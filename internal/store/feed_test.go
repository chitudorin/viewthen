package store

import (
	"context"
	"testing"
	"time"

	"github.com/chitudorin/viewthen/internal/timeproj"
)

func TestListPublicTrendingVideosAndSeedChannels(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	ch1 := Channel{
		ID: "UC0000000000000000000001", Title: "Seed One", ThumbnailURL: "https://example.com/1.jpg",
		IsCuratedSeed: true, SubscriberCount: 500000, IndexStatus: "ready",
	}
	ch2 := Channel{
		ID: "UC0000000000000000000002", Title: "Seed Two", ThumbnailURL: "https://example.com/2.jpg",
		IsCuratedSeed: true, SubscriberCount: 1200000, IndexStatus: "ready",
	}
	chNonSeed := Channel{
		ID: "UC0000000000000000000003", Title: "Not Seed", ThumbnailURL: "https://example.com/3.jpg",
		IsCuratedSeed: false, SubscriberCount: 9999999, IndexStatus: "ready",
	}
	for _, ch := range []Channel{ch1, ch2, chNonSeed} {
		if _, err := st.UpsertChannel(ctx, ch); err != nil {
			t.Fatalf("UpsertChannel(%s): %v", ch.ID, err)
		}
	}

	seeds, err := st.ListPopularSeedChannels(ctx, 10)
	if err != nil {
		t.Fatalf("ListPopularSeedChannels: %v", err)
	}
	if len(seeds) != 2 || seeds[0].ID != ch2.ID || seeds[1].ID != ch1.ID {
		t.Fatalf("seeds = %+v, want [ch2, ch1]", seeds)
	}

	// Projected reference date: Nov 25, 2013.
	if err := st.UpsertVideos(ctx, []Video{
		{ID: "vid_dec_high", ChannelID: ch1.ID, Title: "Future Dec High Views", PublishedAt: time.Date(2013, 12, 10, 12, 0, 0, 0, time.UTC), ViewCount: 99000000, DurationSeconds: 180},
		{ID: "vid_earlier", ChannelID: ch1.ID, Title: "June Classic", PublishedAt: time.Date(2013, 6, 1, 12, 0, 0, 0, time.UTC), ViewCount: 9000000, DurationSeconds: 185},
		{ID: "vid_week", ChannelID: ch2.ID, Title: "Same Week Upload", PublishedAt: time.Date(2013, 11, 22, 12, 0, 0, 0, time.UTC), ViewCount: 50000, DurationSeconds: 200},
		{ID: "vid_day_ch1_b", ChannelID: ch1.ID, Title: "Exact Day Second", PublishedAt: time.Date(2013, 11, 25, 10, 0, 0, 0, time.UTC), ViewCount: 2000, DurationSeconds: 120},
		{ID: "vid_day_ch2", ChannelID: ch2.ID, Title: "Exact Day Pick", PublishedAt: time.Date(2013, 11, 25, 14, 0, 0, 0, time.UTC), ViewCount: 1000, IsTrendingPick: true, DurationSeconds: 240},
		{ID: "vid_day_ch1_a", ChannelID: ch1.ID, Title: "Exact Day First", PublishedAt: time.Date(2013, 11, 25, 16, 0, 0, 0, time.UTC), ViewCount: 50000, DurationSeconds: 190},
		{ID: "vid_2012", ChannelID: ch1.ID, Title: "Old 2012", PublishedAt: time.Date(2012, 11, 25, 12, 0, 0, 0, time.UTC), ViewCount: 9999999},
	}); err != nil {
		t.Fatalf("UpsertVideos: %v", err)
	}

	projected := timeproj.ProjectDate(time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC), time.UTC, 2013)
	trending, err := st.ListPublicTrendingVideos(ctx, projected, 10)
	if err != nil {
		t.Fatalf("ListPublicTrendingVideos: %v", err)
	}
	wantOrder := []string{"vid_day_ch2", "vid_day_ch1_a", "vid_day_ch1_b", "vid_week", "vid_earlier", "vid_dec_high"}
	if len(trending) != len(wantOrder) {
		t.Fatalf("len(trending) = %d, want %d (%+v)", len(trending), len(wantOrder), trending)
	}
	for i, wantID := range wantOrder {
		if trending[i].ID != wantID {
			t.Errorf("trending[%d].ID = %q, want %q", i, trending[i].ID, wantID)
		}
	}

	if _, err := st.ListPublicTrendingVideos(ctx, timeproj.ProjectedDate{Year: 1999, Month: 11, Day: 25}, 10); err == nil {
		t.Fatal("expected error for invalid year 1999")
	}

	// ListActiveChannelsForYear returns only channels with uploads in the target year,
	// prioritizing projected-window activity and excluding channels with only other-year uploads.
	if err := st.UpsertVideos(ctx, []Video{
		{ID: "vid_2014_nonseed", ChannelID: chNonSeed.ID, Title: "Only 2014 Upload", PublishedAt: time.Date(2014, 11, 25, 12, 0, 0, 0, time.UTC), ViewCount: 50000000},
	}); err != nil {
		t.Fatalf("UpsertVideos 2014: %v", err)
	}

	active2013, err := st.ListActiveChannelsForYear(ctx, projected, 10)
	if err != nil {
		t.Fatalf("ListActiveChannelsForYear(2013): %v", err)
	}
	if len(active2013) != 2 {
		t.Fatalf("len(active2013) = %d, want 2 (%+v)", len(active2013), active2013)
	}
	if active2013[0].ID != ch2.ID || active2013[0].VideoCount != 2 {
		t.Fatalf("active2013[0] = %+v, want ch2 with 2 videos in 2013", active2013[0])
	}
	if active2013[1].ID != ch1.ID || active2013[1].VideoCount != 4 {
		t.Fatalf("active2013[1] = %+v, want ch1 with 4 videos in 2013", active2013[1])
	}

	proj2014 := timeproj.ProjectDate(time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC), time.UTC, 2014)
	active2014, err := st.ListActiveChannelsForYear(ctx, proj2014, 10)
	if err != nil {
		t.Fatalf("ListActiveChannelsForYear(2014): %v", err)
	}
	if len(active2014) != 1 || active2014[0].ID != chNonSeed.ID || active2014[0].VideoCount != 1 {
		t.Fatalf("active2014 = %+v, want only chNonSeed with 1 video", active2014)
	}

	if _, err := st.ListActiveChannelsForYear(ctx, timeproj.ProjectedDate{Year: 1999, Month: 11, Day: 25}, 10); err == nil {
		t.Fatal("expected error for invalid year 1999")
	}
}

func TestListUserFeedVideos_FiltersWatchLaterCapAndUpdateYear(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	user, err := st.UpsertGoogleUser(ctx, storeUserParams("feed@example.com"))
	if err != nil {
		t.Fatalf("UpsertGoogleUser: %v", err)
	}

	user, err = st.UpdateUserYear(ctx, user.ID, 2012)
	if err != nil || user.SelectedYear != 2012 {
		t.Fatalf("UpdateUserYear = (%+v, %v), want year 2012", user, err)
	}
	if _, err := st.UpdateUserYear(ctx, user.ID, 2008); err == nil {
		t.Fatal("expected error for out-of-range year 2008")
	}

	ch1 := "UC0000000000000000000101"
	ch2 := "UC0000000000000000000102"
	ch3 := "UC0000000000000000000103"
	for _, id := range []string{ch1, ch2, ch3} {
		if _, err := st.UpsertChannel(ctx, Channel{ID: id, Title: "Chan " + id[len(id)-3:], ThumbnailURL: "https://example.com/" + id + ".jpg", IndexStatus: "ready"}); err != nil {
			t.Fatalf("UpsertChannel: %v", err)
		}
		if err := st.SubscribeWithCap(ctx, user.ID, id, 0); err != nil {
			t.Fatalf("SubscribeWithCap: %v", err)
		}
	}

	start := time.Date(2012, 11, 18, 0, 0, 0, 0, time.UTC)
	end := time.Date(2012, 11, 24, 23, 59, 59, 999999999, time.UTC)

	if err := st.UpsertVideos(ctx, []Video{
		{ID: "v_today", ChannelID: ch1, Title: "Apollo 100% Review", PublishedAt: time.Date(2012, 11, 24, 14, 0, 0, 0, time.UTC), DurationSeconds: 300},
		{ID: "v_watched", ChannelID: ch1, Title: "Already Watched", PublishedAt: time.Date(2012, 11, 23, 14, 0, 0, 0, time.UTC), DurationSeconds: 120},
		{ID: "v_hidden", ChannelID: ch2, Title: "Hidden Video", PublishedAt: time.Date(2012, 11, 22, 14, 0, 0, 0, time.UTC), DurationSeconds: 90},
		{ID: "v_ch2", ChannelID: ch2, Title: "Retro Game", PublishedAt: time.Date(2012, 11, 20, 14, 0, 0, 0, time.UTC), DurationSeconds: 600},
		{ID: "v_ch3_cap", ChannelID: ch3, Title: "Over Cap Channel", PublishedAt: time.Date(2012, 11, 24, 18, 0, 0, 0, time.UTC), DurationSeconds: 150},
		{ID: "v_outside", ChannelID: ch1, Title: "Too Old", PublishedAt: time.Date(2012, 11, 10, 14, 0, 0, 0, time.UTC)},
	}); err != nil {
		t.Fatalf("UpsertVideos: %v", err)
	}

	if err := st.SetWatchState(ctx, user.ID, "v_watched", true, false); err != nil {
		t.Fatalf("SetWatchState watched: %v", err)
	}
	if err := st.SetWatchState(ctx, user.ID, "v_hidden", false, true); err != nil {
		t.Fatalf("SetWatchState hidden: %v", err)
	}
	if added, err := st.ToggleWatchLater(ctx, user.ID, "v_today"); err != nil || !added {
		t.Fatalf("ToggleWatchLater v_today = (%v, %v), want true", added, err)
	}
	if added, err := st.ToggleWatchLater(ctx, user.ID, "v_hidden"); err != nil || !added {
		t.Fatalf("ToggleWatchLater v_hidden = (%v, %v), want true", added, err)
	}

	// Cap=2 excludes ch3; hidden excludes v_hidden; outside window excludes v_outside.
	allFeed, err := st.ListUserFeedVideos(ctx, FeedQuery{
		UserID:     user.ID,
		StartUTC:   start,
		EndUTC:     end,
		ChannelCap: 2,
		Filter:     "all",
	})
	if err != nil {
		t.Fatalf("ListUserFeedVideos all: %v", err)
	}
	if len(allFeed) != 3 {
		t.Fatalf("len(allFeed) = %d, want 3 (v_today, v_watched, v_ch2)", len(allFeed))
	}
	if allFeed[0].ID != "v_today" || !allFeed[0].InWatchLater || allFeed[0].Watched {
		t.Fatalf("allFeed[0] = %+v, want v_today in_watch_later=true watched=false", allFeed[0])
	}
	if allFeed[1].ID != "v_watched" || !allFeed[1].Watched {
		t.Fatalf("allFeed[1] = %+v, want v_watched watched=true", allFeed[1])
	}
	if allFeed[2].ID != "v_ch2" {
		t.Fatalf("allFeed[2] = %+v, want v_ch2", allFeed[2])
	}

	// Unwatched filter excludes v_watched.
	unwatched, err := st.ListUserFeedVideos(ctx, FeedQuery{
		UserID:     user.ID,
		StartUTC:   start,
		EndUTC:     end,
		ChannelCap: 2,
		Filter:     "unwatched",
	})
	if err != nil {
		t.Fatalf("ListUserFeedVideos unwatched: %v", err)
	}
	if len(unwatched) != 2 || unwatched[0].ID != "v_today" || unwatched[1].ID != "v_ch2" {
		t.Fatalf("unwatched = %+v, want [v_today, v_ch2]", unwatched)
	}

	// SearchQuery escapes % literal properly.
	searched, err := st.ListUserFeedVideos(ctx, FeedQuery{
		UserID:      user.ID,
		StartUTC:    start,
		EndUTC:      end,
		ChannelCap:  2,
		SearchQuery: "100%",
	})
	if err != nil {
		t.Fatalf("ListUserFeedVideos search: %v", err)
	}
	if len(searched) != 1 || searched[0].ID != "v_today" {
		t.Fatalf("searched = %+v, want [v_today]", searched)
	}

	// Watch later count & filter exclude hidden v_hidden.
	wlCount, err := st.CountUserWatchLater(ctx, user.ID)
	if err != nil {
		t.Fatalf("CountUserWatchLater: %v", err)
	}
	if wlCount != 1 {
		t.Fatalf("CountUserWatchLater = %d, want 1", wlCount)
	}
	wlFeed, err := st.ListUserFeedVideos(ctx, FeedQuery{
		UserID: user.ID,
		Filter: "watch-later",
	})
	if err != nil {
		t.Fatalf("ListUserFeedVideos watch-later: %v", err)
	}
	if len(wlFeed) != 1 || wlFeed[0].ID != "v_today" {
		t.Fatalf("wlFeed = %+v, want [v_today]", wlFeed)
	}
}

func storeUserParams(email string) UpsertGoogleUserParams {
	return UpsertGoogleUserParams{Email: email, DisplayName: email}
}
