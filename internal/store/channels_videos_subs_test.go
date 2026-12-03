package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestChannelsVideosRefreshAndPurge(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	now := time.Now().UTC()
	oldRefresh := now.Add(-31 * 24 * time.Hour)
	recentRefresh := now.Add(-2 * 24 * time.Hour)

	// 1. Unsubscribed stale non-seed channel -> should appear in refresh & be purged.
	_, err := s.UpsertChannel(ctx, Channel{
		ID:                  "UC_STALE_UNSUB",
		Title:               "Stale Unsubscribed",
		TopicCategories:     []string{"https://en.wikipedia.org/wiki/Music"},
		IndexStatus:         "ready",
		MetadataRefreshedAt: &oldRefresh,
	})
	if err != nil {
		t.Fatalf("upsert UC_STALE_UNSUB: %v", err)
	}

	// 2. Subscribed stale channel -> should appear in refresh, MUST NOT be purged.
	_, err = s.UpsertChannel(ctx, Channel{
		ID:                  "UC_STALE_SUB",
		Title:               "Stale Subscribed",
		IndexStatus:         "ready",
		MetadataRefreshedAt: &oldRefresh,
	})
	if err != nil {
		t.Fatalf("upsert UC_STALE_SUB: %v", err)
	}

	// 3. Unsubscribed curated seed channel (stale) -> MUST NOT be purged.
	_, err = s.UpsertChannel(ctx, Channel{
		ID:                  "UC_SEED_UNSUB",
		Title:               "Curated Seed",
		IsCuratedSeed:       true,
		IndexStatus:         "ready",
		MetadataRefreshedAt: &oldRefresh,
	})
	if err != nil {
		t.Fatalf("upsert UC_SEED_UNSUB: %v", err)
	}

	// 4. Unsubscribed fresh channel -> MUST NOT appear in refresh or be purged.
	_, err = s.UpsertChannel(ctx, Channel{
		ID:                  "UC_FRESH_UNSUB",
		Title:               "Fresh Unsubscribed",
		IndexStatus:         "ready",
		MetadataRefreshedAt: &recentRefresh,
	})
	if err != nil {
		t.Fatalf("upsert UC_FRESH_UNSUB: %v", err)
	}

	u, err := s.UpsertGoogleUser(ctx, UpsertGoogleUserParams{
		Email: "cachetester@example.com",
	})
	if err != nil {
		t.Fatalf("upsert user: %v", err)
	}
	if err := s.SubscribeWithCap(ctx, u.ID, "UC_STALE_SUB", 10); err != nil {
		t.Fatalf("subscribe UC_STALE_SUB: %v", err)
	}

	gotCh, err := s.GetChannel(ctx, "UC_STALE_UNSUB")
	if err != nil || gotCh.Title != "Stale Unsubscribed" {
		t.Fatalf("GetChannel failed: %+v, err=%v", gotCh, err)
	}

	// 30-day rolling cache refresh for channels.
	staleChannels, err := s.ListStaleChannelsForRefresh(ctx, 30*24*time.Hour, 10)
	if err != nil {
		t.Fatalf("ListStaleChannelsForRefresh failed: %v", err)
	}
	if len(staleChannels) != 3 {
		t.Fatalf("len(staleChannels) = %d, want 3", len(staleChannels))
	}

	// Upsert videos across channels, test 30-day stale listing & deletion.
	err = s.UpsertVideos(ctx, []Video{
		{
			ID:                  "vid_old_1",
			ChannelID:           "UC_STALE_SUB",
			Title:               "Old Video 1",
			PublishedAt:         time.Date(2013, 5, 10, 12, 0, 0, 0, time.UTC),
			DurationSeconds:     180,
			Definition:          "hd",
			HasCaptions:         true,
			ViewCount:           5000,
			MetadataRefreshedAt: oldRefresh,
		},
		{
			ID:                  "vid_fresh_1",
			ChannelID:           "UC_STALE_SUB",
			Title:               "Fresh Video 1",
			PublishedAt:         time.Date(2013, 5, 11, 12, 0, 0, 0, time.UTC),
			MetadataRefreshedAt: recentRefresh,
		},
		{
			ID:                  "vid_unsub_cascade",
			ChannelID:           "UC_STALE_UNSUB",
			Title:               "Unsubscribed Video",
			PublishedAt:         time.Date(2012, 4, 1, 9, 0, 0, 0, time.UTC),
			MetadataRefreshedAt: oldRefresh,
		},
	})
	if err != nil {
		t.Fatalf("UpsertVideos failed: %v", err)
	}

	staleVideos, err := s.ListStaleVideosForRefresh(ctx, 30*24*time.Hour, 50)
	if err != nil {
		t.Fatalf("ListStaleVideosForRefresh failed: %v", err)
	}
	if len(staleVideos) != 2 {
		t.Fatalf("len(staleVideos) = %d, want 2", len(staleVideos))
	}

	// Purge stale unsubscribed non-seed channels -> removes only UC_STALE_UNSUB (and cascades vid_unsub_cascade).
	purged, err := s.PurgeStaleUnsubscribedChannels(ctx, 30*24*time.Hour)
	if err != nil {
		t.Fatalf("PurgeStaleUnsubscribedChannels failed: %v", err)
	}
	if purged != 1 {
		t.Fatalf("purged = %d, want 1", purged)
	}

	if _, err := s.GetChannel(ctx, "UC_STALE_UNSUB"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected UC_STALE_UNSUB to be purged, got err=%v", err)
	}
	if _, err := s.GetChannel(ctx, "UC_STALE_SUB"); err != nil {
		t.Fatalf("expected UC_STALE_SUB to remain, got err=%v", err)
	}
	if _, err := s.GetChannel(ctx, "UC_SEED_UNSUB"); err != nil {
		t.Fatalf("expected UC_SEED_UNSUB to remain, got err=%v", err)
	}
	if _, err := s.GetChannel(ctx, "UC_FRESH_UNSUB"); err != nil {
		t.Fatalf("expected UC_FRESH_UNSUB to remain, got err=%v", err)
	}

	// DeleteVideosByID deletes remaining requested video.
	deletedVideos, err := s.DeleteVideosByID(ctx, []string{"vid_old_1"})
	if err != nil {
		t.Fatalf("DeleteVideosByID failed: %v", err)
	}
	if deletedVideos != 1 {
		t.Fatalf("deletedVideos = %d, want 1", deletedVideos)
	}

	// WatchState and ToggleWatchLater.
	if err := s.SetWatchState(ctx, u.ID, "vid_fresh_1", true, false); err != nil {
		t.Fatalf("SetWatchState failed: %v", err)
	}
	var watched, hidden bool
	if err := s.Pool().QueryRow(ctx, `SELECT watched, hidden FROM watch_state WHERE user_id=$1 AND video_id=$2`, u.ID, "vid_fresh_1").Scan(&watched, &hidden); err != nil {
		t.Fatalf("query watch_state: %v", err)
	}
	if !watched || hidden {
		t.Fatalf("watch_state = (%v, %v), want (true, false)", watched, hidden)
	}

	added, err := s.ToggleWatchLater(ctx, u.ID, "vid_fresh_1")
	if err != nil || !added {
		t.Fatalf("first ToggleWatchLater = (%v, %v), want (true, nil)", added, err)
	}
	added, err = s.ToggleWatchLater(ctx, u.ID, "vid_fresh_1")
	if err != nil || added {
		t.Fatalf("second ToggleWatchLater = (%v, %v), want (false, nil)", added, err)
	}
}

func TestSubscribeWithCapConcurrentAndUnlimited(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	u, err := s.UpsertGoogleUser(ctx, UpsertGoogleUserParams{
		Email: "capuser@example.com",
	})
	if err != nil {
		t.Fatalf("upsert user: %v", err)
	}

	const totalChannels = 20
	for i := 0; i < totalChannels; i++ {
		id := fmt.Sprintf("UC_CAP_%02d", i)
		if _, err := s.UpsertChannel(ctx, Channel{ID: id, Title: id}); err != nil {
			t.Fatalf("upsert channel %s: %v", id, err)
		}
	}

	const freeCap = 10
	var succeeded atomic.Int32
	var capErrors atomic.Int32
	var otherErrMu sync.Mutex
	var otherErrs []error

	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < totalChannels; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			err := s.SubscribeWithCap(ctx, u.ID, fmt.Sprintf("UC_CAP_%02d", idx), freeCap)
			if err == nil {
				succeeded.Add(1)
				return
			}
			var capErr *ChannelCapReachedError
			if errors.Is(err, ErrChannelCapReached) && errors.As(err, &capErr) {
				if capErr.Cap != freeCap || capErr.Current != freeCap {
					otherErrMu.Lock()
					otherErrs = append(otherErrs, fmt.Errorf("unexpected capErr %+v", capErr))
					otherErrMu.Unlock()
				}
				capErrors.Add(1)
				return
			}
			otherErrMu.Lock()
			otherErrs = append(otherErrs, err)
			otherErrMu.Unlock()
		}(i)
	}
	close(start)
	wg.Wait()

	if len(otherErrs) > 0 {
		t.Fatalf("unexpected subscription errors: %v", otherErrs)
	}
	if succeeded.Load() != freeCap {
		t.Fatalf("succeeded = %d, want %d", succeeded.Load(), freeCap)
	}
	if capErrors.Load() != totalChannels-freeCap {
		t.Fatalf("capErrors = %d, want %d", capErrors.Load(), totalChannels-freeCap)
	}

	subs, err := s.ListUserSubscriptions(ctx, u.ID)
	if err != nil {
		t.Fatalf("ListUserSubscriptions failed: %v", err)
	}
	if len(subs) != freeCap {
		t.Fatalf("len(subs) = %d, want %d", len(subs), freeCap)
	}

	// Idempotent re-subscribe to an already-subscribed channel must succeed even at cap.
	if err := s.SubscribeWithCap(ctx, u.ID, subs[0].ID, freeCap); err != nil {
		t.Fatalf("re-subscribe to existing channel at cap failed: %v", err)
	}

	// cap <= 0 means unlimited (Pro / self-hosted).
	for i := 0; i < totalChannels; i++ {
		if err := s.SubscribeWithCap(ctx, u.ID, fmt.Sprintf("UC_CAP_%02d", i), 0); err != nil {
			t.Fatalf("unlimited subscribe %d failed: %v", i, err)
		}
	}
	subs, err = s.ListUserSubscriptions(ctx, u.ID)
	if err != nil {
		t.Fatalf("ListUserSubscriptions after unlimited failed: %v", err)
	}
	if len(subs) != totalChannels {
		t.Fatalf("len(subs) = %d, want %d", len(subs), totalChannels)
	}

	// Unsubscribe removes the channel.
	if err := s.Unsubscribe(ctx, u.ID, "UC_CAP_00"); err != nil {
		t.Fatalf("Unsubscribe failed: %v", err)
	}
	subs, err = s.ListUserSubscriptions(ctx, u.ID)
	if err != nil {
		t.Fatalf("ListUserSubscriptions after unsubscribe failed: %v", err)
	}
	if len(subs) != totalChannels-1 {
		t.Fatalf("len(subs) = %d, want %d", len(subs), totalChannels-1)
	}
}

func TestTruncateTitle(t *testing.T) {
	long := strings.Repeat("x", maxUserSuppliedTitleRunes+50)
	got := truncateTitle("  "+long+"  ", maxUserSuppliedTitleRunes)
	if len([]rune(got)) != maxUserSuppliedTitleRunes {
		t.Fatalf("truncateTitle len = %d, want %d", len([]rune(got)), maxUserSuppliedTitleRunes)
	}
}

func TestSwapBulkImportEraStatsAndIndexingStatus(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	freeUser, err := s.UpsertGoogleUser(ctx, UpsertGoogleUserParams{Email: "free@example.com"})
	if err != nil {
		t.Fatalf("upsert free user: %v", err)
	}
	proUser, err := s.UpsertGoogleUser(ctx, UpsertGoogleUserParams{Email: "pro@example.com"})
	if err != nil {
		t.Fatalf("upsert pro user: %v", err)
	}
	proUser, err = s.UpdateUserPlan(ctx, proUser.ID, "pro")
	if err != nil {
		t.Fatalf("update pro plan: %v", err)
	}

	// Pre-seed 16 ready channels, 4 indexing channels, and 1 uncached/error channel.
	var inputs []ChannelImportInput
	for i := 0; i < 16; i++ {
		id := fmt.Sprintf("UC_READY_%015d", i)
		if _, err := s.UpsertChannel(ctx, Channel{ID: id, Title: "Ready " + id, IndexStatus: "ready"}); err != nil {
			t.Fatalf("upsert ready channel: %v", err)
		}
		if err := s.UpsertVideos(ctx, []Video{{
			ID:          fmt.Sprintf("vid_r_%02d", i),
			ChannelID:   id,
			Title:       "Era video",
			PublishedAt: time.Date(2013, 6, 1, 12, 0, 0, 0, time.UTC),
		}}); err != nil {
			t.Fatalf("upsert ready video: %v", err)
		}
		inputs = append(inputs, ChannelImportInput{ChannelID: id, Title: "CSV Ready"})
	}
	for i := 0; i < 4; i++ {
		id := fmt.Sprintf("UC_INDEXING_%012d", i)
		if _, err := s.UpsertChannel(ctx, Channel{ID: id, Title: "Indexing " + id, IndexStatus: "indexing"}); err != nil {
			t.Fatalf("upsert indexing channel: %v", err)
		}
		inputs = append(inputs, ChannelImportInput{ChannelID: id, Title: "CSV Indexing"})
	}

	// PreviewChannelEraStats returns cached stats and 2009-2016 counts.
	stats, err := s.PreviewChannelEraStats(ctx, []string{inputs[0].ChannelID, inputs[16].ChannelID, "UC_MISSING_000000000000"})
	if err != nil {
		t.Fatalf("PreviewChannelEraStats failed: %v", err)
	}
	if !stats[inputs[0].ChannelID].Cached || stats[inputs[0].ChannelID].YearCounts[2013] != 1 {
		t.Fatalf("ready channel stat = %+v", stats[inputs[0].ChannelID])
	}
	if stats[inputs[16].ChannelID].Cached {
		t.Fatalf("indexing channel with 0 videos should not be marked cached: %+v", stats[inputs[16].ChannelID])
	}
	if _, ok := stats["UC_MISSING_000000000000"]; ok {
		t.Fatalf("missing channel should not be in stats map")
	}

	// Free user bulk-imports 20 channels with cap=20, priority=2 -> succeeds, enqueues jobs only for the 4 indexing channels at priority 2.
	res, err := s.BulkImportSubscriptions(ctx, freeUser.ID, inputs, 20, 2, 2013)
	if err != nil {
		t.Fatalf("BulkImportSubscriptions free failed: %v", err)
	}
	if res.ImportedCount != 20 || res.JobsEnqueued != 4 || res.TotalSubscriptions != 20 {
		t.Fatalf("unexpected import result: %+v", res)
	}

	// GetUserIndexingStatus formats "16 of 20 ready, 4 indexing".
	status, err := s.GetUserIndexingStatus(ctx, freeUser.ID)
	if err != nil {
		t.Fatalf("GetUserIndexingStatus failed: %v", err)
	}
	if status.Total != 20 || status.Ready != 16 || status.Indexing != 4 || status.Summary != "16 of 20 ready, 4 indexing" {
		t.Fatalf("unexpected status: %+v", status)
	}

	// Attempting to bulk-import a 21st channel on Free fails with ChannelCapReachedError.
	_, err = s.BulkImportSubscriptions(ctx, freeUser.ID, []ChannelImportInput{{ChannelID: "UC_EXTRA_00000000000001", Title: "Extra"}}, 20, 2, 2013)
	var capErr *ChannelCapReachedError
	if !errors.As(err, &capErr) || capErr.Current != 20 || capErr.Cap != 20 {
		t.Fatalf("expected ChannelCapReachedError(20/20), got %v", err)
	}

	// Swap with bogus removeChannelID at cap MUST NOT bypass cap.
	err = s.SwapSubscriptionWithCap(ctx, freeUser.ID, "UC_STUB_NEW_000000000001", "Stub New", "UC_BOGUS_NOT_SUBSCRIBED", 20)
	if !errors.As(err, &capErr) || capErr.Current != 20 || capErr.Cap != 20 {
		t.Fatalf("bogus swap at cap = %v, want ChannelCapReachedError(20/20)", err)
	}

	// Atomic swap removing one subscribed channel and adding a brand-new stub channel succeeds.
	if err := s.SwapSubscriptionWithCap(ctx, freeUser.ID, "UC_STUB_NEW_000000000001", "Stub New", inputs[16].ChannelID, 20); err != nil {
		t.Fatalf("valid SwapSubscriptionWithCap failed: %v", err)
	}
	stubCh, err := s.GetChannel(ctx, "UC_STUB_NEW_000000000001")
	if err != nil || stubCh.IndexStatus != "pending" || stubCh.Title != "Stub New" {
		t.Fatalf("stub channel = %+v, err=%v", stubCh, err)
	}

	// Pro user importing the same indexing channel escalates existing job priority from 2 -> 1.
	proInputs := append([]ChannelImportInput{}, inputs...)
	proInputs = append(proInputs, ChannelImportInput{ChannelID: "UC_BRAND_NEW_PRO_0000001", Title: "Pro New"})
	proRes, err := s.BulkImportSubscriptions(ctx, proUser.ID, proInputs, 500, 1, 2011)
	if err != nil {
		t.Fatalf("BulkImportSubscriptions pro failed: %v", err)
	}
	if proRes.ImportedCount != 21 || proRes.JobsEnqueued != 5 {
		t.Fatalf("pro import result = %+v", proRes)
	}
	var jobPriority int16
	if err := s.Pool().QueryRow(ctx, `SELECT priority FROM index_jobs WHERE channel_id = $1 AND job_type = 'backfill'`, inputs[17].ChannelID).Scan(&jobPriority); err != nil {
		t.Fatalf("query escalated job priority: %v", err)
	}
	if jobPriority != 1 {
		t.Fatalf("escalated job priority = %d, want 1", jobPriority)
	}

	// Error channels: missing YouTube channel and recent error (<24h) do NOT re-enqueue,
	// while transient error older than 24h DOES re-enqueue.
	const (
		notFoundErrID = "UC_ERR_NOT_FOUND_0000001"
		recentErrID   = "UC_ERR_RECENT_0000000001"
		staleErrID    = "UC_ERR_STALE_00000000001"
	)
	for _, c := range []Channel{
		{ID: notFoundErrID, Title: "Missing", IndexStatus: "error", LastError: "channel not found on YouTube"},
		{ID: recentErrID, Title: "RecentErr", IndexStatus: "error", LastError: "youtube 503"},
		{ID: staleErrID, Title: "StaleErr", IndexStatus: "error", LastError: "youtube 503"},
	} {
		if _, err := s.UpsertChannel(ctx, c); err != nil {
			t.Fatalf("upsert error channel %s: %v", c.ID, err)
		}
	}
	if _, err := s.Pool().Exec(ctx, `UPDATE channels SET updated_at = NOW() - INTERVAL '25 hours' WHERE id = $1`, staleErrID); err != nil {
		t.Fatalf("backdate staleErrID: %v", err)
	}
	errImport, err := s.BulkImportSubscriptions(ctx, proUser.ID, []ChannelImportInput{
		{ChannelID: notFoundErrID, Title: "Missing"},
		{ChannelID: recentErrID, Title: "RecentErr"},
		{ChannelID: staleErrID, Title: "StaleErr"},
	}, 500, 1, 2013)
	if err != nil {
		t.Fatalf("BulkImportSubscriptions error channels: %v", err)
	}
	if errImport.JobsEnqueued != 1 {
		t.Fatalf("error channels JobsEnqueued = %d, want 1 (only stale transient error)", errImport.JobsEnqueued)
	}
}
