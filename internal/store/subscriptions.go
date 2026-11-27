package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/chitudorin/viewthen/internal/timeproj"
)

const (
	// FreeChannelCap is the maximum subscribed channels on the free plan.
	FreeChannelCap = 20
	// ProChannelCap is the maximum subscribed channels on the pro plan.
	ProChannelCap = 500
)

// ChannelImportInput specifies a channel ID and optional title for bulk import.
type ChannelImportInput struct {
	ChannelID string
	Title     string
}

// ImportResult summarizes a BulkImportSubscriptions transaction.
type ImportResult struct {
	ImportedCount      int `json:"imported_count"`
	AlreadySubscribed  int `json:"already_subscribed"`
	JobsEnqueued       int `json:"jobs_enqueued"`
	TotalSubscriptions int `json:"total_subscriptions"`
}

// ChannelEraStat holds cached indexing status and 2009-2016 video upload counts for a channel.
type ChannelEraStat struct {
	ChannelID   string
	Title       string
	IndexStatus string
	Cached      bool
	YearCounts  map[int]int
	TotalEra    int
}

// IndexingStatus summarizes the indexing readiness across a user's subscriptions.
type IndexingStatus struct {
	Total    int    `json:"total"`
	Ready    int    `json:"ready"`
	Indexing int    `json:"indexing"`
	Pending  int    `json:"pending"`
	Skipped  int    `json:"skipped"`
	Failed   int    `json:"failed"`
	Summary  string `json:"summary"`
}

// CanUseProFeatures reports whether u has access to Pro features (either via plan or self-hosted mode).
func CanUseProFeatures(u User, selfHosted bool) bool {
	return selfHosted || strings.EqualFold(strings.TrimSpace(u.Plan), "pro")
}

// ChannelCapForUser returns the subscription cap for u (0 means unlimited when selfHosted is true).
func ChannelCapForUser(u User, selfHosted bool) int {
	if selfHosted {
		return 0
	}
	if strings.EqualFold(strings.TrimSpace(u.Plan), "pro") {
		return ProChannelCap
	}
	return FreeChannelCap
}

// PriorityForUser returns the backfill job priority for u (1 for pro, 2 for free).
func PriorityForUser(u User) int16 {
	if strings.EqualFold(strings.TrimSpace(u.Plan), "pro") {
		return 1
	}
	return 2
}

// ErrChannelCapReached indicates a user has reached their subscription limit.
var ErrChannelCapReached = errors.New("channel subscription cap reached")

// ChannelCapReachedError provides structured current and maximum subscription counts.
type ChannelCapReachedError struct {
	Current int
	Cap     int
}

// Error implements error.
func (e *ChannelCapReachedError) Error() string {
	return fmt.Sprintf("channel subscription cap reached (%d/%d)", e.Current, e.Cap)
}

// Unwrap allows errors.Is(err, ErrChannelCapReached) matching.
func (e *ChannelCapReachedError) Unwrap() error {
	return ErrChannelCapReached
}

// SubscribeWithCap subscribes userID to channelID while enforcing channelCap
// under a row lock on the user's record. A cap <= 0 means unlimited.
func (s *Store) SubscribeWithCap(ctx context.Context, userID int64, channelID string, channelCap int) error {
	if channelID == "" {
		return errors.New("subscribe: channel_id is required")
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	var lockedUserID int64
	if err := tx.QueryRow(ctx, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, userID).Scan(&lockedUserID); err != nil {
		return mapNotFound(err)
	}

	var alreadySubscribed bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM user_subscriptions WHERE user_id = $1 AND channel_id = $2
		)
	`, userID, channelID).Scan(&alreadySubscribed); err != nil {
		return err
	}
	if alreadySubscribed {
		return tx.Commit(ctx)
	}

	if channelCap > 0 {
		var current int
		if err := tx.QueryRow(ctx, `
			SELECT COUNT(*) FROM user_subscriptions WHERE user_id = $1
		`, userID).Scan(&current); err != nil {
			return err
		}
		if current >= channelCap {
			return &ChannelCapReachedError{Current: current, Cap: channelCap}
		}
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO user_subscriptions (user_id, channel_id)
		VALUES ($1, $2)
		ON CONFLICT DO NOTHING
	`, userID, channelID); err != nil {
		return err
	}

	return tx.Commit(ctx)
}

// SwapSubscriptionWithCap atomically subscribes userID to addChannelID (creating a
// pending stub channel row if needed) while optionally removing removeChannelID and
// enforcing channelCap under a user row lock.
func (s *Store) SwapSubscriptionWithCap(ctx context.Context, userID int64, addChannelID, addTitle, removeChannelID string, channelCap int) error {
	addChannelID = strings.TrimSpace(addChannelID)
	addTitle = strings.TrimSpace(addTitle)
	removeChannelID = strings.TrimSpace(removeChannelID)
	if addChannelID == "" {
		return errors.New("swap subscription: add channel_id is required")
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	var lockedUserID int64
	if err := tx.QueryRow(ctx, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, userID).Scan(&lockedUserID); err != nil {
		return mapNotFound(err)
	}

	var alreadySubscribed bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM user_subscriptions WHERE user_id = $1 AND channel_id = $2
		)
	`, userID, addChannelID).Scan(&alreadySubscribed); err != nil {
		return err
	}

	if removeChannelID != "" && removeChannelID != addChannelID {
		if _, err := tx.Exec(ctx, `
			DELETE FROM user_subscriptions WHERE user_id = $1 AND channel_id = $2
		`, userID, removeChannelID); err != nil {
			return err
		}
	}

	if !alreadySubscribed && channelCap > 0 {
		var current int
		if err := tx.QueryRow(ctx, `
			SELECT COUNT(*) FROM user_subscriptions WHERE user_id = $1
		`, userID).Scan(&current); err != nil {
			return err
		}
		if current >= channelCap {
			return &ChannelCapReachedError{Current: current, Cap: channelCap}
		}
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO channels (id, title, index_status)
		VALUES ($1, $2, 'pending')
		ON CONFLICT (id) DO UPDATE SET
			title = CASE WHEN channels.title = '' AND EXCLUDED.title <> '' THEN EXCLUDED.title ELSE channels.title END,
			updated_at = NOW()
	`, addChannelID, addTitle); err != nil {
		return err
	}

	if !alreadySubscribed {
		if _, err := tx.Exec(ctx, `
			INSERT INTO user_subscriptions (user_id, channel_id)
			VALUES ($1, $2)
			ON CONFLICT DO NOTHING
		`, userID, addChannelID); err != nil {
			return err
		}
	}

	return tx.Commit(ctx)
}

// BulkImportSubscriptions atomically validates channelCap under a user row lock,
// upserts stub channels for missing rows, inserts user_subscriptions, and enqueues
// backfill jobs for pending/indexing/error channels.
func (s *Store) BulkImportSubscriptions(ctx context.Context, userID int64, inputs []ChannelImportInput, channelCap int, priority, targetYear int16) (ImportResult, error) {
	if priority != 1 && priority != 2 {
		priority = 2
	}
	if !timeproj.ValidYear(int(targetYear)) {
		targetYear = timeproj.DefaultYear
	}

	unique := make([]ChannelImportInput, 0, len(inputs))
	seen := make(map[string]int, len(inputs))
	for _, in := range inputs {
		id := strings.TrimSpace(in.ChannelID)
		if id == "" {
			continue
		}
		title := strings.TrimSpace(in.Title)
		if idx, exists := seen[id]; exists {
			if unique[idx].Title == "" && title != "" {
				unique[idx].Title = title
			}
			continue
		}
		seen[id] = len(unique)
		unique = append(unique, ChannelImportInput{ChannelID: id, Title: title})
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ImportResult{}, err
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	var lockedUserID int64
	if err := tx.QueryRow(ctx, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, userID).Scan(&lockedUserID); err != nil {
		return ImportResult{}, mapNotFound(err)
	}

	rows, err := tx.Query(ctx, `SELECT channel_id FROM user_subscriptions WHERE user_id = $1`, userID)
	if err != nil {
		return ImportResult{}, err
	}
	existing := make(map[string]struct{})
	for rows.Next() {
		var cid string
		if err := rows.Scan(&cid); err != nil {
			rows.Close()
			return ImportResult{}, err
		}
		existing[cid] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return ImportResult{}, err
	}
	rows.Close()

	currentCount := len(existing)
	toAdd := make([]ChannelImportInput, 0, len(unique))
	alreadySubscribed := 0
	allIDs := make([]string, 0, len(unique))
	for _, in := range unique {
		allIDs = append(allIDs, in.ChannelID)
		if _, ok := existing[in.ChannelID]; ok {
			alreadySubscribed++
			continue
		}
		toAdd = append(toAdd, in)
	}

	if channelCap > 0 && currentCount+len(toAdd) > channelCap {
		return ImportResult{}, &ChannelCapReachedError{Current: currentCount, Cap: channelCap}
	}

	if len(toAdd) > 0 {
		addIDs := make([]string, len(toAdd))
		addTitles := make([]string, len(toAdd))
		for i, in := range toAdd {
			addIDs[i] = in.ChannelID
			addTitles[i] = in.Title
		}

		if _, err := tx.Exec(ctx, `
			INSERT INTO channels (id, title, index_status)
			SELECT id, title, 'pending'
			FROM UNNEST($1::text[], $2::text[]) AS t(id, title)
			ON CONFLICT (id) DO UPDATE SET
				title = CASE WHEN channels.title = '' AND EXCLUDED.title <> '' THEN EXCLUDED.title ELSE channels.title END,
				updated_at = NOW()
		`, addIDs, addTitles); err != nil {
			return ImportResult{}, err
		}

		if _, err := tx.Exec(ctx, `
			INSERT INTO user_subscriptions (user_id, channel_id)
			SELECT $1, id FROM UNNEST($2::text[]) AS id
			ON CONFLICT DO NOTHING
		`, userID, addIDs); err != nil {
			return ImportResult{}, err
		}
	}

	jobsEnqueued := 0
	if len(allIDs) > 0 {
		tag, err := tx.Exec(ctx, `
			INSERT INTO index_jobs (channel_id, job_type, priority, target_year, status)
			SELECT c.id, 'backfill', $2, $3, 'queued'
			FROM channels c
			WHERE c.id = ANY($1::text[])
			  AND c.index_status IN ('pending', 'indexing', 'error')
			ON CONFLICT (channel_id, job_type) WHERE status IN ('queued', 'running')
			DO UPDATE SET
				priority = LEAST(index_jobs.priority, EXCLUDED.priority),
				target_year = LEAST(index_jobs.target_year, EXCLUDED.target_year),
				updated_at = NOW()
		`, allIDs, priority, targetYear)
		if err != nil {
			return ImportResult{}, err
		}
		jobsEnqueued = int(tag.RowsAffected())
	}

	if err := tx.Commit(ctx); err != nil {
		return ImportResult{}, err
	}

	return ImportResult{
		ImportedCount:      len(toAdd),
		AlreadySubscribed:  alreadySubscribed,
		JobsEnqueued:       jobsEnqueued,
		TotalSubscriptions: currentCount + len(toAdd),
	}, nil
}

// PreviewChannelEraStats returns cached channel status and per-year 2009-2016 upload
// counts for the requested channelIDs.
func (s *Store) PreviewChannelEraStats(ctx context.Context, channelIDs []string) (map[string]ChannelEraStat, error) {
	seen := make(map[string]struct{}, len(channelIDs))
	uniqueIDs := make([]string, 0, len(channelIDs))
	for _, id := range channelIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		uniqueIDs = append(uniqueIDs, id)
	}

	out := make(map[string]ChannelEraStat, len(uniqueIDs))
	if len(uniqueIDs) == 0 {
		return out, nil
	}

	cRows, err := s.pool.Query(ctx, `
		SELECT id, title, index_status
		FROM channels
		WHERE id = ANY($1::text[])
	`, uniqueIDs)
	if err != nil {
		return nil, err
	}
	defer cRows.Close()

	for cRows.Next() {
		var stat ChannelEraStat
		if err := cRows.Scan(&stat.ChannelID, &stat.Title, &stat.IndexStatus); err != nil {
			return nil, err
		}
		stat.YearCounts = make(map[int]int)
		stat.Cached = isCachedIndexStatus(stat.IndexStatus)
		out[stat.ChannelID] = stat
	}
	if err := cRows.Err(); err != nil {
		return nil, err
	}

	vRows, err := s.pool.Query(ctx, `
		SELECT channel_id, published_year, COUNT(*)
		FROM videos
		WHERE channel_id = ANY($1::text[])
		  AND published_year BETWEEN $2 AND $3
		GROUP BY channel_id, published_year
	`, uniqueIDs, timeproj.MinYear, timeproj.MaxYear())
	if err != nil {
		return nil, err
	}
	defer vRows.Close()

	for vRows.Next() {
		var channelID string
		var year int
		var count int
		if err := vRows.Scan(&channelID, &year, &count); err != nil {
			return nil, err
		}
		stat, ok := out[channelID]
		if !ok {
			stat = ChannelEraStat{
				ChannelID:  channelID,
				YearCounts: make(map[int]int),
			}
		}
		stat.YearCounts[year] = count
		stat.TotalEra += count
		if count > 0 {
			stat.Cached = true
		}
		out[channelID] = stat
	}
	if err := vRows.Err(); err != nil {
		return nil, err
	}

	return out, nil
}

func isCachedIndexStatus(status string) bool {
	switch status {
	case "ready", "skipped_post_era", "skipped_mega":
		return true
	default:
		return false
	}
}

// GetUserIndexingStatus returns live indexing counts and a formatted summary string
// across userID's subscribed channels.
func (s *Store) GetUserIndexingStatus(ctx context.Context, userID int64) (IndexingStatus, error) {
	var st IndexingStatus
	err := s.pool.QueryRow(ctx, `
		SELECT
			COUNT(*) AS total,
			COUNT(*) FILTER (WHERE c.index_status = 'ready') AS ready,
			COUNT(*) FILTER (WHERE c.index_status = 'indexing') AS indexing,
			COUNT(*) FILTER (WHERE c.index_status = 'pending') AS pending,
			COUNT(*) FILTER (WHERE c.index_status IN ('skipped_post_era', 'skipped_mega')) AS skipped,
			COUNT(*) FILTER (WHERE c.index_status = 'error') AS failed
		FROM user_subscriptions us
		JOIN channels c ON c.id = us.channel_id
		WHERE us.user_id = $1
	`, userID).Scan(&st.Total, &st.Ready, &st.Indexing, &st.Pending, &st.Skipped, &st.Failed)
	if err != nil {
		return IndexingStatus{}, err
	}

	parts := []string{fmt.Sprintf("%d of %d ready", st.Ready, st.Total)}
	if st.Indexing > 0 {
		parts = append(parts, fmt.Sprintf("%d indexing", st.Indexing))
	}
	if st.Pending > 0 {
		parts = append(parts, fmt.Sprintf("%d pending", st.Pending))
	}
	if st.Skipped > 0 {
		parts = append(parts, fmt.Sprintf("%d skipped", st.Skipped))
	}
	if st.Failed > 0 {
		parts = append(parts, fmt.Sprintf("%d failed", st.Failed))
	}
	st.Summary = strings.Join(parts, ", ")
	return st, nil
}

// Unsubscribe removes userID's subscription to channelID.
func (s *Store) Unsubscribe(ctx context.Context, userID int64, channelID string) error {
	_, err := s.pool.Exec(ctx, `
		DELETE FROM user_subscriptions WHERE user_id = $1 AND channel_id = $2
	`, userID, channelID)
	return err
}

// ListUserSubscriptions returns all channels subscribed by userID.
func (s *Store) ListUserSubscriptions(ctx context.Context, userID int64) ([]Channel, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT
			c.id,
			c.title,
			c.uploads_playlist_id,
			c.thumbnail_url,
			c.country,
			c.default_language,
			c.topic_categories,
			c.published_at,
			c.video_count,
			c.subscriber_count,
			c.is_curated_seed,
			c.index_status,
			c.next_page_token,
			c.pages_fetched,
			c.last_indexed_at,
			c.metadata_refreshed_at,
			c.last_error,
			c.created_at,
			c.updated_at
		FROM user_subscriptions us
		JOIN channels c ON c.id = us.channel_id
		WHERE us.user_id = $1
		ORDER BY us.created_at ASC, c.id ASC
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Channel
	for rows.Next() {
		c, err := scanChannel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// SetWatchState upserts the watched and hidden flags for a user's video.
func (s *Store) SetWatchState(ctx context.Context, userID int64, videoID string, watched, hidden bool) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO watch_state (user_id, video_id, watched, hidden, updated_at)
		VALUES ($1, $2, $3, $4, NOW())
		ON CONFLICT (user_id, video_id) DO UPDATE SET
			watched = EXCLUDED.watched,
			hidden = EXCLUDED.hidden,
			updated_at = NOW()
	`, userID, videoID, watched, hidden)
	return err
}

// ToggleWatchLater adds or removes a video from the user's watch_later queue,
// returning true when the video is now in the queue and false when removed.
func (s *Store) ToggleWatchLater(ctx context.Context, userID int64, videoID string) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	var lockedUserID int64
	if err := tx.QueryRow(ctx, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, userID).Scan(&lockedUserID); err != nil {
		return false, mapNotFound(err)
	}

	tag, err := tx.Exec(ctx, `
		DELETE FROM watch_later WHERE user_id = $1 AND video_id = $2
	`, userID, videoID)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() > 0 {
		if err := tx.Commit(ctx); err != nil {
			return false, err
		}
		return false, nil
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO watch_later (user_id, video_id) VALUES ($1, $2)
	`, userID, videoID); err != nil {
		return false, err
	}

	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}
