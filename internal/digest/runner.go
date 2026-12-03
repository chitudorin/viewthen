package digest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/chitudorin/viewthen/internal/discovery"
	"github.com/chitudorin/viewthen/internal/entitlements"
	"github.com/chitudorin/viewthen/internal/store"
	"github.com/chitudorin/viewthen/internal/timeproj"
)

const (
	defaultInactiveDigestDays = 60
	maxDigestVideos           = 100
	maxErrorMessageLen        = 500
)

// Store defines the persistence operations required by Runner and HTTPHandler.
type Store interface {
	PauseInactiveDigestUsers(ctx context.Context, now time.Time, inactiveDays int) (int64, error)
	ListDigestEligibleUsers(ctx context.Context) ([]store.User, error)
	HasDailyDigestLog(ctx context.Context, userID int64, date time.Time) (bool, error)
	ListUserFeedVideos(ctx context.Context, q store.FeedQuery) ([]store.FeedVideo, error)
	RecordDigestLog(ctx context.Context, entry store.DigestLog) (store.DigestLog, error)
	CountUserSamplesOnDate(ctx context.Context, userID int64, date time.Time) (int, error)
	DisableUserDigest(ctx context.Context, userID int64) error
}

// RunnerStore is an alias for Store kept for clarity in runner callers.
type RunnerStore = Store

// DiscoveryProvider defines the 3-slot discovery methods used by Runner and HTTPHandler.
type DiscoveryProvider interface {
	Recommend(ctx context.Context, userID int64, projected timeproj.ProjectedDate) ([]discovery.Recommendation, error)
	Preview(ctx context.Context, userID int64, projected timeproj.ProjectedDate) ([]discovery.Recommendation, error)
}

// RunnerConfig configures the hourly daily digest Runner.
type RunnerConfig struct {
	Store         RunnerStore
	Discovery     DiscoveryProvider
	Mailer        Mailer
	AppBaseURL    string
	SessionSecret string
	Policy        entitlements.Policy
	Logger        *slog.Logger
	Now           func() time.Time
}

// RunStats summarizes one execution of Runner.RunOnce.
type RunStats struct {
	PausedUsers          int64
	EligibleUsers        int
	Sent                 int
	SkippedHour          int
	SkippedAlreadyLogged int
	SkippedEmpty         int
	Failed               int
}

// Runner executes scheduled daily digest runs.
type Runner struct {
	store         RunnerStore
	discovery     DiscoveryProvider
	mailer        Mailer
	appBaseURL    string
	sessionSecret string
	policy        entitlements.Policy
	logger        *slog.Logger
	now           func() time.Time
}

// NewRunner constructs a digest Runner.
func NewRunner(cfg RunnerConfig) *Runner {
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Runner{
		store:         cfg.Store,
		discovery:     cfg.Discovery,
		mailer:        cfg.Mailer,
		appBaseURL:    strings.TrimRight(strings.TrimSpace(cfg.AppBaseURL), "/"),
		sessionSecret: cfg.SessionSecret,
		policy:        cfg.Policy,
		logger:        logger,
		now:           nowFn,
	}
}

// RunOnce pauses inactive digest users, iterates eligible users whose local DigestHour
// matches now, skips users already logged or with 0 uploads today, and sends 2013 digests.
func (r *Runner) RunOnce(ctx context.Context) (RunStats, error) {
	var stats RunStats
	if r == nil || r.store == nil {
		return stats, errors.New("digest: runner store is required")
	}
	if r.mailer == nil {
		return stats, errors.New("digest: runner mailer is required")
	}
	if strings.TrimSpace(r.sessionSecret) == "" {
		return stats, errors.New("digest: session secret is required")
	}

	now := r.now().UTC()
	paused, err := r.store.PauseInactiveDigestUsers(ctx, now, defaultInactiveDigestDays)
	if err != nil {
		return stats, fmt.Errorf("pause inactive digest users: %w", err)
	}
	stats.PausedUsers = paused

	users, err := r.store.ListDigestEligibleUsers(ctx)
	if err != nil {
		return stats, fmt.Errorf("list digest eligible users: %w", err)
	}

	for _, user := range users {
		if ctx.Err() != nil {
			return stats, ctx.Err()
		}
		ent := entitlements.Resolve(ctx, r.policy, entitlements.UserInfo{
			ID:          user.ID,
			Email:       user.Email,
			DisplayName: user.DisplayName,
			Plan:        user.Plan,
		})
		if !ent.CanUseDigest {
			continue
		}
		stats.EligibleUsers++
		r.processUser(ctx, now, user, ent.ChannelCap, &stats)
	}

	return stats, nil
}

func (r *Runner) processUser(ctx context.Context, now time.Time, user store.User, channelCap int, stats *RunStats) {
	loc := timeproj.ParseLocation(user.Timezone)
	userNow := now.In(loc)
	if userNow.Hour() != int(user.DigestHour) {
		stats.SkippedHour++
		return
	}

	localDate := time.Date(userNow.Year(), userNow.Month(), userNow.Day(), 0, 0, 0, 0, time.UTC)
	logged, err := r.store.HasDailyDigestLog(ctx, user.ID, localDate)
	if err != nil {
		r.logger.Error("digest check daily log failed", "user_id", user.ID, "err", err)
		stats.Failed++
		return
	}
	if logged {
		stats.SkippedAlreadyLogged++
		return
	}

	today := timeproj.ProjectSchedule(now, loc, user.ReplaySchedule())
	videos, err := r.store.ListUserFeedVideos(ctx, store.FeedQuery{
		UserID:     user.ID,
		StartUTC:   today.StartUTC,
		EndUTC:     today.EndUTC,
		ChannelCap: channelCap,
		Filter:     "all",
		Limit:      maxDigestVideos,
	})
	if err != nil {
		r.logger.Error("digest list feed videos failed", "user_id", user.ID, "err", err)
		stats.Failed++
		return
	}

	if len(videos) == 0 {
		_, err := r.store.RecordDigestLog(ctx, store.DigestLog{
			UserID:     user.ID,
			DigestDate: localDate,
			Kind:       "daily",
			VideoCount: 0,
			Status:     "skipped_empty",
		})
		if errors.Is(err, store.ErrDailyDigestAlreadyLogged) {
			stats.SkippedAlreadyLogged++
			return
		}
		if err != nil {
			stats.Failed++
			return
		}
		stats.SkippedEmpty++
		return
	}

	var disc []discovery.Recommendation
	if r.discovery != nil {
		if recs, discErr := r.discovery.Recommend(ctx, user.ID, today); discErr == nil {
			disc = recs
		}
	}

	unsubURL, err := buildUnsubscribeURL(r.appBaseURL, r.sessionSecret, user.ID, now)
	if err != nil {
		stats.Failed++
		return
	}

	rendered, err := RenderDigest(RenderData{
		User:           user,
		Projected:      today,
		Location:       loc,
		AppBaseURL:     r.appBaseURL,
		UnsubscribeURL: unsubURL,
		SettingsURL:    buildSettingsURL(r.appBaseURL),
		Videos:         videos,
		Discovery:      disc,
	})
	if err != nil {
		stats.Failed++
		return
	}

	msgID, sendErr := r.mailer.Send(ctx, Message{
		To:             user.Email,
		Subject:        rendered.Subject,
		HTMLBody:       rendered.HTMLBody,
		TextBody:       rendered.TextBody,
		UnsubscribeURL: unsubURL,
	})
	if sendErr != nil {
		r.logger.Error("digest send email failed", "user_id", user.ID, "err", sendErr)
		_, _ = r.store.RecordDigestLog(ctx, store.DigestLog{
			UserID:       user.ID,
			DigestDate:   localDate,
			Kind:         "daily",
			VideoCount:   rendered.VideoCount,
			Status:       "failed",
			ErrorMessage: truncateString(sendErr.Error(), maxErrorMessageLen),
		})
		stats.Failed++
		return
	}

	if _, err := r.store.RecordDigestLog(ctx, store.DigestLog{
		UserID:            user.ID,
		DigestDate:        localDate,
		Kind:              "daily",
		VideoCount:        rendered.VideoCount,
		Status:            "sent",
		ProviderMessageID: msgID,
	}); err != nil {
		if errors.Is(err, store.ErrDailyDigestAlreadyLogged) {
			stats.SkippedAlreadyLogged++
			return
		}
		stats.Failed++
		return
	}

	stats.Sent++
}

func buildSettingsURL(appBaseURL string) string {
	base := strings.TrimRight(strings.TrimSpace(appBaseURL), "/")
	if base == "" {
		return "/settings"
	}
	return base + "/settings"
}

func buildUnsubscribeURL(appBaseURL, secret string, userID int64, now time.Time) (string, error) {
	tok, err := SignUnsubscribeToken(secret, userID, now)
	if err != nil {
		return "", err
	}
	base := strings.TrimRight(strings.TrimSpace(appBaseURL), "/")
	if base == "" {
		return "/digest/unsubscribe?token=" + tok, nil
	}
	return base + "/digest/unsubscribe?token=" + tok, nil
}

func truncateString(s string, maxLen int) string {
	if maxLen <= 0 || len(s) <= maxLen {
		return s
	}
	return s[:maxLen]
}
