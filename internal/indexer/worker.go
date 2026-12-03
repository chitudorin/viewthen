package indexer

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"net/http"
	"time"

	"github.com/chitudorin/viewthen/internal/store"
	"github.com/chitudorin/viewthen/internal/timeproj"
	"github.com/chitudorin/viewthen/internal/youtube"
)

const (
	defaultMaxBackfillPages = 200
	defaultMaxChannelVideos = 10000
	defaultDailyQuotaLimit  = 10000
	defaultStaleJobTimeout  = 15 * time.Minute
	defaultMaxJobAttempts   = 5
	defaultRetryDelay       = 5 * time.Minute
	minArchiveYear          = 2009
	seedStaggerBucketDays   = 25
)

// YouTubeClient defines the official YouTube Data API v3 operations used by the indexer.
type YouTubeClient interface {
	ListChannels(ctx context.Context, ids []string) ([]youtube.Channel, error)
	ListPlaylistItems(ctx context.Context, playlistID, pageToken string) (youtube.PlaylistItemsPage, error)
	ListVideos(ctx context.Context, ids []string) ([]youtube.Video, error)
}

// WorkerStore defines the store operations required by Worker.
type WorkerStore interface {
	QuotaStore
	ClaimNextIndexJob(ctx context.Context) (store.IndexJob, error)
	UpdateIndexJobProgress(ctx context.Context, jobID int64, nextPageToken string, pagesFetched int) error
	CompleteIndexJob(ctx context.Context, jobID int64) error
	FailOrRequeueIndexJob(ctx context.Context, jobID int64, errMsg string, maxAttempts int, retryDelay time.Duration) (store.IndexJob, error)
	RequeueJobForQuota(ctx context.Context, jobID int64, nextPageToken string, pagesFetched int, runAfter time.Time) (store.IndexJob, error)
	RecoverStaleIndexJobs(ctx context.Context, staleAfter time.Duration) (int64, error)
	GetChannel(ctx context.Context, id string) (store.Channel, error)
	UpsertChannel(ctx context.Context, c store.Channel) (store.Channel, error)
	UpdateChannelIndexProgress(ctx context.Context, channelID, indexStatus, nextPageToken string, pagesFetched int, lastIndexedAt *time.Time, lastError string) error
	UpsertVideos(ctx context.Context, videos []store.Video) error
}

// WorkerConfig configures a channel backfill Worker.
type WorkerConfig struct {
	Store              WorkerStore
	YouTube            YouTubeClient
	MaxBackfillPages   int
	MaxChannelVideos   int
	DailyQuotaLimit    int
	StaleJobTimeout    time.Duration
	MaxJobAttempts     int
	RetryDelay         time.Duration
	StaggerSeedRefresh bool
	Now                func() time.Time
	Logger             *slog.Logger
}

// Worker claims and processes channel backfill jobs with atomic quota accounting.
type Worker struct {
	store  WorkerStore
	yt     YouTubeClient
	quota  *QuotaGuard
	cfg    WorkerConfig
	now    func() time.Time
	logger *slog.Logger
}

// NewWorker constructs a Worker with safe defaults.
func NewWorker(cfg WorkerConfig) *Worker {
	if cfg.MaxBackfillPages <= 0 {
		cfg.MaxBackfillPages = defaultMaxBackfillPages
	}
	if cfg.MaxChannelVideos <= 0 {
		cfg.MaxChannelVideos = defaultMaxChannelVideos
	}
	if cfg.DailyQuotaLimit <= 0 {
		cfg.DailyQuotaLimit = defaultDailyQuotaLimit
	}
	if cfg.StaleJobTimeout <= 0 {
		cfg.StaleJobTimeout = defaultStaleJobTimeout
	}
	if cfg.MaxJobAttempts <= 0 {
		cfg.MaxJobAttempts = defaultMaxJobAttempts
	}
	if cfg.RetryDelay <= 0 {
		cfg.RetryDelay = defaultRetryDelay
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}

	return &Worker{
		store:  cfg.Store,
		yt:     cfg.YouTube,
		quota:  NewQuotaGuard(cfg.Store, cfg.DailyQuotaLimit, nowFn),
		cfg:    cfg,
		now:    nowFn,
		logger: logger,
	}
}

// RunOnce recovers stale jobs and drains ready jobs from the queue until empty,
// quota is exhausted, or ctx is cancelled. It returns the number of jobs processed.
func (w *Worker) RunOnce(ctx context.Context) (int, error) {
	if _, err := w.store.RecoverStaleIndexJobs(ctx, w.cfg.StaleJobTimeout); err != nil {
		return 0, fmt.Errorf("recover stale index jobs: %w", err)
	}

	processed := 0
	for {
		if err := ctx.Err(); err != nil {
			return processed, err
		}
		didWork, err := w.ProcessNextJob(ctx)
		if err != nil {
			if errors.Is(err, ErrQuotaExhausted) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || !didWork {
				return processed, err
			}
			w.logger.Error("index job failed; continuing queue", "err", err)
			continue
		}
		if !didWork {
			return processed, nil
		}
		processed++
	}
}

// ProcessNextJob claims and processes at most one ready job from index_jobs.
// It returns (false, nil) when no job is currently ready.
func (w *Worker) ProcessNextJob(ctx context.Context) (bool, error) {
	job, err := w.store.ClaimNextIndexJob(ctx)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("claim next index job: %w", err)
	}

	w.logger.Info("processing index job", "job_id", job.ID, "channel_id", job.ChannelID, "priority", job.Priority, "attempt", job.Attempts+1)
	if err := w.processJob(ctx, job); err != nil {
		w.logger.Warn("index job did not complete", "job_id", job.ID, "channel_id", job.ChannelID, "err", err)
		return true, err
	}
	w.logger.Info("completed index job", "job_id", job.ID, "channel_id", job.ChannelID)
	return true, nil
}

func (w *Worker) processJob(ctx context.Context, job store.IndexJob) error {
	// Step 1: Reserve 1 quota unit atomically and fetch channel metadata via channels.list.
	if err := w.quota.Reserve(ctx, 1); err != nil {
		return w.handleQuotaExhausted(ctx, job, job.NextPageToken, job.PagesFetched, err)
	}

	ytChannels, err := w.yt.ListChannels(ctx, []string{job.ChannelID})
	if err != nil {
		if isYouTubeQuotaError(err) {
			return w.handleQuotaExhausted(ctx, job, job.NextPageToken, job.PagesFetched, ErrQuotaExhausted)
		}
		_, _ = w.store.FailOrRequeueIndexJob(ctx, job.ID, err.Error(), w.cfg.MaxJobAttempts, w.cfg.RetryDelay)
		return err
	}

	if len(ytChannels) == 0 {
		w.logger.Warn("channel not found on youtube", "channel_id", job.ChannelID)
		if err := w.store.UpdateChannelIndexProgress(ctx, job.ChannelID, "error", job.NextPageToken, job.PagesFetched, nil, "channel not found on YouTube"); err != nil {
			return err
		}
		return w.store.CompleteIndexJob(ctx, job.ID)
	}

	ytCh := ytChannels[0]
	now := w.now().UTC()

	existing, err := w.store.GetChannel(ctx, job.ChannelID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		_, _ = w.store.FailOrRequeueIndexJob(ctx, job.ID, err.Error(), w.cfg.MaxJobAttempts, w.cfg.RetryDelay)
		return err
	}

	refreshedAt := w.initialRefreshedAt(job.ChannelID, existing, now)

	var pubPtr *time.Time
	if !ytCh.PublishedAt.IsZero() {
		t := ytCh.PublishedAt.UTC()
		pubPtr = &t
	}
	topics := ytCh.TopicCategories
	if topics == nil {
		topics = []string{}
	}

	chToSave := store.Channel{
		ID:                  job.ChannelID,
		Title:               ytCh.Title,
		UploadsPlaylistID:   ytCh.UploadsPlaylistID,
		ThumbnailURL:        ytCh.ThumbnailURL,
		Country:             ytCh.Country,
		DefaultLanguage:     ytCh.DefaultLanguage,
		TopicCategories:     topics,
		PublishedAt:         pubPtr,
		VideoCount:          ytCh.VideoCount,
		SubscriberCount:     ytCh.SubscriberCount,
		IsCuratedSeed:       existing.IsCuratedSeed,
		IndexStatus:         existing.IndexStatus,
		NextPageToken:       job.NextPageToken,
		PagesFetched:        job.PagesFetched,
		LastIndexedAt:       existing.LastIndexedAt,
		MetadataRefreshedAt: &refreshedAt,
		LastError:           "",
	}
	if _, err := w.store.UpsertChannel(ctx, chToSave); err != nil {
		_, _ = w.store.FailOrRequeueIndexJob(ctx, job.ID, err.Error(), w.cfg.MaxJobAttempts, w.cfg.RetryDelay)
		return err
	}

	// Post-era skip: 0 playlistItems calls.
	if !ytCh.PublishedAt.IsZero() {
		pubYear := ytCh.PublishedAt.UTC().Year()
		if pubYear > int(job.TargetYear) || pubYear > timeproj.MaxYearFor(now) {
			w.logger.Info("skipping post-era channel", "channel_id", job.ChannelID, "published_year", pubYear, "target_year", job.TargetYear)
			if err := w.store.UpdateChannelIndexProgress(ctx, job.ChannelID, "skipped_post_era", "", 0, nil, ""); err != nil {
				return err
			}
			return w.store.CompleteIndexJob(ctx, job.ID)
		}
	}

	// Mega-uploader skip: 0 playlistItems calls.
	if ytCh.VideoCount > int64(w.cfg.MaxChannelVideos) {
		w.logger.Info("skipping mega-uploader channel", "channel_id", job.ChannelID, "video_count", ytCh.VideoCount, "max", w.cfg.MaxChannelVideos)
		if err := w.store.UpdateChannelIndexProgress(ctx, job.ChannelID, "skipped_mega", "", 0, nil, ""); err != nil {
			return err
		}
		return w.store.CompleteIndexJob(ctx, job.ID)
	}

	if ytCh.UploadsPlaylistID == "" {
		if err := w.store.UpdateChannelIndexProgress(ctx, job.ChannelID, "error", job.NextPageToken, job.PagesFetched, nil, "missing uploads playlist id"); err != nil {
			return err
		}
		return w.store.CompleteIndexJob(ctx, job.ID)
	}

	// Step 2: Resumable playlistItems.list -> videos.list backfill loop.
	pageToken := job.NextPageToken
	pagesFetched := job.PagesFetched

	if pagesFetched >= w.cfg.MaxBackfillPages {
		if err := w.store.UpdateChannelIndexProgress(ctx, job.ChannelID, "ready", pageToken, pagesFetched, &now, ""); err != nil {
			return err
		}
		return w.store.CompleteIndexJob(ctx, job.ID)
	}

	for pagesFetched < w.cfg.MaxBackfillPages {
		if err := ctx.Err(); err != nil {
			requeueCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, _ = w.store.FailOrRequeueIndexJob(requeueCtx, job.ID, err.Error(), w.cfg.MaxJobAttempts, 0)
			return err
		}

		if err := w.quota.Reserve(ctx, 1); err != nil {
			return w.handleQuotaExhausted(ctx, job, pageToken, pagesFetched, err)
		}

		page, err := w.yt.ListPlaylistItems(ctx, ytCh.UploadsPlaylistID, pageToken)
		if err != nil {
			if isYouTubeQuotaError(err) {
				return w.handleQuotaExhausted(ctx, job, pageToken, pagesFetched, ErrQuotaExhausted)
			}
			_, _ = w.store.FailOrRequeueIndexJob(ctx, job.ID, err.Error(), w.cfg.MaxJobAttempts, w.cfg.RetryDelay)
			return err
		}

		allPre2009 := len(page.Items) > 0
		videoIDs := make([]string, 0, len(page.Items))
		pubAtByID := make(map[string]time.Time, len(page.Items))
		for _, item := range page.Items {
			if item.PublishedAt.UTC().Year() >= minArchiveYear {
				allPre2009 = false
			}
			videoIDs = append(videoIDs, item.VideoID)
			pubAtByID[item.VideoID] = item.PublishedAt.UTC()
		}

		if len(videoIDs) > 0 && !allPre2009 {
			if err := w.quota.Reserve(ctx, 1); err != nil {
				return w.handleQuotaExhausted(ctx, job, pageToken, pagesFetched, err)
			}

			ytVideos, err := w.yt.ListVideos(ctx, videoIDs)
			if err != nil {
				if isYouTubeQuotaError(err) {
					return w.handleQuotaExhausted(ctx, job, pageToken, pagesFetched, ErrQuotaExhausted)
				}
				_, _ = w.store.FailOrRequeueIndexJob(ctx, job.ID, err.Error(), w.cfg.MaxJobAttempts, w.cfg.RetryDelay)
				return err
			}

			videoRefreshedAt := w.initialRefreshedAt(job.ChannelID, existing, w.now().UTC())
			storeVideos := make([]store.Video, 0, len(ytVideos))
			for _, v := range ytVideos {
				// Always preserve contentDetails.videoPublishedAt from playlistItems.list.
				pubAt, ok := pubAtByID[v.ID]
				if !ok || pubAt.IsZero() {
					pubAt = v.PublishedAt.UTC()
				}
				if pubAt.IsZero() {
					continue
				}
				channelID := v.ChannelID
				if channelID == "" {
					channelID = job.ChannelID
				}
				storeVideos = append(storeVideos, store.Video{
					ID:                  v.ID,
					ChannelID:           channelID,
					Title:               v.Title,
					PublishedAt:         pubAt,
					PublishedYear:       int16(pubAt.Year()),
					PublishedMonth:      int16(pubAt.Month()),
					PublishedDay:        int16(pubAt.Day()),
					DurationSeconds:     v.DurationSeconds,
					Definition:          v.Definition,
					HasCaptions:         v.HasCaptions,
					ViewCount:           v.ViewCount,
					MetadataRefreshedAt: videoRefreshedAt,
				})
			}

			if err := w.store.UpsertVideos(ctx, storeVideos); err != nil {
				_, _ = w.store.FailOrRequeueIndexJob(ctx, job.ID, err.Error(), w.cfg.MaxJobAttempts, w.cfg.RetryDelay)
				return err
			}
		}

		pagesFetched++
		pageToken = page.NextPageToken

		if err := w.store.UpdateIndexJobProgress(ctx, job.ID, pageToken, pagesFetched); err != nil {
			return err
		}
		if err := w.store.UpdateChannelIndexProgress(ctx, job.ChannelID, "indexing", pageToken, pagesFetched, nil, ""); err != nil {
			return err
		}

		if pageToken == "" || pagesFetched >= w.cfg.MaxBackfillPages || allPre2009 {
			doneAt := w.now().UTC()
			if err := w.store.UpdateChannelIndexProgress(ctx, job.ChannelID, "ready", pageToken, pagesFetched, &doneAt, ""); err != nil {
				return err
			}
			return w.store.CompleteIndexJob(ctx, job.ID)
		}
	}

	doneAt := w.now().UTC()
	if err := w.store.UpdateChannelIndexProgress(ctx, job.ChannelID, "ready", pageToken, pagesFetched, &doneAt, ""); err != nil {
		return err
	}
	return w.store.CompleteIndexJob(ctx, job.ID)
}

func (w *Worker) handleQuotaExhausted(ctx context.Context, job store.IndexJob, nextPageToken string, pagesFetched int, quotaErr error) error {
	if errors.Is(quotaErr, ErrQuotaExhausted) {
		resetAt := w.quota.NextReset()
		w.logger.Warn("youtube quota exhausted; requeuing job", "job_id", job.ID, "channel_id", job.ChannelID, "pages_fetched", pagesFetched, "run_after", resetAt)
		if pagesFetched > 0 || nextPageToken != "" {
			_ = w.store.UpdateChannelIndexProgress(ctx, job.ChannelID, "indexing", nextPageToken, pagesFetched, nil, "")
		}
		if _, err := w.store.RequeueJobForQuota(ctx, job.ID, nextPageToken, pagesFetched, resetAt); err != nil {
			return err
		}
		return ErrQuotaExhausted
	}
	_, _ = w.store.FailOrRequeueIndexJob(ctx, job.ID, quotaErr.Error(), w.cfg.MaxJobAttempts, w.cfg.RetryDelay)
	return quotaErr
}

func isYouTubeQuotaError(err error) bool {
	var apiErr *youtube.APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	if apiErr.StatusCode != http.StatusForbidden {
		return false
	}
	return apiErr.Reason == "quotaExceeded" || apiErr.Reason == "dailyLimitExceeded"
}

func (w *Worker) initialRefreshedAt(channelID string, existing store.Channel, now time.Time) time.Time {
	nowUTC := now.UTC()
	if !w.cfg.StaggerSeedRefresh || !existing.IsCuratedSeed || existing.LastIndexedAt != nil {
		return nowUTC
	}
	return nowUTC.Add(-time.Duration(seedStaggerOffsetDays(channelID)) * 24 * time.Hour)
}

func seedStaggerOffsetDays(channelID string) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(channelID))
	return int(h.Sum32() % seedStaggerBucketDays)
}
