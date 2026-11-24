package indexer

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/chitudorin/viewthen/internal/youtube"
)

func TestCuratedSeedsList(t *testing.T) {
	seeds := CuratedSeeds()
	if len(seeds) < 20 {
		t.Fatalf("len(CuratedSeeds) = %d, want >= 20", len(seeds))
	}
	seen := make(map[string]bool, len(seeds))
	for _, s := range seeds {
		if !strings.HasPrefix(s.ID, "UC") || len(s.ID) != 24 {
			t.Errorf("unexpected seed channel ID format %q (%s)", s.ID, s.Label)
		}
		if seen[s.ID] {
			t.Errorf("duplicate seed channel ID %q", s.ID)
		}
		seen[s.ID] = true
	}
}

func TestPrewarmDryRunMakesZeroNetworkOrDBCalls(t *testing.T) {
	p := NewPrewarmer(PrewarmConfig{
		// Nil store and nil YouTube client ensure any call would panic/fail.
	})
	res, err := p.Run(context.Background(), PrewarmOptions{Limit: 5, DryRun: true})
	if err != nil {
		t.Fatalf("DryRun failed: %v", err)
	}
	if !res.DryRun || len(res.SelectedSeeds) != 5 || res.SeededCount != 0 || res.EnqueuedCount != 0 {
		t.Fatalf("unexpected DryRun result: %+v", res)
	}
	if _, err := p.Run(context.Background(), PrewarmOptions{Limit: -1}); err == nil {
		t.Fatal("expected error for negative limit")
	}
}

func TestPrewarmSeedsDatabaseAndQuotaGuard(t *testing.T) {
	st := openTestIndexerStore(t)
	ctx := context.Background()

	var requestedIDs []string
	var calledPaths []string
	httpClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calledPaths = append(calledPaths, r.URL.Path)
			if strings.Contains(r.URL.Path, "search") {
				t.Fatalf("forbidden /search call: %s", r.URL.Path)
			}
			ids := strings.Split(r.URL.Query().Get("id"), ",")
			requestedIDs = append(requestedIDs, ids...)
			items := make([]map[string]any, 0, len(ids))
			for _, id := range ids {
				items = append(items, map[string]any{
					"id": id,
					"snippet": map[string]any{
						"title":       "Seed " + id,
						"publishedAt": "2011-04-01T00:00:00Z",
					},
					"contentDetails": map[string]any{"relatedPlaylists": map[string]string{"uploads": "UU_" + id}},
					"statistics":     map[string]any{"videoCount": "150", "subscriberCount": "100000"},
				})
			}
			return mockJSONResponse(http.StatusOK, map[string]any{"items": items})
		}),
	}

	// Verify quota guard blocks prewarm when budget is insufficient.
	yt := youtube.NewClient(youtube.Config{
		BaseURL:    "https://mock.youtube.test/youtube/v3",
		APIKey:     "yt-key",
		HTTPClient: httpClient,
	})
	p := NewPrewarmer(PrewarmConfig{
		Store:           st,
		YouTube:         yt,
		DailyQuotaLimit: 1,
	})

	res, err := p.Run(ctx, PrewarmOptions{Limit: 4})
	if err != nil {
		t.Fatalf("Prewarm Run failed: %v", err)
	}
	if res.SeededCount != 4 || res.EnqueuedCount != 4 || len(requestedIDs) != 4 {
		t.Fatalf("unexpected PrewarmResult: %+v (requested=%v)", res, requestedIDs)
	}
	if len(calledPaths) != 1 || calledPaths[0] != "/youtube/v3/channels" {
		t.Fatalf("calledPaths = %v, want [/youtube/v3/channels]", calledPaths)
	}

	for _, id := range requestedIDs {
		ch, err := st.GetChannel(ctx, id)
		if err != nil || !ch.IsCuratedSeed || ch.IndexStatus != "pending" {
			t.Fatalf("channel %s = (%+v, %v)", id, ch, err)
		}
	}

	var jobCount int
	if err := st.Pool().QueryRow(ctx, `SELECT COUNT(*) FROM index_jobs WHERE status = 'queued' AND priority = 2`).Scan(&jobCount); err != nil || jobCount != 4 {
		t.Fatalf("queued priority=2 jobs = (%d, %v), want 4", jobCount, err)
	}

	// Second call with DailyQuotaLimit=1 hits ErrQuotaExhausted before making any YouTube API call.
	_, err = p.Run(ctx, PrewarmOptions{Limit: 2})
	if !errors.Is(err, ErrQuotaExhausted) {
		t.Fatalf("expected ErrQuotaExhausted on second prewarm, got %v", err)
	}
}
