package store

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestTryConsumeQuotaConcurrent(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	day := time.Date(2026, 11, 24, 15, 30, 0, 0, time.UTC)

	initial, err := s.GetQuotaUsage(ctx, day)
	if err != nil || initial != 0 {
		t.Fatalf("initial GetQuotaUsage = (%d, %v), want (0, nil)", initial, err)
	}

	const (
		goroutines = 20
		unitsEach  = 15
		dailyLimit = 100
	)
	// 100 / 15 = 6 allowed calls (90 units total).

	var allowed atomic.Int32
	var denied atomic.Int32
	var errMu sync.Mutex
	var errs []error

	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			ok, used, err := s.TryConsumeQuota(ctx, day, unitsEach, dailyLimit)
			if err != nil {
				errMu.Lock()
				errs = append(errs, err)
				errMu.Unlock()
				return
			}
			if used > dailyLimit {
				errMu.Lock()
				errs = append(errs, fmt.Errorf("quota exceeded limit: %d > %d", used, dailyLimit))
				errMu.Unlock()
			}
			if ok {
				allowed.Add(1)
			} else {
				denied.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()

	if len(errs) > 0 {
		t.Fatalf("quota race errors: %v", errs)
	}
	if allowed.Load() != 6 {
		t.Fatalf("allowed = %d, want 6", allowed.Load())
	}
	if denied.Load() != goroutines-6 {
		t.Fatalf("denied = %d, want %d", denied.Load(), goroutines-6)
	}

	total, err := s.GetQuotaUsage(ctx, day)
	if err != nil || total != 90 {
		t.Fatalf("final GetQuotaUsage = (%d, %v), want (90, nil)", total, err)
	}
}

func TestIndexJobsPriorityEscalationAndConcurrentSkipLocked(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	// Enqueue Free-tier job first, then escalate same channel to Pro + earlier year.
	if _, err := s.UpsertChannel(ctx, Channel{ID: "UC_ESCALATE", Title: "Escalate"}); err != nil {
		t.Fatalf("upsert UC_ESCALATE: %v", err)
	}
	j1, err := s.EnqueueIndexJob(ctx, "UC_ESCALATE", "backfill", 2, 2014)
	if err != nil {
		t.Fatalf("EnqueueIndexJob initial: %v", err)
	}
	j2, err := s.EnqueueIndexJob(ctx, "UC_ESCALATE", "backfill", 1, 2010)
	if err != nil {
		t.Fatalf("EnqueueIndexJob escalate: %v", err)
	}
	if j2.ID != j1.ID {
		t.Fatalf("expected conflict update on same job ID %d, got %d", j1.ID, j2.ID)
	}
	if j2.Priority != 1 || j2.TargetYear != 2010 {
		t.Fatalf("expected priority=1 target_year=2010, got priority=%d target_year=%d", j2.Priority, j2.TargetYear)
	}

	// Claim and complete UC_ESCALATE, then test concurrent SKIP LOCKED ordering:
	// 5 Free (priority=2) jobs enqueued first, then 5 Pro (priority=1) jobs.
	claimedEsc, err := s.ClaimNextIndexJob(ctx)
	if err != nil || claimedEsc.ID != j1.ID || claimedEsc.Attempts != 1 {
		t.Fatalf("ClaimNextIndexJob escalate = (%+v, %v)", claimedEsc, err)
	}
	if err := s.UpdateIndexJobProgress(ctx, claimedEsc.ID, "tok_page_2", 1); err != nil {
		t.Fatalf("UpdateIndexJobProgress: %v", err)
	}
	if err := s.CompleteIndexJob(ctx, claimedEsc.ID); err != nil {
		t.Fatalf("CompleteIndexJob: %v", err)
	}

	for i := 0; i < 5; i++ {
		id := fmt.Sprintf("UC_FREE_%d", i)
		if _, err := s.UpsertChannel(ctx, Channel{ID: id, Title: id}); err != nil {
			t.Fatalf("upsert %s: %v", id, err)
		}
		if _, err := s.EnqueueIndexJob(ctx, id, "backfill", 2, 2013); err != nil {
			t.Fatalf("enqueue %s: %v", id, err)
		}
	}
	for i := 0; i < 5; i++ {
		id := fmt.Sprintf("UC_PRO_%d", i)
		if _, err := s.UpsertChannel(ctx, Channel{ID: id, Title: id}); err != nil {
			t.Fatalf("upsert %s: %v", id, err)
		}
		if _, err := s.EnqueueIndexJob(ctx, id, "backfill", 1, 2013); err != nil {
			t.Fatalf("enqueue %s: %v", id, err)
		}
	}

	// First 5 concurrent claims must claim all 5 Pro jobs with zero duplicates!
	proClaimed := make([]IndexJob, 5)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			job, err := s.ClaimNextIndexJob(ctx)
			if err != nil {
				t.Errorf("concurrent ClaimNextIndexJob %d failed: %v", idx, err)
				return
			}
			proClaimed[idx] = job
		}(i)
	}
	close(start)
	wg.Wait()

	seen := make(map[int64]bool)
	for _, j := range proClaimed {
		if j.Priority != 1 {
			t.Fatalf("expected Pro priority=1 claimed first, got %+v", j)
		}
		if seen[j.ID] {
			t.Fatalf("duplicate job claimed under SKIP LOCKED: %d", j.ID)
		}
		seen[j.ID] = true
	}

	// Next 5 concurrent claims must claim the 5 Free jobs, and a 6th returns ErrNotFound.
	for i := 0; i < 5; i++ {
		job, err := s.ClaimNextIndexJob(ctx)
		if err != nil {
			t.Fatalf("claim free job %d: %v", i, err)
		}
		if job.Priority != 2 || seen[job.ID] {
			t.Fatalf("unexpected free job %+v", job)
		}
		seen[job.ID] = true
	}
	if _, err := s.ClaimNextIndexJob(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound when queue empty, got %v", err)
	}

	// Test FailOrRequeueIndexJob and RecoverStaleIndexJobs.
	testJob := proClaimed[0]
	requeued, err := s.FailOrRequeueIndexJob(ctx, testJob.ID, "transient 503", 3, 0)
	if err != nil || requeued.Status != "queued" {
		t.Fatalf("FailOrRequeueIndexJob requeue = (%+v, %v)", requeued, err)
	}

	// Claim again (attempts=2), backdate locked_at to simulate crashed worker, and recover.
	claimedAgain, err := s.ClaimNextIndexJob(ctx)
	if err != nil || claimedAgain.ID != testJob.ID || claimedAgain.Attempts != 2 {
		t.Fatalf("reclaim job = (%+v, %v)", claimedAgain, err)
	}
	if _, err := s.Pool().Exec(ctx, `UPDATE index_jobs SET locked_at = NOW() - INTERVAL '20 minutes' WHERE id = $1`, claimedAgain.ID); err != nil {
		t.Fatalf("backdate locked_at: %v", err)
	}
	recovered, err := s.RecoverStaleIndexJobs(ctx, 10*time.Minute)
	if err != nil || recovered != 1 {
		t.Fatalf("RecoverStaleIndexJobs = (%d, %v), want (1, nil)", recovered, err)
	}

	// Claim a 3rd time (attempts=3) and fail permanently (maxAttempts=3).
	finalClaim, err := s.ClaimNextIndexJob(ctx)
	if err != nil || finalClaim.ID != testJob.ID || finalClaim.Attempts != 3 {
		t.Fatalf("final claim = (%+v, %v)", finalClaim, err)
	}
	failedJob, err := s.FailOrRequeueIndexJob(ctx, finalClaim.ID, "fatal 404", 3, time.Minute)
	if err != nil || failedJob.Status != "failed" || failedJob.LastError != "fatal 404" {
		t.Fatalf("FailOrRequeueIndexJob fail = (%+v, %v)", failedJob, err)
	}

	// Stale worker cannot clobber a job that is no longer running (failed or recovered/queued).
	if _, err := s.FailOrRequeueIndexJob(ctx, finalClaim.ID, "stale clobber", 3, time.Minute); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound when failing non-running job, got %v", err)
	}

	// Verify RequeueJobForQuota and UpdateChannelIndexProgress.
	quotaJob := proClaimed[1]
	resumeAt := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Microsecond)
	quotaRequeued, err := s.RequeueJobForQuota(ctx, quotaJob.ID, "tok_p3", 2, resumeAt)
	if err != nil {
		t.Fatalf("RequeueJobForQuota: %v", err)
	}
	if quotaRequeued.Status != "queued" || quotaRequeued.NextPageToken != "tok_p3" || quotaRequeued.PagesFetched != 2 || quotaRequeued.Attempts != 0 {
		t.Fatalf("unexpected RequeueJobForQuota result: %+v", quotaRequeued)
	}
	if _, err := s.RequeueJobForQuota(ctx, quotaJob.ID, "tok_p4", 3, resumeAt); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for RequeueJobForQuota on queued job, got %v", err)
	}
	// Simulate stale worker attempting FailOrRequeueIndexJob on a recovered/requeued job.
	if _, err := s.FailOrRequeueIndexJob(ctx, quotaJob.ID, "stale worker", 3, 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound when failing queued job, got %v", err)
	}

	indexedAt := time.Now().UTC().Truncate(time.Microsecond)
	if err := s.UpdateChannelIndexProgress(ctx, quotaJob.ChannelID, "indexing", "tok_p3", 2, nil, ""); err != nil {
		t.Fatalf("UpdateChannelIndexProgress indexing: %v", err)
	}
	if err := s.UpdateChannelIndexProgress(ctx, quotaJob.ChannelID, "ready", "", 2, &indexedAt, ""); err != nil {
		t.Fatalf("UpdateChannelIndexProgress ready: %v", err)
	}
	gotCh, err := s.GetChannel(ctx, quotaJob.ChannelID)
	if err != nil || gotCh.IndexStatus != "ready" || gotCh.PagesFetched != 2 || gotCh.LastIndexedAt == nil {
		t.Fatalf("GetChannel after UpdateChannelIndexProgress = (%+v, %v)", gotCh, err)
	}
}

func TestDigestLogsRepository(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	u, err := s.UpsertGoogleUser(ctx, UpsertGoogleUserParams{
		Email: "digestuser@example.com",
	})
	if err != nil {
		t.Fatalf("UpsertGoogleUser: %v", err)
	}

	day := time.Date(2026, 11, 24, 7, 0, 0, 0, time.UTC)

	// Daily digest is unique per (user_id, digest_date).
	daily, err := s.RecordDigestLog(ctx, DigestLog{
		UserID:            u.ID,
		DigestDate:        day,
		Kind:              "daily",
		VideoCount:        12,
		Status:            "sent",
		ProviderMessageID: "msg-1",
	})
	if err != nil || daily.ID == 0 {
		t.Fatalf("RecordDigestLog daily failed: %+v, err=%v", daily, err)
	}

	if _, err := s.RecordDigestLog(ctx, DigestLog{
		UserID:     u.ID,
		DigestDate: day,
		Kind:       "daily",
		VideoCount: 12,
		Status:     "sent",
	}); !errors.Is(err, ErrDailyDigestAlreadyLogged) {
		t.Fatalf("expected ErrDailyDigestAlreadyLogged on duplicate daily, got %v", err)
	}

	// Multiple sample digests are allowed and counted.
	for i := 0; i < 2; i++ {
		if _, err := s.RecordDigestLog(ctx, DigestLog{
			UserID:     u.ID,
			DigestDate: day,
			Kind:       "sample",
			VideoCount: 5,
			Status:     "sent",
		}); err != nil {
			t.Fatalf("RecordDigestLog sample %d failed: %v", i, err)
		}
	}
	if _, err := s.RecordDigestLog(ctx, DigestLog{
		UserID:       u.ID,
		DigestDate:   day,
		Kind:         "sample",
		VideoCount:   0,
		Status:       "failed",
		ErrorMessage: "smtp timeout",
	}); err != nil {
		t.Fatalf("RecordDigestLog failed sample failed: %v", err)
	}

	count, err := s.CountUserSamplesOnDate(ctx, u.ID, day)
	if err != nil || count != 2 {
		t.Fatalf("CountUserSamplesOnDate = (%d, %v), want (2, nil)", count, err)
	}

	hasDaily, err := s.HasDailyDigestLog(ctx, u.ID, day)
	if err != nil || !hasDaily {
		t.Fatalf("HasDailyDigestLog(logged day) = (%v, %v), want (true, nil)", hasDaily, err)
	}
	hasNextDay, err := s.HasDailyDigestLog(ctx, u.ID, day.AddDate(0, 0, 1))
	if err != nil || hasNextDay {
		t.Fatalf("HasDailyDigestLog(next day) = (%v, %v), want (false, nil)", hasNextDay, err)
	}
}

func TestDigestEligibilityPauseAndDisable(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	proActive, err := s.UpsertGoogleUser(ctx, UpsertGoogleUserParams{Email: "pro-active@example.com"})
	if err != nil {
		t.Fatalf("create proActive: %v", err)
	}
	if _, err := s.UpdateUserPlan(ctx, proActive.ID, "pro"); err != nil {
		t.Fatalf("UpdateUserPlan proActive: %v", err)
	}
	if _, err := s.UpdateUserPreferences(ctx, UpdateUserPreferencesParams{
		UserID:        proActive.ID,
		SelectedYear:  2013,
		Timezone:      "UTC",
		DigestEnabled: true,
		DigestHour:    8,
	}); err != nil {
		t.Fatalf("UpdateUserPreferences proActive: %v", err)
	}

	freeActive, err := s.UpsertGoogleUser(ctx, UpsertGoogleUserParams{Email: "free-active@example.com"})
	if err != nil {
		t.Fatalf("create freeActive: %v", err)
	}
	if _, err := s.UpdateUserPreferences(ctx, UpdateUserPreferencesParams{
		UserID:        freeActive.ID,
		SelectedYear:  2013,
		Timezone:      "UTC",
		DigestEnabled: true,
		DigestHour:    8,
	}); err != nil {
		t.Fatalf("UpdateUserPreferences freeActive: %v", err)
	}

	proPaused, err := s.UpsertGoogleUser(ctx, UpsertGoogleUserParams{Email: "pro-paused@example.com"})
	if err != nil {
		t.Fatalf("create proPaused: %v", err)
	}
	if _, err := s.UpdateUserPlan(ctx, proPaused.ID, "pro"); err != nil {
		t.Fatalf("UpdateUserPlan proPaused: %v", err)
	}
	if _, err := s.UpdateUserPreferences(ctx, UpdateUserPreferencesParams{
		UserID:        proPaused.ID,
		SelectedYear:  2013,
		Timezone:      "UTC",
		DigestEnabled: true,
		DigestHour:    8,
	}); err != nil {
		t.Fatalf("UpdateUserPreferences proPaused: %v", err)
	}

	proInactive, err := s.UpsertGoogleUser(ctx, UpsertGoogleUserParams{Email: "pro-inactive@example.com"})
	if err != nil {
		t.Fatalf("create proInactive: %v", err)
	}
	if _, err := s.UpdateUserPlan(ctx, proInactive.ID, "pro"); err != nil {
		t.Fatalf("UpdateUserPlan proInactive: %v", err)
	}
	if _, err := s.UpdateUserPreferences(ctx, UpdateUserPreferencesParams{
		UserID:        proInactive.ID,
		SelectedYear:  2013,
		Timezone:      "UTC",
		DigestEnabled: true,
		DigestHour:    8,
	}); err != nil {
		t.Fatalf("UpdateUserPreferences proInactive: %v", err)
	}

	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	if _, err := s.Pool().Exec(ctx, `UPDATE users SET last_active_at = $1 WHERE id IN ($2, $3)`, now, proActive.ID, freeActive.ID); err != nil {
		t.Fatalf("set active timestamps: %v", err)
	}
	if _, err := s.Pool().Exec(ctx, `UPDATE users SET digest_paused_at = $1, last_active_at = $1 WHERE id = $2`, now, proPaused.ID); err != nil {
		t.Fatalf("set proPaused: %v", err)
	}
	if _, err := s.Pool().Exec(ctx, `UPDATE users SET last_active_at = $1 WHERE id = $2`, now.AddDate(0, 0, -61), proInactive.ID); err != nil {
		t.Fatalf("backdate proInactive: %v", err)
	}

	if _, err := s.PauseInactiveDigestUsers(ctx, now, 0); err == nil {
		t.Fatalf("expected error for inactiveDays=0")
	}

	pausedCount, err := s.PauseInactiveDigestUsers(ctx, now, 60)
	if err != nil || pausedCount != 1 {
		t.Fatalf("PauseInactiveDigestUsers = (%d, %v), want (1, nil)", pausedCount, err)
	}
	inactiveAfter, err := s.GetUserByID(ctx, proInactive.ID)
	if err != nil {
		t.Fatalf("GetUserByID proInactive: %v", err)
	}
	if inactiveAfter.DigestEnabled || inactiveAfter.DigestPausedAt == nil {
		t.Fatalf("expected proInactive to be paused and disabled, got %+v", inactiveAfter)
	}

	// Hosted mode: only active unpaused Pro user is eligible.
	hostedUsers, err := s.ListDigestEligibleUsers(ctx, false)
	if err != nil {
		t.Fatalf("ListDigestEligibleUsers(false): %v", err)
	}
	if len(hostedUsers) != 1 || hostedUsers[0].ID != proActive.ID {
		t.Fatalf("ListDigestEligibleUsers(false) = %+v, want only user %d", hostedUsers, proActive.ID)
	}

	// Self-hosted mode: Free active user is also eligible; paused/inactive are excluded.
	selfHostedUsers, err := s.ListDigestEligibleUsers(ctx, true)
	if err != nil {
		t.Fatalf("ListDigestEligibleUsers(true): %v", err)
	}
	if len(selfHostedUsers) != 2 || selfHostedUsers[0].ID != proActive.ID || selfHostedUsers[1].ID != freeActive.ID {
		t.Fatalf("ListDigestEligibleUsers(true) = %+v, want [%d, %d]", selfHostedUsers, proActive.ID, freeActive.ID)
	}

	if err := s.DisableUserDigest(ctx, proActive.ID); err != nil {
		t.Fatalf("DisableUserDigest: %v", err)
	}
	afterDisable, err := s.GetUserByID(ctx, proActive.ID)
	if err != nil || afterDisable.DigestEnabled {
		t.Fatalf("expected proActive digest disabled, got (%+v, %v)", afterDisable, err)
	}
	if err := s.DisableUserDigest(ctx, 999999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("DisableUserDigest missing user = %v, want ErrNotFound", err)
	}
}
