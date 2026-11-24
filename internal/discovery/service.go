// Package discovery implements pure-Postgres 3-slot channel discovery ("Also uploaded on ...").
package discovery

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/chitudorin/viewthen/internal/timeproj"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// DefaultCooldownDays is the default cooldown window before a discovered channel can reappear.
	DefaultCooldownDays = 21
	// MinCooldownDays is the minimum configurable impression cooldown window.
	MinCooldownDays = 14
	// MaxCooldownDays is the maximum configurable impression cooldown window.
	MaxCooldownDays = 30
	// MaxSlots is the fixed number of discovery cards shown in the bottom shelf.
	MaxSlots = 3
	// MinSimilaritySharedUsers is the minimum shared subscribers required to use Ochiai similarity.
	MinSimilaritySharedUsers = 5
)

// Config configures the discovery Service.
type Config struct {
	Pool         *pgxpool.Pool
	CooldownDays int
	Now          func() time.Time
}

// Recommendation represents one discovered video/channel card for the 3-slot shelf.
type Recommendation struct {
	VideoID             string
	VideoTitle          string
	PublishedAt         time.Time
	DurationSeconds     int
	ViewCount           int64
	ChannelID           string
	ChannelTitle        string
	ChannelThumbnailURL string
	Country             string
	DefaultLanguage     string
	TopicCategories     []string
	Score               float64
	TopicOverlap        int
	CountryMatch        bool
	LanguageMatch       bool
	OchiaiScore         float64
	FallbackDay         bool
	Reason              string
}

// Service computes 3-slot channel recommendations using only cached Postgres data.
type Service struct {
	pool         *pgxpool.Pool
	cooldownDays int
	now          func() time.Time
}

// NewService constructs a discovery Service with clamped cooldown settings (14-30 days, default 21).
func NewService(cfg Config) (*Service, error) {
	if cfg.Pool == nil {
		return nil, errors.New("discovery: pool is required")
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Service{
		pool:         cfg.Pool,
		cooldownDays: ClampCooldownDays(cfg.CooldownDays),
		now:          nowFn,
	}, nil
}

// ClampCooldownDays normalizes cooldownDays to [14, 30], using DefaultCooldownDays (21) for 0.
func ClampCooldownDays(cooldownDays int) int {
	if cooldownDays == 0 {
		return DefaultCooldownDays
	}
	if cooldownDays < MinCooldownDays {
		return MinCooldownDays
	}
	if cooldownDays > MaxCooldownDays {
		return MaxCooldownDays
	}
	return cooldownDays
}

// CooldownDays returns the configured cooldown window in days.
func (s *Service) CooldownDays() int {
	return s.cooldownDays
}

type ymd struct {
	year  int16
	month int16
	day   int16
}

type candidateQueryParams struct {
	userID      int64
	cutoff      time.Time
	dates       []ymd
	excludeIDs  []string
	limit       int
	fallbackDay bool
}

// Recommend returns up to 3 unsubscribed channels that uploaded on the projected date
// (with ±1 day same-year fallback only when fewer than 3 exact-day candidates exist),
// ranked by country/language match, topic overlap, and Ochiai similarity (shared_users >= 5),
// and records returned channel impressions into discovery_impressions.
func (s *Service) Recommend(ctx context.Context, userID int64, projected timeproj.ProjectedDate) ([]Recommendation, error) {
	return s.recommend(ctx, userID, projected, true)
}

// Preview returns the same up to 3 unsubscribed channel recommendations as Recommend
// without recording impressions into discovery_impressions, preserving cooldown windows.
func (s *Service) Preview(ctx context.Context, userID int64, projected timeproj.ProjectedDate) ([]Recommendation, error) {
	return s.recommend(ctx, userID, projected, false)
}

func (s *Service) recommend(ctx context.Context, userID int64, projected timeproj.ProjectedDate, recordImpressions bool) ([]Recommendation, error) {
	if userID <= 0 {
		return nil, errors.New("discovery: valid userID is required")
	}
	if projected.Year == 0 || projected.Month == 0 || projected.Day == 0 {
		return nil, errors.New("discovery: valid projected date is required")
	}

	nowUTC := s.now().UTC()
	cutoff := nowUTC.AddDate(0, 0, -s.cooldownDays)

	txOpts := pgx.TxOptions{AccessMode: pgx.ReadOnly}
	if recordImpressions {
		txOpts.AccessMode = pgx.ReadWrite
	}
	tx, err := s.pool.BeginTx(ctx, txOpts)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	exactDates := []ymd{{
		year:  int16(projected.Year),
		month: int16(projected.Month),
		day:   int16(projected.Day),
	}}

	results, err := queryCandidates(ctx, tx, candidateQueryParams{
		userID:      userID,
		cutoff:      cutoff,
		dates:       exactDates,
		excludeIDs:  nil,
		limit:       MaxSlots,
		fallbackDay: false,
	})
	if err != nil {
		return nil, fmt.Errorf("discovery exact query: %w", err)
	}

	if len(results) < MaxSlots {
		fallbackDates := sameYearAdjacentDates(projected)
		if len(fallbackDates) > 0 {
			excludeIDs := make([]string, len(results))
			for i, rec := range results {
				excludeIDs[i] = rec.ChannelID
			}
			more, err := queryCandidates(ctx, tx, candidateQueryParams{
				userID:      userID,
				cutoff:      cutoff,
				dates:       fallbackDates,
				excludeIDs:  excludeIDs,
				limit:       MaxSlots - len(results),
				fallbackDay: true,
			})
			if err != nil {
				return nil, fmt.Errorf("discovery fallback query: %w", err)
			}
			results = append(results, more...)
		}
	}

	if recordImpressions && len(results) > 0 {
		shownChannelIDs := make([]string, len(results))
		for i, rec := range results {
			shownChannelIDs[i] = rec.ChannelID
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO discovery_impressions (user_id, channel_id, shown_at)
			SELECT $1, cid, $2
			FROM UNNEST($3::text[]) AS cid
			ON CONFLICT (user_id, channel_id) DO UPDATE SET
				shown_at = EXCLUDED.shown_at
		`, userID, nowUTC, shownChannelIDs); err != nil {
			return nil, fmt.Errorf("discovery record impressions: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return results, nil
}

func sameYearAdjacentDates(projected timeproj.ProjectedDate) []ymd {
	base := projected.LocalDate
	if base.IsZero() {
		base = time.Date(projected.Year, projected.Month, projected.Day, 0, 0, 0, 0, time.UTC)
	}
	var out []ymd
	for _, offset := range []int{-1, 1} {
		d := base.AddDate(0, 0, offset)
		if d.Year() == projected.Year {
			out = append(out, ymd{
				year:  int16(d.Year()),
				month: int16(d.Month()),
				day:   int16(d.Day()),
			})
		}
	}
	return out
}

func queryCandidates(ctx context.Context, tx pgx.Tx, p candidateQueryParams) ([]Recommendation, error) {
	if p.limit <= 0 || len(p.dates) == 0 {
		return nil, nil
	}
	years := make([]int16, len(p.dates))
	months := make([]int16, len(p.dates))
	days := make([]int16, len(p.dates))
	for i, d := range p.dates {
		years[i] = d.year
		months[i] = d.month
		days[i] = d.day
	}
	excludeIDs := p.excludeIDs
	if excludeIDs == nil {
		excludeIDs = []string{}
	}

	rows, err := tx.Query(ctx, `
		WITH user_subs AS (
			SELECT
				c.id,
				LOWER(c.country) AS country,
				LOWER(c.default_language) AS lang,
				c.topic_categories
			FROM user_subscriptions us
			JOIN channels c ON c.id = us.channel_id
			WHERE us.user_id = $1
		),
		user_countries AS (
			SELECT DISTINCT country FROM user_subs WHERE country <> ''
		),
		user_langs AS (
			SELECT DISTINCT lang FROM user_subs WHERE lang <> ''
		),
		user_topics AS (
			SELECT DISTINCT t AS topic
			FROM user_subs, UNNEST(user_subs.topic_categories) AS t
			WHERE t <> ''
		),
		target_dates AS (
			SELECT y, m, d
			FROM UNNEST($2::smallint[], $3::smallint[], $4::smallint[]) AS td(y, m, d)
		),
		best_video_per_channel AS (
			SELECT DISTINCT ON (v.channel_id)
				v.id AS video_id,
				v.title AS video_title,
				v.published_at,
				v.duration_seconds,
				v.view_count,
				c.id AS channel_id,
				c.title AS channel_title,
				c.thumbnail_url AS channel_thumbnail_url,
				c.country,
				c.default_language,
				c.topic_categories
			FROM videos v
			JOIN target_dates td
			  ON v.published_year = td.y
			 AND v.published_month = td.m
			 AND v.published_day = td.d
			JOIN channels c ON c.id = v.channel_id
			WHERE NOT EXISTS (
				SELECT 1 FROM user_subscriptions us
				WHERE us.user_id = $1 AND us.channel_id = c.id
			)
			  AND NOT EXISTS (
				SELECT 1 FROM discovery_impressions di
				WHERE di.user_id = $1 AND di.channel_id = c.id AND di.shown_at > $5
			)
			  AND NOT EXISTS (
				SELECT 1 FROM watch_state ws
				WHERE ws.user_id = $1 AND ws.video_id = v.id AND ws.hidden = TRUE
			)
			  AND c.id <> ALL($6::text[])
			ORDER BY v.channel_id, v.view_count DESC, v.published_at DESC, v.id ASC
		),
		scored AS (
			SELECT
				b.*,
				(b.country <> '' AND EXISTS (SELECT 1 FROM user_countries uc WHERE uc.country = LOWER(b.country))) AS country_match,
				(b.default_language <> '' AND EXISTS (SELECT 1 FROM user_langs ul WHERE ul.lang = LOWER(b.default_language))) AS lang_match,
				COALESCE((
					SELECT COUNT(*)::INT
					FROM (
						SELECT UNNEST(b.topic_categories)
						INTERSECT
						SELECT topic FROM user_topics
					) ov
				), 0) AS topic_overlap,
				COALESCE((
					SELECT MAX(cs.ochiai_score)
					FROM channel_similarities cs
					JOIN user_subs us
					  ON ((cs.channel_a = us.id AND cs.channel_b = b.channel_id)
					   OR (cs.channel_b = us.id AND cs.channel_a = b.channel_id))
					WHERE cs.shared_users >= $7
				), 0.0) AS ochiai_score
			FROM best_video_per_channel b
		)
		SELECT
			video_id,
			video_title,
			published_at,
			duration_seconds,
			view_count,
			channel_id,
			channel_title,
			channel_thumbnail_url,
			country,
			default_language,
			topic_categories,
			country_match,
			lang_match,
			topic_overlap,
			ochiai_score,
			(
				(ochiai_score * 10.0)
				+ (topic_overlap::DOUBLE PRECISION * 2.0)
				+ (CASE WHEN country_match THEN 1.5 ELSE 0.0 END)
				+ (CASE WHEN lang_match THEN 1.5 ELSE 0.0 END)
			) AS total_score
		FROM scored
		ORDER BY total_score DESC, view_count DESC, published_at DESC, channel_id ASC
		LIMIT $8
	`, p.userID, years, months, days, p.cutoff, excludeIDs, MinSimilaritySharedUsers, p.limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Recommendation
	for rows.Next() {
		var rec Recommendation
		if err := rows.Scan(
			&rec.VideoID,
			&rec.VideoTitle,
			&rec.PublishedAt,
			&rec.DurationSeconds,
			&rec.ViewCount,
			&rec.ChannelID,
			&rec.ChannelTitle,
			&rec.ChannelThumbnailURL,
			&rec.Country,
			&rec.DefaultLanguage,
			&rec.TopicCategories,
			&rec.CountryMatch,
			&rec.LanguageMatch,
			&rec.TopicOverlap,
			&rec.OchiaiScore,
			&rec.Score,
		); err != nil {
			return nil, err
		}
		if rec.TopicCategories == nil {
			rec.TopicCategories = []string{}
		}
		rec.FallbackDay = p.fallbackDay
		rec.Reason = buildReason(rec)
		out = append(out, rec)
	}
	return out, rows.Err()
}

func buildReason(rec Recommendation) string {
	switch {
	case rec.OchiaiScore > 0:
		return "Similar to channels you follow"
	case rec.TopicOverlap > 0:
		return "Same topic"
	case rec.CountryMatch || rec.LanguageMatch:
		return "Matches your channels"
	case rec.FallbackDay:
		return "Uploaded " + rec.PublishedAt.UTC().Format("Jan 2, 2006")
	default:
		return "Uploaded on this day"
	}
}
