package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/chitudorin/viewthen/internal/store"
)

type stubSessionStore struct {
	users      map[string]store.User
	getErr     error
	touchErr   error
	touchCalls []int64
}

func (s *stubSessionStore) GetSessionUser(_ context.Context, sessionID string) (store.User, error) {
	if s.getErr != nil {
		return store.User{}, s.getErr
	}
	u, ok := s.users[sessionID]
	if !ok {
		return store.User{}, store.ErrNotFound
	}
	return u, nil
}

func (s *stubSessionStore) TouchUserActivity(_ context.Context, userID int64) error {
	s.touchCalls = append(s.touchCalls, userID)
	return s.touchErr
}

func TestLoadSessionAndTouchThrottling(t *testing.T) {
	rawToken := "raw-session-token"
	hashedID := HashSessionToken(rawToken)

	t.Run("attaches user and skips touch when active recently", func(t *testing.T) {
		st := &stubSessionStore{
			users: map[string]store.User{
				hashedID: {
					ID:           42,
					Email:        "alice@example.com",
					LastActiveAt: time.Now().Add(-15 * time.Minute),
				},
			},
		}

		var gotUser store.User
		var gotOK bool
		var gotSessID string
		handler := LoadSession(st)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotUser, gotOK = UserFromContext(r.Context())
			gotSessID, _ = SessionIDFromContext(r.Context())
			w.WriteHeader(http.StatusOK)
		}))

		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: rawToken})
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if !gotOK || gotUser.ID != 42 {
			t.Fatalf("expected user ID 42, got %+v (ok=%v)", gotUser, gotOK)
		}
		if gotSessID != hashedID {
			t.Fatalf("session ID = %q, want %q", gotSessID, hashedID)
		}
		if len(st.touchCalls) != 0 {
			t.Fatalf("expected no TouchUserActivity calls, got %v", st.touchCalls)
		}
	})

	t.Run("touches user activity when older than one hour", func(t *testing.T) {
		st := &stubSessionStore{
			users: map[string]store.User{
				hashedID: {
					ID:           7,
					Email:        "bob@example.com",
					LastActiveAt: time.Now().Add(-65 * time.Minute),
				},
			},
		}

		handler := LoadSession(st)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))

		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: rawToken})
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if len(st.touchCalls) != 1 || st.touchCalls[0] != 7 {
			t.Fatalf("touchCalls = %v, want [7]", st.touchCalls)
		}
	})

	t.Run("unknown or missing cookie leaves request unauthenticated", func(t *testing.T) {
		st := &stubSessionStore{users: map[string]store.User{}}
		var gotOK bool
		handler := LoadSession(st)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, gotOK = UserFromContext(r.Context())
			w.WriteHeader(http.StatusOK)
		}))

		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: "unknown"})
		handler.ServeHTTP(httptest.NewRecorder(), req)
		if gotOK {
			t.Fatal("expected unauthenticated context for unknown token")
		}

		req2 := httptest.NewRequest(http.MethodGet, "/", nil)
		handler.ServeHTTP(httptest.NewRecorder(), req2)
		if gotOK {
			t.Fatal("expected unauthenticated context without cookie")
		}
	})

	t.Run("logs unexpected session store and touch errors", func(t *testing.T) {
		var logBuf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logBuf, nil))

		dbErrStore := &stubSessionStore{getErr: errors.New("connection reset")}
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: rawToken})
		LoadSessionWithLogger(dbErrStore, logger)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		})).ServeHTTP(httptest.NewRecorder(), req)
		if !strings.Contains(logBuf.String(), "load session failed") {
			t.Fatalf("expected load session error log, got %q", logBuf.String())
		}

		logBuf.Reset()
		touchErrStore := &stubSessionStore{
			users: map[string]store.User{
				hashedID: {ID: 99, LastActiveAt: time.Now().Add(-2 * time.Hour)},
			},
			touchErr: errors.New("touch failed"),
		}
		req2 := httptest.NewRequest(http.MethodGet, "/", nil)
		req2.AddCookie(&http.Cookie{Name: SessionCookieName, Value: rawToken})
		LoadSessionWithLogger(touchErrStore, logger)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		})).ServeHTTP(httptest.NewRecorder(), req2)
		if !strings.Contains(logBuf.String(), "touch user activity failed") {
			t.Fatalf("expected touch user activity warning log, got %q", logBuf.String())
		}
	})
}

func TestRequireAuthAndMe(t *testing.T) {
	protectedMe := RequireAuth(http.HandlerFunc(HandleMe))

	t.Run("unauthenticated /api/ returns 401 JSON", func(t *testing.T) {
		h := RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			t.Fatal("next handler should not run")
		}))
		req := httptest.NewRequest(http.MethodGet, "/api/videos", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Fatalf("Content-Type = %q, want application/json", ct)
		}
	})

	t.Run("unauthenticated Accept application/json on /auth/me returns 401 JSON", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/auth/me", nil)
		req.Header.Set("Accept", "application/json")
		rec := httptest.NewRecorder()
		protectedMe.ServeHTTP(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
	})

	t.Run("unauthenticated browser request redirects 303 to /", func(t *testing.T) {
		h := RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			t.Fatal("next handler should not run")
		}))
		req := httptest.NewRequest(http.MethodGet, "/subscriptions", nil)
		req.Header.Set("Accept", "text/html")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusSeeOther {
			t.Fatalf("status = %d, want 303", rec.Code)
		}
		if loc := rec.Header().Get("Location"); loc != "/" {
			t.Fatalf("Location = %q, want /", loc)
		}
	})

	t.Run("authenticated GET /auth/me returns safe profile JSON only", func(t *testing.T) {
		user := store.User{
			ID:           15,
			GoogleSub:    "secret-sub-should-not-leak",
			Email:        "carol@example.com",
			DisplayName:  "Carol",
			AvatarURL:    "https://example.com/carol.png",
			Plan:         "pro",
			SelectedYear: 2012,
			Timezone:     "Europe/London",
			RSSToken:     "secret-rss-token-should-not-leak",
		}
		req := httptest.NewRequest(http.MethodGet, "/auth/me", nil)
		req = req.WithContext(WithUser(req.Context(), user))
		rec := httptest.NewRecorder()
		protectedMe.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}

		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode /auth/me JSON: %v", err)
		}
		if len(body) != 7 {
			t.Fatalf("expected exactly 7 fields in /auth/me response, got %d (%v)", len(body), body)
		}
		if body["email"] != "carol@example.com" || body["plan"] != "pro" || body["timezone"] != "Europe/London" {
			t.Fatalf("unexpected profile body: %v", body)
		}
		if _, leaked := body["rss_token"]; leaked {
			t.Fatal("rss_token must not be exposed in /auth/me")
		}
		if _, leaked := body["google_sub"]; leaked {
			t.Fatal("google_sub must not be exposed in /auth/me")
		}
	})
}

func TestCSRFMiddleware(t *testing.T) {
	const secret = "csrf-test-secret"
	rawToken := "user-session-token"
	hashedID := HashSessionToken(rawToken)

	st := &stubSessionStore{
		users: map[string]store.User{
			hashedID: {ID: 1, Email: "alice@example.com", LastActiveAt: time.Now()},
		},
	}

	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(CSRFToken(r, secret)))
	})
	chain := LoadSession(st)(CSRFMiddleware(secret, false)(okHandler))

	// GET sets vt_csrf cookie and generates an anonymous CSRF token.
	getReq := httptest.NewRequest(http.MethodGet, "/auth/dev-login", nil)
	getRec := httptest.NewRecorder()
	chain.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET status = %d, want 200", getRec.Code)
	}
	var csrfCookie *http.Cookie
	for _, c := range getRec.Result().Cookies() {
		if c.Name == CSRFCookieName {
			csrfCookie = c
		}
	}
	if csrfCookie == nil || csrfCookie.Value == "" {
		t.Fatal("expected vt_csrf cookie to be set on GET")
	}
	anonToken := getRec.Body.String()
	if anonToken == "" {
		t.Fatal("expected non-empty CSRF token")
	}

	// Mutating request without CSRF token or cookie is rejected.
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		req := httptest.NewRequest(method, "/subscriptions/add", nil)
		rec := httptest.NewRecorder()
		chain.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s without CSRF expected 403, got %d", method, rec.Code)
		}
	}

	// Valid anonymous POST with csrf_token form field succeeds.
	form := url.Values{"csrf_token": {anonToken}}
	postReq := httptest.NewRequest(http.MethodPost, "/auth/dev-login", strings.NewReader(form.Encode()))
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postReq.AddCookie(csrfCookie)
	postRec := httptest.NewRecorder()
	chain.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusOK {
		t.Fatalf("POST with valid anon CSRF form field = %d, want 200", postRec.Code)
	}

	// Anonymous CSRF token MUST be rejected once a session is active.
	authPost := httptest.NewRequest(http.MethodPost, "/auth/logout", strings.NewReader(form.Encode()))
	authPost.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	authPost.AddCookie(csrfCookie)
	authPost.AddCookie(&http.Cookie{Name: SessionCookieName, Value: rawToken})
	authRec := httptest.NewRecorder()
	chain.ServeHTTP(authRec, authPost)
	if authRec.Code != http.StatusForbidden {
		t.Fatalf("POST with anon CSRF token under authenticated session = %d, want 403", authRec.Code)
	}

	// Fetch session-bound CSRF token and verify X-CSRF-Token header succeeds.
	authGet := httptest.NewRequest(http.MethodGet, "/subscriptions", nil)
	authGet.AddCookie(csrfCookie)
	authGet.AddCookie(&http.Cookie{Name: SessionCookieName, Value: rawToken})
	authGetRec := httptest.NewRecorder()
	chain.ServeHTTP(authGetRec, authGet)
	sessionToken := authGetRec.Body.String()
	if sessionToken == anonToken {
		t.Fatal("session CSRF token must differ from anonymous CSRF token")
	}

	apiPost := httptest.NewRequest(http.MethodPost, "/api/watch-state", nil)
	apiPost.Header.Set("X-CSRF-Token", sessionToken)
	apiPost.AddCookie(csrfCookie)
	apiPost.AddCookie(&http.Cookie{Name: SessionCookieName, Value: rawToken})
	apiRec := httptest.NewRecorder()
	chain.ServeHTTP(apiRec, apiPost)
	if apiRec.Code != http.StatusOK {
		t.Fatalf("POST /api/watch-state with valid X-CSRF-Token = %d, want 200", apiRec.Code)
	}

	// Exact /digest/unsubscribe exemption works; non-exact paths are still blocked.
	unsubReq := httptest.NewRequest(http.MethodPost, "/digest/unsubscribe", nil)
	unsubRec := httptest.NewRecorder()
	chain.ServeHTTP(unsubRec, unsubReq)
	if unsubRec.Code != http.StatusOK {
		t.Fatalf("POST /digest/unsubscribe = %d, want 200", unsubRec.Code)
	}

	nonExactReq := httptest.NewRequest(http.MethodPost, "/digest/unsubscribe/extra", nil)
	nonExactRec := httptest.NewRecorder()
	chain.ServeHTTP(nonExactRec, nonExactReq)
	if nonExactRec.Code != http.StatusForbidden {
		t.Fatalf("POST /digest/unsubscribe/extra = %d, want 403", nonExactRec.Code)
	}

	// Multipart upload with csrf_token form field within 4 MiB passes and preserves file for handler.
	var mpBody bytes.Buffer
	mw := multipart.NewWriter(&mpBody)
	_ = mw.WriteField("csrf_token", sessionToken)
	fw, err := mw.CreateFormFile("file", "subs.csv")
	if err != nil {
		t.Fatalf("CreateFormFile: %v", err)
	}
	_, _ = fw.Write([]byte("Channel Id\nUC_x5XG1OV2P6uZZ5FSM9Ttw\n"))
	_ = mw.Close()

	mpHandler := LoadSession(st)(CSRFMiddleware(secret, false)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f, _, err := r.FormFile("file")
		if err != nil {
			t.Fatalf("downstream FormFile failed: %v", err)
		}
		f.Close()
		w.WriteHeader(http.StatusOK)
	})))

	mpReq := httptest.NewRequest(http.MethodPost, "/subscriptions/import/preview", &mpBody)
	mpReq.Header.Set("Content-Type", mw.FormDataContentType())
	mpReq.AddCookie(csrfCookie)
	mpReq.AddCookie(&http.Cookie{Name: SessionCookieName, Value: rawToken})
	mpRec := httptest.NewRecorder()
	mpHandler.ServeHTTP(mpRec, mpReq)
	if mpRec.Code != http.StatusOK {
		t.Fatalf("multipart CSRF form POST = %d, want 200", mpRec.Code)
	}

	// Oversized (> 4 MiB) form/multipart payload without X-CSRF-Token fails safely with 413.
	var bigBody bytes.Buffer
	bigMW := multipart.NewWriter(&bigBody)
	_ = bigMW.WriteField("csrf_token", sessionToken)
	bigFW, err := bigMW.CreateFormFile("file", "huge.csv")
	if err != nil {
		t.Fatalf("CreateFormFile huge: %v", err)
	}
	_, _ = bigFW.Write(bytes.Repeat([]byte("a"), maxCSRFFormBytes+1024))
	_ = bigMW.Close()

	bigReq := httptest.NewRequest(http.MethodPost, "/subscriptions/import/preview", &bigBody)
	bigReq.Header.Set("Content-Type", bigMW.FormDataContentType())
	bigReq.AddCookie(csrfCookie)
	bigReq.AddCookie(&http.Cookie{Name: SessionCookieName, Value: rawToken})
	bigRec := httptest.NewRecorder()
	mpHandler.ServeHTTP(bigRec, bigReq)
	if bigRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized multipart CSRF POST = %d, want 413", bigRec.Code)
	}
}
