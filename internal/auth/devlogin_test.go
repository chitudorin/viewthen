package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/chitudorin/viewthen/internal/store"
)

var csrfInputRe = regexp.MustCompile(`<input[^>]*name="csrf_token"[^>]*value="([^"]+)"`)

func TestDevLoginDisabledReturns404(t *testing.T) {
	const secret = "dev-login-disabled-secret"
	h := NewHandler(HandlerConfig{
		SessionSecret: secret,
		DevLogin:      false,
	})
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	for _, method := range []string{http.MethodGet, http.MethodPost} {
		req := httptest.NewRequest(method, "/auth/dev-login", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s /auth/dev-login with DEV_LOGIN=false = %d, want 404", method, rec.Code)
		}
	}

	// Also verify through full middleware chain with a valid CSRF token.
	chain := CSRFMiddleware(secret, false)(mux)
	getRec := httptest.NewRecorder()
	chain.ServeHTTP(getRec, httptest.NewRequest(http.MethodGet, "/auth/google", nil))
	csrfCookie := findCookie(getRec.Result().Cookies(), CSRFCookieName)

	reqForToken := httptest.NewRequest(http.MethodGet, "/", nil)
	reqForToken.AddCookie(csrfCookie)
	tok := CSRFToken(reqForToken, secret)

	postReq := httptest.NewRequest(http.MethodPost, "/auth/dev-login", strings.NewReader(url.Values{"csrf_token": {tok}}.Encode()))
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postReq.AddCookie(csrfCookie)
	postRec := httptest.NewRecorder()
	chain.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusNotFound {
		t.Fatalf("POST /auth/dev-login through middleware with DEV_LOGIN=false = %d, want 404", postRec.Code)
	}
}

func TestDevLoginFlow(t *testing.T) {
	st := openTestAuthStore(t)
	const secret = "dev-login-enabled-secret"

	h := NewHandler(HandlerConfig{
		Store:         st,
		SessionSecret: secret,
		CookieSecure:  false,
		DevLogin:      true,
	})
	router := newTestRouter(st, h, secret)

	// Step 1: GET /auth/dev-login renders form with CSRF hidden input.
	getReq := httptest.NewRequest(http.MethodGet, "/auth/dev-login", nil)
	getRec := httptest.NewRecorder()
	router.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET /auth/dev-login = %d, want 200", getRec.Code)
	}
	if ct := getRec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("Content-Type = %q, want text/html", ct)
	}
	csrfCookie := findCookie(getRec.Result().Cookies(), CSRFCookieName)
	if csrfCookie == nil || csrfCookie.Value == "" {
		t.Fatal("expected vt_csrf cookie to be set")
	}

	m := csrfInputRe.FindStringSubmatch(getRec.Body.String())
	if len(m) != 2 || m[1] == "" {
		t.Fatalf("expected hidden csrf_token input in HTML form, got:\n%s", getRec.Body.String())
	}
	csrfTok := m[1]

	// Step 2: POST without CSRF token is rejected.
	noCSRFReq := httptest.NewRequest(http.MethodPost, "/auth/dev-login", strings.NewReader("email=dev@example.com"))
	noCSRFReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	noCSRFRec := httptest.NewRecorder()
	router.ServeHTTP(noCSRFRec, noCSRFReq)
	if noCSRFRec.Code != http.StatusForbidden {
		t.Fatalf("POST /auth/dev-login without CSRF = %d, want 403", noCSRFRec.Code)
	}

	// Step 3: POST with invalid email is rejected with 400.
	badEmailForm := url.Values{
		"csrf_token": {csrfTok},
		"email":      {"not-an-email"},
	}
	badEmailReq := httptest.NewRequest(http.MethodPost, "/auth/dev-login", strings.NewReader(badEmailForm.Encode()))
	badEmailReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	badEmailReq.AddCookie(csrfCookie)
	badEmailRec := httptest.NewRecorder()
	router.ServeHTTP(badEmailRec, badEmailReq)
	if badEmailRec.Code != http.StatusBadRequest {
		t.Fatalf("POST /auth/dev-login invalid email = %d, want 400", badEmailRec.Code)
	}

	// Step 4: Valid POST signs in user, sets session cookie, redirects 303 to /subscriptions.
	form := url.Values{
		"csrf_token":   {csrfTok},
		"email":        {"DevUser@Example.com"},
		"display_name": {"Dev User"},
	}
	postReq := httptest.NewRequest(http.MethodPost, "/auth/dev-login", strings.NewReader(form.Encode()))
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postReq.AddCookie(csrfCookie)
	postRec := httptest.NewRecorder()
	router.ServeHTTP(postRec, postReq)

	if postRec.Code != http.StatusSeeOther {
		t.Fatalf("POST /auth/dev-login = %d, want 303 (body=%s)", postRec.Code, postRec.Body.String())
	}
	if loc := postRec.Header().Get("Location"); loc != "/subscriptions" {
		t.Fatalf("Location = %q, want /subscriptions", loc)
	}

	sessCookie := findCookie(postRec.Result().Cookies(), SessionCookieName)
	if sessCookie == nil || sessCookie.Value == "" {
		t.Fatal("expected vt_session cookie to be set")
	}

	dbUser, err := st.GetUserByEmail(context.Background(), "devuser@example.com")
	if err != nil {
		t.Fatalf("GetUserByEmail failed: %v", err)
	}
	if dbUser.GoogleSub != "" || dbUser.DisplayName != "Dev User" {
		t.Fatalf("unexpected dev user: %+v", dbUser)
	}

	// Step 5: GET /auth/me returns the signed-in dev user.
	meReq := httptest.NewRequest(http.MethodGet, "/auth/me", nil)
	meReq.AddCookie(sessCookie)
	meRec := httptest.NewRecorder()
	router.ServeHTTP(meRec, meReq)
	if meRec.Code != http.StatusOK {
		t.Fatalf("GET /auth/me = %d, want 200", meRec.Code)
	}
	var me MeResponse
	if err := json.Unmarshal(meRec.Body.Bytes(), &me); err != nil {
		t.Fatalf("decode /auth/me: %v", err)
	}
	if me.Email != "devuser@example.com" || me.DisplayName != "Dev User" {
		t.Fatalf("unexpected /auth/me response: %+v", me)
	}

	// Step 6: Dev-login refuses to hijack an existing Google-linked account.
	_, err = st.UpsertGoogleUser(context.Background(), store.UpsertGoogleUserParams{
		GoogleSub:   "sub-real",
		Email:       "googleuser@example.com",
		DisplayName: "Google Real",
		AvatarURL:   "https://example.com/g.png",
	})
	if err != nil {
		t.Fatalf("seed google user: %v", err)
	}
	conflictForm := url.Values{
		"csrf_token":   {csrfTok},
		"email":        {"googleuser@example.com"},
		"display_name": {"Attacker"},
	}
	conflictReq := httptest.NewRequest(http.MethodPost, "/auth/dev-login", strings.NewReader(conflictForm.Encode()))
	conflictReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	conflictReq.AddCookie(csrfCookie)
	conflictRec := httptest.NewRecorder()
	router.ServeHTTP(conflictRec, conflictReq)
	if conflictRec.Code != http.StatusConflict {
		t.Fatalf("POST /auth/dev-login against Google account = %d, want 409", conflictRec.Code)
	}
	googleUser, err := st.GetUserByEmail(context.Background(), "googleuser@example.com")
	if err != nil || googleUser.DisplayName != "Google Real" || googleUser.AvatarURL != "https://example.com/g.png" {
		t.Fatalf("Google account should remain unchanged after conflict, got %+v (err=%v)", googleUser, err)
	}

	// Step 7: Oversized dev-login payload returns 413.
	bigForm := url.Values{
		"email":        {"devuser@example.com"},
		"display_name": {strings.Repeat("x", maxDevLoginBodyBytes+256)},
	}
	bigReq := httptest.NewRequest(http.MethodPost, "/auth/dev-login", strings.NewReader(bigForm.Encode()))
	bigReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	bigReq.Header.Set("X-CSRF-Token", csrfTok)
	bigReq.AddCookie(csrfCookie)
	bigRec := httptest.NewRecorder()
	router.ServeHTTP(bigRec, bigReq)
	if bigRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized POST /auth/dev-login = %d, want 413", bigRec.Code)
	}
}
