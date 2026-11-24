package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/chitudorin/viewthen/internal/db"
	"github.com/chitudorin/viewthen/internal/store"
)

const defaultTestDatabaseURL = "postgres://viewthen:viewthen@127.0.0.1:5432/viewthen_test?sslmode=disable"

func openTestAuthStore(t *testing.T) *store.Store {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL"))
	if dsn == "" {
		dsn = defaultTestDatabaseURL
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("invalid TEST_DATABASE_URL %q: %v", dsn, err)
	}
	if strings.TrimPrefix(u.Path, "/") == "viewthen" {
		t.Fatalf("refusing to run destructive auth tests against main database %q", dsn)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(pool.Close)

	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatalf("migrate test db: %v", err)
	}

	_, err = pool.Exec(ctx, `
		TRUNCATE TABLE
			channel_similarities,
			discovery_impressions,
			digest_logs,
			index_jobs,
			quota_usage,
			watch_later,
			watch_state,
			user_subscriptions,
			videos,
			channels,
			sessions,
			users
		RESTART IDENTITY CASCADE
	`)
	if err != nil {
		t.Fatalf("truncate test tables: %v", err)
	}

	return store.New(pool)
}

func newTestRouter(st *store.Store, h *Handler, secret string) http.Handler {
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	return LoadSession(st)(CSRFMiddleware(secret, false)(mux))
}

func findCookie(cookies []*http.Cookie, name string) *http.Cookie {
	for _, c := range cookies {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func TestGoogleOAuthUnconfiguredReturns503(t *testing.T) {
	h := NewHandler(HandlerConfig{
		SessionSecret: "test-secret",
	})
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	req := httptest.NewRequest(http.MethodGet, "/auth/google", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /auth/google unconfigured = %d, want 503", rec.Code)
	}

	cbReq := httptest.NewRequest(http.MethodGet, "/auth/google/callback?code=x&state=y", nil)
	cbRec := httptest.NewRecorder()
	mux.ServeHTTP(cbRec, cbReq)
	if cbRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /auth/google/callback unconfigured = %d, want 503", cbRec.Code)
	}
}

func TestGoogleOAuthFlowAndLogout(t *testing.T) {
	st := openTestAuthStore(t)
	const secret = "google-oauth-test-secret"

	var receivedVerifier string
	var userinfoPayload map[string]any

	mockGoogle := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			if err := r.ParseForm(); err != nil {
				t.Fatalf("parse token form: %v", err)
			}
			if r.PostForm.Get("client_id") != "test-client-id" || r.PostForm.Get("client_secret") != "test-client-secret" {
				t.Errorf("unexpected client creds: %v", r.PostForm)
			}
			if r.PostForm.Get("code") != "auth-code-123" {
				http.Error(w, "invalid code", http.StatusBadRequest)
				return
			}
			receivedVerifier = r.PostForm.Get("code_verifier")
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "mock-access-token",
				"token_type":   "Bearer",
			})
		case "/userinfo":
			if r.Header.Get("Authorization") != "Bearer mock-access-token" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(userinfoPayload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockGoogle.Close()

	h := NewHandler(HandlerConfig{
		Store:         st,
		SessionSecret: secret,
		CookieSecure:  false,
		Google: GoogleOAuthConfig{
			ClientID:     "test-client-id",
			ClientSecret: "test-client-secret",
			RedirectURL:  "http://localhost:8080/auth/google/callback",
			AuthURL:      mockGoogle.URL + "/authorize",
			TokenURL:     mockGoogle.URL + "/token",
			UserInfoURL:  mockGoogle.URL + "/userinfo",
			HTTPClient:   mockGoogle.Client(),
		},
	})
	router := newTestRouter(st, h, secret)

	t.Run("happy path login, /auth/me, and logout invalidating session", func(t *testing.T) {
		userinfoPayload = map[string]any{
			"sub":            "google-sub-001",
			"email":          "  Alice@Example.COM  ",
			"email_verified": true,
			"name":           "Alice",
			"picture":        "https://example.com/alice.png",
		}

		// Step 1: GET /auth/google
		loginReq := httptest.NewRequest(http.MethodGet, "/auth/google", nil)
		loginRec := httptest.NewRecorder()
		router.ServeHTTP(loginRec, loginReq)

		if loginRec.Code != http.StatusFound {
			t.Fatalf("GET /auth/google status = %d, want 302", loginRec.Code)
		}
		oauthCookie := findCookie(loginRec.Result().Cookies(), OAuthCookieName)
		if oauthCookie == nil || oauthCookie.Value == "" {
			t.Fatal("expected vt_oauth cookie to be set")
		}
		if !oauthCookie.HttpOnly || oauthCookie.SameSite != http.SameSiteLaxMode {
			t.Fatalf("unexpected vt_oauth cookie flags: %+v", oauthCookie)
		}

		authLoc, err := url.Parse(loginRec.Header().Get("Location"))
		if err != nil {
			t.Fatalf("parse redirect Location: %v", err)
		}
		q := authLoc.Query()
		if q.Get("scope") != "openid email profile" || q.Get("code_challenge_method") != "S256" {
			t.Fatalf("unexpected OAuth authorize params: %v", q)
		}
		state := q.Get("state")
		challenge := q.Get("code_challenge")
		if state == "" || challenge == "" {
			t.Fatal("expected non-empty state and code_challenge")
		}

		// Step 2: GET /auth/google/callback
		cbReq := httptest.NewRequest(http.MethodGet, "/auth/google/callback?code=auth-code-123&state="+url.QueryEscape(state), nil)
		cbReq.AddCookie(oauthCookie)
		cbRec := httptest.NewRecorder()
		router.ServeHTTP(cbRec, cbReq)

		if cbRec.Code != http.StatusSeeOther {
			t.Fatalf("GET /auth/google/callback status = %d, want 303 (body=%s)", cbRec.Code, cbRec.Body.String())
		}
		if loc := cbRec.Header().Get("Location"); loc != "/subscriptions" {
			t.Fatalf("callback Location = %q, want /subscriptions", loc)
		}

		// Verify PKCE S256 verifier matches challenge sent on /auth/google.
		sum := sha256.Sum256([]byte(receivedVerifier))
		if gotChallenge := base64.RawURLEncoding.EncodeToString(sum[:]); gotChallenge != challenge {
			t.Fatalf("PKCE challenge mismatch: got %q, want %q", gotChallenge, challenge)
		}

		clearedOAuth := findCookie(cbRec.Result().Cookies(), OAuthCookieName)
		if clearedOAuth == nil || clearedOAuth.MaxAge != -1 {
			t.Fatalf("expected vt_oauth cookie to be cleared, got %+v", clearedOAuth)
		}

		sessionCookie := findCookie(cbRec.Result().Cookies(), SessionCookieName)
		if sessionCookie == nil || sessionCookie.Value == "" {
			t.Fatal("expected vt_session cookie to be set")
		}
		if !sessionCookie.HttpOnly || sessionCookie.SameSite != http.SameSiteLaxMode || sessionCookie.Path != "/" {
			t.Fatalf("unexpected vt_session cookie flags: %+v", sessionCookie)
		}

		// Confirm DB stores only the SHA-256 hash, not the raw token.
		if _, err := st.GetSessionUser(context.Background(), sessionCookie.Value); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("DB must not store raw session token; got err=%v", err)
		}
		dbUser, err := st.GetSessionUser(context.Background(), HashSessionToken(sessionCookie.Value))
		if err != nil || dbUser.Email != "alice@example.com" {
			t.Fatalf("GetSessionUser(hashed) failed: user=%+v err=%v", dbUser, err)
		}

		// Step 3: GET /auth/me succeeds with vt_session.
		csrfCookie := findCookie(loginRec.Result().Cookies(), CSRFCookieName)
		meReq := httptest.NewRequest(http.MethodGet, "/auth/me", nil)
		meReq.AddCookie(sessionCookie)
		meReq.AddCookie(csrfCookie)
		meRec := httptest.NewRecorder()
		router.ServeHTTP(meRec, meReq)
		if meRec.Code != http.StatusOK {
			t.Fatalf("GET /auth/me status = %d, want 200", meRec.Code)
		}

		// Compute valid session-bound CSRF token and POST /auth/logout.
		authedReq := meReq.WithContext(WithUser(meReq.Context(), dbUser))
		authedReq = authedReq.WithContext(withSessionID(authedReq.Context(), HashSessionToken(sessionCookie.Value)))
		csrfTok := CSRFToken(authedReq, secret)

		logoutForm := url.Values{"csrf_token": {csrfTok}}
		logoutReq := httptest.NewRequest(http.MethodPost, "/auth/logout", strings.NewReader(logoutForm.Encode()))
		logoutReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		logoutReq.AddCookie(sessionCookie)
		logoutReq.AddCookie(csrfCookie)
		logoutRec := httptest.NewRecorder()
		router.ServeHTTP(logoutRec, logoutReq)

		if logoutRec.Code != http.StatusSeeOther {
			t.Fatalf("POST /auth/logout status = %d, want 303", logoutRec.Code)
		}
		if loc := logoutRec.Header().Get("Location"); loc != "/" {
			t.Fatalf("logout Location = %q, want /", loc)
		}
		clearedSession := findCookie(logoutRec.Result().Cookies(), SessionCookieName)
		if clearedSession == nil || clearedSession.MaxAge != -1 {
			t.Fatalf("expected vt_session cookie to be cleared on logout, got %+v", clearedSession)
		}

		// Session is invalidated in DB and /auth/me rejects old token.
		if _, err := st.GetSessionUser(context.Background(), HashSessionToken(sessionCookie.Value)); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("expected ErrNotFound after logout, got %v", err)
		}
		afterLogoutReq := httptest.NewRequest(http.MethodGet, "/auth/me", nil)
		afterLogoutReq.Header.Set("Accept", "application/json")
		afterLogoutReq.AddCookie(sessionCookie)
		afterLogoutRec := httptest.NewRecorder()
		router.ServeHTTP(afterLogoutRec, afterLogoutReq)
		if afterLogoutRec.Code != http.StatusUnauthorized {
			t.Fatalf("GET /auth/me after logout = %d, want 401", afterLogoutRec.Code)
		}
	})

	t.Run("tampered or missing state rejected", func(t *testing.T) {
		// Missing cookie.
		req1 := httptest.NewRequest(http.MethodGet, "/auth/google/callback?code=auth-code-123&state=abc", nil)
		rec1 := httptest.NewRecorder()
		router.ServeHTTP(rec1, req1)
		if rec1.Code != http.StatusBadRequest {
			t.Fatalf("missing vt_oauth status = %d, want 400", rec1.Code)
		}

		// Tampered vt_oauth cookie.
		req2 := httptest.NewRequest(http.MethodGet, "/auth/google/callback?code=auth-code-123&state=abc", nil)
		req2.AddCookie(&http.Cookie{Name: OAuthCookieName, Value: "tampered.cookie.sig"})
		rec2 := httptest.NewRecorder()
		router.ServeHTTP(rec2, req2)
		if rec2.Code != http.StatusBadRequest {
			t.Fatalf("tampered vt_oauth status = %d, want 400", rec2.Code)
		}

		// Valid cookie but mismatched state query param.
		loginRec := httptest.NewRecorder()
		router.ServeHTTP(loginRec, httptest.NewRequest(http.MethodGet, "/auth/google", nil))
		oauthCookie := findCookie(loginRec.Result().Cookies(), OAuthCookieName)

		req3 := httptest.NewRequest(http.MethodGet, "/auth/google/callback?code=auth-code-123&state=wrong-state", nil)
		req3.AddCookie(oauthCookie)
		rec3 := httptest.NewRecorder()
		router.ServeHTTP(rec3, req3)
		if rec3.Code != http.StatusBadRequest {
			t.Fatalf("state mismatch status = %d, want 400", rec3.Code)
		}
	})

	t.Run("unverified email rejected", func(t *testing.T) {
		userinfoPayload = map[string]any{
			"sub":            "google-sub-unverified",
			"email":          "unverified@example.com",
			"email_verified": false,
			"name":           "Unverified",
		}

		loginRec := httptest.NewRecorder()
		router.ServeHTTP(loginRec, httptest.NewRequest(http.MethodGet, "/auth/google", nil))
		oauthCookie := findCookie(loginRec.Result().Cookies(), OAuthCookieName)
		authLoc, _ := url.Parse(loginRec.Header().Get("Location"))
		state := authLoc.Query().Get("state")

		cbReq := httptest.NewRequest(http.MethodGet, "/auth/google/callback?code=auth-code-123&state="+url.QueryEscape(state), nil)
		cbReq.AddCookie(oauthCookie)
		cbRec := httptest.NewRecorder()
		router.ServeHTTP(cbRec, cbReq)

		if cbRec.Code != http.StatusForbidden {
			t.Fatalf("unverified email status = %d, want 403", cbRec.Code)
		}
		if _, err := st.GetUserByEmail(context.Background(), "unverified@example.com"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("unverified user must not be persisted, got err=%v", err)
		}
	})

	t.Run("ErrAccountConflict returns 409", func(t *testing.T) {
		if _, err := st.UpsertGoogleUser(context.Background(), store.UpsertGoogleUserParams{
			GoogleSub:   "existing-google-sub",
			Email:       "conflict@example.com",
			DisplayName: "Existing",
		}); err != nil {
			t.Fatalf("seed user: %v", err)
		}

		userinfoPayload = map[string]any{
			"sub":            "other-google-sub",
			"email":          "conflict@example.com",
			"email_verified": true,
			"name":           "Conflicting",
		}

		loginRec := httptest.NewRecorder()
		router.ServeHTTP(loginRec, httptest.NewRequest(http.MethodGet, "/auth/google", nil))
		oauthCookie := findCookie(loginRec.Result().Cookies(), OAuthCookieName)
		authLoc, _ := url.Parse(loginRec.Header().Get("Location"))
		state := authLoc.Query().Get("state")

		cbReq := httptest.NewRequest(http.MethodGet, "/auth/google/callback?code=auth-code-123&state="+url.QueryEscape(state), nil)
		cbReq.AddCookie(oauthCookie)
		cbRec := httptest.NewRecorder()
		router.ServeHTTP(cbRec, cbReq)

		if cbRec.Code != http.StatusConflict {
			t.Fatalf("account conflict status = %d, want 409", cbRec.Code)
		}
		if findCookie(cbRec.Result().Cookies(), SessionCookieName) != nil {
			t.Fatal("must not set vt_session on account conflict")
		}
	})
}
