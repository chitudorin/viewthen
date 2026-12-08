package web

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"log/slog"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chitudorin/viewthen/internal/auth"
	"github.com/chitudorin/viewthen/internal/db"
	"github.com/chitudorin/viewthen/internal/rss"
	"github.com/chitudorin/viewthen/internal/store"
	"github.com/chitudorin/viewthen/internal/subscriptions"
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
		DevLogin:      false,
	})

	// Unauthenticated request redirects to /.
	unauthReq := httptest.NewRequest(http.MethodGet, "/subscriptions", nil)
	unauthRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusSeeOther || unauthRec.Header().Get("Location") != "/" {
		t.Fatalf("unauthenticated GET /subscriptions = (%d, %q), want (303, /)", unauthRec.Code, unauthRec.Header().Get("Location"))
	}

	// Dev-login disabled -> 404.
	devReq := httptest.NewRequest(http.MethodGet, "/auth/dev-login", nil)
	devRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(devRec, devReq)
	if devRec.Code != http.StatusNotFound {
		t.Fatalf("GET /auth/dev-login with DevLogin=false = %d, want 404", devRec.Code)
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

const defaultWebTestDatabaseURL = "postgres://viewthen:viewthen@127.0.0.1:5432/viewthen_test?sslmode=disable"

func openWebTestStore(t *testing.T) *store.Store {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL"))
	if dsn == "" {
		dsn = defaultWebTestDatabaseURL
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("invalid TEST_DATABASE_URL %q: %v", dsn, err)
	}
	if strings.TrimPrefix(u.Path, "/") == "viewthen" {
		t.Fatalf("refusing to run destructive tests against main database %q", dsn)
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

var csrfHiddenInputRe = regexp.MustCompile(`name="csrf_token"\s+value="([^"]+)"`)

func createAuthenticatedSession(t *testing.T, srv *Server, st *store.Store, email, plan string, year int16) (store.User, *http.Cookie, *http.Cookie, string) {
	t.Helper()
	ctx := context.Background()

	u, err := st.UpsertGoogleUser(ctx, store.UpsertGoogleUserParams{Email: email, DisplayName: email})
	if err != nil {
		t.Fatalf("UpsertGoogleUser: %v", err)
	}
	if plan != "" && plan != "free" {
		u, err = st.UpdateUserPlan(ctx, u.ID, plan)
		if err != nil {
			t.Fatalf("UpdateUserPlan: %v", err)
		}
	}
	if year != 0 && year != u.SelectedYear {
		u, err = st.UpdateUserPreferences(ctx, store.UpdateUserPreferencesParams{
			UserID:       u.ID,
			SelectedYear: year,
			Timezone:     "UTC",
		})
		if err != nil {
			t.Fatalf("UpdateUserPreferences: %v", err)
		}
	}

	rawToken := fmt.Sprintf("session-%d-%s", u.ID, email)
	if _, err := st.CreateSession(ctx, auth.HashSessionToken(rawToken), u.ID, time.Now().UTC().Add(24*time.Hour)); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sessionCookie := &http.Cookie{Name: auth.SessionCookieName, Value: rawToken}

	req := httptest.NewRequest(http.MethodGet, "/subscriptions", nil)
	req.AddCookie(sessionCookie)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /subscriptions = %d, want 200", rec.Code)
	}

	var csrfCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.CSRFCookieName {
			csrfCookie = c
		}
	}
	if csrfCookie == nil || csrfCookie.Value == "" {
		t.Fatal("missing vt_csrf cookie")
	}
	m := csrfHiddenInputRe.FindStringSubmatch(rec.Body.String())
	if len(m) != 2 {
		t.Fatalf("missing csrf_token in /subscriptions HTML:\n%s", rec.Body.String())
	}
	return u, sessionCookie, csrfCookie, m[1]
}

func TestSubscriptionsIntegration_EraPreviewStatusSwapPriorityAndCSRF(t *testing.T) {
	st := openWebTestStore(t)
	ctx := context.Background()

	const secret = "integration-test-secret"
	policy := testWebPlanPolicy()
	srv := NewServer(ServerConfig{
		Store:         st,
		Subscriptions: subscriptions.NewService(subscriptions.Config{Store: st, Policy: policy}),
		SessionSecret: secret,
		Policy:        policy,
	})

	freeUser, freeSess, freeCSRFCookie, freeCSRFToken := createAuthenticatedSession(t, srv, st, "free@example.com", "free", 2013)
	proUser, proSess, proCSRFCookie, proCSRFToken := createAuthenticatedSession(t, srv, st, "pro@example.com", "pro", 2013)

	// Seed 16 ready channels active in 2013, 4 indexing channels with 2013 era videos,
	// 4 ready channels active in 2010 only, and 6 uncached channels in the CSV.
	var csvBuf strings.Builder
	csvBuf.WriteString("Channel Id,Channel Url,Channel Title\n")

	var ready2013IDs []string
	for i := 0; i < 16; i++ {
		id := fmt.Sprintf("UC%022d", 100+i)
		ready2013IDs = append(ready2013IDs, id)
		if _, err := st.UpsertChannel(ctx, store.Channel{ID: id, Title: fmt.Sprintf("Ready2013_%02d", i), IndexStatus: "ready"}); err != nil {
			t.Fatalf("upsert ready2013: %v", err)
		}
		if err := st.UpsertVideos(ctx, []store.Video{{
			ID:          fmt.Sprintf("v2013_%02d", i),
			ChannelID:   id,
			Title:       "2013 Upload",
			PublishedAt: time.Date(2013, 7, 1, 12, 0, 0, 0, time.UTC),
		}}); err != nil {
			t.Fatalf("upsert video 2013: %v", err)
		}
		csvBuf.WriteString(id + ",,\n")
	}

	var indexingIDs []string
	for i := 0; i < 4; i++ {
		id := fmt.Sprintf("UC%022d", 200+i)
		indexingIDs = append(indexingIDs, id)
		if _, err := st.UpsertChannel(ctx, store.Channel{ID: id, Title: fmt.Sprintf("Indexing_%02d", i), IndexStatus: "indexing"}); err != nil {
			t.Fatalf("upsert indexing: %v", err)
		}
		// Give each indexing channel a 2013 video so preview ranks them in the top 20 active 2013 channels
		// while their index_status remains 'indexing'.
		if err := st.UpsertVideos(ctx, []store.Video{{
			ID:          fmt.Sprintf("vidx_%02d", i),
			ChannelID:   id,
			Title:       "Indexing 2013 Upload",
			PublishedAt: time.Date(2013, 8, 1, 12, 0, 0, 0, time.UTC),
		}}); err != nil {
			t.Fatalf("upsert indexing video: %v", err)
		}
		csvBuf.WriteString(id + ",,\n")
	}

	for i := 0; i < 4; i++ {
		id := fmt.Sprintf("UC%022d", 300+i)
		if _, err := st.UpsertChannel(ctx, store.Channel{ID: id, Title: fmt.Sprintf("Ready2010_%02d", i), IndexStatus: "ready"}); err != nil {
			t.Fatalf("upsert ready2010: %v", err)
		}
		if err := st.UpsertVideos(ctx, []store.Video{{
			ID:          fmt.Sprintf("v2010_%02d", i),
			ChannelID:   id,
			Title:       "2010 Upload",
			PublishedAt: time.Date(2010, 5, 1, 12, 0, 0, 0, time.UTC),
		}}); err != nil {
			t.Fatalf("upsert video 2010: %v", err)
		}
		csvBuf.WriteString(id + ",,\n")
	}

	for i := 0; i < 6; i++ {
		id := fmt.Sprintf("UC%022d", 400+i)
		csvBuf.WriteString(fmt.Sprintf("%s,,Uncached_%02d\n", id, i))
	}

	// CSRF protection: POST without CSRF token is rejected 403.
	noCSRFReq := httptest.NewRequest(http.MethodPost, "/subscriptions/import/preview", strings.NewReader(`{"csv":"Channel Id\nUC0000000000000000000100\n"}`))
	noCSRFReq.Header.Set("Content-Type", "application/json")
	noCSRFReq.Header.Set("Accept", "application/json")
	noCSRFReq.AddCookie(freeSess)
	noCSRFRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(noCSRFRec, noCSRFReq)
	if noCSRFRec.Code != http.StatusForbidden {
		t.Fatalf("POST without CSRF = %d, want 403", noCSRFRec.Code)
	}

	// Multipart preview with csrf_token form field auto-selects 20 cached active 2013 channels on Free.
	var mpBody bytes.Buffer
	mw := multipart.NewWriter(&mpBody)
	_ = mw.WriteField("csrf_token", freeCSRFToken)
	fw, err := mw.CreateFormFile("file", "subscriptions.csv")
	if err != nil {
		t.Fatalf("CreateFormFile: %v", err)
	}
	_, _ = fw.Write([]byte(csvBuf.String()))
	_ = mw.Close()

	prevReq := httptest.NewRequest(http.MethodPost, "/subscriptions/import/preview", &mpBody)
	prevReq.Header.Set("Content-Type", mw.FormDataContentType())
	prevReq.AddCookie(freeSess)
	prevReq.AddCookie(freeCSRFCookie)
	prevRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(prevRec, prevReq)
	if prevRec.Code != http.StatusOK {
		t.Fatalf("POST /subscriptions/import/preview = %d, body=%s", prevRec.Code, prevRec.Body.String())
	}

	var preview subscriptions.ImportPreview
	if err := json.Unmarshal(prevRec.Body.Bytes(), &preview); err != nil {
		t.Fatalf("decode preview JSON: %v", err)
	}
	if preview.Cap != 20 || preview.SelectedCount != 20 || preview.TotalParsed != 30 {
		t.Fatalf("unexpected preview summary: cap=%d selected=%d parsed=%d", preview.Cap, preview.SelectedCount, preview.TotalParsed)
	}
	for i := 0; i < 20; i++ {
		if !preview.Channels[i].Selected || preview.Channels[i].SelectedYearCount == 0 {
			t.Fatalf("expected top 20 selected channels to be cached active 2013, got [%d]=%+v", i, preview.Channels[i])
		}
	}

	// Confirm the 20 selected channels on Free via X-CSRF-Token.
	confirmPayload, _ := json.Marshal(map[string]any{"channel_ids": preview.SelectedIDs})
	confReq := httptest.NewRequest(http.MethodPost, "/subscriptions/import/confirm", bytes.NewReader(confirmPayload))
	confReq.Header.Set("Content-Type", "application/json")
	confReq.Header.Set("X-CSRF-Token", freeCSRFToken)
	confReq.AddCookie(freeSess)
	confReq.AddCookie(freeCSRFCookie)
	confRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(confRec, confReq)
	if confRec.Code != http.StatusOK {
		t.Fatalf("POST /subscriptions/import/confirm = %d, body=%s", confRec.Code, confRec.Body.String())
	}

	// Live GET /api/subscriptions/status formats "16 of 20 ready, 4 indexing".
	statusReq := httptest.NewRequest(http.MethodGet, "/api/subscriptions/status", nil)
	statusReq.AddCookie(freeSess)
	statusRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(statusRec, statusReq)
	if statusRec.Code != http.StatusOK {
		t.Fatalf("GET /api/subscriptions/status = %d, body=%s", statusRec.Code, statusRec.Body.String())
	}
	var statusResp subscriptions.StatusResult
	if err := json.Unmarshal(statusRec.Body.Bytes(), &statusResp); err != nil {
		t.Fatalf("decode status JSON: %v", err)
	}
	if statusResp.Cap != 20 || statusResp.Status.Summary != "16 of 20 ready, 4 indexing" {
		t.Fatalf("unexpected status response: %+v", statusResp)
	}

	// Free user at 20 cap: subscribing to a 21st channel returns 409 Conflict JSON.
	newID := "UC0000000000000000000900"
	capReq := httptest.NewRequest(http.MethodPost, "/subscriptions/subscribe", strings.NewReader(fmt.Sprintf(`{"channel_id":%q,"title":"Over Cap"}`, newID)))
	capReq.Header.Set("Content-Type", "application/json")
	capReq.Header.Set("X-CSRF-Token", freeCSRFToken)
	capReq.AddCookie(freeSess)
	capReq.AddCookie(freeCSRFCookie)
	capRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(capRec, capReq)
	if capRec.Code != http.StatusConflict {
		t.Fatalf("subscribe over Free cap = %d, want 409 (%s)", capRec.Code, capRec.Body.String())
	}

	// Bogus swap_channel_id at cap cannot bypass cap (409 Conflict).
	bogusSwapReq := httptest.NewRequest(http.MethodPost, "/subscriptions/subscribe", strings.NewReader(fmt.Sprintf(`{"channel_id":%q,"swap_channel_id":"UC0000000000000000000999"}`, newID)))
	bogusSwapReq.Header.Set("Content-Type", "application/json")
	bogusSwapReq.Header.Set("X-CSRF-Token", freeCSRFToken)
	bogusSwapReq.AddCookie(freeSess)
	bogusSwapReq.AddCookie(freeCSRFCookie)
	bogusSwapRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(bogusSwapRec, bogusSwapReq)
	if bogusSwapRec.Code != http.StatusConflict {
		t.Fatalf("bogus swap at cap = %d, want 409 (%s)", bogusSwapRec.Code, bogusSwapRec.Body.String())
	}

	// Valid atomic channel swap succeeds (removes indexingIDs[0], adds newID).
	swapReq := httptest.NewRequest(http.MethodPost, "/subscriptions/subscribe", strings.NewReader(fmt.Sprintf(`{"channel_id":%q,"title":"Swapped In","swap_channel_id":%q}`, newID, indexingIDs[0])))
	swapReq.Header.Set("Content-Type", "application/json")
	swapReq.Header.Set("X-CSRF-Token", freeCSRFToken)
	swapReq.AddCookie(freeSess)
	swapReq.AddCookie(freeCSRFCookie)
	swapRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(swapRec, swapReq)
	if swapRec.Code != http.StatusOK {
		t.Fatalf("valid atomic swap = %d, body=%s", swapRec.Code, swapRec.Body.String())
	}

	// Verify Free user's backfill job priority = 2.
	var freeJobPriority int16
	if err := st.Pool().QueryRow(ctx, `SELECT priority FROM index_jobs WHERE channel_id = $1 AND job_type = 'backfill'`, newID).Scan(&freeJobPriority); err != nil {
		t.Fatalf("query free job priority: %v", err)
	}
	if freeJobPriority != 2 {
		t.Fatalf("free job priority = %d, want 2", freeJobPriority)
	}

	// Pro user importing/subscribing enqueues priority=1 backfill job.
	proSubID := "UC0000000000000000000901"
	proSubReq := httptest.NewRequest(http.MethodPost, "/subscriptions/subscribe", strings.NewReader(fmt.Sprintf(`{"channel_id":%q,"title":"Pro Channel"}`, proSubID)))
	proSubReq.Header.Set("Content-Type", "application/json")
	proSubReq.Header.Set("X-CSRF-Token", proCSRFToken)
	proSubReq.AddCookie(proSess)
	proSubReq.AddCookie(proCSRFCookie)
	proSubRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(proSubRec, proSubReq)
	if proSubRec.Code != http.StatusOK {
		t.Fatalf("pro subscribe = %d, body=%s", proSubRec.Code, proSubRec.Body.String())
	}
	var proJobPriority int16
	if err := st.Pool().QueryRow(ctx, `SELECT priority FROM index_jobs WHERE channel_id = $1 AND job_type = 'backfill'`, proSubID).Scan(&proJobPriority); err != nil {
		t.Fatalf("query pro job priority: %v", err)
	}
	if proJobPriority != 1 {
		t.Fatalf("pro job priority = %d, want 1", proJobPriority)
	}
	_ = freeUser
	_ = proUser
	_ = ready2013IDs
}

func TestSubscriptionsIntegration_Concurrent20And500CapsAndUnlimitedDefault(t *testing.T) {
	st := openWebTestStore(t)
	ctx := context.Background()

	policy := testWebPlanPolicy()
	srv := NewServer(ServerConfig{
		Store:         st,
		Subscriptions: subscriptions.NewService(subscriptions.Config{Store: st, Policy: policy}),
		SessionSecret: "cap-concurrency-secret",
		Policy:        policy,
	})

	_, freeSess, freeCSRFCookie, freeCSRFToken := createAuthenticatedSession(t, srv, st, "conc-free@example.com", "free", 2013)
	proUser, proSess, proCSRFCookie, proCSRFToken := createAuthenticatedSession(t, srv, st, "conc-pro@example.com", "pro", 2013)

	// 1. Concurrent 20 cap enforcement on Free via HTTP POST /subscriptions/subscribe.
	const freeAttempts = 28
	var freeOK atomic.Int32
	var freeConflict atomic.Int32
	var errMu sync.Mutex
	var unexpected []string

	var wg sync.WaitGroup
	startFree := make(chan struct{})
	for i := 0; i < freeAttempts; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-startFree
			id := fmt.Sprintf("UC%022d", 1000+idx)
			req := httptest.NewRequest(http.MethodPost, "/subscriptions/subscribe", strings.NewReader(fmt.Sprintf(`{"channel_id":%q}`, id)))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-CSRF-Token", freeCSRFToken)
			req.AddCookie(freeSess)
			req.AddCookie(freeCSRFCookie)
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)
			switch rec.Code {
			case http.StatusOK:
				freeOK.Add(1)
			case http.StatusConflict:
				freeConflict.Add(1)
			default:
				errMu.Lock()
				unexpected = append(unexpected, fmt.Sprintf("free[%d]=%d:%s", idx, rec.Code, rec.Body.String()))
				errMu.Unlock()
			}
		}(i)
	}
	close(startFree)
	wg.Wait()

	if len(unexpected) > 0 {
		t.Fatalf("unexpected concurrent free errors: %v", unexpected)
	}
	if freeOK.Load() != 20 || freeConflict.Load() != freeAttempts-20 {
		t.Fatalf("concurrent free = (ok=%d, conflict=%d), want (20, %d)", freeOK.Load(), freeConflict.Load(), freeAttempts-20)
	}

	// 2. Concurrent 500 cap enforcement on Pro: seed 495 subscriptions, then race 12 HTTP subscribes -> 5 OK, 7 Conflict.
	proSeed := make([]store.ChannelImportInput, 495)
	for i := 0; i < 495; i++ {
		proSeed[i] = store.ChannelImportInput{ChannelID: fmt.Sprintf("UC%022d", 2000+i)}
	}
	if _, err := st.BulkImportSubscriptions(ctx, proUser.ID, proSeed, 500, 1, 2013); err != nil {
		t.Fatalf("seed 495 pro channels: %v", err)
	}

	const proRaceAttempts = 12
	var proOK atomic.Int32
	var proConflict atomic.Int32
	startPro := make(chan struct{})
	for i := 0; i < proRaceAttempts; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-startPro
			id := fmt.Sprintf("UC%022d", 3000+idx)
			req := httptest.NewRequest(http.MethodPost, "/subscriptions/subscribe", strings.NewReader(fmt.Sprintf(`{"channel_id":%q}`, id)))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-CSRF-Token", proCSRFToken)
			req.AddCookie(proSess)
			req.AddCookie(proCSRFCookie)
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)
			switch rec.Code {
			case http.StatusOK:
				proOK.Add(1)
			case http.StatusConflict:
				proConflict.Add(1)
			default:
				errMu.Lock()
				unexpected = append(unexpected, fmt.Sprintf("pro[%d]=%d:%s", idx, rec.Code, rec.Body.String()))
				errMu.Unlock()
			}
		}(i)
	}
	close(startPro)
	wg.Wait()

	if len(unexpected) > 0 {
		t.Fatalf("unexpected concurrent pro errors: %v", unexpected)
	}
	if proOK.Load() != 5 || proConflict.Load() != proRaceAttempts-5 {
		t.Fatalf("concurrent pro = (ok=%d, conflict=%d), want (5, %d)", proOK.Load(), proConflict.Load(), proRaceAttempts-5)
	}

	// 3. Default nil policy allows unlimited subscriptions (> 500 channels).
	unlimSrv := NewServer(ServerConfig{
		Store:         st,
		Subscriptions: subscriptions.NewService(subscriptions.Config{Store: st}),
		SessionSecret: "unlimited-secret",
	})
	_, shSess, shCSRFCookie, shCSRFToken := createAuthenticatedSession(t, unlimSrv, st, "unlimited@example.com", "free", 2013)

	ids := make([]string, 510)
	for i := 0; i < 510; i++ {
		ids[i] = fmt.Sprintf("UC%022d", 4000+i)
	}
	shPayload, _ := json.Marshal(map[string]any{"channel_ids": ids})
	shReq := httptest.NewRequest(http.MethodPost, "/subscriptions/import/confirm", bytes.NewReader(shPayload))
	shReq.Header.Set("Content-Type", "application/json")
	shReq.Header.Set("X-CSRF-Token", shCSRFToken)
	shReq.AddCookie(shSess)
	shReq.AddCookie(shCSRFCookie)
	shRec := httptest.NewRecorder()
	unlimSrv.Handler().ServeHTTP(shRec, shReq)
	if shRec.Code != http.StatusOK {
		t.Fatalf("self-hosted 510 confirm = %d, body=%s", shRec.Code, shRec.Body.String())
	}
	var shConfirm subscriptions.ConfirmImportResult
	if err := json.Unmarshal(shRec.Body.Bytes(), &shConfirm); err != nil {
		t.Fatalf("decode self-hosted confirm: %v", err)
	}
	if shConfirm.Cap != 0 || shConfirm.Import.TotalSubscriptions != 510 {
		t.Fatalf("self-hosted confirm = %+v, want cap=0 total=510", shConfirm)
	}
}

func TestPrivateRSSFeedIntegration(t *testing.T) {
	st := openWebTestStore(t)
	ctx := context.Background()
	fixedNow := time.Date(2026, 11, 24, 15, 0, 0, 0, time.UTC)

	srv := NewServer(ServerConfig{
		Store:         st,
		FeedStore:     st,
		AppBaseURL:    "https://viewthen.com",
		SessionSecret: "rss-integration-secret",
		Policy:        testWebPlanPolicy(),
		Now:           func() time.Time { return fixedNow },
	})

	user, sessCookie, csrfCookie, csrfToken := createAuthenticatedSession(t, srv, st, "rss-web@example.com", "free", 2013)

	// Seed 25 subscribed channels with 1 video each inside the 7-day projected window.
	var videos []store.Video
	for i := 1; i <= 25; i++ {
		chID := fmt.Sprintf("UC%022d", 7000+i)
		if _, err := st.UpsertChannel(ctx, store.Channel{
			ID:          chID,
			Title:       fmt.Sprintf("RSS Channel %02d", i),
			IndexStatus: "ready",
		}); err != nil {
			t.Fatalf("UpsertChannel %d: %v", i, err)
		}
		if err := st.SubscribeWithCap(ctx, user.ID, chID, 0); err != nil {
			t.Fatalf("SubscribeWithCap %d: %v", i, err)
		}
		videos = append(videos, store.Video{
			ID:              fmt.Sprintf("rssvid%05d", i),
			ChannelID:       chID,
			Title:           fmt.Sprintf("RSS Video %02d", i),
			PublishedAt:     time.Date(2013, 11, 24, 12, 0, 0, 0, time.UTC).Add(-time.Duration(i) * time.Minute),
			DurationSeconds: 185,
		})
	}
	if err := st.UpsertVideos(ctx, videos); err != nil {
		t.Fatalf("UpsertVideos: %v", err)
	}

	// 1. Capped free user: RSS hidden on /settings, /rss/{token}.xml returns 403, rotate returns 403.
	rssPath := "/rss/" + user.RSSToken + ".xml"
	freeSettingsReq := httptest.NewRequest(http.MethodGet, "/settings", nil)
	freeSettingsReq.AddCookie(sessCookie)
	freeSettingsRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(freeSettingsRec, freeSettingsReq)
	if freeSettingsRec.Code != http.StatusOK || strings.Contains(freeSettingsRec.Body.String(), user.RSSToken) || !strings.Contains(freeSettingsRec.Body.String(), "Private RSS feed requires a paid plan.") {
		t.Fatalf("Free hosted /settings unexpected state: code=%d", freeSettingsRec.Code)
	}

	freeRSSReq := httptest.NewRequest(http.MethodGet, rssPath, nil)
	freeRSSRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(freeRSSRec, freeRSSReq)
	if freeRSSRec.Code != http.StatusForbidden {
		t.Fatalf("Free hosted GET %s = %d, want 403", rssPath, freeRSSRec.Code)
	}
	if len(freeRSSRec.Result().Cookies()) != 0 {
		t.Fatalf("403 RSS emitted Set-Cookie: %v", freeRSSRec.Header().Values("Set-Cookie"))
	}

	freeRotReq := httptest.NewRequest(http.MethodPost, "/settings/rss/rotate", strings.NewReader("{}"))
	freeRotReq.Header.Set("Content-Type", "application/json")
	freeRotReq.Header.Set("Accept", "application/json")
	freeRotReq.Header.Set("X-CSRF-Token", csrfToken)
	freeRotReq.AddCookie(sessCookie)
	freeRotReq.AddCookie(csrfCookie)
	freeRotRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(freeRotRec, freeRotReq)
	if freeRotRec.Code != http.StatusForbidden {
		t.Fatalf("Free hosted POST /settings/rss/rotate = %d, want 403", freeRotRec.Code)
	}

	// Default nil policy serves all 25 channels even on free plan with zero Set-Cookie headers.
	shSrv := NewServer(ServerConfig{
		Store:         st,
		FeedStore:     st,
		AppBaseURL:    "https://viewthen.com",
		SessionSecret: "rss-sh-secret",
		Now:           func() time.Time { return fixedNow },
	})
	shReq := httptest.NewRequest(http.MethodGet, rssPath, nil)
	shRec := httptest.NewRecorder()
	shSrv.Handler().ServeHTTP(shRec, shReq)
	if shRec.Code != http.StatusOK {
		t.Fatalf("self-hosted GET %s = %d, want 200", rssPath, shRec.Code)
	}
	if len(shRec.Result().Cookies()) != 0 {
		t.Fatalf("self-hosted RSS emitted Set-Cookie: %v", shRec.Header().Values("Set-Cookie"))
	}
	var shFeed rss.Feed
	if err := xml.Unmarshal(shRec.Body.Bytes(), &shFeed); err != nil {
		t.Fatalf("decode self-hosted Atom XML: %v", err)
	}
	if len(shFeed.Entries) != 25 {
		t.Fatalf("self-hosted RSS entries = %d, want 25", len(shFeed.Entries))
	}

	// Upgrade user to Pro -> /settings renders rotate form and /rss/{token}.xml returns 200 OK, Atom XML, ETag, zero Set-Cookie.
	if _, err := st.UpdateUserPlan(ctx, user.ID, "pro"); err != nil {
		t.Fatalf("UpdateUserPlan pro: %v", err)
	}

	settingsReq := httptest.NewRequest(http.MethodGet, "/settings", nil)
	settingsReq.AddCookie(sessCookie)
	settingsRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(settingsRec, settingsReq)
	if settingsRec.Code != http.StatusOK {
		t.Fatalf("GET /settings = %d, want 200", settingsRec.Code)
	}
	for _, want := range []string{
		`action="/settings/rss/rotate"`,
		`id="settings-rotate-rss-btn"`,
		`https://viewthen.com/rss/` + user.RSSToken + `.xml`,
	} {
		if !strings.Contains(settingsRec.Body.String(), want) {
			t.Errorf("GET /settings missing %q", want)
		}
	}

	rssReq := httptest.NewRequest(http.MethodGet, rssPath, nil)
	rssRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rssRec, rssReq)

	if rssRec.Code != http.StatusOK {
		t.Fatalf("Pro GET %s = %d, want 200", rssPath, rssRec.Code)
	}
	if ct := rssRec.Header().Get("Content-Type"); ct != "application/atom+xml; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want application/atom+xml; charset=utf-8", ct)
	}
	if cc := rssRec.Header().Get("Cache-Control"); cc != "private, max-age=900" {
		t.Fatalf("Cache-Control = %q, want private, max-age=900", cc)
	}
	if len(rssRec.Result().Cookies()) != 0 || rssRec.Header().Get("Set-Cookie") != "" {
		t.Fatalf("RSS response emitted unexpected Set-Cookie headers: %v", rssRec.Header().Values("Set-Cookie"))
	}
	etag := rssRec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("missing ETag header on RSS response")
	}

	var feed rss.Feed
	if err := xml.Unmarshal(rssRec.Body.Bytes(), &feed); err != nil {
		t.Fatalf("decode Atom XML: %v", err)
	}
	if len(feed.Entries) != 25 {
		t.Fatalf("pro RSS feed entries = %d, want 25", len(feed.Entries))
	}
	if feed.Entries[0].Link.Href != "https://www.youtube.com/watch?v=rssvid00001" {
		t.Fatalf("entry[0] link = %q", feed.Entries[0].Link.Href)
	}
	if !strings.Contains(feed.Entries[0].Content.Body, "https://i.ytimg.com/vi/rssvid00001/mqdefault.jpg") {
		t.Fatalf("entry[0] content missing mqdefault.jpg: %s", feed.Entries[0].Content.Body)
	}

	// 2. Conditional ETag / 304 Not Modified and ETag invalidation on new video.
	condReq := httptest.NewRequest(http.MethodGet, rssPath, nil)
	condReq.Header.Set("If-None-Match", etag)
	condRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(condRec, condReq)
	if condRec.Code != http.StatusNotModified {
		t.Fatalf("conditional GET = %d, want 304", condRec.Code)
	}
	if condRec.Body.Len() != 0 {
		t.Fatalf("304 body len = %d, want 0", condRec.Body.Len())
	}
	if condRec.Header().Get("ETag") != etag {
		t.Fatalf("304 ETag = %q, want %q", condRec.Header().Get("ETag"), etag)
	}
	if condRec.Header().Get("Cache-Control") != "private, max-age=900" {
		t.Fatalf("304 Cache-Control = %q, want private, max-age=900", condRec.Header().Get("Cache-Control"))
	}
	if len(condRec.Result().Cookies()) != 0 {
		t.Fatalf("304 emitted Set-Cookie: %v", condRec.Header().Values("Set-Cookie"))
	}

	if err := st.UpsertVideos(ctx, []store.Video{{
		ID:          "rssvid_new1",
		ChannelID:   "UC0000000000000000007001",
		Title:       "Fresh Projected Upload",
		PublishedAt: time.Date(2013, 11, 24, 14, 30, 0, 0, time.UTC),
	}}); err != nil {
		t.Fatalf("UpsertVideos fresh: %v", err)
	}
	afterInsertReq := httptest.NewRequest(http.MethodGet, rssPath, nil)
	afterInsertReq.Header.Set("If-None-Match", etag)
	afterInsertRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(afterInsertRec, afterInsertReq)
	if afterInsertRec.Code != http.StatusOK {
		t.Fatalf("GET after new video = %d, want 200", afterInsertRec.Code)
	}
	if afterInsertRec.Header().Get("ETag") == etag {
		t.Fatal("ETag did not change after inserting new projected video")
	}

	// 3. Token rotation end-to-end: CSRF required; JSON and form rotation invalidate old URL.
	noCSRF := httptest.NewRequest(http.MethodPost, "/settings/rss/rotate", nil)
	noCSRF.AddCookie(sessCookie)
	noCSRFRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(noCSRFRec, noCSRF)
	if noCSRFRec.Code != http.StatusForbidden {
		t.Fatalf("POST /settings/rss/rotate without CSRF = %d, want 403", noCSRFRec.Code)
	}

	rotJSONReq := httptest.NewRequest(http.MethodPost, "/settings/rss/rotate", strings.NewReader("{}"))
	rotJSONReq.Header.Set("Content-Type", "application/json")
	rotJSONReq.Header.Set("Accept", "application/json")
	rotJSONReq.Header.Set("X-CSRF-Token", csrfToken)
	rotJSONReq.AddCookie(sessCookie)
	rotJSONReq.AddCookie(csrfCookie)
	rotJSONRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rotJSONRec, rotJSONReq)
	if rotJSONRec.Code != http.StatusOK {
		t.Fatalf("JSON POST /settings/rss/rotate = %d, body=%s", rotJSONRec.Code, rotJSONRec.Body.String())
	}
	var rotPayload struct {
		RSSURL   string `json:"rss_url"`
		RSSToken string `json:"rss_token"`
	}
	if err := json.Unmarshal(rotJSONRec.Body.Bytes(), &rotPayload); err != nil {
		t.Fatalf("decode rotate response: %v", err)
	}
	if rotPayload.RSSToken == "" || rotPayload.RSSToken == user.RSSToken {
		t.Fatalf("unexpected rotated token: %+v", rotPayload)
	}
	if rotPayload.RSSURL != "https://viewthen.com/rss/"+rotPayload.RSSToken+".xml" {
		t.Fatalf("unexpected rotated url: %q", rotPayload.RSSURL)
	}

	// Old URL returns 404 without Set-Cookie.
	oldReq := httptest.NewRequest(http.MethodGet, rssPath, nil)
	oldRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(oldRec, oldReq)
	if oldRec.Code != http.StatusNotFound {
		t.Fatalf("GET old RSS URL after rotation = %d, want 404", oldRec.Code)
	}
	if len(oldRec.Result().Cookies()) != 0 {
		t.Fatalf("404 RSS emitted Set-Cookie: %v", oldRec.Header().Values("Set-Cookie"))
	}

	// New URL returns 200 OK without Set-Cookie.
	newReq := httptest.NewRequest(http.MethodGet, "/rss/"+rotPayload.RSSToken+".xml", nil)
	newRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(newRec, newReq)
	if newRec.Code != http.StatusOK {
		t.Fatalf("GET rotated RSS URL = %d, want 200", newRec.Code)
	}
	if len(newRec.Result().Cookies()) != 0 {
		t.Fatalf("rotated RSS emitted Set-Cookie: %v", newRec.Header().Values("Set-Cookie"))
	}

	// Non-JS form POST redirects 303 to /settings?saved=1 and rotates again.
	form := url.Values{"csrf_token": {csrfToken}}
	rotFormReq := httptest.NewRequest(http.MethodPost, "/settings/rss/rotate", strings.NewReader(form.Encode()))
	rotFormReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rotFormReq.AddCookie(sessCookie)
	rotFormReq.AddCookie(csrfCookie)
	rotFormRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rotFormRec, rotFormReq)
	if rotFormRec.Code != http.StatusSeeOther || rotFormRec.Header().Get("Location") != "/settings?saved=1" {
		t.Fatalf("form POST /settings/rss/rotate = (%d, %q), want (303, /settings?saved=1)", rotFormRec.Code, rotFormRec.Header().Get("Location"))
	}
	prevNewReq := httptest.NewRequest(http.MethodGet, "/rss/"+rotPayload.RSSToken+".xml", nil)
	prevNewRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(prevNewRec, prevNewReq)
	if prevNewRec.Code != http.StatusNotFound {
		t.Fatalf("GET previous rotated URL after form rotation = %d, want 404", prevNewRec.Code)
	}
}

func TestRequestLoggingRedactsRSSToken(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	srv := NewServer(ServerConfig{
		Logger: logger,
	})

	secretToken := "supersecret9876543210abcdef"
	req := httptest.NewRequest(http.MethodGet, "/rss/"+secretToken+".xml", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	logged := logBuf.String()
	if strings.Contains(logged, secretToken) {
		t.Fatalf("request log leaked secret RSS token: %s", logged)
	}
	if !strings.Contains(logged, "path=/rss/[redacted]") {
		t.Fatalf("request log missing redacted RSS path: %s", logged)
	}
}
