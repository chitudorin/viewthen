package store

import (
	"context"
	"errors"
	"time"
)

// Session represents a persisted browser session keyed by its SHA-256 hex token hash.
type Session struct {
	ID        string
	UserID    int64
	ExpiresAt time.Time
	CreatedAt time.Time
}

// CreateSession stores a new session record for userID.
func (s *Store) CreateSession(ctx context.Context, id string, userID int64, expiresAt time.Time) (Session, error) {
	if id == "" {
		return Session{}, errors.New("create session: id is required")
	}

	var sess Session
	err := s.pool.QueryRow(ctx, `
		INSERT INTO sessions (id, user_id, expires_at)
		VALUES ($1, $2, $3)
		RETURNING id, user_id, expires_at, created_at
	`, id, userID, expiresAt).Scan(&sess.ID, &sess.UserID, &sess.ExpiresAt, &sess.CreatedAt)
	if err != nil {
		return Session{}, err
	}
	return sess, nil
}

// GetSessionUser returns the User associated with an unexpired session ID.
func (s *Store) GetSessionUser(ctx context.Context, sessionID string) (User, error) {
	if sessionID == "" {
		return User{}, ErrNotFound
	}

	row := s.pool.QueryRow(ctx, `
		SELECT
			u.id,
			COALESCE(u.google_sub, ''),
			u.email,
			u.display_name,
			u.avatar_url,
			u.plan,
			u.selected_year,
			u.timezone,
			u.digest_enabled,
			u.digest_hour,
			u.rss_token,
			u.last_active_at,
			u.digest_paused_at,
			u.replay_start_date,
			u.replay_anchor_date,
			u.created_at,
			u.updated_at
		FROM sessions s
		JOIN users u ON u.id = s.user_id
		WHERE s.id = $1 AND s.expires_at > NOW()
	`, sessionID)
	return scanUser(row)
}

// DeleteSession removes a session by ID.
func (s *Store) DeleteSession(ctx context.Context, sessionID string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE id = $1`, sessionID)
	return err
}

// DeleteExpiredSessions deletes all expired sessions and returns the count removed.
func (s *Store) DeleteExpiredSessions(ctx context.Context) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE expires_at <= NOW()`)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
