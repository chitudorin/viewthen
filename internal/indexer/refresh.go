package indexer

import (
	"context"
	"log/slog"
	"time"

	"github.com/chitudorin/viewthen/internal/store"
	"github.com/chitudorin/viewthen/internal/youtube"
)

const (
	defaultRefreshStaleAfter = 25 * 24 * time.Hour
	defaultPurgeAfter        = 30 * 24 * time.Hour
	defaultMinSharedUsers    = 5
	refreshBatchSize         = 50
)

// RefreshStore defines the store operations required for rolling metadata
// refresh, unsubscribed channel purge, and Ochiai similarity computation.
type RefreshStore interface {
	QuotaStore
	UpsertChannel(ctx context.Context, c store.Channel) (store.Channel, error)
	UpsertVideos(ctx context.Context, videos []store.Video) error
	DeleteVideosByID(ctx context.Context, ids []string) (int64, error)
	ListStaleChannelsForRefresh(ctx context.Context, olderThan time.Duration, limit int) ([]store.Channel, error)
	ListStaleVideosForRefresh(ctx context.Context, olderThan time.Duration, limit int) ([]store.Video, error)
	PurgeStaleUnsubscribedChannels(ctx context.Context, olderThan time.Duration) (int64, error)
	ComputeChannelSimilarities(ctx context.Context, minSharedUsers int) (int64, error)
}

// RefreshConfig configures a Refresher.
type RefreshConfig struct {
	Store           RefreshStore
	YouTube         YouTubeClient
	DailyQuotaLimit int
	Now             func() time.Time
	Logger          *slog.Logger
}

// RefreshStats summarizes one RefreshStaleMetadata pass.
type RefreshStats struct {
	PurgedChannels    int64
	RefreshedChannels int
	MissingChannels   int
	RefreshedVideos   int
	DeletedVideos     int64
}

// Refresher performs rolling YouTube metadata refresh, stale unsubscribed
// channel purging, and channel similarity updates.
type Refresher struct {
	store  RefreshStore
	yt     YouTubeClient
	quota  *QuotaGuard
	now    func() time.Time
	logger *slog.Logger
}

// NewRefresher constructs a Refresher with safe defaults.
func NewRefresher(cfg RefreshConfig) *Refresher {
	dailyLimit := cfg.DailyQuotaLimit
	if dailyLimit <= 0 {
		dailyLimit = defaultDailyQuotaLimit
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Refresher{
		store:  cfg.Store,
		yt:     cfg.YouTube,
		quota:  NewQuotaGuard(cfg.Store, dailyLimit, nowFn),
		now:    nowFn,
		logger: logger,
	}
}

// RefreshStaleMetadata purges stale unsubscribed non-seed channels older than
// purgeAfter, then refreshes stale channels and videos older than staleAfter in
// batches of 50 under the atomic quota guard, deleting videos removed upstream.
func (r *Refresher) RefreshStaleMetadata(ctx context.Context, staleAfter, purgeAfter time.Duration) (RefreshStats, error) {
	if staleAfter <= 0 {
		staleAfter = defaultRefreshStaleAfter
	}
	if purgeAfter <= 0 {
		purgeAfter = defaultPurgeAfter
	}

	var stats RefreshStats

	purged, err := r.store.PurgeStaleUnsubscribedChannels(ctx, purgeAfter)
	if err != nil {
		r.logger.Error("purge stale unsubscribed channels failed", "err", err)
		return stats, err
	}
	stats.PurgedChannels = purged

	if err := r.refreshChannels(ctx, staleAfter, &stats); err != nil {
		r.logger.Warn("refresh channels stopped", "refreshed_channels", stats.RefreshedChannels, "err", err)
		return stats, err
	}
	if err := r.refreshVideos(ctx, staleAfter, &stats); err != nil {
		r.logger.Warn("refresh videos stopped", "refreshed_videos", stats.RefreshedVideos, "err", err)
		return stats, err
	}
	r.logger.Info("refresh stale metadata complete",
		"purged_channels", stats.PurgedChannels,
		"refreshed_channels", stats.RefreshedChannels,
		"missing_channels", stats.MissingChannels,
		"refreshed_videos", stats.RefreshedVideos,
		"deleted_videos", stats.DeletedVideos,
	)
	return stats, nil
}

func (r *Refresher) refreshChannels(ctx context.Context, staleAfter time.Duration, stats *RefreshStats) error {
	seen := make(map[string]struct{})
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		stale, err := r.store.ListStaleChannelsForRefresh(ctx, staleAfter, refreshBatchSize)
		if err != nil {
			return err
		}

		batch := make([]store.Channel, 0, len(stale))
		ids := make([]string, 0, len(stale))
		for _, ch := range stale {
			if _, ok := seen[ch.ID]; ok {
				continue
			}
			seen[ch.ID] = struct{}{}
			batch = append(batch, ch)
			ids = append(ids, ch.ID)
		}
		if len(batch) == 0 {
			return nil
		}

		if err := r.quota.Reserve(ctx, 1); err != nil {
			return err
		}

		ytChannels, err := r.yt.ListChannels(ctx, ids)
		if err != nil {
			if isYouTubeQuotaError(err) {
				return ErrQuotaExhausted
			}
			return err
		}

		ytByID := make(map[string]youtube.Channel, len(ytChannels))
		for _, ytCh := range ytChannels {
			ytByID[ytCh.ID] = ytCh
		}

		now := r.now().UTC()
		for _, existing := range batch {
			ytCh, found := ytByID[existing.ID]
			if !found {
				existing.IndexStatus = "error"
				existing.LastError = "channel not found on YouTube"
				existing.MetadataRefreshedAt = &now
				if _, err := r.store.UpsertChannel(ctx, existing); err != nil {
					return err
				}
				stats.MissingChannels++
				continue
			}

			var pubPtr *time.Time
			if !ytCh.PublishedAt.IsZero() {
				t := ytCh.PublishedAt.UTC()
				pubPtr = &t
			} else {
				pubPtr = existing.PublishedAt
			}
			topics := ytCh.TopicCategories
			if topics == nil {
				topics = []string{}
			}

			updated := existing
			updated.Title = ytCh.Title
			if ytCh.UploadsPlaylistID != "" {
				updated.UploadsPlaylistID = ytCh.UploadsPlaylistID
			}
			updated.ThumbnailURL = ytCh.ThumbnailURL
			updated.Country = ytCh.Country
			updated.DefaultLanguage = ytCh.DefaultLanguage
			updated.TopicCategories = topics
			updated.PublishedAt = pubPtr
			updated.VideoCount = ytCh.VideoCount
			updated.SubscriberCount = ytCh.SubscriberCount
			updated.MetadataRefreshedAt = &now
			updated.LastError = ""

			if _, err := r.store.UpsertChannel(ctx, updated); err != nil {
				return err
			}
			stats.RefreshedChannels++
		}

		if len(stale) < refreshBatchSize {
			return nil
		}
	}
}

func (r *Refresher) refreshVideos(ctx context.Context, staleAfter time.Duration, stats *RefreshStats) error {
	seen := make(map[string]struct{})
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		stale, err := r.store.ListStaleVideosForRefresh(ctx, staleAfter, refreshBatchSize)
		if err != nil {
			return err
		}

		byID := make(map[string]store.Video, len(stale))
		ids := make([]string, 0, len(stale))
		for _, v := range stale {
			if _, ok := seen[v.ID]; ok {
				continue
			}
			seen[v.ID] = struct{}{}
			byID[v.ID] = v
			ids = append(ids, v.ID)
		}
		if len(ids) == 0 {
			return nil
		}

		if err := r.quota.Reserve(ctx, 1); err != nil {
			return err
		}

		ytVideos, err := r.yt.ListVideos(ctx, ids)
		if err != nil {
			if isYouTubeQuotaError(err) {
				return ErrQuotaExhausted
			}
			return err
		}

		ytByID := make(map[string]youtube.Video, len(ytVideos))
		for _, v := range ytVideos {
			ytByID[v.ID] = v
		}

		now := r.now().UTC()
		var toUpsert []store.Video
		var toDelete []string

		for _, id := range ids {
			existing := byID[id]
			ytV, found := ytByID[id]
			if !found {
				toDelete = append(toDelete, id)
				continue
			}

			pubAt := existing.PublishedAt.UTC()
			if pubAt.IsZero() {
				pubAt = ytV.PublishedAt.UTC()
			}
			channelID := existing.ChannelID
			if channelID == "" {
				channelID = ytV.ChannelID
			}

			toUpsert = append(toUpsert, store.Video{
				ID:                  existing.ID,
				ChannelID:           channelID,
				Title:               ytV.Title,
				PublishedAt:         pubAt,
				PublishedYear:       int16(pubAt.Year()),
				PublishedMonth:      int16(pubAt.Month()),
				PublishedDay:        int16(pubAt.Day()),
				DurationSeconds:     ytV.DurationSeconds,
				Definition:          ytV.Definition,
				HasCaptions:         ytV.HasCaptions,
				ViewCount:           ytV.ViewCount,
				IsTrendingPick:      existing.IsTrendingPick,
				MetadataRefreshedAt: now,
			})
		}

		if len(toUpsert) > 0 {
			if err := r.store.UpsertVideos(ctx, toUpsert); err != nil {
				return err
			}
			stats.RefreshedVideos += len(toUpsert)
		}
		if len(toDelete) > 0 {
			deleted, err := r.store.DeleteVideosByID(ctx, toDelete)
			if err != nil {
				return err
			}
			stats.DeletedVideos += deleted
		}

		if len(stale) < refreshBatchSize {
			return nil
		}
	}
}

// ComputeSimilarities recomputes channel_similarities using the Ochiai
// similarity metric for channel pairs sharing at least minSharedUsers users.
func (r *Refresher) ComputeSimilarities(ctx context.Context, minSharedUsers int) (int64, error) {
	if minSharedUsers <= 0 {
		minSharedUsers = defaultMinSharedUsers
	}
	return r.store.ComputeChannelSimilarities(ctx, minSharedUsers)
}
