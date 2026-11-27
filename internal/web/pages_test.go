package web

import (
	"context"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chitudorin/viewthen/internal/discovery"
	"github.com/chitudorin/viewthen/internal/store"
	"github.com/chitudorin/viewthen/internal/subscriptions"
)

func TestPublicPagesAssetsAndEraValidation(t *testing.T) {
	st := openWebTestStore(t)
	ctx := context.Background()

	seedCh := store.Channel{
		ID:              "UC0000000000000000000501",
		Title:           "Classic Science",
		ThumbnailURL:    "https://example.com/classic.jpg",
		IsCuratedSeed:   true,
		SubscriberCount: 1500000,
		IndexStatus:     "ready",
	}
	if _, err := st.UpsertChannel(ctx, seedCh); err != nil {
		t.Fatalf("UpsertChannel: %v", err)
	}
	if err := st.UpsertVideos(ctx, []store.Video{
		{
			ID:              "vid2013_hero",
			ChannelID:       seedCh.ID,
			Title:           "2013 Hero <script>alert('xss')</script>",
			PublishedAt:     time.Date(2013, 6, 15, 12, 0, 0, 0, time.UTC),
			DurationSeconds: 215,
			ViewCount:       2500000,
			IsTrendingPick:  true,
		},
		{
			ID:              "vid2012_one",
			ChannelID:       seedCh.ID,
			Title:           "2012 Classic Video",
			PublishedAt:     time.Date(2012, 3, 10, 12, 0, 0, 0, time.UTC),
			DurationSeconds: 180,
			ViewCount:       900000,
		},
	}); err != nil {
		t.Fatalf("UpsertVideos: %v", err)
	}

	srv := NewServer(ServerConfig{
		Store:         st,
		FeedStore:     st,
		AppBaseURL:    "https://viewthen.com",
		SessionSecret: "public-pages-secret",
		SelfHosted:    false,
	})

	// 1. Public pages return 200 OK and escape XSS payloads.
	for _, tc := range []struct {
		path     string
		contains []string
	}{
		{"/", []string{"Relive YouTube from", "Sign in with Google", "Classic Science", "2013 Hero &lt;script&gt;alert(&#39;xss&#39;)&lt;/script&gt;", "Not affiliated with YouTube.", "landing-trending-shelves"}},
		{"/?year=2013", []string{"Trending in 2013", "vid2013_hero", "https://i.ytimg.com/vi/vid2013_hero/mqdefault.jpg", "landing-trending-shelves"}},
		{"/?year=2012", []string{"Trending in 2012", "2012 Classic Video", "landing-trending-shelves"}},
		{"/?year=2025", []string{"Trending in 2025", "No trending videos cached for 2025 yet", "landing-trending-shelves"}},
		{"/privacy", []string{"Privacy Policy", "https://policies.google.com/privacy", "https://www.youtube.com/t/terms"}},
		{"/terms", []string{"Terms of Service", "AGPLv3", "https://www.youtube.com/t/terms"}},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", tc.path, rec.Code)
		}
		body := rec.Body.String()
		if strings.Contains(body, "<script>alert('xss')</script>") {
			t.Fatalf("GET %s rendered unescaped XSS script tag", tc.path)
		}
		if strings.Contains(body, "guide-open") {
			t.Fatalf("GET %s has guide open by default", tc.path)
		}
		if strings.Contains(body, "Self-hosted sign in") {
			t.Fatalf("GET %s leaked self-hosted sign in link when SelfHosted=false", tc.path)
		}
		for _, want := range tc.contains {
			if !strings.Contains(body, want) {
				t.Errorf("GET %s missing %q", tc.path, want)
			}
		}
		for _, unwanted := range []string{"guide-toggle-btn", `id="guide"`, "hero-start-cta", "cat-dot", "BROWSE YEARS", `href="/era/`} {
			if strings.Contains(body, unwanted) {
				t.Errorf("GET %s should not contain %q when logged out", tc.path, unwanted)
			}
		}
		assertNoForbiddenStrings(t, "GET "+tc.path, body)
	}

	// 2. /era and /era/{year} redirect 303 to / or /?year=YYYY; invalid year returns 404.
	for _, tc := range []struct {
		path string
		want string
	}{
		{"/era", "/"},
		{"/era?year=2012", "/?year=2012"},
		{"/era/2013", "/?year=2013"},
		{"/era/2012", "/?year=2012"},
		{"/era/2025", "/?year=2025"},
	} {
		eraRedirReq := httptest.NewRequest(http.MethodGet, tc.path, nil)
		eraRedirRec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(eraRedirRec, eraRedirReq)
		if eraRedirRec.Code != http.StatusSeeOther || eraRedirRec.Header().Get("Location") != tc.want {
			t.Fatalf("GET %s = (%d, %q), want (303, %s)", tc.path, eraRedirRec.Code, eraRedirRec.Header().Get("Location"), tc.want)
		}
	}

	for _, badPath := range []string{"/era/1999", "/era/" + strconv.Itoa(time.Now().UTC().Year()), "/era/abc", "/era?year=1999"} {
		req := httptest.NewRequest(http.MethodGet, badPath, nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s = %d, want 404", badPath, rec.Code)
		}
	}

	// 3. Static assets & manifest.
	for _, tc := range []struct {
		path string
		ct   string
	}{
		{"/static/styles.css", "text/css"},
		{"/static/app.js", "javascript"},
		{"/static/favicon.svg", "image/svg+xml"},
		{"/favicon.ico", "image/svg+xml"},
		{"/favicon.svg", "image/svg+xml"},
		{"/manifest.webmanifest", "application/manifest+json"},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", tc.path, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.Contains(strings.ToLower(ct), tc.ct) {
			t.Errorf("GET %s Content-Type = %q, want substring %q", tc.path, ct, tc.ct)
		}
		assertNoForbiddenStrings(t, "GET "+tc.path, rec.Body.String())
	}

	// 4. Unauthenticated access to /subscriptions and /settings redirects to /.
	for _, p := range []string{"/subscriptions", "/settings"} {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
			t.Fatalf("unauthenticated GET %s = (%d, %q), want (303, /)", p, rec.Code, rec.Header().Get("Location"))
		}
	}

	// 5. SELF_HOSTED=false blocks /auth/dev-login and /settings/plan.
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/auth/dev-login"},
		{http.MethodPost, "/settings/plan"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if tc.method == http.MethodGet && rec.Code != http.StatusNotFound {
			t.Fatalf("%s %s with SelfHosted=false = %d, want 404", tc.method, tc.path, rec.Code)
		}
		if tc.method == http.MethodPost && rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
			t.Fatalf("%s %s = %d, want 403 or 404", tc.method, tc.path, rec.Code)
		}
	}
}

func TestAuthenticatedPagesWatchStateSettingsAndSelfHostedPlan(t *testing.T) {
	st := openWebTestStore(t)
	ctx := context.Background()

	fixedNow := time.Date(2026, 11, 24, 15, 0, 0, 0, time.UTC)
	discSvc, err := discovery.NewService(discovery.Config{
		Pool: st.Pool(),
		Now:  func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("discovery.NewService: %v", err)
	}

	srv := NewServer(ServerConfig{
		Store:         st,
		FeedStore:     st,
		Discovery:     discSvc,
		Subscriptions: subscriptions.NewService(subscriptions.Config{Store: st, SelfHosted: false}),
		AppBaseURL:    "https://viewthen.com",
		SessionSecret: "auth-pages-secret",
		SelfHosted:    false,
		Now:           func() time.Time { return fixedNow },
	})

	user, sessCookie, csrfCookie, csrfToken := createAuthenticatedSession(t, srv, st, "viewer@example.com", "free", 2013)

	// Logged-in GET / redirects 303 to /subscriptions; /?view=home renders 200 OK.
	homeRedirReq := httptest.NewRequest(http.MethodGet, "/", nil)
	homeRedirReq.AddCookie(sessCookie)
	homeRedirRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(homeRedirRec, homeRedirReq)
	if homeRedirRec.Code != http.StatusSeeOther || homeRedirRec.Header().Get("Location") != "/subscriptions" {
		t.Fatalf("logged-in GET / = (%d, %q), want (303, /subscriptions)", homeRedirRec.Code, homeRedirRec.Header().Get("Location"))
	}

	homeViewReq := httptest.NewRequest(http.MethodGet, "/?view=home", nil)
	homeViewReq.AddCookie(sessCookie)
	homeViewRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(homeViewRec, homeViewReq)
	if homeViewRec.Code != http.StatusOK {
		t.Fatalf("logged-in GET /?view=home = %d, want 200", homeViewRec.Code)
	}
	homeViewBody := homeViewRec.Body.String()
	for _, want := range []string{"guide-toggle-btn", `id="guide"`, "My Subscriptions"} {
		if !strings.Contains(homeViewBody, want) {
			t.Errorf("logged-in GET /?view=home missing %q", want)
		}
	}
	if strings.Contains(homeViewBody, "BROWSE YEARS") {
		t.Errorf("logged-in GET /?view=home should not contain BROWSE YEARS")
	}

	authEraReq := httptest.NewRequest(http.MethodGet, "/era/2012", nil)
	authEraReq.AddCookie(sessCookie)
	authEraRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(authEraRec, authEraReq)
	if authEraRec.Code != http.StatusSeeOther || authEraRec.Header().Get("Location") != "/?view=home&year=2012" {
		t.Fatalf("logged-in GET /era/2012 = (%d, %q), want (303, /?view=home&year=2012)", authEraRec.Code, authEraRec.Header().Get("Location"))
	}

	// Seed a subscribed channel with 2 uploads (today & yesterday) and 1 discovery channel.
	subCh := "UC0000000000000000000601"
	discCh := "UC0000000000000000000602"
	if _, err := st.UpsertChannel(ctx, store.Channel{ID: subCh, Title: "Sub <Channel>", IndexStatus: "ready"}); err != nil {
		t.Fatalf("UpsertChannel sub: %v", err)
	}
	if _, err := st.UpsertChannel(ctx, store.Channel{ID: discCh, Title: "Disc Channel", IndexStatus: "ready"}); err != nil {
		t.Fatalf("UpsertChannel disc: %v", err)
	}
	if err := st.SubscribeWithCap(ctx, user.ID, subCh, 20); err != nil {
		t.Fatalf("SubscribeWithCap: %v", err)
	}
	if err := st.UpsertVideos(ctx, []store.Video{
		{ID: "sub_today", ChannelID: subCh, Title: "Today <b>Upload</b>", PublishedAt: time.Date(2013, 11, 24, 10, 0, 0, 0, time.UTC), DurationSeconds: 320, ViewCount: 12000},
		{ID: "sub_yest", ChannelID: subCh, Title: "Yesterday Upload", PublishedAt: time.Date(2013, 11, 23, 10, 0, 0, 0, time.UTC), DurationSeconds: 150, ViewCount: 8000},
		{ID: "disc_today", ChannelID: discCh, Title: "Also Today", PublishedAt: time.Date(2013, 11, 24, 9, 0, 0, 0, time.UTC), DurationSeconds: 200, ViewCount: 50000},
	}); err != nil {
		t.Fatalf("UpsertVideos: %v", err)
	}

	// GET /subscriptions shows chronological groups, escaped title, discovery shelf, RSS URL, and NO "+ N more" pill.
	subsReq := httptest.NewRequest(http.MethodGet, "/subscriptions", nil)
	subsReq.AddCookie(sessCookie)
	subsRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(subsRec, subsReq)
	if subsRec.Code != http.StatusOK {
		t.Fatalf("GET /subscriptions = %d, want 200", subsRec.Code)
	}
	subsBody := subsRec.Body.String()
	for _, want := range []string{
		"Today — Nov 24, 2013",
		"Yesterday — Nov 23, 2013",
		"Today &lt;b&gt;Upload&lt;/b&gt;",
		"Sub &lt;Channel&gt;",
		"Also uploaded on Nov 24, 2013",
		"Disc Channel",
		"https://viewthen.com/rss/" + user.RSSToken + ".xml",
	} {
		if !strings.Contains(subsBody, want) {
			t.Errorf("/subscriptions missing %q", want)
		}
	}
	if strings.Contains(subsBody, "grouped-more-pill") {
		t.Fatal("/subscriptions contains forbidden grouped-more-pill")
	}
	assertNoForbiddenStrings(t, "GET /subscriptions", subsBody)

	// CSRF enforcement: POST /api/watch-later without CSRF token -> 403.
	noCSRF := httptest.NewRequest(http.MethodPost, "/api/watch-later", strings.NewReader(`{"video_id":"sub_today"}`))
	noCSRF.Header.Set("Content-Type", "application/json")
	noCSRF.AddCookie(sessCookie)
	noCSRFRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(noCSRFRec, noCSRF)
	if noCSRFRec.Code != http.StatusForbidden {
		t.Fatalf("POST /api/watch-later without CSRF = %d, want 403", noCSRFRec.Code)
	}

	// POST /api/watch-later adds video.
	wlReq := httptest.NewRequest(http.MethodPost, "/api/watch-later", strings.NewReader(`{"video_id":"sub_today"}`))
	wlReq.Header.Set("Content-Type", "application/json")
	wlReq.Header.Set("X-CSRF-Token", csrfToken)
	wlReq.AddCookie(sessCookie)
	wlReq.AddCookie(csrfCookie)
	wlRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(wlRec, wlReq)
	if wlRec.Code != http.StatusOK || !strings.Contains(wlRec.Body.String(), `"in_watch_later":true`) {
		t.Fatalf("POST /api/watch-later = (%d, %s)", wlRec.Code, wlRec.Body.String())
	}

	// POST /api/watch-state marks sub_yest as hidden; verify it disappears from /subscriptions.
	wsReq := httptest.NewRequest(http.MethodPost, "/api/watch-state", strings.NewReader(`{"video_id":"sub_yest","watched":false,"hidden":true}`))
	wsReq.Header.Set("Content-Type", "application/json")
	wsReq.Header.Set("X-CSRF-Token", csrfToken)
	wsReq.AddCookie(sessCookie)
	wsReq.AddCookie(csrfCookie)
	wsRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(wsRec, wsReq)
	if wsRec.Code != http.StatusOK {
		t.Fatalf("POST /api/watch-state = (%d, %s)", wsRec.Code, wsRec.Body.String())
	}

	subsReq2 := httptest.NewRequest(http.MethodGet, "/subscriptions", nil)
	subsReq2.AddCookie(sessCookie)
	subsRec2 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(subsRec2, subsReq2)
	if strings.Contains(subsRec2.Body.String(), "Yesterday Upload") {
		t.Fatal("hidden video Yesterday Upload still rendered on /subscriptions")
	}

	// POST /api/preferences/year updates user's selected_year.
	yrReq := httptest.NewRequest(http.MethodPost, "/api/preferences/year", strings.NewReader(`{"year":2011}`))
	yrReq.Header.Set("Content-Type", "application/json")
	yrReq.Header.Set("X-CSRF-Token", csrfToken)
	yrReq.AddCookie(sessCookie)
	yrReq.AddCookie(csrfCookie)
	yrRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(yrRec, yrReq)
	if yrRec.Code != http.StatusOK || !strings.Contains(yrRec.Body.String(), `"selected_year":2011`) {
		t.Fatalf("POST /api/preferences/year = (%d, %s)", yrRec.Code, yrRec.Body.String())
	}

	// GET /settings renders 200 OK; POST /settings saves timezone & year (free user cannot enable digest).
	setGetReq := httptest.NewRequest(http.MethodGet, "/settings", nil)
	setGetReq.AddCookie(sessCookie)
	setGetRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(setGetRec, setGetReq)
	if setGetRec.Code != http.StatusOK {
		t.Fatalf("GET /settings = %d, want 200", setGetRec.Code)
	}
	assertNoForbiddenStrings(t, "GET /settings", setGetRec.Body.String())

	form := url.Values{
		"csrf_token":     {csrfToken},
		"selected_year":  {"2014"},
		"timezone":       {"America/New_York"},
		"digest_enabled": {"1"},
	}
	setPostReq := httptest.NewRequest(http.MethodPost, "/settings", strings.NewReader(form.Encode()))
	setPostReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	setPostReq.AddCookie(sessCookie)
	setPostReq.AddCookie(csrfCookie)
	setPostRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(setPostRec, setPostReq)
	if setPostRec.Code != http.StatusSeeOther || setPostRec.Header().Get("Location") != "/settings?saved=1" {
		t.Fatalf("POST /settings = (%d, %q), want (303, /settings?saved=1)", setPostRec.Code, setPostRec.Header().Get("Location"))
	}

	updatedUser, err := st.GetUserByID(ctx, user.ID)
	if err != nil {
		t.Fatalf("GetUserByID: %v", err)
	}
	if updatedUser.SelectedYear != 2014 || updatedUser.Timezone != "America/New_York" || updatedUser.DigestEnabled {
		t.Fatalf("updatedUser = %+v, want year=2014 tz=America/New_York digest_enabled=false", updatedUser)
	}

	// SelfHosted=false: authenticated POST /settings/plan must return 404.
	planForm := url.Values{"csrf_token": {csrfToken}, "plan": {"pro"}}
	planDisabledReq := httptest.NewRequest(http.MethodPost, "/settings/plan", strings.NewReader(planForm.Encode()))
	planDisabledReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	planDisabledReq.AddCookie(sessCookie)
	planDisabledReq.AddCookie(csrfCookie)
	planDisabledRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(planDisabledRec, planDisabledReq)
	if planDisabledRec.Code != http.StatusNotFound {
		t.Fatalf("POST /settings/plan with SelfHosted=false = %d, want 404", planDisabledRec.Code)
	}

	// SelfHosted=true: POST /settings/plan toggles plan to pro.
	shSrv := NewServer(ServerConfig{
		Store:         st,
		FeedStore:     st,
		SessionSecret: "self-hosted-pages-secret",
		SelfHosted:    true,
	})
	shUser, shSess, shCSRFCookie, shCSRFToken := createAuthenticatedSession(t, shSrv, st, "sh-plan@example.com", "free", 2013)
	shPlanForm := url.Values{"csrf_token": {shCSRFToken}, "plan": {"pro"}}
	shPlanReq := httptest.NewRequest(http.MethodPost, "/settings/plan", strings.NewReader(shPlanForm.Encode()))
	shPlanReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	shPlanReq.AddCookie(shSess)
	shPlanReq.AddCookie(shCSRFCookie)
	shPlanRec := httptest.NewRecorder()
	shSrv.Handler().ServeHTTP(shPlanRec, shPlanReq)
	if shPlanRec.Code != http.StatusSeeOther || shPlanRec.Header().Get("Location") != "/settings?saved=1" {
		t.Fatalf("self-hosted POST /settings/plan = (%d, %q), want (303, /settings?saved=1)", shPlanRec.Code, shPlanRec.Header().Get("Location"))
	}
	shUpdated, err := st.GetUserByID(ctx, shUser.ID)
	if err != nil {
		t.Fatalf("GetUserByID self-hosted: %v", err)
	}
	if shUpdated.Plan != "pro" {
		t.Fatalf("shUpdated.Plan = %q, want pro", shUpdated.Plan)
	}

	// Settings form bodies larger than maxActionBodyBytes (64 KiB) return 413 Request Entity Too Large.
	oversizedBody := "selected_year=2013&timezone=" + strings.Repeat("a", maxActionBodyBytes+1024)
	bigSaveReq := httptest.NewRequest(http.MethodPost, "/settings", strings.NewReader(oversizedBody))
	bigSaveReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	bigSaveReq.Header.Set("X-CSRF-Token", csrfToken)
	bigSaveReq.AddCookie(sessCookie)
	bigSaveReq.AddCookie(csrfCookie)
	bigSaveRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(bigSaveRec, bigSaveReq)
	if bigSaveRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized POST /settings = %d, want 413", bigSaveRec.Code)
	}

	oversizedPlanBody := "plan=pro&pad=" + strings.Repeat("b", maxActionBodyBytes+1024)
	bigPlanReq := httptest.NewRequest(http.MethodPost, "/settings/plan", strings.NewReader(oversizedPlanBody))
	bigPlanReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	bigPlanReq.Header.Set("X-CSRF-Token", shCSRFToken)
	bigPlanReq.AddCookie(shSess)
	bigPlanReq.AddCookie(shCSRFCookie)
	bigPlanRec := httptest.NewRecorder()
	shSrv.Handler().ServeHTTP(bigPlanRec, bigPlanReq)
	if bigPlanRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized POST /settings/plan = %d, want 413", bigPlanRec.Code)
	}
}

func TestEmbeddedAssetsZeroLeakScan(t *testing.T) {
	err := fs.WalkDir(embeddedAssets, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		b, readErr := embeddedAssets.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		assertNoForbiddenStrings(t, path, string(b))
		return nil
	})
	if err != nil {
		t.Fatalf("walk embeddedAssets: %v", err)
	}
}

func assertNoForbiddenStrings(t *testing.T, label, content string) {
	t.Helper()
	lower := strings.ToLower(content)
	for _, needle := range []string{
		"yesterfeed",
		"yf-",
		"proto-bar",
		"logo-lab",
		"yesterfeed_data",
		"brief.md",
		"handoff.md",
	} {
		if strings.Contains(lower, needle) {
			t.Fatalf("%s contains forbidden string %q", label, needle)
		}
	}
}
