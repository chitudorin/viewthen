package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Channel represents a cached YouTube channel and its backfill indexing state.
type Channel struct {
	ID                  string
	Title               string
	UploadsPlaylistID   string
	ThumbnailURL        string
	Country             string
	DefaultLanguage     string
	TopicCategories     []string
	PublishedAt         *time.Time
	VideoCount          int64
	SubscriberCount     int64
	IsCuratedSeed       bool
	IndexStatus         string
	NextPageToken       string
	PagesFetched        int
	LastIndexedAt       *time.Time
	MetadataRefreshedAt *time.Time
	LastError           string
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

const channelSelectCols = `
	id,
	title,
	uploads_playlist_id,
	thumbnail_url,
	country,
	default_language,
	topic_categories,
	published_at,
	video_count,
	subscriber_count,
	is_curated_seed,
	index_status,
	next_page_token,
	pages_fetched,
	last_indexed_at,
	metadata_refreshed_at,
	last_error,
	created_at,
	updated_at
`

func scanChannel(row pgx.Row) (Channel, error) {
	var c Channel
	err := row.Scan(
		&c.ID,
		&c.Title,
		&c.UploadsPlaylistID,
		&c.ThumbnailURL,
		&c.Country,
		&c.DefaultLanguage,
		&c.TopicCategories,
		&c.PublishedAt,
		&c.VideoCount,
		&c.SubscriberCount,
		&c.IsCuratedSeed,
		&c.IndexStatus,
		&c.NextPageToken,
		&c.PagesFetched,
		&c.LastIndexedAt,
		&c.MetadataRefreshedAt,
		&c.LastError,
		&c.CreatedAt,
		&c.UpdatedAt,
	)
	if err != nil {
		return Channel{}, mapNotFound(err)
	}
	if c.TopicCategories == nil {
		c.TopicCategories = []string{}
	}
	return c, nil
}

// UpsertChannel inserts or updates a channel record.
func (s *Store) UpsertChannel(ctx context.Context, c Channel) (Channel, error) {
	if c.ID == "" {
		return Channel{}, errors.New("upsert channel: id is required")
	}
	if c.TopicCategories == nil {
		c.TopicCategories = []string{}
	}
	if c.IndexStatus == "" {
		c.IndexStatus = "pending"
	}

	row := s.pool.QueryRow(ctx, `
		INSERT INTO channels (
			id,
			title,
			uploads_playlist_id,
			thumbnail_url,
			country,
			default_language,
			topic_categories,
			published_at,
			video_count,
			subscriber_count,
			is_curated_seed,
			index_status,
			next_page_token,
			pages_fetched,
			last_indexed_at,
			metadata_refreshed_at,
			last_error
		)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)
		ON CONFLICT (id) DO UPDATE SET
			title = EXCLUDED.title,
			uploads_playlist_id = EXCLUDED.uploads_playlist_id,
			thumbnail_url = EXCLUDED.thumbnail_url,
			country = EXCLUDED.country,
			default_language = EXCLUDED.default_language,
			topic_categories = EXCLUDED.topic_categories,
			published_at = EXCLUDED.published_at,
			video_count = EXCLUDED.video_count,
			subscriber_count = EXCLUDED.subscriber_count,
			is_curated_seed = EXCLUDED.is_curated_seed,
			index_status = EXCLUDED.index_status,
			next_page_token = EXCLUDED.next_page_token,
			pages_fetched = EXCLUDED.pages_fetched,
			last_indexed_at = EXCLUDED.last_indexed_at,
			metadata_refreshed_at = EXCLUDED.metadata_refreshed_at,
			last_error = EXCLUDED.last_error,
			updated_at = NOW()
		RETURNING `+channelSelectCols,
		c.ID,
		c.Title,
		c.UploadsPlaylistID,
		c.ThumbnailURL,
		c.Country,
		c.DefaultLanguage,
		c.TopicCategories,
		c.PublishedAt,
		c.VideoCount,
		c.SubscriberCount,
		c.IsCuratedSeed,
		c.IndexStatus,
		c.NextPageToken,
		c.PagesFetched,
		c.LastIndexedAt,
		c.MetadataRefreshedAt,
		c.LastError,
	)
	return scanChannel(row)
}

// GetChannel retrieves a channel by YouTube channel ID.
func (s *Store) GetChannel(ctx context.Context, id string) (Channel, error) {
	row := s.pool.QueryRow(ctx, `SELECT `+channelSelectCols+` FROM channels WHERE id = $1`, id)
	return scanChannel(row)
}

// UpdateChannelIndexProgress updates a channel's indexing status, pagination
// checkpoint, optional lastIndexedAt timestamp, and last error.
func (s *Store) UpdateChannelIndexProgress(ctx context.Context, channelID, indexStatus, nextPageToken string, pagesFetched int, lastIndexedAt *time.Time, lastError string) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE channels
		SET index_status = $2,
			next_page_token = $3,
			pages_fetched = $4,
			last_indexed_at = COALESCE($5, last_indexed_at),
			last_error = $6,
			updated_at = NOW()
		WHERE id = $1
	`, channelID, indexStatus, nextPageToken, pagesFetched, lastIndexedAt, lastError)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ListStaleChannelsForRefresh returns channels whose metadata has never been
// refreshed or was refreshed before now - olderThan, oldest first.
func (s *Store) ListStaleChannelsForRefresh(ctx context.Context, olderThan time.Duration, limit int) ([]Channel, error) {
	if limit <= 0 {
		limit = 50
	}
	cutoff := time.Now().UTC().Add(-olderThan)

	rows, err := s.pool.Query(ctx, `
		SELECT `+channelSelectCols+`
		FROM channels
		WHERE metadata_refreshed_at IS NULL OR metadata_refreshed_at < $1
		ORDER BY metadata_refreshed_at ASC NULLS FIRST, created_at ASC, id ASC
		LIMIT $2
	`, cutoff, limit)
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

// PurgeStaleUnsubscribedChannels deletes non-seed channels that have no
// subscribers and whose latest metadata/index timestamp is older than olderThan.
func (s *Store) PurgeStaleUnsubscribedChannels(ctx context.Context, olderThan time.Duration) (int64, error) {
	cutoff := time.Now().UTC().Add(-olderThan)
	tag, err := s.pool.Exec(ctx, `
		DELETE FROM channels c
		WHERE c.is_curated_seed = FALSE
		  AND NOT EXISTS (
			  SELECT 1 FROM user_subscriptions us WHERE us.channel_id = c.id
		  )
		  AND COALESCE(c.metadata_refreshed_at, c.last_indexed_at, c.created_at) < $1
	`, cutoff)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
