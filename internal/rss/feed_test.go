package rss

import (
	"context"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/chitudorin/viewthen/internal/db"
	"github.com/chitudorin/viewthen/internal/entitlements"
	"github.com/chitudorin/viewthen/internal/store"
)

func testPlanPolicy() entitlements.Policy {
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
			PlanLabel:   "Free",
			ChannelCap:  20,
			JobPriority: 2,
		}
	})
}

type stubStore struct {
	users      map[string]store.User
	videos     []store.FeedVideo
	lastQuery  store.FeedQuery
	queryCount int
}

func (s *stubStore) GetUserByRSSToken(_ context.Context, token string) (store.User, error) {
	u, ok := s.users[token]
	if !ok {
		return store.User{}, store.ErrNotFound
	}
	return u, nil
}

func (s *stubStore) ListUserFeedVideos(_ context.Context, q store.FeedQuery) ([]store.FeedVideo, error) {
	s.lastQuery = q
	s.queryCount++
	return s.videos, nil
}

func TestAtomFeedGenerationAndDecoding(t *testing.T) {
	fixedNow := time.Date(2026, 11, 24, 18, 0, 0, 0, time.UTC)
	st := &stubStore{
		users: map[string]store.User{
			"deadbeef1234": {
				ID:           42,
				Plan:         "pro",
				SelectedYear: 2013,
				Timezone:     "America/New_York",
				RSSToken:     "deadbeef1234",
			},
			"freetoken001": {
				ID:           43,
				Plan:         "free",
				SelectedYear: 2013,
				Timezone:     "UTC",
				RSSToken:     "freetoken001",
			},
		},
		videos: []store.FeedVideo{
			{
				ID:              "abc123XYZ01",
				ChannelID:       "UC0000000000000000000001",
				ChannelTitle:    `Tech & "Retro" <Channel>`,
				Title:           `Hello <script>alert("xss")</script> World`,
				PublishedAt:     time.Date(2013, 11, 24, 15, 30, 0, 0, time.UTC),
				DurationSeconds: 215,
			},
			{
				ID:              "def456UVW02",
				ChannelID:       "UC0000000000000000000002",
				ChannelTitle:    "Music Vault",
				Title:           "Acoustic Session",
				PublishedAt:     time.Date(2013, 11, 23, 20, 0, 0, 0, time.UTC),
				DurationSeconds: 3665,
			},
		},
	}

	h := NewHandler(HandlerConfig{
		Store:      st,
		AppBaseURL: "https://viewthen.com/",
		Policy:     testPlanPolicy(),
		Now:        func() time.Time { return fixedNow },
	})
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	req := httptest.NewRequest(http.MethodGet, "/rss/deadbeef1234.xml", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /rss/deadbeef1234.xml = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/atom+xml; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want application/atom+xml; charset=utf-8", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "private, max-age=900" {
		t.Fatalf("Cache-Control = %q, want private, max-age=900", cc)
	}
	if xcto := rec.Header().Get("X-Content-Type-Options"); xcto != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", xcto)
	}
	if rp := rec.Header().Get("Referrer-Policy"); rp != "no-referrer" {
		t.Fatalf("Referrer-Policy = %q, want no-referrer", rp)
	}

	raw := rec.Body.String()
	if !strings.HasPrefix(raw, `<?xml version="1.0" encoding="UTF-8"?>`) {
		t.Fatalf("missing XML header prefix: %q", raw[:min(len(raw), 60)])
	}

	var decoded Feed
	if err := xml.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("xml.Unmarshal: %v\n%s", err, raw)
	}

	if decoded.XMLName.Space != atomNamespace || decoded.XMLName.Local != "feed" {
		t.Fatalf("XMLName = %+v, want {%s feed}", decoded.XMLName, atomNamespace)
	}
	if decoded.ID != "tag:viewthen.com,2026:feed:42:2013" {
		t.Fatalf("feed id = %q", decoded.ID)
	}
	if decoded.Title != "ViewThen — 2013 Subscriptions" {
		t.Fatalf("feed title = %q", decoded.Title)
	}
	if decoded.Updated != "2013-11-24T15:30:00Z" {
		t.Fatalf("feed updated = %q, want 2013-11-24T15:30:00Z", decoded.Updated)
	}
	if len(decoded.Links) != 2 {
		t.Fatalf("len(links) = %d, want 2", len(decoded.Links))
	}
	if decoded.Links[0].Href != "https://viewthen.com/rss/deadbeef1234.xml" || decoded.Links[0].Rel != "self" || decoded.Links[0].Type != "application/atom+xml" {
		t.Fatalf("self link = %+v", decoded.Links[0])
	}
	if decoded.Links[1].Href != "https://viewthen.com/subscriptions" || decoded.Links[1].Rel != "alternate" || decoded.Links[1].Type != "text/html" {
		t.Fatalf("alternate link = %+v", decoded.Links[1])
	}

	if len(decoded.Entries) != 2 {
		t.Fatalf("len(entries) = %d, want 2", len(decoded.Entries))
	}

	e0 := decoded.Entries[0]
	if e0.ID != "https://www.youtube.com/watch?v=abc123XYZ01" {
		t.Fatalf("entry[0].ID = %q", e0.ID)
	}
	if e0.Title != `Hello <script>alert("xss")</script> World` {
		t.Fatalf("entry[0].Title = %q", e0.Title)
	}
	if e0.Link.Href != "https://www.youtube.com/watch?v=abc123XYZ01" || e0.Link.Rel != "alternate" || e0.Link.Type != "text/html" {
		t.Fatalf("entry[0].Link = %+v", e0.Link)
	}
	if e0.Published != "2013-11-24T15:30:00Z" || e0.Updated != "2013-11-24T15:30:00Z" {
		t.Fatalf("entry[0] timestamps = (%q, %q)", e0.Published, e0.Updated)
	}
	if e0.Author.Name != `Tech & "Retro" <Channel>` || e0.Author.URI != "https://www.youtube.com/channel/UC0000000000000000000001" {
		t.Fatalf("entry[0].Author = %+v", e0.Author)
	}
	if e0.Content.Type != "html" {
		t.Fatalf("entry[0].Content.Type = %q, want html", e0.Content.Type)
	}
	if strings.Contains(e0.Content.Body, "<script>") {
		t.Fatalf("entry[0].Content.Body contains unescaped <script>: %s", e0.Content.Body)
	}
	for _, want := range []string{
		`https://i.ytimg.com/vi/abc123XYZ01/mqdefault.jpg`,
		`width="320" height="180"`,
		`https://www.youtube.com/watch?v=abc123XYZ01`,
		`&lt;script&gt;alert(&#34;xss&#34;)&lt;/script&gt;`,
		`Tech &amp; &#34;Retro&#34; &lt;Channel&gt;`,
		`(3:35)`,
		`Nov 24, 2013`,
	} {
		if !strings.Contains(e0.Content.Body, want) {
			t.Errorf("entry[0].Content.Body missing %q\ngot: %s", want, e0.Content.Body)
		}
	}

	// Verify second entry has 1:01:05 duration formatting.
	if !strings.Contains(decoded.Entries[1].Content.Body, "(1:01:05)") {
		t.Errorf("entry[1].Content.Body missing duration (1:01:05): %s", decoded.Entries[1].Content.Body)
	}

	// Verify Pro 500-channel cap and FeedQuery propagation.
	if st.lastQuery.UserID != 42 || st.lastQuery.ChannelCap != 500 || st.lastQuery.Filter != "all" || st.lastQuery.Limit != 100 {
		t.Fatalf("FeedQuery = %+v, want UserID=42 ChannelCap=500 Filter=all Limit=100", st.lastQuery)
	}

	// Free hosted user is blocked from private RSS with 403 Forbidden and no Set-Cookie.
	freeReq := httptest.NewRequest(http.MethodGet, "/rss/freetoken001.xml", nil)
	freeRec := httptest.NewRecorder()
	mux.ServeHTTP(freeRec, freeReq)
	if freeRec.Code != http.StatusForbidden {
		t.Fatalf("Free hosted GET /rss = %d, want 403", freeRec.Code)
	}
	if len(freeRec.Result().Cookies()) != 0 {
		t.Fatalf("Free hosted RSS emitted Set-Cookie: %v", freeRec.Header().Values("Set-Cookie"))
	}
}

func TestHandlerDeterministicETagAndIfNoneMatch(t *testing.T) {
	fixedNow := time.Date(2026, 11, 24, 18, 0, 0, 0, time.UTC)
	st := &stubStore{
		users: map[string]store.User{
			"tok1": {
				ID:           7,
				Plan:         "pro",
				SelectedYear: 2012,
				Timezone:     "UTC",
				RSSToken:     "tok1",
			},
		},
		videos: nil, // Empty video list still produces deterministic <updated> and ETag.
	}

	h := NewHandler(HandlerConfig{
		Store:      st,
		AppBaseURL: "https://viewthen.com",
		Policy:     testPlanPolicy(),
		Now:        func() time.Time { return fixedNow },
	})
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	req1 := httptest.NewRequest(http.MethodGet, "/rss/tok1.xml", nil)
	rec1 := httptest.NewRecorder()
	mux.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("first GET = %d, want 200", rec1.Code)
	}
	etag1 := rec1.Header().Get("ETag")
	if !strings.HasPrefix(etag1, `"`) || !strings.HasSuffix(etag1, `"`) || len(etag1) < 10 {
		t.Fatalf("unexpected ETag format: %q", etag1)
	}

	var emptyFeed Feed
	if err := xml.Unmarshal(rec1.Body.Bytes(), &emptyFeed); err != nil {
		t.Fatalf("xml.Unmarshal empty feed: %v", err)
	}
	if emptyFeed.Updated != "2012-11-24T00:00:00Z" {
		t.Fatalf("empty feed updated = %q, want 2012-11-24T00:00:00Z", emptyFeed.Updated)
	}

	// Repeat request produces identical ETag and body.
	req2 := httptest.NewRequest(http.MethodGet, "/rss/tok1.xml", nil)
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, req2)
	if rec2.Header().Get("ETag") != etag1 || rec2.Body.String() != rec1.Body.String() {
		t.Fatalf("non-deterministic ETag or body across repeated requests")
	}

	// Conditional requests returning 304 Not Modified.
	for _, inm := range []string{
		"*",
		etag1,
		"W/" + etag1,
		`"other,with,comma", ` + etag1 + `, "tail"`,
		`"other", W/` + etag1,
	} {
		creq := httptest.NewRequest(http.MethodGet, "/rss/tok1.xml", nil)
		creq.Header.Set("If-None-Match", inm)
		crec := httptest.NewRecorder()
		mux.ServeHTTP(crec, creq)

		if crec.Code != http.StatusNotModified {
			t.Fatalf("If-None-Match=%q status = %d, want 304", inm, crec.Code)
		}
		if crec.Body.Len() != 0 {
			t.Fatalf("If-None-Match=%q body len = %d, want 0", inm, crec.Body.Len())
		}
		if crec.Header().Get("ETag") != etag1 {
			t.Fatalf("304 ETag = %q, want %q", crec.Header().Get("ETag"), etag1)
		}
		if crec.Header().Get("Cache-Control") != "private, max-age=900" {
			t.Fatalf("304 Cache-Control = %q", crec.Header().Get("Cache-Control"))
		}
		if crec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("304 X-Content-Type-Options = %q", crec.Header().Get("X-Content-Type-Options"))
		}
		if crec.Header().Get("Referrer-Policy") != "no-referrer" {
			t.Fatalf("304 Referrer-Policy = %q", crec.Header().Get("Referrer-Policy"))
		}
	}

	// Non-matching If-None-Match returns 200 OK with body.
	missReq := httptest.NewRequest(http.MethodGet, "/rss/tok1.xml", nil)
	missReq.Header.Set("If-None-Match", `"different"`)
	missRec := httptest.NewRecorder()
	mux.ServeHTTP(missRec, missReq)
	if missRec.Code != http.StatusOK || missRec.Body.Len() == 0 {
		t.Fatalf("non-matching If-None-Match = (%d, len=%d), want (200, >0)", missRec.Code, missRec.Body.Len())
	}

	// HEAD request returns 200 OK with ETag and empty body.
	headReq := httptest.NewRequest(http.MethodHead, "/rss/tok1.xml", nil)
	headRec := httptest.NewRecorder()
	mux.ServeHTTP(headRec, headReq)
	if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 || headRec.Header().Get("ETag") != etag1 {
		t.Fatalf("HEAD = (%d, len=%d, etag=%q), want (200, 0, %q)", headRec.Code, headRec.Body.Len(), headRec.Header().Get("ETag"), etag1)
	}
}

func TestHandlerValidationAndNotFound(t *testing.T) {
	st := &stubStore{
		users: map[string]store.User{
			"validtoken99": {
				ID:           1,
				Plan:         "free",
				SelectedYear: 0, // Falls back to DefaultYear
				Timezone:     "UTC",
				RSSToken:     "validtoken99",
			},
		},
	}

	h := NewHandler(HandlerConfig{
		Store:      st,
		AppBaseURL: "https://viewthen.com",
		Now:        func() time.Time { return time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC) },
	})
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	for _, path := range []string{
		"/rss/unknown.xml",
		"/rss/validtoken99",
		"/rss/validtoken99.json",
		"/rss/.xml",
		"/rss/bad-token.xml",
		"/rss/bad%20token.xml",
		"/rss/a/b.xml",
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, rec.Code)
		}
	}

	// Default nil policy passes ChannelCap=0 and invalid SelectedYear falls back to DefaultYear (2013).
	okReq := httptest.NewRequest(http.MethodGet, "/rss/validtoken99.xml", nil)
	okRec := httptest.NewRecorder()
	mux.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("GET /rss/validtoken99.xml = %d, want 200", okRec.Code)
	}
	if st.lastQuery.ChannelCap != 0 {
		t.Fatalf("default nil policy ChannelCap = %d, want 0", st.lastQuery.ChannelCap)
	}
	if !strings.Contains(okRec.Body.String(), "ViewThen — 2013 Subscriptions") {
		t.Fatalf("expected DefaultYear 2013 in feed title")
	}
}

const defaultRSSTestDatabaseURL = "postgres://viewthen:viewthen@127.0.0.1:5432/viewthen_test?sslmode=disable"

func openRSSTestStore(t *testing.T) *store.Store {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL"))
	if dsn == "" {
		dsn = defaultRSSTestDatabaseURL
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

func TestHandlerPostgresIntegration_CapETagAndRotation(t *testing.T) {
	st := openRSSTestStore(t)
	ctx := context.Background()
	fixedNow := time.Date(2026, 11, 24, 15, 0, 0, 0, time.UTC)

	user, err := st.UpsertGoogleUser(ctx, store.UpsertGoogleUserParams{
		Email:       "rss-pg@example.com",
		DisplayName: "RSS Tester",
	})
	if err != nil {
		t.Fatalf("UpsertGoogleUser: %v", err)
	}

	// Seed 25 subscribed channels (ordered UC...01 .. UC...25) with 1 video each in window.
	var videos []store.Video
	for i := 1; i <= 25; i++ {
		chID := fmt.Sprintf("UC%022d", i)
		if _, err := st.UpsertChannel(ctx, store.Channel{
			ID:          chID,
			Title:       fmt.Sprintf("Channel %02d", i),
			IndexStatus: "ready",
		}); err != nil {
			t.Fatalf("UpsertChannel %d: %v", i, err)
		}
		if err := st.SubscribeWithCap(ctx, user.ID, chID, 0); err != nil {
			t.Fatalf("SubscribeWithCap %d: %v", i, err)
		}
		videos = append(videos, store.Video{
			ID:              fmt.Sprintf("vid_%07d", i),
			ChannelID:       chID,
			Title:           fmt.Sprintf("Video %02d", i),
			PublishedAt:     time.Date(2013, 11, 24, 12, 0, 0, 0, time.UTC).Add(-time.Duration(i) * time.Minute),
			DurationSeconds: 120 + i,
		})
	}
	if err := st.UpsertVideos(ctx, videos); err != nil {
		t.Fatalf("UpsertVideos: %v", err)
	}

	// Capped free user is blocked with 403 Forbidden.
	freeMux := http.NewServeMux()
	NewHandler(HandlerConfig{
		Store:      st,
		AppBaseURL: "https://viewthen.com",
		Policy:     testPlanPolicy(),
		Now:        func() time.Time { return fixedNow },
	}).RegisterRoutes(freeMux)

	freeReq := httptest.NewRequest(http.MethodGet, "/rss/"+user.RSSToken+".xml", nil)
	freeRec := httptest.NewRecorder()
	freeMux.ServeHTTP(freeRec, freeReq)
	if freeRec.Code != http.StatusForbidden {
		t.Fatalf("GET free RSS = %d, want 403", freeRec.Code)
	}
	if len(freeRec.Result().Cookies()) != 0 {
		t.Fatalf("403 RSS emitted Set-Cookie: %v", freeRec.Header().Values("Set-Cookie"))
	}

	// Default nil policy includes all 25 channels even for free plan.
	shMux := http.NewServeMux()
	NewHandler(HandlerConfig{
		Store:      st,
		AppBaseURL: "https://viewthen.com",
		Now:        func() time.Time { return fixedNow },
	}).RegisterRoutes(shMux)
	shReq := httptest.NewRequest(http.MethodGet, "/rss/"+user.RSSToken+".xml", nil)
	shRec := httptest.NewRecorder()
	shMux.ServeHTTP(shRec, shReq)
	if shRec.Code != http.StatusOK {
		t.Fatalf("GET self-hosted RSS = %d, want 200", shRec.Code)
	}
	var shFeed Feed
	if err := xml.Unmarshal(shRec.Body.Bytes(), &shFeed); err != nil {
		t.Fatalf("decode self-hosted Atom XML: %v", err)
	}
	if len(shFeed.Entries) != 25 {
		t.Fatalf("self-hosted RSS entries = %d, want 25", len(shFeed.Entries))
	}

	// Upgrade user to Pro -> hosted RSS serves 200 OK with all 25 channels, ETag invalidation, and token rotation.
	if _, err := st.UpdateUserPlan(ctx, user.ID, "pro"); err != nil {
		t.Fatalf("UpdateUserPlan pro: %v", err)
	}
	req1 := httptest.NewRequest(http.MethodGet, "/rss/"+user.RSSToken+".xml", nil)
	rec1 := httptest.NewRecorder()
	freeMux.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("GET pro RSS = %d, want 200", rec1.Code)
	}
	var proFeed Feed
	if err := xml.Unmarshal(rec1.Body.Bytes(), &proFeed); err != nil {
		t.Fatalf("decode pro RSS: %v", err)
	}
	if len(proFeed.Entries) != 25 {
		t.Fatalf("pro RSS entries = %d, want 25", len(proFeed.Entries))
	}

	// Inserting a new video in window changes ETag.
	etag1 := rec1.Header().Get("ETag")
	if err := st.UpsertVideos(ctx, []store.Video{{
		ID:          "vid_new_001",
		ChannelID:   "UC0000000000000000000001",
		Title:       "Brand New Projected Upload",
		PublishedAt: time.Date(2013, 11, 24, 14, 0, 0, 0, time.UTC),
	}}); err != nil {
		t.Fatalf("UpsertVideos new: %v", err)
	}
	req2 := httptest.NewRequest(http.MethodGet, "/rss/"+user.RSSToken+".xml", nil)
	req2.Header.Set("If-None-Match", etag1)
	rec2 := httptest.NewRecorder()
	freeMux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("GET after new video with old ETag = %d, want 200", rec2.Code)
	}
	if rec2.Header().Get("ETag") == etag1 {
		t.Fatal("ETag did not change after new video insertion")
	}

	// Rotating token invalidates old URL.
	newToken, err := st.RotateRSSToken(ctx, user.ID)
	if err != nil {
		t.Fatalf("RotateRSSToken: %v", err)
	}
	oldReq := httptest.NewRequest(http.MethodGet, "/rss/"+user.RSSToken+".xml", nil)
	oldRec := httptest.NewRecorder()
	freeMux.ServeHTTP(oldRec, oldReq)
	if oldRec.Code != http.StatusNotFound {
		t.Fatalf("old token after rotate = %d, want 404", oldRec.Code)
	}
	newReq := httptest.NewRequest(http.MethodGet, "/rss/"+newToken+".xml", nil)
	newRec := httptest.NewRecorder()
	freeMux.ServeHTTP(newRec, newReq)
	if newRec.Code != http.StatusOK {
		t.Fatalf("new token after rotate = %d, want 200", newRec.Code)
	}
}

func TestHandlerCustomReplayScheduleWindow(t *testing.T) {
	fixedNow := time.Date(2026, time.November, 27, 12, 0, 0, 0, time.UTC)
	start := time.Date(2013, time.June, 15, 0, 0, 0, 0, time.UTC)
	anchor := time.Date(2026, time.November, 25, 0, 0, 0, 0, time.UTC) // +2 real days => Jun 17, 2013
	st := &stubStore{
		users: map[string]store.User{
			"customtok": {
				ID:               9,
				Plan:             "pro",
				SelectedYear:     2013,
				Timezone:         "UTC",
				RSSToken:         "customtok",
				ReplayStartDate:  &start,
				ReplayAnchorDate: &anchor,
			},
		},
	}

	h := NewHandler(HandlerConfig{
		Store:      st,
		AppBaseURL: "https://viewthen.com",
		Policy:     testPlanPolicy(),
		Now:        func() time.Time { return fixedNow },
	})
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	req := httptest.NewRequest(http.MethodGet, "/rss/customtok.xml", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /rss/customtok.xml = %d, want 200", rec.Code)
	}
	wantStart := time.Date(2013, time.June, 11, 0, 0, 0, 0, time.UTC)
	wantEnd := time.Date(2013, time.June, 17, 23, 59, 59, 999999999, time.UTC)
	if !st.lastQuery.StartUTC.Equal(wantStart) || !st.lastQuery.EndUTC.Equal(wantEnd) {
		t.Fatalf("custom RSS window = (%v, %v), want (%v, %v)", st.lastQuery.StartUTC, st.lastQuery.EndUTC, wantStart, wantEnd)
	}
}
