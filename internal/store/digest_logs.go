package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// ErrDailyDigestAlreadyLogged indicates a daily digest log already exists for the user and date.
var ErrDailyDigestAlreadyLogged = errors.New("daily digest already logged for user and date")

// DigestLog records a daily or sample email digest delivery attempt.
type DigestLog struct {
	ID                int64
	UserID            int64
	DigestDate        time.Time
	Kind              string
	VideoCount        int
	Status            string
	ProviderMessageID string
	ErrorMessage      string
	SentAt            time.Time
}

// RecordDigestLog inserts a digest log entry for a user and UTC date.
func (s *Store) RecordDigestLog(ctx context.Context, entry DigestLog) (DigestLog, error) {
	day := dateOnlyUTC(entry.DigestDate)

	var out DigestLog
	err := s.pool.QueryRow(ctx, `
		INSERT INTO digest_logs (
			user_id,
			digest_date,
			kind,
			video_count,
			status,
			provider_message_id,
			error_message
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING id, user_id, digest_date, kind, video_count, status, provider_message_id, error_message, sent_at
	`,
		entry.UserID,
		day,
		entry.Kind,
		entry.VideoCount,
		entry.Status,
		entry.ProviderMessageID,
		entry.ErrorMessage,
	).Scan(
		&out.ID,
		&out.UserID,
		&out.DigestDate,
		&out.Kind,
		&out.VideoCount,
		&out.Status,
		&out.ProviderMessageID,
		&out.ErrorMessage,
		&out.SentAt,
	)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "idx_digest_logs_daily_unique" {
			return DigestLog{}, fmt.Errorf("%w: %v", ErrDailyDigestAlreadyLogged, err)
		}
		return DigestLog{}, err
	}
	return out, nil
}

// CountUserSamplesOnDate returns how many sent sample digests userID has on date.
func (s *Store) CountUserSamplesOnDate(ctx context.Context, userID int64, date time.Time) (int, error) {
	day := dateOnlyUTC(date)
	var count int
	err := s.pool.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM digest_logs
		WHERE user_id = $1
		  AND digest_date = $2
		  AND kind = 'sample'
		  AND status = 'sent'
	`, userID, day).Scan(&count)
	if err != nil {
		return 0, err
	}
	return count, nil
}

// HasDailyDigestLog reports whether userID already has a daily digest log entry on date.
func (s *Store) HasDailyDigestLog(ctx context.Context, userID int64, date time.Time) (bool, error) {
	day := dateOnlyUTC(date)
	var exists bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM digest_logs
			WHERE user_id = $1
			  AND digest_date = $2
			  AND kind = 'daily'
		)
	`, userID, day).Scan(&exists)
	if err != nil {
		return false, err
	}
	return exists, nil
}
