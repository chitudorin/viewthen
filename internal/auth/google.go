package auth

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/chitudorin/viewthen/internal/config"
	"github.com/chitudorin/viewthen/internal/store"
)

const (
	// DefaultGoogleAuthURL is Google's OAuth2 authorization endpoint.
	DefaultGoogleAuthURL = "https://accounts.google.com/o/oauth2/v2/auth"
	// DefaultGoogleTokenURL is Google's OAuth2 token exchange endpoint.
	DefaultGoogleTokenURL = "https://oauth2.googleapis.com/token"
	// DefaultGoogleUserInfoURL is Google's OpenID Connect userinfo endpoint.
	DefaultGoogleUserInfoURL = "https://openidconnect.googleapis.com/v1/userinfo"

	oauthCookieTTL = 10 * time.Minute
	sessionTTL     = 30 * 24 * time.Hour
	httpTimeout    = 10 * time.Second
	maxBodyBytes   = 1 << 20
)

// AuthStore defines the store operations needed by auth handlers.
type AuthStore interface {
	SessionStore
	UpsertGoogleUser(ctx context.Context, p store.UpsertGoogleUserParams) (store.User, error)
	CreateSession(ctx context.Context, id string, userID int64, expiresAt time.Time) (store.Session, error)
	DeleteSession(ctx context.Context, sessionID string) error
}

// GoogleOAuthConfig configures Google OAuth2 / OIDC endpoints and credentials.
type GoogleOAuthConfig struct {
	ClientID     string
	ClientSecret string
	RedirectURL  string
	AuthURL      string
	TokenURL     string
	UserInfoURL  string
	HTTPClient   *http.Client
}

// GoogleConfigFromAppConfig builds a GoogleOAuthConfig from application Config.
func GoogleConfigFromAppConfig(cfg config.Config) GoogleOAuthConfig {
	return GoogleOAuthConfig{
		ClientID:     cfg.GoogleClientID,
		ClientSecret: cfg.GoogleClientSecret,
		RedirectURL:  strings.TrimRight(cfg.AppBaseURL, "/") + "/auth/google/callback",
		AuthURL:      DefaultGoogleAuthURL,
		TokenURL:     DefaultGoogleTokenURL,
		UserInfoURL:  DefaultGoogleUserInfoURL,
		HTTPClient:   &http.Client{Timeout: httpTimeout},
	}
}

// HandlerConfig configures the auth Handler.
type HandlerConfig struct {
	Store         AuthStore
	SessionSecret string
	CookieSecure  bool
	SelfHosted    bool
	Google        GoogleOAuthConfig
	Now           func() time.Time
}

// Handler serves ViewThen authentication endpoints.
type Handler struct {
	store         AuthStore
	sessionSecret string
	cookieSecure  bool
	selfHosted    bool
	google        GoogleOAuthConfig
	now           func() time.Time
}

// NewHandler constructs an auth Handler with safe endpoint and HTTP client defaults.
func NewHandler(cfg HandlerConfig) *Handler {
	g := cfg.Google
	if g.AuthURL == "" {
		g.AuthURL = DefaultGoogleAuthURL
	}
	if g.TokenURL == "" {
		g.TokenURL = DefaultGoogleTokenURL
	}
	if g.UserInfoURL == "" {
		g.UserInfoURL = DefaultGoogleUserInfoURL
	}
	if g.HTTPClient == nil {
		g.HTTPClient = &http.Client{Timeout: httpTimeout}
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	return &Handler{
		store:         cfg.Store,
		sessionSecret: cfg.SessionSecret,
		cookieSecure:  cfg.CookieSecure,
		selfHosted:    cfg.SelfHosted,
		google:        g,
		now:           nowFn,
	}
}

// RegisterRoutes mounts the auth routes onto mux.
func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	mux.Handle("GET /auth/me", RequireAuth(http.HandlerFunc(HandleMe)))
	mux.HandleFunc("GET /auth/google", h.HandleGoogleLogin)
	mux.HandleFunc("GET /auth/google/callback", h.HandleGoogleCallback)
	mux.HandleFunc("POST /auth/logout", h.HandleLogout)
	if h.selfHosted {
		mux.HandleFunc("GET /auth/dev-login", h.HandleDevLoginPage)
		mux.HandleFunc("POST /auth/dev-login", h.HandleDevLoginSubmit)
	}
}

type oauthCookiePayload struct {
	State    string `json:"state"`
	Verifier string `json:"verifier"`
}

func (h *Handler) googleConfigured() bool {
	return strings.TrimSpace(h.google.ClientID) != "" &&
		strings.TrimSpace(h.google.ClientSecret) != "" &&
		strings.TrimSpace(h.google.RedirectURL) != ""
}

// HandleGoogleLogin initiates the Google OAuth2 authorization code + PKCE flow.
func (h *Handler) HandleGoogleLogin(w http.ResponseWriter, r *http.Request) {
	if !h.googleConfigured() {
		http.Error(w, "google oauth is not configured", http.StatusServiceUnavailable)
		return
	}

	state, err := GenerateToken(32)
	if err != nil {
		http.Error(w, "failed to initialize login", http.StatusInternalServerError)
		return
	}
	verifier, challenge, err := GeneratePKCE()
	if err != nil {
		http.Error(w, "failed to initialize login", http.StatusInternalServerError)
		return
	}

	rawPayload, err := json.Marshal(oauthCookiePayload{
		State:    state,
		Verifier: verifier,
	})
	if err != nil {
		http.Error(w, "failed to initialize login", http.StatusInternalServerError)
		return
	}

	signed, err := SignCookieValue(string(rawPayload), h.sessionSecret, h.now())
	if err != nil {
		http.Error(w, "failed to initialize login", http.StatusInternalServerError)
		return
	}

	authURL, err := url.Parse(h.google.AuthURL)
	if err != nil {
		http.Error(w, "invalid google auth url", http.StatusInternalServerError)
		return
	}
	q := authURL.Query()
	q.Set("client_id", h.google.ClientID)
	q.Set("redirect_uri", h.google.RedirectURL)
	q.Set("response_type", "code")
	q.Set("scope", "openid email profile")
	q.Set("state", state)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	authURL.RawQuery = q.Encode()

	http.SetCookie(w, &http.Cookie{
		Name:     OAuthCookieName,
		Value:    signed,
		Path:     "/",
		MaxAge:   int(oauthCookieTTL.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   h.cookieSecure,
	})
	http.Redirect(w, r, authURL.String(), http.StatusFound)
}

// HandleGoogleCallback completes the Google OAuth2 login, creates a DB session, and redirects.
func (h *Handler) HandleGoogleCallback(w http.ResponseWriter, r *http.Request) {
	if !h.googleConfigured() {
		http.Error(w, "google oauth is not configured", http.StatusServiceUnavailable)
		return
	}

	// Always clear the transient OAuth state cookie once the callback is reached.
	h.clearCookie(w, OAuthCookieName)

	if oauthErr := strings.TrimSpace(r.URL.Query().Get("error")); oauthErr != "" {
		http.Error(w, "google authentication cancelled or denied", http.StatusBadRequest)
		return
	}

	cookie, err := r.Cookie(OAuthCookieName)
	if err != nil || strings.TrimSpace(cookie.Value) == "" {
		http.Error(w, "missing oauth state cookie", http.StatusBadRequest)
		return
	}

	verified, err := VerifyCookieValue(cookie.Value, h.sessionSecret, oauthCookieTTL, h.now())
	if err != nil {
		http.Error(w, "invalid or expired oauth state", http.StatusBadRequest)
		return
	}

	var payload oauthCookiePayload
	if err := json.Unmarshal([]byte(verified), &payload); err != nil {
		http.Error(w, "invalid oauth state payload", http.StatusBadRequest)
		return
	}

	queryState := r.URL.Query().Get("state")
	if payload.State == "" || queryState == "" || subtle.ConstantTimeCompare([]byte(payload.State), []byte(queryState)) != 1 {
		http.Error(w, "oauth state mismatch", http.StatusBadRequest)
		return
	}

	code := strings.TrimSpace(r.URL.Query().Get("code"))
	if code == "" || payload.Verifier == "" {
		http.Error(w, "missing authorization code", http.StatusBadRequest)
		return
	}

	accessToken, err := h.exchangeCode(r.Context(), code, payload.Verifier)
	if err != nil {
		http.Error(w, "failed to exchange authorization code", http.StatusBadGateway)
		return
	}

	info, err := h.fetchUserInfo(r.Context(), accessToken)
	if err != nil {
		http.Error(w, "failed to fetch Google user profile", http.StatusBadGateway)
		return
	}

	if strings.TrimSpace(info.Sub) == "" || strings.TrimSpace(info.Email) == "" {
		http.Error(w, "incomplete Google profile", http.StatusBadGateway)
		return
	}
	if !info.EmailVerified {
		http.Error(w, "Google account email must be verified", http.StatusForbidden)
		return
	}

	user, err := h.store.UpsertGoogleUser(r.Context(), store.UpsertGoogleUserParams{
		GoogleSub:   strings.TrimSpace(info.Sub),
		Email:       strings.ToLower(strings.TrimSpace(info.Email)),
		DisplayName: strings.TrimSpace(info.Name),
		AvatarURL:   strings.TrimSpace(info.Picture),
	})
	if err != nil {
		if errors.Is(err, store.ErrAccountConflict) {
			http.Error(w, store.ErrAccountConflict.Error(), http.StatusConflict)
			return
		}
		http.Error(w, "failed to save user account", http.StatusInternalServerError)
		return
	}

	if err := h.createSessionAndSetCookie(r.Context(), w, user.ID); err != nil {
		http.Error(w, "failed to create session", http.StatusInternalServerError)
		return
	}

	http.Redirect(w, r, "/subscriptions", http.StatusSeeOther)
}

// HandleLogout deletes the active DB session, clears the session cookie, and redirects to "/".
func (h *Handler) HandleLogout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(SessionCookieName); err == nil && strings.TrimSpace(cookie.Value) != "" {
		if h.store != nil {
			if err := h.store.DeleteSession(r.Context(), HashSessionToken(cookie.Value)); err != nil {
				http.Error(w, "failed to end session", http.StatusInternalServerError)
				return
			}
		}
	}

	h.clearCookie(w, SessionCookieName)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

type googleTokenResponse struct {
	AccessToken string `json:"access_token"`
}

type googleUserInfo struct {
	Sub           string `json:"sub"`
	Email         string `json:"email"`
	EmailVerified bool   `json:"email_verified"`
	Name          string `json:"name"`
	Picture       string `json:"picture"`
}

func (h *Handler) exchangeCode(ctx context.Context, code, codeVerifier string) (string, error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"client_id":     {h.google.ClientID},
		"client_secret": {h.google.ClientSecret},
		"redirect_uri":  {h.google.RedirectURL},
		"code_verifier": {codeVerifier},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.google.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := h.google.HTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("token endpoint returned status %d", resp.StatusCode)
	}

	var tok googleTokenResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBodyBytes)).Decode(&tok); err != nil {
		return "", err
	}
	if strings.TrimSpace(tok.AccessToken) == "" {
		return "", errors.New("empty access_token in token response")
	}
	return tok.AccessToken, nil
}

func (h *Handler) fetchUserInfo(ctx context.Context, accessToken string) (googleUserInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.google.UserInfoURL, nil)
	if err != nil {
		return googleUserInfo{}, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")

	resp, err := h.google.HTTPClient.Do(req)
	if err != nil {
		return googleUserInfo{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return googleUserInfo{}, fmt.Errorf("userinfo endpoint returned status %d", resp.StatusCode)
	}

	var info googleUserInfo
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBodyBytes)).Decode(&info); err != nil {
		return googleUserInfo{}, err
	}
	return info, nil
}

func (h *Handler) createSessionAndSetCookie(ctx context.Context, w http.ResponseWriter, userID int64) error {
	rawToken, err := GenerateToken(32)
	if err != nil {
		return err
	}

	expiresAt := h.now().Add(sessionTTL)
	if _, err := h.store.CreateSession(ctx, HashSessionToken(rawToken), userID, expiresAt); err != nil {
		return err
	}

	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    rawToken,
		Path:     "/",
		MaxAge:   int(sessionTTL.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   h.cookieSecure,
	})
	return nil
}

func (h *Handler) clearCookie(w http.ResponseWriter, name string) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   h.cookieSecure,
	})
}
