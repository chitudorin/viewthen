package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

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
		if errors.Is(err, pgx.ErrNoRows) {
			return false, ErrNotFound
		}
		return false, err
	}

	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}
