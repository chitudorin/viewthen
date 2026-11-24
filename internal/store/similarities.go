package store

import (
	"context"
	"time"
)

const defaultMinSharedUsers = 5

// ChannelSimilarity represents a symmetric Ochiai similarity pair in channel_similarities.
type ChannelSimilarity struct {
	ChannelA    string
	ChannelB    string
	SharedUsers int
	OchiaiScore float64
	ComputedAt  time.Time
}

// ComputeChannelSimilarities transactionally recomputes channel_similarities
// using the Ochiai coefficient (shared_users / sqrt(deg_a * deg_b)) for all
// ordered channel pairs (channel_a < channel_b) sharing at least minSharedUsers
// subscribers. It returns the number of similarity pairs stored.
func (s *Store) ComputeChannelSimilarities(ctx context.Context, minSharedUsers int) (int64, error) {
	if minSharedUsers <= 0 {
		minSharedUsers = defaultMinSharedUsers
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	if _, err := tx.Exec(ctx, `DELETE FROM channel_similarities`); err != nil {
		return 0, err
	}

	tag, err := tx.Exec(ctx, `
		WITH degrees AS (
			SELECT channel_id, COUNT(*)::DOUBLE PRECISION AS deg
			FROM user_subscriptions
			GROUP BY channel_id
		),
		pairs AS (
			SELECT
				a.channel_id AS channel_a,
				b.channel_id AS channel_b,
				COUNT(*)::INT AS shared_users
			FROM user_subscriptions a
			JOIN user_subscriptions b
			  ON a.user_id = b.user_id
			 AND a.channel_id < b.channel_id
			GROUP BY a.channel_id, b.channel_id
			HAVING COUNT(*) >= $1
		)
		INSERT INTO channel_similarities (
			channel_a,
			channel_b,
			shared_users,
			ochiai_score,
			computed_at
		)
		SELECT
			p.channel_a,
			p.channel_b,
			p.shared_users,
			p.shared_users::DOUBLE PRECISION / SQRT(da.deg * db.deg) AS ochiai_score,
			NOW()
		FROM pairs p
		JOIN degrees da ON da.channel_id = p.channel_a
		JOIN degrees db ON db.channel_id = p.channel_b
		WHERE da.deg > 0 AND db.deg > 0
	`, minSharedUsers)
	if err != nil {
		return 0, err
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
