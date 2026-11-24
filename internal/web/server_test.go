package web

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chitudorin/viewthen/internal/auth"
	"github.com/chitudorin/viewthen/internal/store"
)

type pipeAddr string

func (a pipeAddr) Network() string { return "pipe" }
func (a pipeAddr) String() string  { return string(a) }

type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{
		conns:  make(chan net.Conn),
		closed: make(chan struct{}),
	}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() {
		close(l.closed)
	})
	return nil
}

func (l *pipeListener) Addr() net.Addr {
	return pipeAddr("pipe-listener")
}

func (l *pipeListener) DialContext(ctx context.Context, _, _ string) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case l.conns <- server:
		return client, nil
	case <-l.closed:
		client.Close()
		server.Close()
		return nil, net.ErrClosed
	case <-ctx.Done():
		client.Close()
		server.Close()
		return nil, ctx.Err()
	}
}

func TestHealthzOK(t *testing.T) {
	srv := NewServer(ServerConfig{Addr: ":8080"})

	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /healthz status = %d, want %d", rec.Code, http.StatusOK)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}

	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode JSON body: %v", err)
	}
	if body["status"] != "ok" {
		t.Errorf("status = %q, want ok", body["status"])
	}
}

func TestHealthzReadinessCheck(t *testing.T) {
	t.Run("healthy readiness check", func(t *testing.T) {
		called := false
		srv := NewServer(ServerConfig{
			ReadinessCheck: func(context.Context) error {
				called = true
				return nil
			},
		})

		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)

		if !called {
			t.Fatal("expected readiness check to be called")
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
		}
	})

	t.Run("failing readiness check returns 503", func(t *testing.T) {
		srv := NewServer(ServerConfig{
			ReadinessCheck: func(context.Context) error {
				return errors.New("database unreachable")
			},
		})

		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusServiceUnavailable)
		}

		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode JSON body: %v", err)
		}
		if body["status"] != "unavailable" {
			t.Errorf("status = %q, want unavailable", body["status"])
		}
	})
}

func TestHealthzMethodNotAllowed(t *testing.T) {
	srv := NewServer(ServerConfig{})

	req := httptest.NewRequest(http.MethodPost, "/healthz", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /healthz status = %d, want %d", rec.Code, http.StatusMethodNotAllowed)
	}
}

func TestServerTimeoutsConfigured(t *testing.T) {
	srv := NewServer(ServerConfig{})
	hs := srv.HTTPServer()

	if hs.ReadHeaderTimeout <= 0 {
		t.Errorf("ReadHeaderTimeout = %v, want > 0", hs.ReadHeaderTimeout)
	}
	if hs.ReadTimeout <= 0 {
		t.Errorf("ReadTimeout = %v, want > 0", hs.ReadTimeout)
	}
	if hs.WriteTimeout <= 0 {
		t.Errorf("WriteTimeout = %v, want > 0", hs.WriteTimeout)
	}
	if hs.IdleTimeout <= 0 {
		t.Errorf("IdleTimeout = %v, want > 0", hs.IdleTimeout)
	}
}

func TestServerGracefulShutdown(t *testing.T) {
	ln := newPipeListener()

	srv := NewServer(ServerConfig{
		Addr:            ":0",
		ShutdownTimeout: 2 * time.Second,
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Serve(ctx, ln)
	}()

	client := &http.Client{
		Transport: &http.Transport{
			DialContext: ln.DialContext,
		},
	}
	defer client.CloseIdleConnections()

	resp, err := client.Get("http://viewthen.test/healthz")
	if err != nil {
		t.Fatalf("GET /healthz failed: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /healthz status = %d, want %d", resp.StatusCode, http.StatusOK)
	}

	cancel()

	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("Serve() returned error after cancel: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Serve() did not shut down within timeout")
	}
}

type stubWebAuthStore struct {
	users map[string]store.User
}

func (s *stubWebAuthStore) GetSessionUser(_ context.Context, sessionID string) (store.User, error) {
	u, ok := s.users[sessionID]
	if !ok {
		return store.User{}, store.ErrNotFound
	}
	return u, nil
}

func (s *stubWebAuthStore) TouchUserActivity(context.Context, int64) error { return nil }
func (s *stubWebAuthStore) UpsertGoogleUser(context.Context, store.UpsertGoogleUserParams) (store.User, error) {
	return store.User{}, errors.New("not implemented")
}
func (s *stubWebAuthStore) CreateSession(context.Context, string, int64, time.Time) (store.Session, error) {
	return store.Session{}, errors.New("not implemented")
}
func (s *stubWebAuthStore) DeleteSession(context.Context, string) error { return nil }

func TestSubscriptionsStubRequiresAuthAndRendersUser(t *testing.T) {
	rawToken := "web-test-session-token"
	st := &stubWebAuthStore{
		users: map[string]store.User{
			auth.HashSessionToken(rawToken): {
				ID:           1,
				Email:        "viewer@example.com",
				DisplayName:  "Retro Viewer",
				LastActiveAt: time.Now(),
			},
		},
	}

	srv := NewServer(ServerConfig{
		Store:         st,
		SessionSecret: "web-test-secret",
		SelfHosted:    false,
	})

	// Unauthenticated request redirects to /.
	unauthReq := httptest.NewRequest(http.MethodGet, "/subscriptions", nil)
	unauthRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusSeeOther || unauthRec.Header().Get("Location") != "/" {
		t.Fatalf("unauthenticated GET /subscriptions = (%d, %q), want (303, /)", unauthRec.Code, unauthRec.Header().Get("Location"))
	}

	// Self-hosted dev-login disabled -> 404.
	devReq := httptest.NewRequest(http.MethodGet, "/auth/dev-login", nil)
	devRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(devRec, devReq)
	if devRec.Code != http.StatusNotFound {
		t.Fatalf("GET /auth/dev-login with SelfHosted=false = %d, want 404", devRec.Code)
	}

	// Authenticated request renders HTML with display name and sign-out form.
	authReq := httptest.NewRequest(http.MethodGet, "/subscriptions", nil)
	authReq.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: rawToken})
	authRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(authRec, authReq)
	if authRec.Code != http.StatusOK {
		t.Fatalf("authenticated GET /subscriptions = %d, want 200", authRec.Code)
	}
	body := authRec.Body.String()
	if !strings.Contains(body, "Retro Viewer") || !strings.Contains(body, `action="/auth/logout"`) || !strings.Contains(body, `name="csrf_token"`) {
		t.Fatalf("unexpected /subscriptions body:\n%s", body)
	}
}
