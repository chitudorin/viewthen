package indexer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chitudorin/viewthen/internal/db"
	"github.com/chitudorin/viewthen/internal/store"
	"github.com/chitudorin/viewthen/internal/youtube"
)

const defaultTestDatabaseURL = "postgres://viewthen:viewthen@127.0.0.1:5432/viewthen_test?sslmode=disable"

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func mockJSONResponse(status int, payload any) (*http.Response, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(data)),
	}, nil
}

func openTestIndexerStore(t *testing.T) *store.Store {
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
		t.Fatalf("refusing to run destructive indexer tests against main database %q", dsn)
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

func TestPacificQuotaDateAndMidnight(t *testing.T) {
	// 2026-01-15 07:30 UTC == 2026-01-14 23:30 PST (-08:00)
	winterUTC := time.Date(2026, 1, 15, 7, 30, 0, 0, time.UTC)
	gotWinterDate := PacificQuotaDate(winterUTC)
	wantWinterDate := time.Date(2026, 1, 14, 0, 0, 0, 0, time.UTC)
	if !gotWinterDate.Equal(wantWinterDate) {
		t.Fatalf("PacificQuotaDate(winter) = %v, want %v", gotWinterDate, wantWinterDate)
	}
	gotWinterReset := NextPacificMidnight(winterUTC)
	wantWinterReset := time.Date(2026, 1, 15, 8, 0, 0, 0, time.UTC)
	if !gotWinterReset.Equal(wantWinterReset) {
		t.Fatalf("NextPacificMidnight(winter) = %v, want %v", gotWinterReset, wantWinterReset)
	}

	// 2026-07-15 06:30 UTC == 2026-07-14 23:30 PDT (-07:00)
	summerUTC := time.Date(2026, 7, 15, 6, 30, 0, 0, time.UTC)
	gotSummerDate := PacificQuotaDate(summerUTC)
	wantSummerDate := time.Date(2026, 7, 14, 0, 0, 0, 0, time.UTC)
	if !gotSummerDate.Equal(wantSummerDate) {
		t.Fatalf("PacificQuotaDate(summer) = %v, want %v", gotSummerDate, wantSummerDate)
	}
	gotSummerReset := NextPacificMidnight(summerUTC)
	wantSummerReset := time.Date(2026, 7, 15, 7, 0, 0, 0, time.UTC)
	if !gotSummerReset.Equal(wantSummerReset) {
		t.Fatalf("NextPacificMidnight(summer) = %v, want %v", gotSummerReset, wantSummerReset)
	}
}

func TestWorkerBackfillPostEraMegaAndMissingSkips(t *testing.T) {
	st := openTestIndexerStore(t)
	ctx := context.Background()

	var mu sync.Mutex
	var playlistCalls int
	var searchCalls int

	httpClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			mu.Lock()
			defer mu.Unlock()

			if strings.Contains(r.URL.Path, "search") {
				searchCalls++
				t.Fatalf("forbidden /search call: %s", r.URL.Path)
			}
			switch r.URL.Path {
			case "/youtube/v3/channels":
				id := r.URL.Query().Get("id")
				switch id {
				case "UC_POST_ERA":
					return mockJSONResponse(http.StatusOK, map[string]any{
						"items": []map[string]any{{
							"id": "UC_POST_ERA",
							"snippet": map[string]any{
								"title":       "Post Era Channel",
								"publishedAt": "2018-03-01T00:00:00Z",
							},
							"contentDetails": map[string]any{"relatedPlaylists": map[string]string{"uploads": "UU_POST_ERA"}},
							"statistics":     map[string]any{"videoCount": "50", "subscriberCount": "1000"},
						}},
					})
				case "UC_MEGA":
					return mockJSONResponse(http.StatusOK, map[string]any{
						"items": []map[string]any{{
							"id": "UC_MEGA",
							"snippet": map[string]any{
								"title":       "Mega Uploader",
								"publishedAt": "2010-01-01T00:00:00Z",
							},
							"contentDetails": map[string]any{"relatedPlaylists": map[string]string{"uploads": "UU_MEGA"}},
							"statistics":     map[string]any{"videoCount": "25000", "subscriberCount": "500000"},
						}},
					})
				case "UC_MISSING":
					return mockJSONResponse(http.StatusOK, map[string]any{"items": []any{}})
				default:
					t.Fatalf("unexpected channel id %q", id)
				}
			case "/youtube/v3/playlistItems":
				playlistCalls++
				t.Fatalf("playlistItems must not be called for skipped/missing channels")
			default:
				t.Fatalf("unexpected path %s", r.URL.Path)
			}
			return nil, nil
		}),
	}

	yt := youtube.NewClient(youtube.Config{
		BaseURL:    "https://mock.youtube.test/youtube/v3",
		APIKey:     "yt-key",
		HTTPClient: httpClient,
	})
	w := NewWorker(WorkerConfig{
		Store:            st,
		YouTube:          yt,
		MaxBackfillPages: 10,
		MaxChannelVideos: 10000,
		DailyQuotaLimit:  1000,
	})

	for _, id := range []string{"UC_POST_ERA", "UC_MEGA", "UC_MISSING"} {
		if _, err := st.UpsertChannel(ctx, store.Channel{ID: id, Title: id}); err != nil {
			t.Fatalf("upsert %s: %v", id, err)
		}
		if _, err := st.EnqueueIndexJob(ctx, id, "backfill", 1, 2013); err != nil {
			t.Fatalf("enqueue %s: %v", id, err)
		}
	}

	processed, err := w.RunOnce(ctx)
	if err != nil || processed != 3 {
		t.Fatalf("RunOnce = (%d, %v), want (3, nil)", processed, err)
	}
	if playlistCalls != 0 || searchCalls != 0 {
		t.Fatalf("playlistCalls=%d searchCalls=%d, want 0/0", playlistCalls, searchCalls)
	}

	chPost, err := st.GetChannel(ctx, "UC_POST_ERA")
	if err != nil || chPost.IndexStatus != "skipped_post_era" || chPost.MetadataRefreshedAt == nil {
		t.Fatalf("UC_POST_ERA = (%+v, %v)", chPost, err)
	}
	chMega, err := st.GetChannel(ctx, "UC_MEGA")
	if err != nil || chMega.IndexStatus != "skipped_mega" {
		t.Fatalf("UC_MEGA = (%+v, %v)", chMega, err)
	}
	chMissing, err := st.GetChannel(ctx, "UC_MISSING")
	if err != nil || chMissing.IndexStatus != "error" {
		t.Fatalf("UC_MISSING = (%+v, %v)", chMissing, err)
	}
}

func TestWorkerResumableMultiPageQuotaAndPriority(t *testing.T) {
	st := openTestIndexerStore(t)
	ctx := context.Background()

	var mu sync.Mutex
	var claimOrder []string
	var searchCalls int

	httpClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			mu.Lock()
			defer mu.Unlock()

			if strings.Contains(r.URL.Path, "search") {
				searchCalls++
				t.Fatalf("forbidden /search call: %s", r.URL.Path)
			}
			switch r.URL.Path {
			case "/youtube/v3/channels":
				id := r.URL.Query().Get("id")
				claimOrder = append(claimOrder, id)
				return mockJSONResponse(http.StatusOK, map[string]any{
					"items": []map[string]any{{
						"id": id,
						"snippet": map[string]any{
							"title":       "Channel " + id,
							"publishedAt": "2010-02-01T00:00:00Z",
						},
						"contentDetails": map[string]any{"relatedPlaylists": map[string]string{"uploads": "UU_" + id}},
						"statistics":     map[string]any{"videoCount": "120", "subscriberCount": "9000"},
					}},
				})
			case "/youtube/v3/playlistItems":
				pl := r.URL.Query().Get("playlistId")
				tok := r.URL.Query().Get("pageToken")
				if pl == "UU_UC_PRO" {
					switch tok {
					case "":
						return mockJSONResponse(http.StatusOK, map[string]any{
							"nextPageToken": "p2",
							"items": []map[string]any{{
								"snippet": map[string]any{
									"title":       "Pro Vid 1",
									"publishedAt": "2025-11-01T00:00:00Z", // MUST be ignored
								},
								"contentDetails": map[string]any{
									"videoId":          "pro_v1",
									"videoPublishedAt": "2013-04-05T10:00:00Z",
								},
							}, {
								"snippet":        map[string]any{"title": "Missing Pub", "publishedAt": "2025-01-01T00:00:00Z"},
								"contentDetails": map[string]any{"videoId": "pro_missing"},
							}},
						})
					case "p2":
						return mockJSONResponse(http.StatusOK, map[string]any{
							"nextPageToken": "p3",
							"items": []map[string]any{{
								"snippet": map[string]any{
									"title":       "Pro Vid 2",
									"publishedAt": "2025-11-02T00:00:00Z",
								},
								"contentDetails": map[string]any{
									"videoId":          "pro_v2",
									"videoPublishedAt": "2012-07-08T11:00:00Z",
								},
							}},
						})
					case "p3":
						return mockJSONResponse(http.StatusOK, map[string]any{
							"nextPageToken": "",
							"items": []map[string]any{{
								"snippet": map[string]any{
									"title":       "Pro Vid 3",
									"publishedAt": "2025-11-03T00:00:00Z",
								},
								"contentDetails": map[string]any{
									"videoId":          "pro_v3",
									"videoPublishedAt": "2011-01-02T12:00:00Z",
								},
							}},
						})
					}
				}
				if pl == "UU_UC_FREE" {
					return mockJSONResponse(http.StatusOK, map[string]any{
						"nextPageToken": "",
						"items": []map[string]any{{
							"snippet": map[string]any{
								"title":       "Free Vid 1",
								"publishedAt": "2025-11-04T00:00:00Z",
							},
							"contentDetails": map[string]any{
								"videoId":          "free_v1",
								"videoPublishedAt": "2013-09-10T15:00:00Z",
							},
						}},
					})
				}
				t.Fatalf("unexpected playlist %q token %q", pl, tok)
			case "/youtube/v3/videos":
				ids := strings.Split(r.URL.Query().Get("id"), ",")
				items := make([]map[string]any, 0, len(ids))
				for _, id := range ids {
					chID := "UC_PRO"
					if strings.HasPrefix(id, "free_") {
						chID = "UC_FREE"
					}
					items = append(items, map[string]any{
						"id": id,
						"snippet": map[string]any{
							"channelId":   chID,
							"title":       "Title " + id,
							"publishedAt": "2025-12-31T00:00:00Z", // playlistItems contentDetails.videoPublishedAt takes precedence
						},
						"contentDetails": map[string]any{
							"duration":   "PT3M20S",
							"definition": "hd",
							"caption":    "true",
						},
						"statistics": map[string]any{"viewCount": "777"},
					})
				}
				return mockJSONResponse(http.StatusOK, map[string]any{"items": items})
			}
			return nil, nil
		}),
	}

	// Seed Free channel first (priority=2), then Pro channel (priority=1) marked as curated seed.
	if _, err := st.UpsertChannel(ctx, store.Channel{ID: "UC_FREE", Title: "Free"}); err != nil {
		t.Fatalf("upsert UC_FREE: %v", err)
	}
	if _, err := st.EnqueueIndexJob(ctx, "UC_FREE", "backfill", 2, 2013); err != nil {
		t.Fatalf("enqueue UC_FREE: %v", err)
	}
	if _, err := st.UpsertChannel(ctx, store.Channel{ID: "UC_PRO", Title: "Pro", IsCuratedSeed: true}); err != nil {
		t.Fatalf("upsert UC_PRO: %v", err)
	}
	proJob, err := st.EnqueueIndexJob(ctx, "UC_PRO", "backfill", 1, 2013)
	if err != nil {
		t.Fatalf("enqueue UC_PRO: %v", err)
	}

	day1 := time.Date(2026, 11, 24, 18, 0, 0, 0, time.UTC) // 10:00 PST
	currentNow := day1
	yt := youtube.NewClient(youtube.Config{
		BaseURL:    "https://mock.youtube.test/youtube/v3",
		APIKey:     "yt-key",
		HTTPClient: httpClient,
	})

	// Quota limit 4 on Day 1:
	// 1 (channels) + 1 (playlist p1) + 1 (videos p1) + 1 (playlist p2) = 4, then videos p2 hits ErrQuotaExhausted.
	w := NewWorker(WorkerConfig{
		Store:            st,
		YouTube:          yt,
		MaxBackfillPages: 10,
		MaxChannelVideos: 10000,
		DailyQuotaLimit:  4,
		Now:              func() time.Time { return currentNow },
	})

	processed, err := w.RunOnce(ctx)
	if !errors.Is(err, ErrQuotaExhausted) || processed != 0 {
		t.Fatalf("Day 1 RunOnce = (%d, %v), want (0, ErrQuotaExhausted)", processed, err)
	}

	// Verify Pro channel was claimed first, page 1 saved, and job requeued for NextPacificMidnight(day1) at p2.
	if len(claimOrder) == 0 || claimOrder[0] != "UC_PRO" {
		t.Fatalf("expected UC_PRO claimed before UC_FREE, got order %v", claimOrder)
	}
	var status, nextTok string
	var pages, attempts int
	var runAfter time.Time
	err = st.Pool().QueryRow(ctx, `
		SELECT status, next_page_token, pages_fetched, attempts, run_after
		FROM index_jobs WHERE id = $1
	`, proJob.ID).Scan(&status, &nextTok, &pages, &attempts, &runAfter)
	if err != nil {
		t.Fatalf("query proJob: %v", err)
	}
	wantReset := NextPacificMidnight(day1)
	if status != "queued" || nextTok != "p2" || pages != 1 || attempts != 0 || !runAfter.Equal(wantReset) {
		t.Fatalf("paused proJob = (status=%s tok=%s pages=%d attempts=%d runAfter=%v), want (queued p2 1 0 %v)",
			status, nextTok, pages, attempts, runAfter, wantReset)
	}

	// Advance to Day 2 in Pacific Time and allow queued Pro job to run immediately.
	currentNow = day1.Add(24 * time.Hour)
	if _, err := st.Pool().Exec(ctx, `UPDATE index_jobs SET run_after = NOW() - INTERVAL '1 second' WHERE id = $1`, proJob.ID); err != nil {
		t.Fatalf("make proJob ready on day 2: %v", err)
	}
	wDay2 := NewWorker(WorkerConfig{
		Store:            st,
		YouTube:          yt,
		MaxBackfillPages: 10,
		MaxChannelVideos: 10000,
		DailyQuotaLimit:  100,
		Now:              func() time.Time { return currentNow },
	})

	processed, err = wDay2.RunOnce(ctx)
	if err != nil || processed != 2 {
		t.Fatalf("Day 2 RunOnce = (%d, %v), want (2, nil)", processed, err)
	}
	if searchCalls != 0 {
		t.Fatalf("searchCalls = %d, want 0", searchCalls)
	}

	chPro, err := st.GetChannel(ctx, "UC_PRO")
	if err != nil || chPro.IndexStatus != "ready" || chPro.PagesFetched != 3 || !chPro.IsCuratedSeed {
		t.Fatalf("UC_PRO after resume = (%+v, %v)", chPro, err)
	}
	chFree, err := st.GetChannel(ctx, "UC_FREE")
	if err != nil || chFree.IndexStatus != "ready" || chFree.PagesFetched != 1 {
		t.Fatalf("UC_FREE = (%+v, %v)", chFree, err)
	}

	// Verify contentDetails.videoPublishedAt (2013/2012/2011) was persisted, NOT snippet.publishedAt (2025).
	var pubAt time.Time
	var pubYear int16
	err = st.Pool().QueryRow(ctx, `SELECT published_at, published_year FROM videos WHERE id = 'pro_v1'`).Scan(&pubAt, &pubYear)
	if err != nil {
		t.Fatalf("query pro_v1: %v", err)
	}
	wantV1 := time.Date(2013, 4, 5, 10, 0, 0, 0, time.UTC)
	if !pubAt.Equal(wantV1) || pubYear != 2013 {
		t.Fatalf("pro_v1 published = (%v, %d), want (%v, 2013)", pubAt, pubYear, wantV1)
	}
	// pro_missing had no contentDetails.videoPublishedAt and must not exist.
	var missingCount int
	if err := st.Pool().QueryRow(ctx, `SELECT COUNT(*) FROM videos WHERE id = 'pro_missing'`).Scan(&missingCount); err != nil || missingCount != 0 {
		t.Fatalf("pro_missing count = (%d, %v), want 0", missingCount, err)
	}
}

func TestWorkerEarlyStopPre2009Cutoff(t *testing.T) {
	st := openTestIndexerStore(t)
	ctx := context.Background()

	var pagesCalled []string
	httpClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/youtube/v3/channels":
				return mockJSONResponse(http.StatusOK, map[string]any{
					"items": []map[string]any{{
						"id":             "UC_OLD",
						"snippet":        map[string]any{"title": "Old Channel", "publishedAt": "2007-01-01T00:00:00Z"},
						"contentDetails": map[string]any{"relatedPlaylists": map[string]string{"uploads": "UU_OLD"}},
						"statistics":     map[string]any{"videoCount": "100"},
					}},
				})
			case "/youtube/v3/playlistItems":
				tok := r.URL.Query().Get("pageToken")
				pagesCalled = append(pagesCalled, tok)
				switch tok {
				case "":
					return mockJSONResponse(http.StatusOK, map[string]any{
						"nextPageToken": "pre2009_page",
						"items": []map[string]any{{
							"snippet":        map[string]any{"title": "2010 Vid"},
							"contentDetails": map[string]any{"videoId": "old_2010", "videoPublishedAt": "2010-05-01T00:00:00Z"},
						}},
					})
				case "pre2009_page":
					return mockJSONResponse(http.StatusOK, map[string]any{
						"nextPageToken": "should_never_fetch",
						"items": []map[string]any{{
							"snippet":        map[string]any{"title": "2008 Vid"},
							"contentDetails": map[string]any{"videoId": "old_2008", "videoPublishedAt": "2008-11-01T00:00:00Z"},
						}},
					})
				default:
					t.Fatalf("unexpected pageToken %q fetched after pre-2009 cutoff", tok)
				}
			case "/youtube/v3/videos":
				return mockJSONResponse(http.StatusOK, map[string]any{
					"items": []map[string]any{{
						"id":             "old_2010",
						"snippet":        map[string]any{"channelId": "UC_OLD", "title": "2010 Vid", "publishedAt": "2010-05-01T00:00:00Z"},
						"contentDetails": map[string]any{"duration": "PT2M", "definition": "sd", "caption": "false"},
						"statistics":     map[string]any{"viewCount": "42"},
					}},
				})
			}
			return nil, nil
		}),
	}

	if _, err := st.UpsertChannel(ctx, store.Channel{ID: "UC_OLD", Title: "Old"}); err != nil {
		t.Fatalf("upsert UC_OLD: %v", err)
	}
	if _, err := st.EnqueueIndexJob(ctx, "UC_OLD", "backfill", 1, 2013); err != nil {
		t.Fatalf("enqueue UC_OLD: %v", err)
	}

	yt := youtube.NewClient(youtube.Config{BaseURL: "https://mock.youtube.test/youtube/v3", APIKey: "yt-key", HTTPClient: httpClient})
	w := NewWorker(WorkerConfig{Store: st, YouTube: yt, MaxBackfillPages: 10, DailyQuotaLimit: 100})

	processed, err := w.RunOnce(ctx)
	if err != nil || processed != 1 {
		t.Fatalf("RunOnce = (%d, %v), want (1, nil)", processed, err)
	}
	if len(pagesCalled) != 2 {
		t.Fatalf("pagesCalled = %v, want 2 pages before early stop", pagesCalled)
	}
	ch, err := st.GetChannel(ctx, "UC_OLD")
	if err != nil || ch.IndexStatus != "ready" || ch.PagesFetched != 2 {
		t.Fatalf("UC_OLD = (%+v, %v)", ch, err)
	}
}

func TestWorkerStaggerSeedRefresh(t *testing.T) {
	now := time.Date(2026, time.November, 25, 8, 0, 0, 0, time.UTC)
	w := NewWorker(WorkerConfig{
		StaggerSeedRefresh: true,
		Now:                func() time.Time { return now },
	})

	// Non-seed channels always receive exact nowUTC.
	userGot := w.initialRefreshedAt("UC_USER_12345678901234", store.Channel{ID: "UC_USER_12345678901234", IsCuratedSeed: false}, now)
	if !userGot.Equal(now) {
		t.Fatalf("non-seed refreshedAt = %v, want %v", userGot, now)
	}

	// Curated seed on initial backfill gets staggered into [now - 24d, now].
	offsets := make(map[int]bool)
	for _, ch := range CuratedSeeds() {
		got := w.initialRefreshedAt(ch.ID, store.Channel{ID: ch.ID, IsCuratedSeed: true, LastIndexedAt: nil}, now)
		diffDays := int(now.Sub(got) / (24 * time.Hour))
		if diffDays < 0 || diffDays >= seedStaggerBucketDays {
			t.Fatalf("seed %s staggered diffDays = %d, want [0, %d)", ch.ID, diffDays, seedStaggerBucketDays)
		}
		offsets[diffDays] = true
	}
	if len(offsets) < 10 {
		t.Fatalf("expected wide staggered spread across 25 buckets, got only %d distinct days", len(offsets))
	}
}

func TestWorkerContinuesPastSingleJobError(t *testing.T) {
	st := openTestIndexerStore(t)
	ctx := context.Background()

	httpClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/youtube/v3/channels":
				id := r.URL.Query().Get("id")
				if id == "UC_FAIL_503" {
					return mockJSONResponse(http.StatusServiceUnavailable, map[string]any{
						"error": map[string]any{"message": "upstream unavailable"},
					})
				}
				return mockJSONResponse(http.StatusOK, map[string]any{
					"items": []map[string]any{{
						"id":             id,
						"snippet":        map[string]any{"title": "Good Channel", "publishedAt": "2018-01-01T00:00:00Z"},
						"contentDetails": map[string]any{"relatedPlaylists": map[string]string{"uploads": "UU_GOOD"}},
						"statistics":     map[string]any{"videoCount": "10"},
					}},
				})
			default:
				t.Fatalf("unexpected path %s", r.URL.Path)
			}
			return nil, nil
		}),
	}

	for _, id := range []string{"UC_FAIL_503", "UC_GOOD_AFTER_ERR"} {
		if _, err := st.UpsertChannel(ctx, store.Channel{ID: id, Title: id}); err != nil {
			t.Fatalf("upsert %s: %v", id, err)
		}
	}
	failJob, err := st.EnqueueIndexJob(ctx, "UC_FAIL_503", "backfill", 1, 2013)
	if err != nil {
		t.Fatalf("enqueue failJob: %v", err)
	}
	if _, err := st.EnqueueIndexJob(ctx, "UC_GOOD_AFTER_ERR", "backfill", 2, 2013); err != nil {
		t.Fatalf("enqueue goodJob: %v", err)
	}

	yt := youtube.NewClient(youtube.Config{BaseURL: "https://mock.youtube.test/youtube/v3", APIKey: "yt-key", HTTPClient: httpClient})
	w := NewWorker(WorkerConfig{
		Store:            st,
		YouTube:          yt,
		MaxBackfillPages: 10,
		DailyQuotaLimit:  100,
		RetryDelay:       5 * time.Minute,
	})

	processed, err := w.RunOnce(ctx)
	if err != nil {
		t.Fatalf("RunOnce unexpected fatal error: %v", err)
	}
	if processed != 1 {
		t.Fatalf("RunOnce processed = %d, want 1 (second job completed after first failed)", processed)
	}

	var status string
	var attempts int
	if err := st.Pool().QueryRow(ctx, `SELECT status, attempts FROM index_jobs WHERE id = $1`, failJob.ID).Scan(&status, &attempts); err != nil {
		t.Fatalf("query failJob: %v", err)
	}
	if status != "queued" || attempts != 1 {
		t.Fatalf("failJob = (status=%s, attempts=%d), want (queued, 1)", status, attempts)
	}

	chGood, err := st.GetChannel(ctx, "UC_GOOD_AFTER_ERR")
	if err != nil || chGood.IndexStatus != "skipped_post_era" {
		t.Fatalf("UC_GOOD_AFTER_ERR = (%+v, %v), want skipped_post_era", chGood, err)
	}
}
