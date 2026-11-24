// Package indexer implements YouTube channel backfilling, rolling metadata
// refresh, similarity computation, and curated seed prewarming for ViewThen.
package indexer

import (
	"context"
	"errors"
	"time"
)

// ErrQuotaExhausted is returned when the daily YouTube API quota limit has been reached.
var ErrQuotaExhausted = errors.New("indexer: daily YouTube API quota exhausted")

// QuotaStore defines the store methods required by the quota guard.
type QuotaStore interface {
	TryConsumeQuota(ctx context.Context, date time.Time, units, limit int) (bool, int, error)
	GetQuotaUsage(ctx context.Context, date time.Time) (int, error)
}

func pacificLocation() *time.Location {
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		return time.FixedZone("PST", -8*3600)
	}
	return loc
}

// PacificQuotaDate returns the calendar date in America/Los_Angeles for now,
// normalized to midnight UTC for storage in the DATE-typed quota_usage table.
func PacificQuotaDate(now time.Time) time.Time {
	pt := now.In(pacificLocation())
	return time.Date(pt.Year(), pt.Month(), pt.Day(), 0, 0, 0, 0, time.UTC)
}

// NextPacificMidnight returns the next 00:00:00 in America/Los_Angeles after now,
// converted to UTC.
func NextPacificMidnight(now time.Time) time.Time {
	loc := pacificLocation()
	pt := now.In(loc)
	return time.Date(pt.Year(), pt.Month(), pt.Day()+1, 0, 0, 0, 0, loc).UTC()
}

// QuotaGuard enforces atomic daily YouTube Data API quota budgets anchored to Pacific Time.
type QuotaGuard struct {
	store      QuotaStore
	dailyLimit int
	now        func() time.Time
}

// NewQuotaGuard constructs a QuotaGuard using dailyLimit units per Pacific Time day.
func NewQuotaGuard(store QuotaStore, dailyLimit int, now func() time.Time) *QuotaGuard {
	if now == nil {
		now = time.Now
	}
	return &QuotaGuard{
		store:      store,
		dailyLimit: dailyLimit,
		now:        now,
	}
}

// Reserve atomically consumes units from today's Pacific Time quota budget.
// It returns ErrQuotaExhausted if the remaining budget is insufficient.
func (g *QuotaGuard) Reserve(ctx context.Context, units int) error {
	ok, _, err := g.store.TryConsumeQuota(ctx, PacificQuotaDate(g.now()), units, g.dailyLimit)
	if err != nil {
		return err
	}
	if !ok {
		return ErrQuotaExhausted
	}
	return nil
}

// NextReset returns the UTC timestamp when today's Pacific Time quota resets.
func (g *QuotaGuard) NextReset() time.Time {
	return NextPacificMidnight(g.now())
}
