package discovery

import (
	"context"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/chitudorin/viewthen/internal/db"
	"github.com/chitudorin/viewthen/internal/store"
	"github.com/chitudorin/viewthen/internal/timeproj"
)

const defaultTestDatabaseURL = "postgres://viewthen:viewthen@127.0.0.1:5432/viewthen_test?sslmode=disable"

func openTestStore(t *testing.T) *store.Store {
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
		t.Fatalf("refusing to run destructive discovery tests against main database %q", dsn)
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

func TestClampCooldownDays(t *testing.T) {
	cases := []struct {
		in   int
		want int
	}{
		{0, 21},
		{7, 14},
		{14, 14},
		{21, 21},
		{30, 30},
		{45, 30},
	}
	for _, tc := range cases {
		if got := ClampCooldownDays(tc.in); got != tc.want {
			t.Errorf("ClampCooldownDays(%d) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

func TestRecommend_GuardrailsRankingFallbackAndCooldown(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	user, err := st.UpsertGoogleUser(ctx, store.UpsertGoogleUserParams{
		Email:       "disc@example.com",
		DisplayName: "Discovery User",
	})
	if err != nil {
		t.Fatalf("UpsertGoogleUser: %v", err)
	}

	// Subscribed anchor channel: US / en / [Science, Technology]
	subCh := "UC0000000000000000000001"
	if _, err := st.UpsertChannel(ctx, store.Channel{
		ID:              subCh,
		Title:           "Anchor Sub",
		Country:         "US",
		DefaultLanguage: "en",
		TopicCategories: []string{"Science", "Technology"},
		IndexStatus:     "ready",
	}); err != nil {
		t.Fatalf("upsert sub channel: %v", err)
	}
	if err := st.SubscribeWithCap(ctx, user.ID, subCh, 20); err != nil {
		t.Fatalf("SubscribeWithCap: %v", err)
	}

	// Candidate channels:
	// A: Ochiai score 0.8 (shared_users=6 >= 5) -> highest rank
	// B: Topic overlap (Science + Technology) + US + en -> second rank
	// C: Country US only -> third rank
	// D: Unrelated FR / fr / Gaming, high view count -> fourth (excluded when A/B/C present)
	// E: Similarity with shared_users=4 (< 5) -> similarity ignored
	// Subscribed channel also has a video on the exact date -> must be excluded.
	candA := "UC0000000000000000000010"
	candB := "UC0000000000000000000011"
	candC := "UC0000000000000000000012"
	candD := "UC0000000000000000000013"
	candE := "UC0000000000000000000014"

	seedChannels := []store.Channel{
		{ID: candA, Title: "Cand A Ochiai", Country: "GB", DefaultLanguage: "en", TopicCategories: []string{"History"}, IndexStatus: "ready"},
		{ID: candB, Title: "Cand B Topics", Country: "US", DefaultLanguage: "en", TopicCategories: []string{"Science", "Technology"}, IndexStatus: "ready"},
		{ID: candC, Title: "Cand C Country", Country: "US", DefaultLanguage: "es", TopicCategories: []string{"Music"}, IndexStatus: "ready"},
		{ID: candD, Title: "Cand D Unrelated", Country: "FR", DefaultLanguage: "fr", TopicCategories: []string{"Gaming"}, IndexStatus: "ready"},
		{ID: candE, Title: "Cand E LowShared", Country: "DE", DefaultLanguage: "de", TopicCategories: []string{"Sports"}, IndexStatus: "ready"},
	}
	for _, ch := range seedChannels {
		if _, err := st.UpsertChannel(ctx, ch); err != nil {
			t.Fatalf("upsert %s: %v", ch.ID, err)
		}
	}

	// Insert similarity rows: candA has shared_users=6, candE has shared_users=4 (must be ignored).
	if _, err := st.Pool().Exec(ctx, `
		INSERT INTO channel_similarities (channel_a, channel_b, shared_users, ochiai_score)
		VALUES
			($1, $2, 6, 0.8),
			($1, $3, 4, 0.99)
	`, subCh, candA, candE); err != nil {
		t.Fatalf("insert channel_similarities: %v", err)
	}

	targetDay := time.Date(2013, 11, 24, 15, 0, 0, 0, time.UTC)
	if err := st.UpsertVideos(ctx, []store.Video{
		{ID: "v_sub", ChannelID: subCh, Title: "Sub Video", PublishedAt: targetDay, ViewCount: 9999999},
		{ID: "v_a1", ChannelID: candA, Title: "A Lower Views", PublishedAt: targetDay, ViewCount: 100},
		{ID: "v_a2", ChannelID: candA, Title: "A Best Views", PublishedAt: targetDay.Add(time.Hour), ViewCount: 500},
		{ID: "v_b", ChannelID: candB, Title: "B Science", PublishedAt: targetDay, ViewCount: 300},
		{ID: "v_c", ChannelID: candC, Title: "C US", PublishedAt: targetDay, ViewCount: 200},
		{ID: "v_d", ChannelID: candD, Title: "D Viral Unrelated", PublishedAt: targetDay, ViewCount: 5000000},
		{ID: "v_e", ChannelID: candE, Title: "E Low Shared", PublishedAt: targetDay, ViewCount: 1000},
		// Wrong year must never match
		{ID: "v_wrong_year", ChannelID: candD, Title: "D 2014", PublishedAt: time.Date(2014, 11, 24, 12, 0, 0, 0, time.UTC), ViewCount: 9000000},
	}); err != nil {
		t.Fatalf("UpsertVideos: %v", err)
	}

	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	svc, err := NewService(Config{
		Pool:         st.Pool(),
		CooldownDays: 21,
		Now:          func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	proj := timeproj.ProjectDate(now, time.UTC, 2013)
	recs, err := svc.Recommend(ctx, user.ID, proj)
	if err != nil {
		t.Fatalf("Recommend 1: %v", err)
	}
	if len(recs) != 3 {
		t.Fatalf("len(recs) = %d, want 3", len(recs))
	}

	// Verify ranking: candA (Ochiai + lang), candB (2 topics + country + lang), candC (country)
	if recs[0].ChannelID != candA || recs[0].VideoID != "v_a2" {
		t.Fatalf("recs[0] = (%s, %s), want (%s, v_a2) [max 1 video per channel, highest view]", recs[0].ChannelID, recs[0].VideoID, candA)
	}
	if recs[1].ChannelID != candB {
		t.Fatalf("recs[1].ChannelID = %s, want %s", recs[1].ChannelID, candB)
	}
	if recs[2].ChannelID != candC {
		t.Fatalf("recs[2].ChannelID = %s, want %s", recs[2].ChannelID, candC)
	}
	for _, r := range recs {
		if r.ChannelID == subCh {
			t.Fatalf("subscribed channel %s appeared in recommendations", subCh)
		}
		if r.FallbackDay {
			t.Fatalf("unexpected fallback day when 3 exact-day candidates exist: %+v", r)
		}
	}

	// Verify impressions were persisted in discovery_impressions.
	var impCount int
	if err := st.Pool().QueryRow(ctx, `SELECT COUNT(*) FROM discovery_impressions WHERE user_id = $1`, user.ID).Scan(&impCount); err != nil {
		t.Fatalf("count impressions: %v", err)
	}
	if impCount != 3 {
		t.Fatalf("discovery_impressions count = %d, want 3", impCount)
	}

	// Day +10 (within 21-day cooldown): candA, candB, candC must be excluded.
	// Remaining exact-day candidates are candE and candD (only 2 < 3), so ±1 day fallback triggers!
	fallbackDayVideo := time.Date(2013, 11, 25, 10, 0, 0, 0, time.UTC)
	candF := "UC0000000000000000000015"
	if _, err := st.UpsertChannel(ctx, store.Channel{
		ID: candF, Title: "Cand F NextDay", Country: "US", DefaultLanguage: "en", IndexStatus: "ready",
	}); err != nil {
		t.Fatalf("upsert candF: %v", err)
	}
	if err := st.UpsertVideos(ctx, []store.Video{
		{ID: "v_f_next", ChannelID: candF, Title: "F Nov 25", PublishedAt: fallbackDayVideo, ViewCount: 400},
	}); err != nil {
		t.Fatalf("upsert v_f_next: %v", err)
	}

	now = now.AddDate(0, 0, 10)
	recs2, err := svc.Recommend(ctx, user.ID, proj)
	if err != nil {
		t.Fatalf("Recommend 2: %v", err)
	}
	if len(recs2) != 3 {
		t.Fatalf("len(recs2) = %d, want 3", len(recs2))
	}
	// Exact-day candidates candD and candE (both score 0 because candE has shared_users < 5,
	// so candD wins tie-break on view_count), followed by ±1 day fallback candF.
	if recs2[0].ChannelID != candD {
		t.Fatalf("recs2[0].ChannelID = %s, want %s", recs2[0].ChannelID, candD)
	}
	if recs2[1].ChannelID != candE || recs2[1].OchiaiScore != 0 {
		t.Fatalf("recs2[1] = (%s, ochiai=%v), want (%s, 0 [shared_users<5 ignored])", recs2[1].ChannelID, recs2[1].OchiaiScore, candE)
	}
	if recs2[2].ChannelID != candF || !recs2[2].FallbackDay {
		t.Fatalf("recs2[2] = (%s, fallback=%v), want (%s, true)", recs2[2].ChannelID, recs2[2].FallbackDay, candF)
	}

	// Day +21 from initial run (cooldown expired for A, B, C): they become eligible again!
	now = now.AddDate(0, 0, 11) // +21 days from t0
	recs3, err := svc.Recommend(ctx, user.ID, proj)
	if err != nil {
		t.Fatalf("Recommend 3: %v", err)
	}
	if len(recs3) != 3 || recs3[0].ChannelID != candA || recs3[1].ChannelID != candB || recs3[2].ChannelID != candC {
		t.Fatalf("after 21-day cooldown expired, got [%s, %s, %s], want [%s, %s, %s]",
			recs3[0].ChannelID, recs3[1].ChannelID, recs3[2].ChannelID, candA, candB, candC)
	}
}

func TestRecommend_SameYearBoundaryForFallback(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	user, err := st.UpsertGoogleUser(ctx, store.UpsertGoogleUserParams{
		Email: "boundary@example.com",
	})
	if err != nil {
		t.Fatalf("UpsertGoogleUser: %v", err)
	}

	chPrevYear := "UC0000000000000000000021"
	chSameYear := "UC0000000000000000000022"
	for _, id := range []string{chPrevYear, chSameYear} {
		if _, err := st.UpsertChannel(ctx, store.Channel{ID: id, Title: id, IndexStatus: "ready"}); err != nil {
			t.Fatalf("UpsertChannel: %v", err)
		}
	}

	// Projected Jan 1, 2013: Dec 31, 2012 must NOT match, Jan 2, 2013 MUST match.
	if err := st.UpsertVideos(ctx, []store.Video{
		{ID: "v_dec31_2012", ChannelID: chPrevYear, Title: "Dec 31 2012", PublishedAt: time.Date(2012, 12, 31, 12, 0, 0, 0, time.UTC)},
		{ID: "v_jan02_2013", ChannelID: chSameYear, Title: "Jan 2 2013", PublishedAt: time.Date(2013, 1, 2, 12, 0, 0, 0, time.UTC)},
	}); err != nil {
		t.Fatalf("UpsertVideos: %v", err)
	}

	jan1Now := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	svc, err := NewService(Config{Pool: st.Pool(), Now: func() time.Time { return jan1Now }})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	proj := timeproj.ProjectDate(jan1Now, time.UTC, 2013)
	recs, err := svc.Recommend(ctx, user.ID, proj)
	if err != nil {
		t.Fatalf("Recommend: %v", err)
	}
	if len(recs) != 1 || recs[0].ChannelID != chSameYear {
		t.Fatalf("got %+v, want only same-year fallback %s", recs, chSameYear)
	}
}

func TestPreview_ReadOnlyDoesNotRecordImpressions(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	user, err := st.UpsertGoogleUser(ctx, store.UpsertGoogleUserParams{
		Email: "preview-disc@example.com",
	})
	if err != nil {
		t.Fatalf("UpsertGoogleUser: %v", err)
	}

	cand1 := "UC0000000000000000000031"
	cand2 := "UC0000000000000000000032"
	for _, id := range []string{cand1, cand2} {
		if _, err := st.UpsertChannel(ctx, store.Channel{ID: id, Title: id, IndexStatus: "ready"}); err != nil {
			t.Fatalf("UpsertChannel: %v", err)
		}
	}

	targetDay := time.Date(2013, 11, 24, 15, 0, 0, 0, time.UTC)
	if err := st.UpsertVideos(ctx, []store.Video{
		{ID: "v_prev_1", ChannelID: cand1, Title: "Preview One", PublishedAt: targetDay, ViewCount: 200},
		{ID: "v_prev_2", ChannelID: cand2, Title: "Preview Two", PublishedAt: targetDay, ViewCount: 100},
	}); err != nil {
		t.Fatalf("UpsertVideos: %v", err)
	}

	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	svc, err := NewService(Config{Pool: st.Pool(), Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	proj := timeproj.ProjectDate(now, time.UTC, 2013)
	recs, err := svc.Preview(ctx, user.ID, proj)
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	if len(recs) != 2 || recs[0].ChannelID != cand1 || recs[1].ChannelID != cand2 {
		t.Fatalf("Preview got %+v, want [%s, %s]", recs, cand1, cand2)
	}

	var impCount int
	if err := st.Pool().QueryRow(ctx, `SELECT COUNT(*) FROM discovery_impressions WHERE user_id = $1`, user.ID).Scan(&impCount); err != nil {
		t.Fatalf("count impressions: %v", err)
	}
	if impCount != 0 {
		t.Fatalf("discovery_impressions count = %d after Preview, want 0", impCount)
	}

	// Repeated Preview returns the exact same candidates since no cooldown impressions were recorded.
	recs2, err := svc.Preview(ctx, user.ID, proj)
	if err != nil {
		t.Fatalf("Preview 2: %v", err)
	}
	if len(recs2) != 2 || recs2[0].ChannelID != cand1 || recs2[1].ChannelID != cand2 {
		t.Fatalf("Preview 2 got %+v, want same [%s, %s]", recs2, cand1, cand2)
	}
}
