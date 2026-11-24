package rss

import (
	"context"
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/chitudorin/viewthen/internal/store"
)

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
				Plan:         "free",
				SelectedYear: 2013,
				Timezone:     "America/New_York",
				RSSToken:     "deadbeef1234",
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
		SelfHosted: false,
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

	// Verify Free 20-channel cap and FeedQuery propagation.
	if st.lastQuery.UserID != 42 || st.lastQuery.ChannelCap != 20 || st.lastQuery.Filter != "all" || st.lastQuery.Limit != 100 {
		t.Fatalf("FeedQuery = %+v, want UserID=42 ChannelCap=20 Filter=all Limit=100", st.lastQuery)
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
		SelfHosted: false,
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
		SelfHosted: true,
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

	// SelfHosted=true passes ChannelCap=0 and invalid SelectedYear falls back to DefaultYear (2013).
	okReq := httptest.NewRequest(http.MethodGet, "/rss/validtoken99.xml", nil)
	okRec := httptest.NewRecorder()
	mux.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("GET /rss/validtoken99.xml = %d, want 200", okRec.Code)
	}
	if st.lastQuery.ChannelCap != 0 {
		t.Fatalf("SelfHosted=true ChannelCap = %d, want 0", st.lastQuery.ChannelCap)
	}
	if !strings.Contains(okRec.Body.String(), "ViewThen — 2013 Subscriptions") {
		t.Fatalf("expected DefaultYear 2013 in feed title")
	}
}
