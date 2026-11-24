package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// IndexJob represents a channel backfill or refresh job in index_jobs.
type IndexJob struct {
	ID            int64
	ChannelID     string
	JobType       string
	Priority      int16
	TargetYear    int16
	Status        string
	NextPageToken string
	PagesFetched  int
	Attempts      int
	LastError     string
	RunAfter      time.Time
	LockedAt      *time.Time
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

const indexJobSelectCols = `
	id,
	channel_id,
	job_type,
	priority,
	target_year,
	status,
	next_page_token,
	pages_fetched,
	attempts,
	last_error,
	run_after,
	locked_at,
	created_at,
	updated_at
`

func scanIndexJob(row pgx.Row) (IndexJob, error) {
	var j IndexJob
	err := row.Scan(
		&j.ID,
		&j.ChannelID,
		&j.JobType,
		&j.Priority,
		&j.TargetYear,
		&j.Status,
		&j.NextPageToken,
		&j.PagesFetched,
		&j.Attempts,
		&j.LastError,
		&j.RunAfter,
		&j.LockedAt,
		&j.CreatedAt,
		&j.UpdatedAt,
	)
	if err != nil {
		return IndexJob{}, mapNotFound(err)
	}
	return j, nil
}

// EnqueueIndexJob inserts a queued job or escalates an existing queued/running
// job for the same (channel_id, job_type) to the lowest priority and earliest target year.
func (s *Store) EnqueueIndexJob(ctx context.Context, channelID, jobType string, priority, targetYear int16) (IndexJob, error) {
	if channelID == "" {
		return IndexJob{}, errors.New("enqueue index job: channel_id is required")
	}

	row := s.pool.QueryRow(ctx, `
		INSERT INTO index_jobs (channel_id, job_type, priority, target_year, status)
		VALUES ($1, $2, $3, $4, 'queued')
		ON CONFLICT (channel_id, job_type) WHERE status IN ('queued', 'running')
		DO UPDATE SET
			priority = LEAST(index_jobs.priority, EXCLUDED.priority),
			target_year = LEAST(index_jobs.target_year, EXCLUDED.target_year),
			updated_at = NOW()
		RETURNING `+indexJobSelectCols,
		channelID, jobType, priority, targetYear,
	)
	return scanIndexJob(row)
}

// ClaimNextIndexJob atomically claims the highest-priority ready job using
// FOR UPDATE SKIP LOCKED, returning ErrNotFound when no job is ready.
func (s *Store) ClaimNextIndexJob(ctx context.Context) (IndexJob, error) {
	row := s.pool.QueryRow(ctx, `
		WITH next_job AS (
			SELECT id
			FROM index_jobs
			WHERE status = 'queued'
			  AND run_after <= NOW()
			ORDER BY priority ASC, run_after ASC, id ASC
			FOR UPDATE SKIP LOCKED
			LIMIT 1
		)
		UPDATE index_jobs j
		SET status = 'running',
			locked_at = NOW(),
			attempts = j.attempts + 1,
			updated_at = NOW()
		FROM next_job
		WHERE j.id = next_job.id
		RETURNING
			j.id,
			j.channel_id,
			j.job_type,
			j.priority,
			j.target_year,
			j.status,
			j.next_page_token,
			j.pages_fetched,
			j.attempts,
			j.last_error,
			j.run_after,
			j.locked_at,
			j.created_at,
			j.updated_at
	`)
	return scanIndexJob(row)
}

// UpdateIndexJobProgress persists pagination checkpoint state and refreshes locked_at.
func (s *Store) UpdateIndexJobProgress(ctx context.Context, jobID int64, nextPageToken string, pagesFetched int) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE index_jobs
		SET next_page_token = $2,
			pages_fetched = $3,
			locked_at = NOW(),
			updated_at = NOW()
		WHERE id = $1 AND status = 'running'
	`, jobID, nextPageToken, pagesFetched)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// CompleteIndexJob marks a job as done and releases its lock timestamp.
func (s *Store) CompleteIndexJob(ctx context.Context, jobID int64) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE index_jobs
		SET status = 'done',
			locked_at = NULL,
			last_error = '',
			updated_at = NOW()
		WHERE id = $1
	`, jobID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// FailOrRequeueIndexJob marks a running job as failed once attempts >= maxAttempts,
// or requeues it with run_after delayed by retryDelay. It returns ErrNotFound
// if the job does not exist or is no longer in the running state.
func (s *Store) FailOrRequeueIndexJob(ctx context.Context, jobID int64, errMsg string, maxAttempts int, retryDelay time.Duration) (IndexJob, error) {
	if maxAttempts <= 0 {
		maxAttempts = 1
	}
	runAfter := time.Now().UTC().Add(retryDelay)

	row := s.pool.QueryRow(ctx, `
		UPDATE index_jobs
		SET status = CASE WHEN attempts >= $3 THEN 'failed' ELSE 'queued' END,
			locked_at = NULL,
			last_error = $2,
			run_after = CASE WHEN attempts >= $3 THEN run_after ELSE $4 END,
			updated_at = NOW()
		WHERE id = $1
		  AND status = 'running'
		RETURNING `+indexJobSelectCols,
		jobID, errMsg, maxAttempts, runAfter,
	)
	return scanIndexJob(row)
}

// RequeueJobForQuota persists pagination progress and returns a running job to
// the queued state scheduled for runAfter without consuming a failure attempt.
func (s *Store) RequeueJobForQuota(ctx context.Context, jobID int64, nextPageToken string, pagesFetched int, runAfter time.Time) (IndexJob, error) {
	row := s.pool.QueryRow(ctx, `
		UPDATE index_jobs
		SET status = 'queued',
			next_page_token = $2,
			pages_fetched = $3,
			attempts = GREATEST(0, attempts - 1),
			locked_at = NULL,
			run_after = $4,
			last_error = 'quota exhausted',
			updated_at = NOW()
		WHERE id = $1
		  AND status = 'running'
		RETURNING `+indexJobSelectCols,
		jobID, nextPageToken, pagesFetched, runAfter.UTC(),
	)
	return scanIndexJob(row)
}

// RecoverStaleIndexJobs returns running jobs whose locked_at is older than
// staleAfter back to the queued state so another worker can resume them.
func (s *Store) RecoverStaleIndexJobs(ctx context.Context, staleAfter time.Duration) (int64, error) {
	cutoff := time.Now().UTC().Add(-staleAfter)
	tag, err := s.pool.Exec(ctx, `
		UPDATE index_jobs
		SET status = 'queued',
			locked_at = NULL,
			run_after = NOW(),
			updated_at = NOW()
		WHERE status = 'running'
		  AND locked_at < $1
	`, cutoff)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
