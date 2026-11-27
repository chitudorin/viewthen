package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/chitudorin/viewthen/internal/timeproj"
)

// FeedVideo represents a video joined with channel metadata and per-user watch state.
type FeedVideo struct {
	ID                  string
	ChannelID           string
	ChannelTitle        string
	ChannelThumbnailURL string
	Title               string
	PublishedAt         time.Time
	PublishedYear       int16
	PublishedMonth      int16
	PublishedDay        int16
	DurationSeconds     int
	Definition          string
	HasCaptions         bool
	ViewCount           int64
	IsTrendingPick      bool
	Watched             bool
	Hidden              bool
	InWatchLater        bool
}

// YearChannel summarizes a channel's cached activity within a target year.
type YearChannel struct {
	ID           string
	Title        string
	ThumbnailURL string
	VideoCount   int
	TopViewCount int64
}

// FeedQuery configures ListUserFeedVideos.
type FeedQuery struct {
	UserID      int64
	StartUTC    time.Time
	EndUTC      time.Time
	ChannelCap  int
	Filter      string // "all" (default), "unwatched", "watch-later"
	ChannelID   string
	SearchQuery string
	Limit       int
}

// ListPublicTrendingVideos returns public videos for projected's year, prioritizing
// uploads on the exact projected calendar date, then the 7-day rolling window ending
// on that date, then earlier uploads from that year (promoting channel diversity).
func (s *Store) ListPublicTrendingVideos(ctx context.Context, projected timeproj.ProjectedDate, limit int) ([]FeedVideo, error) {
	if projected.Year < timeproj.MinYear || projected.Year > timeproj.MaxYear() {
		return nil, fmt.Errorf("list public trending videos: invalid year %d", projected.Year)
	}
	if projected.Month < time.January || projected.Month > time.December || projected.Day < 1 || projected.Day > 31 {
		return nil, fmt.Errorf("list public trending videos: invalid projected date (%d-%d-%d)", projected.Year, projected.Month, projected.Day)
	}
	if limit <= 0 {
		limit = 16
	}

	localBase := projected.LocalDate
	if localBase.IsZero() {
		localBase = time.Date(projected.Year, projected.Month, projected.Day, 0, 0, 0, 0, time.UTC)
	}
	weekStart := localBase.AddDate(0, 0, -6).UTC()
	weekEnd := projected.EndUTC.UTC()
	if weekEnd.IsZero() {
		weekEnd = time.Date(projected.Year, projected.Month, projected.Day, 23, 59, 59, 999999999, time.UTC)
	}

	rows, err := s.pool.Query(ctx, `
		WITH ranked AS (
			SELECT
				v.id,
				v.channel_id,
				c.title AS channel_title,
				c.thumbnail_url AS channel_thumbnail_url,
				v.title,
				v.published_at,
				v.published_year,
				v.published_month,
				v.published_day,
				v.duration_seconds,
				v.definition,
				v.has_captions,
				v.view_count,
				v.is_trending_pick,
				CASE
					WHEN v.published_month = $2 AND v.published_day = $3 THEN 0
					WHEN v.published_at >= $4 AND v.published_at <= $5 THEN 1
					WHEN v.published_at < $4 THEN 2
					ELSE 3
				END AS window_tier,
				ROW_NUMBER() OVER (
					PARTITION BY v.channel_id
					ORDER BY
						CASE
							WHEN v.published_month = $2 AND v.published_day = $3 THEN 0
							WHEN v.published_at >= $4 AND v.published_at <= $5 THEN 1
							WHEN v.published_at < $4 THEN 2
							ELSE 3
						END ASC,
						v.is_trending_pick DESC,
						v.view_count DESC,
						v.published_at DESC,
						v.id ASC
				) AS chan_rank
			FROM videos v
			JOIN channels c ON c.id = v.channel_id
			WHERE v.published_year = $1
		)
		SELECT
			id,
			channel_id,
			channel_title,
			channel_thumbnail_url,
			title,
			published_at,
			published_year,
			published_month,
			published_day,
			duration_seconds,
			definition,
			has_captions,
			view_count,
			is_trending_pick
		FROM ranked
		ORDER BY
			window_tier ASC,
			CASE WHEN chan_rank = 1 THEN 0 ELSE 1 END ASC,
			is_trending_pick DESC,
			view_count DESC,
			published_at DESC,
			id ASC
		LIMIT $6
	`, int16(projected.Year), int16(projected.Month), int16(projected.Day), weekStart, weekEnd, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []FeedVideo
	for rows.Next() {
		var fv FeedVideo
		if err := rows.Scan(
			&fv.ID,
			&fv.ChannelID,
			&fv.ChannelTitle,
			&fv.ChannelThumbnailURL,
			&fv.Title,
			&fv.PublishedAt,
			&fv.PublishedYear,
			&fv.PublishedMonth,
			&fv.PublishedDay,
			&fv.DurationSeconds,
			&fv.Definition,
			&fv.HasCaptions,
			&fv.ViewCount,
			&fv.IsTrendingPick,
		); err != nil {
			return nil, err
		}
		out = append(out, fv)
	}
	return out, rows.Err()
}

// ListActiveChannelsForYear returns channels with cached uploads in projected's year,
// prioritizing channels active in projected's 7-day window and ordered by peak views and video count.
func (s *Store) ListActiveChannelsForYear(ctx context.Context, projected timeproj.ProjectedDate, limit int) ([]YearChannel, error) {
	if projected.Year < timeproj.MinYear || projected.Year > timeproj.MaxYear() {
		return nil, fmt.Errorf("list active channels for year: invalid year %d", projected.Year)
	}
	if limit <= 0 {
		limit = 8
	}

	localBase := projected.LocalDate
	if localBase.IsZero() {
		month := projected.Month
		if month < time.January || month > time.December {
			month = time.January
		}
		day := projected.Day
		if day < 1 || day > 31 {
			day = 1
		}
		localBase = time.Date(projected.Year, month, day, 0, 0, 0, 0, time.UTC)
	}
	winStart := localBase.AddDate(0, 0, -6).UTC()
	winEnd := projected.EndUTC.UTC()
	if winEnd.IsZero() {
		winEnd = time.Date(localBase.Year(), localBase.Month(), localBase.Day(), 23, 59, 59, 999999999, time.UTC)
	}

	rows, err := s.pool.Query(ctx, `
		SELECT
			c.id,
			c.title,
			c.thumbnail_url,
			COUNT(v.id)::int AS year_video_count,
			COALESCE(MAX(v.view_count), 0) AS top_view_count
		FROM channels c
		JOIN videos v ON v.channel_id = c.id
		WHERE v.published_year = $1
		GROUP BY c.id, c.title, c.thumbnail_url
		ORDER BY
			BOOL_OR(v.published_at >= $2 AND v.published_at <= $3) DESC,
			BOOL_OR(v.is_trending_pick) DESC,
			COALESCE(MAX(v.view_count), 0) DESC,
			COUNT(v.id) DESC,
			c.id ASC
		LIMIT $4
	`, int16(projected.Year), winStart, winEnd, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []YearChannel
	for rows.Next() {
		var yc YearChannel
		if err := rows.Scan(&yc.ID, &yc.Title, &yc.ThumbnailURL, &yc.VideoCount, &yc.TopViewCount); err != nil {
			return nil, err
		}
		out = append(out, yc)
	}
	return out, rows.Err()
}

// ListPopularSeedChannels returns curated seed channels ordered by subscriber and video counts.
func (s *Store) ListPopularSeedChannels(ctx context.Context, limit int) ([]Channel, error) {
	if limit <= 0 {
		limit = 8
	}

	rows, err := s.pool.Query(ctx, `
		SELECT `+channelSelectCols+`
		FROM channels
		WHERE is_curated_seed = TRUE
		ORDER BY subscriber_count DESC, video_count DESC, id ASC
		LIMIT $1
	`, limit)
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

// ListUserFeedVideos returns chronological uploads for a user's 7-day projected window
// or their Watch Later queue, respecting ChannelCapForUser and excluding hidden videos.
func (s *Store) ListUserFeedVideos(ctx context.Context, q FeedQuery) ([]FeedVideo, error) {
	if q.UserID <= 0 {
		return nil, errors.New("list user feed videos: valid user_id is required")
	}

	filter := strings.ToLower(strings.TrimSpace(q.Filter))
	if filter == "" {
		filter = "all"
	}

	searchPattern := ""
	if trimmed := strings.TrimSpace(q.SearchQuery); trimmed != "" {
		searchPattern = "%" + escapeILIKE(trimmed) + "%"
	}
	channelID := strings.TrimSpace(q.ChannelID)

	var sqlQuery string
	var args []any

	if filter == "watch-later" {
		args = []any{q.UserID, channelID, searchPattern}
		sqlQuery = `
			SELECT
				v.id,
				v.channel_id,
				c.title,
				c.thumbnail_url,
				v.title,
				v.published_at,
				v.published_year,
				v.published_month,
				v.published_day,
				v.duration_seconds,
				v.definition,
				v.has_captions,
				v.view_count,
				v.is_trending_pick,
				COALESCE(ws.watched, FALSE) AS watched,
				COALESCE(ws.hidden, FALSE) AS hidden,
				TRUE AS in_watch_later
			FROM watch_later wl
			JOIN videos v ON v.id = wl.video_id
			JOIN channels c ON c.id = v.channel_id
			LEFT JOIN watch_state ws ON ws.user_id = $1 AND ws.video_id = v.id
			WHERE wl.user_id = $1
			  AND COALESCE(ws.hidden, FALSE) = FALSE
			  AND ($2 = '' OR v.channel_id = $2)
			  AND ($3 = '' OR v.title ILIKE $3 ESCAPE '\' OR c.title ILIKE $3 ESCAPE '\')
			ORDER BY wl.created_at DESC, v.published_at DESC, v.id ASC
		`
		if q.Limit > 0 {
			args = append(args, q.Limit)
			sqlQuery += fmt.Sprintf(" LIMIT $%d", len(args))
		}
	} else {
		unwatchedOnly := filter == "unwatched"
		useStart := !q.StartUTC.IsZero()
		useEnd := !q.EndUTC.IsZero()

		capClause := ""
		args = []any{
			q.UserID,
			useStart,
			q.StartUTC.UTC(),
			useEnd,
			q.EndUTC.UTC(),
			unwatchedOnly,
			channelID,
			searchPattern,
		}
		if q.ChannelCap > 0 {
			args = append(args, q.ChannelCap)
			capClause = fmt.Sprintf(" LIMIT $%d", len(args))
		}

		limitClause := ""
		if q.Limit > 0 {
			args = append(args, q.Limit)
			limitClause = fmt.Sprintf(" LIMIT $%d", len(args))
		}

		sqlQuery = `
			WITH capped_subs AS (
				SELECT us.channel_id
				FROM user_subscriptions us
				WHERE us.user_id = $1
				ORDER BY us.created_at ASC, us.channel_id ASC` + capClause + `
			)
			SELECT
				v.id,
				v.channel_id,
				c.title,
				c.thumbnail_url,
				v.title,
				v.published_at,
				v.published_year,
				v.published_month,
				v.published_day,
				v.duration_seconds,
				v.definition,
				v.has_captions,
				v.view_count,
				v.is_trending_pick,
				COALESCE(ws.watched, FALSE) AS watched,
				COALESCE(ws.hidden, FALSE) AS hidden,
				(wl.video_id IS NOT NULL) AS in_watch_later
			FROM capped_subs cs
			JOIN videos v ON v.channel_id = cs.channel_id
			JOIN channels c ON c.id = v.channel_id
			LEFT JOIN watch_state ws ON ws.user_id = $1 AND ws.video_id = v.id
			LEFT JOIN watch_later wl ON wl.user_id = $1 AND wl.video_id = v.id
			WHERE COALESCE(ws.hidden, FALSE) = FALSE
			  AND (NOT $2 OR v.published_at >= $3)
			  AND (NOT $4 OR v.published_at <= $5)
			  AND (NOT $6 OR COALESCE(ws.watched, FALSE) = FALSE)
			  AND ($7 = '' OR v.channel_id = $7)
			  AND ($8 = '' OR v.title ILIKE $8 ESCAPE '\' OR c.title ILIKE $8 ESCAPE '\')
			ORDER BY v.published_at DESC, v.id ASC` + limitClause
	}

	rows, err := s.pool.Query(ctx, sqlQuery, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []FeedVideo
	for rows.Next() {
		var fv FeedVideo
		if err := rows.Scan(
			&fv.ID,
			&fv.ChannelID,
			&fv.ChannelTitle,
			&fv.ChannelThumbnailURL,
			&fv.Title,
			&fv.PublishedAt,
			&fv.PublishedYear,
			&fv.PublishedMonth,
			&fv.PublishedDay,
			&fv.DurationSeconds,
			&fv.Definition,
			&fv.HasCaptions,
			&fv.ViewCount,
			&fv.IsTrendingPick,
			&fv.Watched,
			&fv.Hidden,
			&fv.InWatchLater,
		); err != nil {
			return nil, err
		}
		out = append(out, fv)
	}
	return out, rows.Err()
}

// CountUserWatchLater returns the number of non-hidden videos in the user's Watch Later queue.
func (s *Store) CountUserWatchLater(ctx context.Context, userID int64) (int, error) {
	var count int
	err := s.pool.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM watch_later wl
		LEFT JOIN watch_state ws ON ws.user_id = wl.user_id AND ws.video_id = wl.video_id
		WHERE wl.user_id = $1
		  AND COALESCE(ws.hidden, FALSE) = FALSE
	`, userID).Scan(&count)
	return count, err
}

// UpdateUserYear updates the user's selected replay year (2009 through currentYear-1).
func (s *Store) UpdateUserYear(ctx context.Context, userID int64, year int16) (User, error) {
	maxYear := timeproj.MaxYear()
	if int(year) < timeproj.MinYear || int(year) > maxYear {
		return User{}, fmt.Errorf("update user year: year %d out of range [%d, %d]", year, timeproj.MinYear, maxYear)
	}
	row := s.pool.QueryRow(ctx, `
		UPDATE users
		SET selected_year = $2,
			updated_at = NOW()
		WHERE id = $1
		RETURNING `+userSelectCols,
		userID, year,
	)
	return scanUser(row)
}

func escapeILIKE(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}
