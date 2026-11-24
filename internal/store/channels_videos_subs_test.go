package store

import (
	"context"
	"errors"
	"fmt"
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
