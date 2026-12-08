package web

import (
	"context"
	"html/template"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chitudorin/viewthen/internal/discovery"
	"github.com/chitudorin/viewthen/internal/entitlements"
	"github.com/chitudorin/viewthen/internal/store"
	"github.com/chitudorin/viewthen/internal/subscriptions"
	"github.com/chitudorin/viewthen/internal/timeproj"
)

func testWebPlanPolicy() entitlements.Policy {
	return entitlements.PolicyFunc(func(_ context.Context, u entitlements.UserInfo) entitlements.Entitlement {
		if strings.EqualFold(strings.TrimSpace(u.Plan), "pro") {
			return entitlements.Entitlement{
				PlanLabel:    "Pro",
				IsPaid:       true,
				ChannelCap:   500,
				CanUseRSS:    true,
				CanUseDigest: true,
				JobPriority:  1,
			}
		}
		return entitlements.Entitlement{
			PlanLabel:       "Free",
			ChannelCap:      20,
			JobPriority:     2,
			RSSDeniedMsg:    "Private RSS feed requires a paid plan.",
			DigestDeniedMsg: "Daily email digest requires a paid plan.",
			UpgradeURL:      "/upgrade",
		}
	})
}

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
	})

	// 1. Public pages return 200 OK and escape XSS payloads.
	for _, tc := range []struct {
		path     string
		contains []string
	}{
		{"/", []string{"Relive YouTube from", ">Sign in</a>", "Classic Science", "2013 Hero &lt;script&gt;alert(&#39;xss&#39;)&lt;/script&gt;", "Not affiliated with YouTube.", "landing-dynamic-columns", "Active in 2013", "1 video in 2013"}},
		{"/?year=2013", []string{"Relive YouTube from", "Trending in 2013", "vid2013_hero", "https://i.ytimg.com/vi/vid2013_hero/mqdefault.jpg", "landing-dynamic-columns", "Active in 2013"}},
		{"/?year=2012", []string{"Relive YouTube from", "Trending in 2012", "2012 Classic Video", "Active in 2012", "1 video in 2012"}},
		{"/?year=2025", []string{"Relive YouTube from", "Trending in 2025", "No trending videos cached for 2025 yet", "Active in 2025", "No channels cached for 2025 yet."}},
		{"/era/2013", []string{"Trending in 2013", "vid2013_hero", "https://i.ytimg.com/vi/vid2013_hero/mqdefault.jpg", "era-dynamic-columns", "Active in 2013", "1 video in 2013"}},
		{"/era/2012", []string{"Trending in 2012", "2012 Classic Video", "era-dynamic-columns", "Active in 2012", "1 video in 2012"}},
		{"/era/2025", []string{"Trending in 2025", "No trending videos cached for 2025 yet", "era-dynamic-columns", "Active in 2025", "No channels cached for 2025 yet."}},
		{"/about", []string{"About ViewThen", "How it works", "subscriptions.csv", "AGPLv3"}},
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
		if strings.Contains(body, "Self-hosted sign in") || strings.Contains(body, "Dev sign in") {
			t.Fatalf("GET %s leaked dev-login link when DevLogin=false", tc.path)
		}
		if strings.Contains(body, "$24") {
			t.Fatalf("GET %s leaked closed-source pricing copy $24", tc.path)
		}
		for _, want := range tc.contains {
			if !strings.Contains(body, want) {
				t.Errorf("GET %s missing %q", tc.path, want)
			}
		}
		for _, wantGuide := range []string{"/static/guide-init.js", "guide-toggle-btn", `id="guide"`, `id="guide-footer"`, `href="/about"`, `href="/privacy"`, `href="/terms"`, "https://www.youtube.com/t/terms", "SUBSCRIPTIONS", "BROWSE YEARS", "js-guide-year", `href="/era/2013"`} {
			if !strings.Contains(body, wantGuide) {
				t.Errorf("GET %s missing %q", tc.path, wantGuide)
			}
		}
		guideStart := strings.Index(body, `<aside id="guide"`)
		guideEnd := strings.Index(body, `</aside>`)
		footerPos := strings.Index(body, `id="guide-footer"`)
		if guideStart == -1 || guideEnd == -1 || footerPos <= guideStart || footerPos >= guideEnd {
			t.Errorf("GET %s expected id=\"guide-footer\" inside <aside id=\"guide\">", tc.path)
		}
		for _, unwanted := range []string{`id="yt-footer"`, `<span class="guide-label">About</span>`, `href="/pricing"`, "hero-start-cta", "cat-dot", "POPULAR CHANNELS", `href="/?year=`, `href="#pricing"`, `href="#landing-trending-shelves"`, "subscribers"} {
			if strings.Contains(body, unwanted) {
				t.Errorf("GET %s should not contain %q when logged out", tc.path, unwanted)
			}
		}
		if tc.path == "/" || strings.HasPrefix(tc.path, "/?year=") {
			if !strings.Contains(body, `class="guide-item js-guide-home is-active"`) {
				t.Errorf("GET %s expected Home guide link to stay active on landing page", tc.path)
			}
			if strings.Contains(body, `class="guide-item js-guide-year is-active"`) {
				t.Errorf("GET %s expected no Browse Years link to be active on landing page", tc.path)
			}
		}
		if strings.HasPrefix(tc.path, "/era/") {
			wantYear := strings.TrimPrefix(tc.path, "/era/")
			if strings.Contains(body, "Relive YouTube from") || strings.Contains(body, "landing-year-select") {
				t.Errorf("GET %s should render a non-landing page without the landing hero dropdown", tc.path)
			}
			if !strings.Contains(body, `class="guide-item js-guide-year is-active" data-year="`+wantYear+`"`) {
				t.Errorf("GET %s expected %s year guide link to be active", tc.path, wantYear)
			}
			if strings.Contains(body, `class="guide-item js-guide-home is-active"`) {
				t.Errorf("GET %s expected Home guide link not to be active", tc.path)
			}
		}
		if (tc.path == "/?year=2025" || tc.path == "/era/2025") && strings.Contains(body, "Classic Science") {
			t.Errorf("GET %s should not show 2012/2013 channel Classic Science", tc.path)
		}
		assertNoForbiddenStrings(t, "GET "+tc.path, body)
	}

	// Verify /pricing has been removed and returns 404.
	pricingReq := httptest.NewRequest(http.MethodGet, "/pricing", nil)
	pricingRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(pricingRec, pricingReq)
	if pricingRec.Code != http.StatusNotFound {
		t.Fatalf("GET /pricing = %d, want 404", pricingRec.Code)
	}

	// Verify guide-init.js asset is served cleanly.
	guideInitReq := httptest.NewRequest(http.MethodGet, "/static/guide-init.js", nil)
	guideInitRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(guideInitRec, guideInitReq)
	if guideInitRec.Code != http.StatusOK || !strings.Contains(guideInitRec.Body.String(), "vt_guide_open") {
		t.Fatalf("GET /static/guide-init.js = (%d, %q), want 200 with vt_guide_open", guideInitRec.Code, guideInitRec.Body.String())
	}

	// 2. /era redirects 303 to / or /era/YYYY; invalid year returns 404.
	for _, tc := range []struct {
		path string
		want string
	}{
		{"/era", "/"},
		{"/era?year=2012", "/era/2012"},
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

	// 5. DevLogin=false blocks /auth/dev-login, and /settings/plan is not mounted (404).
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
			t.Fatalf("%s %s with DevLogin=false = %d, want 404", tc.method, tc.path, rec.Code)
		}
		if tc.method == http.MethodPost && rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
			t.Fatalf("%s %s = %d, want 403 or 404", tc.method, tc.path, rec.Code)
		}
	}
}

func TestAuthenticatedPagesWatchStateSettingsAndPolicyHooks(t *testing.T) {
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

	policy := testWebPlanPolicy()
	srv := NewServer(ServerConfig{
		Store:         st,
		FeedStore:     st,
		Discovery:     discSvc,
		Subscriptions: subscriptions.NewService(subscriptions.Config{Store: st, Policy: policy}),
		AppBaseURL:    "https://viewthen.com",
		SessionSecret: "auth-pages-secret",
		Policy:        policy,
		Now:           func() time.Time { return fixedNow },
	})

	user, sessCookie, csrfCookie, csrfToken := createAuthenticatedSession(t, srv, st, "viewer@example.com", "free", 2013)

	// Logged-in GET /, /?view=home, and /era/2012 all redirect 303 to /subscriptions (no trending for logged-in users).
	for _, p := range []string{"/", "/?view=home", "/era/2012"} {
		authRedirReq := httptest.NewRequest(http.MethodGet, p, nil)
		authRedirReq.AddCookie(sessCookie)
		authRedirRec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(authRedirRec, authRedirReq)
		if authRedirRec.Code != http.StatusSeeOther || authRedirRec.Header().Get("Location") != "/subscriptions" {
			t.Fatalf("logged-in GET %s = (%d, %q), want (303, /subscriptions)", p, authRedirRec.Code, authRedirRec.Header().Get("Location"))
		}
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

	// GET /subscriptions shows chronological groups, escaped title, discovery shelf, and NO unavailable right-sidebar cards, email preview UI, or Trending link for Free hosted user.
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
		"guide-toggle-btn",
		`id="guide"`,
		`id="guide-footer"`,
		"My Subscriptions",
		`<span class="subs-date-inline">Nov 24, 2013</span>`,
	} {
		if !strings.Contains(subsBody, want) {
			t.Errorf("/subscriptions missing %q", want)
		}
	}
	for _, unwanted := range []string{
		user.RSSToken,
		`id="yt-footer"`,
		"subs-year-select",
		"guide-import-csv-btn",
		"dd-open-csv-btn",
		"masthead-nav-link",
		"grouped-more-pill",
		"secondary-col",
		"RSS &amp; Email",
		"Private RSS feed",
		"Daily email digest",
		"side-preview-email-btn",
		"guide-email-digest-btn",
		"dd-open-email-btn",
		"email-modal-backdrop",
		"view=home",
		"Trending",
	} {
		if strings.Contains(subsBody, unwanted) {
			t.Errorf("Free hosted /subscriptions should not contain %q", unwanted)
		}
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

	// GET /settings renders 200 OK; Free hosted user does NOT see private RSS token and cannot rotate RSS.
	setGetReq := httptest.NewRequest(http.MethodGet, "/settings", nil)
	setGetReq.AddCookie(sessCookie)
	setGetRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(setGetRec, setGetReq)
	if setGetRec.Code != http.StatusOK {
		t.Fatalf("GET /settings = %d, want 200", setGetRec.Code)
	}
	setGetBody := setGetRec.Body.String()
	if strings.Contains(setGetBody, user.RSSToken) || strings.Contains(setGetBody, "settings-rotate-rss-btn") {
		t.Fatalf("Free hosted /settings exposed private RSS controls")
	}
	if !strings.Contains(setGetBody, `id="guide-footer"`) {
		t.Fatalf("GET /settings missing id=\"guide-footer\"")
	}
	for _, want := range []string{"My Subscriptions", "Watch Later", "SUBSCRIPTIONS", "Sub &lt;Channel&gt;"} {
		if !strings.Contains(setGetBody, want) {
			t.Errorf("GET /settings missing %q", want)
		}
	}
	for _, unwanted := range []string{`id="yt-footer"`, "masthead-nav-link", `<a href="/subscriptions" class="guide-item is-active">`, "view=home", "Trending", "email-modal-backdrop"} {
		if strings.Contains(setGetBody, unwanted) {
			t.Errorf("Free hosted /settings should not contain %q", unwanted)
		}
	}
	if !strings.Contains(setGetBody, "Private RSS feed requires a paid plan.") || !strings.Contains(setGetBody, `href="/upgrade"`) {
		t.Fatalf("capped /settings missing denied RSS message or upgrade link")
	}
	assertNoForbiddenStrings(t, "GET /settings", setGetBody)

	// Authenticated GET /about shares the same logged-in guide without marking feed items active.
	authAboutReq := httptest.NewRequest(http.MethodGet, "/about", nil)
	authAboutReq.AddCookie(sessCookie)
	authAboutRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(authAboutRec, authAboutReq)
	if authAboutRec.Code != http.StatusOK {
		t.Fatalf("authenticated GET /about = %d, want 200", authAboutRec.Code)
	}
	authAboutBody := authAboutRec.Body.String()
	for _, want := range []string{"My Subscriptions", "Watch Later", "Sub &lt;Channel&gt;"} {
		if !strings.Contains(authAboutBody, want) {
			t.Errorf("authenticated GET /about missing %q", want)
		}
	}
	if strings.Contains(authAboutBody, `<a href="/subscriptions" class="guide-item is-active">`) {
		t.Errorf("authenticated GET /about should not mark My Subscriptions active")
	}

	rotFreeReq := httptest.NewRequest(http.MethodPost, "/settings/rss/rotate", strings.NewReader("{}"))
	rotFreeReq.Header.Set("Content-Type", "application/json")
	rotFreeReq.Header.Set("Accept", "application/json")
	rotFreeReq.Header.Set("X-CSRF-Token", csrfToken)
	rotFreeReq.AddCookie(sessCookie)
	rotFreeReq.AddCookie(csrfCookie)
	rotFreeRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rotFreeRec, rotFreeReq)
	if rotFreeRec.Code != http.StatusForbidden {
		t.Fatalf("Free hosted POST /settings/rss/rotate = %d, want 403", rotFreeRec.Code)
	}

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

	// Custom replay start date: save June 15, 2013 -> shifts /subscriptions date, rejects invalid Feb 30, preserves anchor when unchanged, and clears cleanly back to realtime.
	customForm := url.Values{
		"csrf_token":         {csrfToken},
		"selected_year":      {"2013"},
		"timezone":           {"UTC"},
		"replay_date_mode":   {"custom"},
		"replay_start_month": {"6"},
		"replay_start_day":   {"15"},
	}
	customPostReq := httptest.NewRequest(http.MethodPost, "/settings", strings.NewReader(customForm.Encode()))
	customPostReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	customPostReq.AddCookie(sessCookie)
	customPostReq.AddCookie(csrfCookie)
	customPostRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(customPostRec, customPostReq)
	if customPostRec.Code != http.StatusSeeOther || customPostRec.Header().Get("Location") != "/settings?saved=1" {
		t.Fatalf("custom POST /settings = (%d, %q), want (303, /settings?saved=1)", customPostRec.Code, customPostRec.Header().Get("Location"))
	}
	customUser, err := st.GetUserByID(ctx, user.ID)
	if err != nil {
		t.Fatalf("GetUserByID custom: %v", err)
	}
	if customUser.ReplayStartDate == nil || customUser.ReplayStartDate.Month() != time.June || customUser.ReplayStartDate.Day() != 15 || customUser.ReplayStartDate.Year() != 2013 {
		t.Fatalf("ReplayStartDate = %v, want 2013-06-15", customUser.ReplayStartDate)
	}
	origAnchor := *customUser.ReplayAnchorDate
	if err := st.UpsertVideos(ctx, []store.Video{{
		ID:          "sub_june15",
		ChannelID:   subCh,
		Title:       "June 15 Classic",
		PublishedAt: time.Date(2013, 6, 15, 14, 0, 0, 0, time.UTC),
	}}); err != nil {
		t.Fatalf("UpsertVideos june15: %v", err)
	}
	customSubsReq := httptest.NewRequest(http.MethodGet, "/subscriptions", nil)
	customSubsReq.AddCookie(sessCookie)
	customSubsRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(customSubsRec, customSubsReq)
	if customSubsRec.Code != http.StatusOK || !strings.Contains(customSubsRec.Body.String(), "Today — Jun 15, 2013") || !strings.Contains(customSubsRec.Body.String(), "June 15 Classic") {
		t.Fatalf("custom /subscriptions missing Jun 15, 2013 video/heading")
	}

	// Re-saving unchanged start date preserves ReplayAnchorDate even if wall clock were earlier/different.
	if _, err := st.Pool().Exec(ctx, `UPDATE users SET replay_anchor_date = '2026-11-20' WHERE id = $1`, user.ID); err != nil {
		t.Fatalf("set anchor date: %v", err)
	}
	resaveReq := httptest.NewRequest(http.MethodPost, "/settings", strings.NewReader(customForm.Encode()))
	resaveReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resaveReq.AddCookie(sessCookie)
	resaveReq.AddCookie(csrfCookie)
	resaveRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(resaveRec, resaveReq)
	if resaveRec.Code != http.StatusSeeOther || resaveRec.Header().Get("Location") != "/settings?saved=1" {
		t.Fatalf("resave POST /settings = (%d, %q)", resaveRec.Code, resaveRec.Header().Get("Location"))
	}
	preservedUser, err := st.GetUserByID(ctx, user.ID)
	if err != nil || preservedUser.ReplayAnchorDate == nil || !preservedUser.ReplayAnchorDate.Equal(time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("ReplayAnchorDate = %v (orig=%v), want preserved 2026-11-20", preservedUser.ReplayAnchorDate, origAnchor)
	}

	// Invalid Feb 30 returns /settings?error=...
	badDateForm := url.Values{
		"csrf_token":         {csrfToken},
		"selected_year":      {"2013"},
		"timezone":           {"UTC"},
		"replay_date_mode":   {"custom"},
		"replay_start_month": {"2"},
		"replay_start_day":   {"30"},
	}
	badDateReq := httptest.NewRequest(http.MethodPost, "/settings", strings.NewReader(badDateForm.Encode()))
	badDateReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	badDateReq.AddCookie(sessCookie)
	badDateReq.AddCookie(csrfCookie)
	badDateRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(badDateRec, badDateReq)
	if badDateRec.Code != http.StatusSeeOther || !strings.HasPrefix(badDateRec.Header().Get("Location"), "/settings?error=") {
		t.Fatalf("badDate POST /settings = (%d, %q), want 303 /settings?error=...", badDateRec.Code, badDateRec.Header().Get("Location"))
	}

	// Switching back to realtime clears custom dates.
	rtForm := url.Values{
		"csrf_token":       {csrfToken},
		"selected_year":    {"2014"},
		"timezone":         {"America/New_York"},
		"replay_date_mode": {"realtime"},
	}
	rtReq := httptest.NewRequest(http.MethodPost, "/settings", strings.NewReader(rtForm.Encode()))
	rtReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rtReq.AddCookie(sessCookie)
	rtReq.AddCookie(csrfCookie)
	rtRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rtRec, rtReq)
	if rtRec.Code != http.StatusSeeOther || rtRec.Header().Get("Location") != "/settings?saved=1" {
		t.Fatalf("realtime POST /settings = (%d, %q)", rtRec.Code, rtRec.Header().Get("Location"))
	}
	clearedUser, err := st.GetUserByID(ctx, user.ID)
	if err != nil || clearedUser.ReplayStartDate != nil || clearedUser.ReplayAnchorDate != nil {
		t.Fatalf("expected cleared custom dates, got %+v", clearedUser)
	}

	// Upgrading to Pro reveals RSS URL and digest Settings link on /subscriptions without email preview UI.
	proUser, err := st.UpdateUserPlan(ctx, user.ID, "pro")
	if err != nil {
		t.Fatalf("UpdateUserPlan pro: %v", err)
	}
	proSubsReq := httptest.NewRequest(http.MethodGet, "/subscriptions", nil)
	proSubsReq.AddCookie(sessCookie)
	proSubsRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(proSubsRec, proSubsReq)
	proSubsBody := proSubsRec.Body.String()
	if proSubsRec.Code != http.StatusOK || !strings.Contains(proSubsBody, "secondary-col") || !strings.Contains(proSubsBody, "https://viewthen.com/rss/"+proUser.RSSToken+".xml") {
		t.Fatalf("Pro /subscriptions missing secondary-col or RSS URL")
	}
	for _, unwanted := range []string{"side-preview-email-btn", "guide-email-digest-btn", "dd-open-email-btn", "email-modal-backdrop"} {
		if strings.Contains(proSubsBody, unwanted) {
			t.Errorf("Pro /subscriptions should not contain %q", unwanted)
		}
	}

	// /settings/plan does not exist in open core (returns 404).
	planForm := url.Values{"csrf_token": {csrfToken}, "plan": {"pro"}}
	planDisabledReq := httptest.NewRequest(http.MethodPost, "/settings/plan", strings.NewReader(planForm.Encode()))
	planDisabledReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	planDisabledReq.AddCookie(sessCookie)
	planDisabledReq.AddCookie(csrfCookie)
	planDisabledRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(planDisabledRec, planDisabledReq)
	if planDisabledRec.Code != http.StatusNotFound {
		t.Fatalf("POST /settings/plan = %d, want 404", planDisabledRec.Code)
	}

	// Open-source defaults (nil Policy): RSS and Digest are unlocked, no plan badge, custom SettingsPanel & route hooks work.
	ossSrv := NewServer(ServerConfig{
		Store:         st,
		FeedStore:     st,
		AppBaseURL:    "https://viewthen.com",
		SessionSecret: "oss-pages-secret",
		SettingsPanel: func(_ context.Context, _ *http.Request, u store.User) template.HTML {
			return template.HTML(`<div id="custom-panel">Panel for ` + template.HTMLEscapeString(u.Email) + `</div>`)
		},
		AboutHandler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("custom-about"))
		}),
		TermsHandler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("custom-terms"))
		}),
	})
	_, ossSess, _, _ := createAuthenticatedSession(t, ossSrv, st, "oss-user@example.com", "free", 2013)
	ossSetReq := httptest.NewRequest(http.MethodGet, "/settings", nil)
	ossSetReq.AddCookie(ossSess)
	ossSetRec := httptest.NewRecorder()
	ossSrv.Handler().ServeHTTP(ossSetRec, ossSetReq)
	ossSetBody := ossSetRec.Body.String()
	if ossSetRec.Code != http.StatusOK || !strings.Contains(ossSetBody, `id="settings-rotate-rss-btn"`) || !strings.Contains(ossSetBody, `id="custom-panel"`) {
		t.Fatalf("OSS /settings missing unlocked RSS or custom SettingsPanel (status=%d)", ossSetRec.Code)
	}
	for _, unwanted := range []string{"Self-Hosted Plan", "/settings/plan", "$24", "account-plan-badge"} {
		if strings.Contains(ossSetBody, unwanted) {
			t.Errorf("OSS /settings should not contain %q", unwanted)
		}
	}
	aboutRec := httptest.NewRecorder()
	ossSrv.Handler().ServeHTTP(aboutRec, httptest.NewRequest(http.MethodGet, "/about", nil))
	if aboutRec.Body.String() != "custom-about" {
		t.Fatalf("custom AboutHandler = %q, want custom-about", aboutRec.Body.String())
	}
	termsRec := httptest.NewRecorder()
	ossSrv.Handler().ServeHTTP(termsRec, httptest.NewRequest(http.MethodGet, "/terms", nil))
	if termsRec.Body.String() != "custom-terms" {
		t.Fatalf("custom TermsHandler = %q, want custom-terms", termsRec.Body.String())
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

func TestGroupFeedVideosFormatsPublishedDateInUserTimezone(t *testing.T) {
	nyLoc := timeproj.ParseLocation("America/New_York")
	projected := timeproj.ProjectDate(time.Date(2026, 12, 3, 20, 0, 0, 0, nyLoc), nyLoc, 2013)

	// Published 2013-12-04 03:45 UTC = 2013-12-03 22:45 EST (still Dec 3 in America/New_York).
	videos := []store.FeedVideo{
		{
			ID:           "late_est",
			ChannelID:    "UCZYTClx2T1of7BRZ86-8fow",
			ChannelTitle: "SciShow",
			Title:        "Placebos & Nocebos",
			PublishedAt:  time.Date(2013, 12, 4, 3, 45, 0, 0, time.UTC),
		},
	}

	groups := groupFeedVideos(videos, "all", projected, nyLoc, "", "list")
	if len(groups) != 1 {
		t.Fatalf("len(groups) = %d, want 1", len(groups))
	}
	if groups[0].Label != "Today — Dec 3, 2013" {
		t.Fatalf("group label = %q, want %q", groups[0].Label, "Today — Dec 3, 2013")
	}
	if got := groups[0].Videos[0].PublishedText; got != "Dec 3, 2013" {
		t.Fatalf("PublishedText = %q, want %q", got, "Dec 3, 2013")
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
		"$24",
	} {
		if strings.Contains(lower, needle) {
			t.Fatalf("%s contains forbidden string %q", label, needle)
		}
	}
}
