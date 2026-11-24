package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Video represents a cached YouTube video from a channel's uploads playlist.
type Video struct {
	ID                  string
	ChannelID           string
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
	MetadataRefreshedAt time.Time
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

const videoSelectCols = `
	id,
	channel_id,
	title,
	published_at,
	published_year,
	published_month,
	published_day,
	duration_seconds,
	definition,
	has_captions,
	view_count,
	is_trending_pick,
	metadata_refreshed_at,
	created_at,
	updated_at
`

func scanVideo(row pgx.Row) (Video, error) {
	var v Video
	err := row.Scan(
		&v.ID,
		&v.ChannelID,
		&v.Title,
		&v.PublishedAt,
		&v.PublishedYear,
		&v.PublishedMonth,
		&v.PublishedDay,
		&v.DurationSeconds,
		&v.Definition,
		&v.HasCaptions,
		&v.ViewCount,
		&v.IsTrendingPick,
		&v.MetadataRefreshedAt,
		&v.CreatedAt,
		&v.UpdatedAt,
	)
	if err != nil {
		return Video{}, mapNotFound(err)
	}
	return v, nil
}

// UpsertVideos atomically inserts or updates a batch of videos.
func (s *Store) UpsertVideos(ctx context.Context, videos []Video) error {
	if len(videos) == 0 {
		return nil
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	batch := &pgx.Batch{}
	now := time.Now().UTC()

	for _, v := range videos {
		if v.ID == "" || v.ChannelID == "" {
			return errors.New("upsert videos: video id and channel_id are required")
		}
		pubUTC := v.PublishedAt.UTC()
		year := v.PublishedYear
		month := v.PublishedMonth
		day := v.PublishedDay
		if year == 0 {
			year = int16(pubUTC.Year())
		}
		if month == 0 {
			month = int16(pubUTC.Month())
		}
		if day == 0 {
			day = int16(pubUTC.Day())
		}
		refreshedAt := v.MetadataRefreshedAt
		if refreshedAt.IsZero() {
			refreshedAt = now
		}

		batch.Queue(`
			INSERT INTO videos (
				id,
				channel_id,
				title,
				published_at,
				published_year,
				published_month,
				published_day,
				duration_seconds,
				definition,
				has_captions,
				view_count,
				is_trending_pick,
				metadata_refreshed_at
			)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
			ON CONFLICT (id) DO UPDATE SET
				channel_id = EXCLUDED.channel_id,
				title = EXCLUDED.title,
				published_at = EXCLUDED.published_at,
				published_year = EXCLUDED.published_year,
				published_month = EXCLUDED.published_month,
				published_day = EXCLUDED.published_day,
				duration_seconds = EXCLUDED.duration_seconds,
				definition = EXCLUDED.definition,
				has_captions = EXCLUDED.has_captions,
				view_count = EXCLUDED.view_count,
				is_trending_pick = EXCLUDED.is_trending_pick,
				metadata_refreshed_at = EXCLUDED.metadata_refreshed_at,
				updated_at = NOW()
		`,
			v.ID,
			v.ChannelID,
			v.Title,
			pubUTC,
			year,
			month,
			day,
			v.DurationSeconds,
			v.Definition,
			v.HasCaptions,
			v.ViewCount,
			v.IsTrendingPick,
			refreshedAt,
		)
	}

	br := tx.SendBatch(ctx, batch)
	for range videos {
		if _, err := br.Exec(); err != nil {
			_ = br.Close()
			return err
		}
	}
	if err := br.Close(); err != nil {
		return err
	}

	return tx.Commit(ctx)
}

// DeleteVideosByID deletes cached videos whose IDs are in ids (for example,
// videos removed or made private upstream) and returns the number removed.
func (s *Store) DeleteVideosByID(ctx context.Context, ids []string) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM videos WHERE id = ANY($1)`, ids)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// ListStaleVideosForRefresh returns videos whose metadata_refreshed_at is older
// than now - olderThan, oldest first.
func (s *Store) ListStaleVideosForRefresh(ctx context.Context, olderThan time.Duration, limit int) ([]Video, error) {
	if limit <= 0 {
		limit = 50
	}
	cutoff := time.Now().UTC().Add(-olderThan)

	rows, err := s.pool.Query(ctx, `
		SELECT `+videoSelectCols+`
		FROM videos
		WHERE metadata_refreshed_at < $1
		ORDER BY metadata_refreshed_at ASC, id ASC
		LIMIT $2
	`, cutoff, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Video
	for rows.Next() {
		v, err := scanVideo(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
