package indexer

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/chitudorin/viewthen/internal/store"
	"github.com/chitudorin/viewthen/internal/youtube"
)

func TestRefreshStaleMetadataPurgeAndDeletedVideoCleanup(t *testing.T) {
	st := openTestIndexerStore(t)
	ctx := context.Background()

	now := time.Now().UTC()
	day35Ago := now.Add(-35 * 24 * time.Hour)
	day27Ago := now.Add(-27 * 24 * time.Hour)
	day2Ago := now.Add(-2 * 24 * time.Hour)

	// 1. Unsubscribed non-seed channel older than 30 days -> purged.
	if _, err := st.UpsertChannel(ctx, store.Channel{
		ID:                  "UC_PURGE",
		Title:               "Purge Me",
		IndexStatus:         "ready",
		MetadataRefreshedAt: &day35Ago,
	}); err != nil {
		t.Fatalf("upsert UC_PURGE: %v", err)
	}

	// 2. Subscribed channel older than 30 days -> retained & refreshed.
	if _, err := st.UpsertChannel(ctx, store.Channel{
		ID:                  "UC_SUB",
		Title:               "Old Subscribed",
		IndexStatus:         "ready",
		MetadataRefreshedAt: &day35Ago,
	}); err != nil {
		t.Fatalf("upsert UC_SUB: %v", err)
	}

	// 3. Unsubscribed curated seed older than 30 days -> retained & refreshed.
	if _, err := st.UpsertChannel(ctx, store.Channel{
		ID:                  "UC_SEED",
		Title:               "Old Seed",
		IsCuratedSeed:       true,
		IndexStatus:         "ready",
		MetadataRefreshedAt: &day35Ago,
	}); err != nil {
		t.Fatalf("upsert UC_SEED: %v", err)
	}

	// 4. Unsubscribed channel 27 days old -> between 25d refresh and 30d purge -> retained & refreshed.
	if _, err := st.UpsertChannel(ctx, store.Channel{
		ID:                  "UC_RECENT_STALE",
		Title:               "27d Unsub",
		IndexStatus:         "ready",
		MetadataRefreshedAt: &day27Ago,
	}); err != nil {
		t.Fatalf("upsert UC_RECENT_STALE: %v", err)
	}

	// 5. Fresh channel 2 days old -> untouched.
	if _, err := st.UpsertChannel(ctx, store.Channel{
		ID:                  "UC_FRESH",
		Title:               "Fresh",
		IndexStatus:         "ready",
		MetadataRefreshedAt: &day2Ago,
	}); err != nil {
		t.Fatalf("upsert UC_FRESH: %v", err)
	}

	u, err := st.UpsertGoogleUser(ctx, store.UpsertGoogleUserParams{Email: "refresher@example.com"})
	if err != nil {
		t.Fatalf("upsert user: %v", err)
	}
	if err := st.SubscribeWithCap(ctx, u.ID, "UC_SUB", 10); err != nil {
		t.Fatalf("subscribe UC_SUB: %v", err)
	}

	// Seed videos: live stale video, deleted/private stale video, and fresh video.
	err = st.UpsertVideos(ctx, []store.Video{
		{
			ID:                  "vid_live",
			ChannelID:           "UC_SUB",
			Title:               "Old Live Title",
			PublishedAt:         time.Date(2013, 3, 1, 10, 0, 0, 0, time.UTC),
			ViewCount:           100,
			IsTrendingPick:      true,
			MetadataRefreshedAt: day27Ago,
		},
		{
			ID:                  "vid_deleted",
			ChannelID:           "UC_SUB",
			Title:               "Deleted Upstream",
			PublishedAt:         time.Date(2013, 3, 2, 10, 0, 0, 0, time.UTC),
			MetadataRefreshedAt: day27Ago,
		},
		{
			ID:                  "vid_fresh",
			ChannelID:           "UC_SUB",
			Title:               "Fresh Video",
			PublishedAt:         time.Date(2013, 3, 3, 10, 0, 0, 0, time.UTC),
			MetadataRefreshedAt: day2Ago,
		},
	})
	if err != nil {
		t.Fatalf("UpsertVideos: %v", err)
	}

	var requestedChannels []string
	var requestedVideos []string
	httpClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.Contains(r.URL.Path, "search") {
				t.Fatalf("forbidden /search call: %s", r.URL.Path)
			}
			switch r.URL.Path {
			case "/youtube/v3/channels":
				ids := strings.Split(r.URL.Query().Get("id"), ",")
				requestedChannels = append(requestedChannels, ids...)
				items := make([]map[string]any, 0, len(ids))
				for _, id := range ids {
					items = append(items, map[string]any{
						"id": id,
						"snippet": map[string]any{
							"title":       "Refreshed " + id,
							"publishedAt": "2011-01-01T00:00:00Z",
						},
						"contentDetails": map[string]any{"relatedPlaylists": map[string]string{"uploads": "UU_" + id}},
						"statistics":     map[string]any{"videoCount": "200", "subscriberCount": "12345"},
					})
				}
				return mockJSONResponse(http.StatusOK, map[string]any{"items": items})
			case "/youtube/v3/videos":
				ids := strings.Split(r.URL.Query().Get("id"), ",")
				requestedVideos = append(requestedVideos, ids...)
				// Return ONLY vid_live; omit vid_deleted to simulate deleted/private upstream.
				return mockJSONResponse(http.StatusOK, map[string]any{
					"items": []map[string]any{{
						"id": "vid_live",
						"snippet": map[string]any{
							"channelId":   "UC_SUB",
							"title":       "Updated Live Title",
							"publishedAt": "2013-03-01T10:00:00Z",
						},
						"contentDetails": map[string]any{
							"duration":   "PT5M10S",
							"definition": "hd",
							"caption":    "true",
						},
						"statistics": map[string]any{"viewCount": "9999"},
					}},
				})
			default:
				t.Fatalf("unexpected path %s", r.URL.Path)
			}
			return nil, nil
		}),
	}

	yt := youtube.NewClient(youtube.Config{BaseURL: "https://mock.youtube.test/youtube/v3", APIKey: "yt-key", HTTPClient: httpClient})
	refresher := NewRefresher(RefreshConfig{
		Store:           st,
		YouTube:         yt,
		DailyQuotaLimit: 100,
	})

	stats, err := refresher.RefreshStaleMetadata(ctx, 25*24*time.Hour, 30*24*time.Hour)
	if err != nil {
		t.Fatalf("RefreshStaleMetadata failed: %v", err)
	}
	if stats.PurgedChannels != 1 || stats.RefreshedChannels != 3 || stats.RefreshedVideos != 1 || stats.DeletedVideos != 1 {
		t.Fatalf("unexpected RefreshStats: %+v", stats)
	}

	if _, err := st.GetChannel(ctx, "UC_PURGE"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected UC_PURGE to be purged, got err=%v", err)
	}
	chSeed, err := st.GetChannel(ctx, "UC_SEED")
	if err != nil || !chSeed.IsCuratedSeed || chSeed.Title != "Refreshed UC_SEED" {
		t.Fatalf("UC_SEED after refresh = (%+v, %v)", chSeed, err)
	}
	chSub, err := st.GetChannel(ctx, "UC_SUB")
	if err != nil || chSub.Title != "Refreshed UC_SUB" || chSub.SubscriberCount != 12345 {
		t.Fatalf("UC_SUB after refresh = (%+v, %v)", chSub, err)
	}

	// Verify vid_deleted removed and vid_live updated preserving IsTrendingPick.
	var liveTitle string
	var liveViews int64
	var trending bool
	err = st.Pool().QueryRow(ctx, `SELECT title, view_count, is_trending_pick FROM videos WHERE id = 'vid_live'`).Scan(&liveTitle, &liveViews, &trending)
	if err != nil || liveTitle != "Updated Live Title" || liveViews != 9999 || !trending {
		t.Fatalf("vid_live after refresh = (title=%q views=%d trending=%v err=%v)", liveTitle, liveViews, trending, err)
	}
	var deletedCount int
	if err := st.Pool().QueryRow(ctx, `SELECT COUNT(*) FROM videos WHERE id = 'vid_deleted'`).Scan(&deletedCount); err != nil || deletedCount != 0 {
		t.Fatalf("vid_deleted count = (%d, %v), want 0", deletedCount, err)
	}
	if len(requestedChannels) != 3 || len(requestedVideos) != 2 {
		t.Fatalf("requestedChannels=%v requestedVideos=%v", requestedChannels, requestedVideos)
	}
}

func TestComputeChannelSimilaritiesOchiaiThreshold(t *testing.T) {
	st := openTestIndexerStore(t)
	ctx := context.Background()

	for _, id := range []string{"UC_A", "UC_B", "UC_C"} {
		if _, err := st.UpsertChannel(ctx, store.Channel{ID: id, Title: id, IndexStatus: "ready"}); err != nil {
			t.Fatalf("upsert %s: %v", id, err)
		}
	}

	users := make([]store.User, 6)
	for i := 0; i < 6; i++ {
		u, err := st.UpsertGoogleUser(ctx, store.UpsertGoogleUserParams{
			Email: fmt.Sprintf("simuser%d@example.com", i),
		})
		if err != nil {
			t.Fatalf("upsert user %d: %v", i, err)
		}
		users[i] = u
	}

	// Users 0..4 subscribe to UC_A and UC_B (5 shared users).
	// User 5 subscribes only to UC_B (deg(UC_A)=5, deg(UC_B)=6).
	// Users 0..3 subscribe to UC_C (4 shared users with UC_A and UC_B — below threshold 5).
	for i := 0; i < 5; i++ {
		if err := st.SubscribeWithCap(ctx, users[i].ID, "UC_A", 10); err != nil {
			t.Fatalf("sub A: %v", err)
		}
		if err := st.SubscribeWithCap(ctx, users[i].ID, "UC_B", 10); err != nil {
			t.Fatalf("sub B: %v", err)
		}
	}
	if err := st.SubscribeWithCap(ctx, users[5].ID, "UC_B", 10); err != nil {
		t.Fatalf("sub B u5: %v", err)
	}
	for i := 0; i < 4; i++ {
		if err := st.SubscribeWithCap(ctx, users[i].ID, "UC_C", 10); err != nil {
			t.Fatalf("sub C: %v", err)
		}
	}

	refresher := NewRefresher(RefreshConfig{Store: st})
	count, err := refresher.ComputeSimilarities(ctx, 5)
	if err != nil {
		t.Fatalf("ComputeSimilarities failed: %v", err)
	}
	if count != 1 {
		t.Fatalf("similarities count = %d, want 1", count)
	}

	var chA, chB string
	var shared int
	var score float64
	err = st.Pool().QueryRow(ctx, `
		SELECT channel_a, channel_b, shared_users, ochiai_score
		FROM channel_similarities
	`).Scan(&chA, &chB, &shared, &score)
	if err != nil {
		t.Fatalf("query channel_similarities: %v", err)
	}
	wantScore := 5.0 / math.Sqrt(5.0*6.0)
	if chA != "UC_A" || chB != "UC_B" || shared != 5 || math.Abs(score-wantScore) > 1e-9 {
		t.Fatalf("got (%s, %s, %d, %.9f), want (UC_A, UC_B, 5, %.9f)", chA, chB, shared, score, wantScore)
	}

	// Dropping shared count below 5 removes the similarity pair on recompute.
	if err := st.Unsubscribe(ctx, users[0].ID, "UC_A"); err != nil {
		t.Fatalf("unsubscribe: %v", err)
	}
	count, err = refresher.ComputeSimilarities(ctx, 5)
	if err != nil || count != 0 {
		t.Fatalf("ComputeSimilarities after unsub = (%d, %v), want (0, nil)", count, err)
	}
}
