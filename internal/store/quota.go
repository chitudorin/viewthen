package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

func dateOnlyUTC(t time.Time) time.Time {
	u := t.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
}

// TryConsumeQuota atomically adds units to the quota_usage row for date if the
// resulting total does not exceed limit. It returns whether consumption
// succeeded and the current total units used for that date.
func (s *Store) TryConsumeQuota(ctx context.Context, date time.Time, units, limit int) (bool, int, error) {
	if units < 0 {
		return false, 0, errors.New("try consume quota: units must be non-negative")
	}
	if limit <= 0 {
		used, err := s.GetQuotaUsage(ctx, date)
		return false, used, err
	}
	if units == 0 {
		used, err := s.GetQuotaUsage(ctx, date)
		return used <= limit, used, err
	}

	day := dateOnlyUTC(date)

	if _, err := s.pool.Exec(ctx, `
		INSERT INTO quota_usage (usage_date, units_used)
		VALUES ($1, 0)
		ON CONFLICT (usage_date) DO NOTHING
	`, day); err != nil {
		return false, 0, err
	}

	var updated int
	err := s.pool.QueryRow(ctx, `
		UPDATE quota_usage
		SET units_used = units_used + $2,
			updated_at = NOW()
		WHERE usage_date = $1
		  AND units_used + $2 <= $3
		RETURNING units_used
	`, day, units, limit).Scan(&updated)
	if err == nil {
		return true, updated, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return false, 0, err
	}

	used, err := s.GetQuotaUsage(ctx, day)
	if err != nil {
		return false, 0, err
	}
	return false, used, nil
}

// GetQuotaUsage returns the total YouTube API quota units recorded for date.
func (s *Store) GetQuotaUsage(ctx context.Context, date time.Time) (int, error) {
	day := dateOnlyUTC(date)
	var used int
	err := s.pool.QueryRow(ctx, `
		SELECT units_used FROM quota_usage WHERE usage_date = $1
	`, day).Scan(&used)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return used, nil
}
