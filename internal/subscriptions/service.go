// Package subscriptions implements YouTube channel import preview/confirmation,
// individual subscribe/swap/unsubscribe, and indexing status queries.
package subscriptions

import (
	"context"
	"errors"
	"io"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/chitudorin/viewthen/internal/entitlements"
	"github.com/chitudorin/viewthen/internal/store"
	"github.com/chitudorin/viewthen/internal/takeout"
	"github.com/chitudorin/viewthen/internal/timeproj"
)

const (
	defaultRateLimitWindow        = 10 * time.Minute
	defaultMaxSubscribesPerWindow = 60
	defaultMaxImportsPerWindow    = 10
	errorRequeueCooldown          = 24 * time.Hour
	errChannelNotFound            = "channel not found on YouTube"
)

var (
	// ErrInvalidChannelID indicates a malformed YouTube UC... channel ID.
	ErrInvalidChannelID = errors.New("subscriptions: invalid channel ID")
	// ErrInvalidSwapChannelID indicates a malformed swap_channel_id parameter.
	ErrInvalidSwapChannelID = errors.New("subscriptions: invalid swap channel ID")
	// ErrNoChannels indicates an import confirmation with zero channels.
	ErrNoChannels = errors.New("subscriptions: at least one channel is required")
	// ErrRateLimited indicates a user exceeded the per-user subscribe or import rate limit.
	ErrRateLimited = errors.New("subscriptions: rate limit exceeded")
)

// Store defines the persistence operations required by Service.
type Store interface {
	ListUserSubscriptions(ctx context.Context, userID int64) ([]store.Channel, error)
	SwapSubscriptionWithCap(ctx context.Context, userID int64, addChannelID, addTitle, removeChannelID string, channelCap int) error
	BulkImportSubscriptions(ctx context.Context, userID int64, inputs []store.ChannelImportInput, channelCap int, priority, targetYear int16) (store.ImportResult, error)
	Unsubscribe(ctx context.Context, userID int64, channelID string) error
	PreviewChannelEraStats(ctx context.Context, channelIDs []string) (map[string]store.ChannelEraStat, error)
	GetUserIndexingStatus(ctx context.Context, userID int64) (store.IndexingStatus, error)
	GetChannel(ctx context.Context, id string) (store.Channel, error)
	EnqueueIndexJob(ctx context.Context, channelID, jobType string, priority, targetYear int16) (store.IndexJob, error)
}

// Config configures a subscriptions Service.
type Config struct {
	Store                  Store
	Policy                 entitlements.Policy
	Now                    func() time.Time
	RateLimitWindow        time.Duration
	MaxSubscribesPerWindow int
	MaxImportsPerWindow    int
}

// Service orchestrates subscription imports, cap enforcement, swaps, and status.
type Service struct {
	store           Store
	policy          entitlements.Policy
	now             func() time.Time
	rateLimitWindow time.Duration
	maxSubscribes   int
	maxImports      int
	mu              sync.Mutex
	buckets         map[rateKey][]time.Time
}

type rateKey struct {
	userID int64
	action string
}

// NewService constructs a subscriptions Service.
func NewService(cfg Config) *Service {
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	window := cfg.RateLimitWindow
	if window <= 0 {
		window = defaultRateLimitWindow
	}
	maxSub := cfg.MaxSubscribesPerWindow
	if maxSub == 0 {
		maxSub = defaultMaxSubscribesPerWindow
	}
	maxImp := cfg.MaxImportsPerWindow
	if maxImp == 0 {
		maxImp = defaultMaxImportsPerWindow
	}
	return &Service{
		store:           cfg.Store,
		policy:          cfg.Policy,
		now:             nowFn,
		rateLimitWindow: window,
		maxSubscribes:   maxSub,
		maxImports:      maxImp,
		buckets:         make(map[rateKey][]time.Time),
	}
}

func (s *Service) allowAction(userID int64, action string, limit int) bool {
	if limit < 0 {
		return true
	}
	now := s.now()
	cutoff := now.Add(-s.rateLimitWindow)
	key := rateKey{userID: userID, action: action}

	s.mu.Lock()
	defer s.mu.Unlock()

	prev := s.buckets[key]
	kept := prev[:0]
	for _, ts := range prev {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= limit {
		s.buckets[key] = kept
		return false
	}
	kept = append(kept, now)
	s.buckets[key] = kept
	return true
}

func userInfoFromStore(u store.User) entitlements.UserInfo {
	return entitlements.UserInfo{
		ID:          u.ID,
		Email:       u.Email,
		DisplayName: u.DisplayName,
		Plan:        u.Plan,
	}
}

// YearStat holds aggregate 2009-2016 activity across channels in a CSV preview.
type YearStat struct {
	Year           int     `json:"year"`
	ActiveChannels int     `json:"active_channels"`
	TotalUploads   int     `json:"total_uploads"`
	WeeklyUploads  float64 `json:"weekly_uploads"`
}

// PreviewChannel describes one channel in an import preview, including era match stats.
type PreviewChannel struct {
	ChannelID         string      `json:"channel_id"`
	Title             string      `json:"title"`
	IndexStatus       string      `json:"index_status"`
	Cached            bool        `json:"cached"`
	Selected          bool        `json:"selected"`
	AlreadySubscribed bool        `json:"already_subscribed"`
	YearCounts        map[int]int `json:"year_counts"`
	SelectedYearCount int         `json:"selected_year_count"`
	TotalEraCount     int         `json:"total_era_count"`
}

// ImportPreview is returned by PreviewImport with era stats and smart auto-selection.
type ImportPreview struct {
	Cap           int              `json:"cap"`
	SelectedYear  int              `json:"selected_year"`
	TotalParsed   int              `json:"total_parsed"`
	InvalidRows   int              `json:"invalid_rows"`
	DuplicateRows int              `json:"duplicate_rows"`
	SelectedCount int              `json:"selected_count"`
	SelectedIDs   []string         `json:"selected_ids"`
	YearStats     []YearStat       `json:"year_stats"`
	Channels      []PreviewChannel `json:"channels"`
}

// ConfirmImportResult is returned by ConfirmImport.
type ConfirmImportResult struct {
	Cap    int                  `json:"cap"`
	Import store.ImportResult   `json:"import"`
	Status store.IndexingStatus `json:"status"`
}

// SubscribeResult is returned by Subscribe.
type SubscribeResult struct {
	ChannelID string               `json:"channel_id"`
	Cap       int                  `json:"cap"`
	Status    store.IndexingStatus `json:"status"`
}

// SubscribedChannel is the safe public representation of a subscribed channel.
type SubscribedChannel struct {
	ID            string     `json:"id"`
	Title         string     `json:"title"`
	ThumbnailURL  string     `json:"thumbnail_url"`
	IndexStatus   string     `json:"index_status"`
	VideoCount    int64      `json:"video_count"`
	LastIndexedAt *time.Time `json:"last_indexed_at,omitempty"`
}

// StatusResult is returned by Status.
type StatusResult struct {
	Cap        int                  `json:"cap"`
	UpgradeURL string               `json:"upgrade_url,omitempty"`
	Status     store.IndexingStatus `json:"status"`
	Channels   []SubscribedChannel  `json:"channels"`
}

// PreviewImport parses a Takeout CSV, inspects cached era stats for 2009-2016,
// computes aggregate per-year upload activity, and smartly auto-selects up to cap.
func (s *Service) PreviewImport(ctx context.Context, user store.User, r io.Reader) (ImportPreview, error) {
	if !s.allowAction(user.ID, "import", s.maxImports) {
		return ImportPreview{}, ErrRateLimited
	}
	parsed, err := takeout.ParseSubscriptionsCSV(r)
	if err != nil {
		return ImportPreview{}, err
	}

	channelIDs := make([]string, len(parsed.Channels))
	for i, ch := range parsed.Channels {
		channelIDs[i] = ch.ID
	}

	stats, err := s.store.PreviewChannelEraStats(ctx, channelIDs)
	if err != nil {
		return ImportPreview{}, err
	}

	existingSubs, err := s.store.ListUserSubscriptions(ctx, user.ID)
	if err != nil {
		return ImportPreview{}, err
	}
	subscribedSet := make(map[string]struct{}, len(existingSubs))
	for _, sub := range existingSubs {
		subscribedSet[sub.ID] = struct{}{}
	}

	selectedYear := int(resolveTargetYear(user.SelectedYear))
	ent := entitlements.Resolve(ctx, s.policy, userInfoFromStore(user))
	cap := ent.ChannelCap

	yearActive := make(map[int]int, 8)
	yearUploads := make(map[int]int, 8)

	type rankedCandidate struct {
		channel PreviewChannel
		tier    int
		csvIdx  int
	}

	candidates := make([]rankedCandidate, len(parsed.Channels))
	for i, ch := range parsed.Channels {
		stat, hasStat := stats[ch.ID]
		yearCounts := make(map[int]int)
		if hasStat && stat.YearCounts != nil {
			for y, cnt := range stat.YearCounts {
				yearCounts[y] = cnt
				if cnt > 0 {
					yearActive[y]++
					yearUploads[y] += cnt
				}
			}
		}

		title := ch.Title
		if title == "" && hasStat {
			title = stat.Title
		}
		indexStatus := "pending"
		if hasStat && stat.IndexStatus != "" {
			indexStatus = stat.IndexStatus
		}

		_, alreadySub := subscribedSet[ch.ID]
		selectedYearCount := yearCounts[selectedYear]

		tier := 3
		if hasStat && stat.Cached {
			if selectedYearCount > 0 {
				tier = 1
			} else {
				tier = 2
			}
		}

		candidates[i] = rankedCandidate{
			channel: PreviewChannel{
				ChannelID:         ch.ID,
				Title:             title,
				IndexStatus:       indexStatus,
				Cached:            hasStat && stat.Cached,
				AlreadySubscribed: alreadySub,
				YearCounts:        yearCounts,
				SelectedYearCount: selectedYearCount,
				TotalEraCount:     stat.TotalEra,
			},
			tier:   tier,
			csvIdx: i,
		}
	}

	sort.SliceStable(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.tier != b.tier {
			return a.tier < b.tier
		}
		if a.tier == 1 {
			if a.channel.SelectedYearCount != b.channel.SelectedYearCount {
				return a.channel.SelectedYearCount > b.channel.SelectedYearCount
			}
			if a.channel.TotalEraCount != b.channel.TotalEraCount {
				return a.channel.TotalEraCount > b.channel.TotalEraCount
			}
		}
		return a.csvIdx < b.csvIdx
	})

	channels := make([]PreviewChannel, len(candidates))
	selectedIDs := make([]string, 0)
	for i, cand := range candidates {
		ch := cand.channel
		if cap <= 0 || i < cap {
			ch.Selected = true
			selectedIDs = append(selectedIDs, ch.ChannelID)
		}
		channels[i] = ch
	}

	maxYear := timeproj.MaxYear()
	yearStats := make([]YearStat, 0, maxYear-timeproj.MinYear+1)
	for y := timeproj.MinYear; y <= maxYear; y++ {
		total := yearUploads[y]
		weekly := math.Round((float64(total)/52.0)*10) / 10
		yearStats = append(yearStats, YearStat{
			Year:           y,
			ActiveChannels: yearActive[y],
			TotalUploads:   total,
			WeeklyUploads:  weekly,
		})
	}

	return ImportPreview{
		Cap:           cap,
		SelectedYear:  selectedYear,
		TotalParsed:   len(parsed.Channels),
		InvalidRows:   parsed.InvalidRows,
		DuplicateRows: parsed.DuplicateRows,
		SelectedCount: len(selectedIDs),
		SelectedIDs:   selectedIDs,
		YearStats:     yearStats,
		Channels:      channels,
	}, nil
}

// ConfirmImport validates selected channels, enforces the subscription cap,
// bulk-imports them, and returns updated indexing status.
func (s *Service) ConfirmImport(ctx context.Context, user store.User, channels []takeout.Channel) (ConfirmImportResult, error) {
	if !s.allowAction(user.ID, "import", s.maxImports) {
		return ConfirmImportResult{}, ErrRateLimited
	}
	if len(channels) == 0 {
		return ConfirmImportResult{}, ErrNoChannels
	}

	inputs := make([]store.ChannelImportInput, 0, len(channels))
	seen := make(map[string]int, len(channels))
	for _, ch := range channels {
		id := strings.TrimSpace(ch.ID)
		if !takeout.IsValidChannelID(id) {
			return ConfirmImportResult{}, ErrInvalidChannelID
		}
		title := strings.TrimSpace(ch.Title)
		if idx, exists := seen[id]; exists {
			if inputs[idx].Title == "" && title != "" {
				inputs[idx].Title = title
			}
			continue
		}
		seen[id] = len(inputs)
		inputs = append(inputs, store.ChannelImportInput{
			ChannelID: id,
			Title:     title,
		})
	}

	ent := entitlements.Resolve(ctx, s.policy, userInfoFromStore(user))
	cap := ent.ChannelCap
	priority := ent.JobPriority
	targetYear := resolveTargetYear(user.SelectedYear)

	res, err := s.store.BulkImportSubscriptions(ctx, user.ID, inputs, cap, priority, targetYear)
	if err != nil {
		return ConfirmImportResult{}, err
	}

	status, err := s.store.GetUserIndexingStatus(ctx, user.ID)
	if err != nil {
		return ConfirmImportResult{}, err
	}

	return ConfirmImportResult{
		Cap:    cap,
		Import: res,
		Status: status,
	}, nil
}

// Subscribe subscribes user to channelID (optionally atomically swapping out
// swapRemoveChannelID) and enqueues a backfill job if the channel is not yet indexed.
func (s *Service) Subscribe(ctx context.Context, user store.User, channelID, title, swapRemoveChannelID string) (SubscribeResult, error) {
	if !s.allowAction(user.ID, "subscribe", s.maxSubscribes) {
		return SubscribeResult{}, ErrRateLimited
	}
	channelID = strings.TrimSpace(channelID)
	if !takeout.IsValidChannelID(channelID) {
		return SubscribeResult{}, ErrInvalidChannelID
	}

	swapRemoveChannelID = strings.TrimSpace(swapRemoveChannelID)
	if swapRemoveChannelID != "" && !takeout.IsValidChannelID(swapRemoveChannelID) {
		return SubscribeResult{}, ErrInvalidSwapChannelID
	}

	ent := entitlements.Resolve(ctx, s.policy, userInfoFromStore(user))
	cap := ent.ChannelCap
	if err := s.store.SwapSubscriptionWithCap(ctx, user.ID, channelID, strings.TrimSpace(title), swapRemoveChannelID, cap); err != nil {
		return SubscribeResult{}, err
	}

	ch, err := s.store.GetChannel(ctx, channelID)
	if err != nil {
		return SubscribeResult{}, err
	}
	shouldEnqueue := ch.IndexStatus == "pending" || ch.IndexStatus == "indexing" ||
		(ch.IndexStatus == "error" && ch.LastError != errChannelNotFound && s.now().Sub(ch.UpdatedAt) >= errorRequeueCooldown)
	if shouldEnqueue {
		if _, err := s.store.EnqueueIndexJob(ctx, channelID, "backfill", ent.JobPriority, resolveTargetYear(user.SelectedYear)); err != nil {
			return SubscribeResult{}, err
		}
	}

	status, err := s.store.GetUserIndexingStatus(ctx, user.ID)
	if err != nil {
		return SubscribeResult{}, err
	}

	return SubscribeResult{
		ChannelID: channelID,
		Cap:       cap,
		Status:    status,
	}, nil
}

// Unsubscribe removes user's subscription to channelID and returns updated indexing status.
func (s *Service) Unsubscribe(ctx context.Context, user store.User, channelID string) (store.IndexingStatus, error) {
	channelID = strings.TrimSpace(channelID)
	if !takeout.IsValidChannelID(channelID) {
		return store.IndexingStatus{}, ErrInvalidChannelID
	}
	if err := s.store.Unsubscribe(ctx, user.ID, channelID); err != nil {
		return store.IndexingStatus{}, err
	}
	return s.store.GetUserIndexingStatus(ctx, user.ID)
}

// Status returns the user's subscription cap, live indexing status summary, and channels.
func (s *Service) Status(ctx context.Context, user store.User) (StatusResult, error) {
	ent := entitlements.Resolve(ctx, s.policy, userInfoFromStore(user))
	cap := ent.ChannelCap
	status, err := s.store.GetUserIndexingStatus(ctx, user.ID)
	if err != nil {
		return StatusResult{}, err
	}
	subs, err := s.store.ListUserSubscriptions(ctx, user.ID)
	if err != nil {
		return StatusResult{}, err
	}

	channels := make([]SubscribedChannel, len(subs))
	for i, c := range subs {
		channels[i] = SubscribedChannel{
			ID:            c.ID,
			Title:         c.Title,
			ThumbnailURL:  c.ThumbnailURL,
			IndexStatus:   c.IndexStatus,
			VideoCount:    c.VideoCount,
			LastIndexedAt: c.LastIndexedAt,
		}
	}

	return StatusResult{
		Cap:        cap,
		UpgradeURL: ent.UpgradeURL,
		Status:     status,
		Channels:   channels,
	}, nil
}

func resolveTargetYear(selectedYear int16) int16 {
	if selectedYear == 0 {
		return timeproj.DefaultYear
	}
	return int16(timeproj.ClampYear(int(selectedYear)))
}
