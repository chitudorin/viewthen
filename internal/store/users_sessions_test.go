package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestUsersRepository(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	// Create via Google OAuth upsert.
	created, err := s.UpsertGoogleUser(ctx, UpsertGoogleUserParams{
		GoogleSub:   "sub-123",
		Email:       "alice@example.com",
		DisplayName: "Alice",
		AvatarURL:   "https://example.com/a1.png",
	})
	if err != nil {
		t.Fatalf("UpsertGoogleUser create failed: %v", err)
	}
	if created.ID == 0 || created.RSSToken == "" {
		t.Fatalf("expected non-zero ID and generated RSS token, got %+v", created)
	}
	if created.Plan != "free" || created.SelectedYear != 2013 || created.Timezone != "UTC" || created.DigestHour != 7 {
		t.Fatalf("unexpected defaults: %+v", created)
	}

	// Re-upsert updates profile while preserving RSS token and preferences.
	updatedPref, err := s.UpdateUserPreferences(ctx, UpdateUserPreferencesParams{
		UserID:        created.ID,
		SelectedYear:  2011,
		Timezone:      "America/New_York",
		DigestEnabled: true,
		DigestHour:    9,
	})
	if err != nil {
		t.Fatalf("UpdateUserPreferences failed: %v", err)
	}
	if updatedPref.SelectedYear != 2011 || updatedPref.Timezone != "America/New_York" || !updatedPref.DigestEnabled || updatedPref.DigestHour != 9 {
		t.Fatalf("unexpected updated preferences: %+v", updatedPref)
	}
	if updatedPref.ReplayStartDate != nil || updatedPref.ReplayAnchorDate != nil {
		t.Fatalf("expected nil replay start/anchor dates, got %v / %v", updatedPref.ReplayStartDate, updatedPref.ReplayAnchorDate)
	}

	// Custom replay start date + anchor round-trips and clears cleanly.
	startDate := time.Date(2011, time.June, 15, 0, 0, 0, 0, time.UTC)
	anchorDate := time.Date(2026, time.November, 27, 0, 0, 0, 0, time.UTC)
	withCustomDate, err := s.UpdateUserPreferences(ctx, UpdateUserPreferencesParams{
		UserID:           created.ID,
		SelectedYear:     2011,
		Timezone:         "America/New_York",
		DigestEnabled:    true,
		DigestHour:       9,
		ReplayStartDate:  &startDate,
		ReplayAnchorDate: &anchorDate,
	})
	if err != nil {
		t.Fatalf("UpdateUserPreferences custom date failed: %v", err)
	}
	if withCustomDate.ReplayStartDate == nil || !withCustomDate.ReplayStartDate.Equal(startDate) {
		t.Fatalf("ReplayStartDate = %v, want %v", withCustomDate.ReplayStartDate, startDate)
	}
	if withCustomDate.ReplayAnchorDate == nil || !withCustomDate.ReplayAnchorDate.Equal(anchorDate) {
		t.Fatalf("ReplayAnchorDate = %v, want %v", withCustomDate.ReplayAnchorDate, anchorDate)
	}

	// Half-null custom date pair is rejected by store and DB check constraint.
	if _, err := s.UpdateUserPreferences(ctx, UpdateUserPreferencesParams{
		UserID:          created.ID,
		SelectedYear:    2011,
		Timezone:        "America/New_York",
		DigestEnabled:   true,
		DigestHour:      9,
		ReplayStartDate: &startDate,
	}); err == nil {
		t.Fatal("expected error when only ReplayStartDate is set")
	}
	if _, err := s.Pool().Exec(ctx, `UPDATE users SET replay_start_date = NULL WHERE id = $1`, created.ID); err == nil {
		t.Fatal("expected DB check constraint to reject half-null replay date pair")
	}

	// Clearing back to nil succeeds.
	clearedDate, err := s.UpdateUserPreferences(ctx, UpdateUserPreferencesParams{
		UserID:        created.ID,
		SelectedYear:  2011,
		Timezone:      "America/New_York",
		DigestEnabled: true,
		DigestHour:    9,
	})
	if err != nil {
		t.Fatalf("UpdateUserPreferences clear date failed: %v", err)
	}
	if clearedDate.ReplayStartDate != nil || clearedDate.ReplayAnchorDate != nil {
		t.Fatalf("expected cleared dates to be nil, got %+v", clearedDate)
	}

	reupserted, err := s.UpsertGoogleUser(ctx, UpsertGoogleUserParams{
		GoogleSub:   "sub-123",
		Email:       "alice+new@example.com",
		DisplayName: "Alice Updated",
		AvatarURL:   "https://example.com/a2.png",
	})
	if err != nil {
		t.Fatalf("UpsertGoogleUser update failed: %v", err)
	}
	if reupserted.ID != created.ID {
		t.Fatalf("ID changed: got %d, want %d", reupserted.ID, created.ID)
	}
	if reupserted.RSSToken != created.RSSToken {
		t.Fatalf("RSS token should be preserved on upsert")
	}
	if reupserted.SelectedYear != 2011 || !reupserted.DigestEnabled {
		t.Fatalf("preferences should be preserved on upsert, got %+v", reupserted)
	}
	if reupserted.Email != "alice+new@example.com" || reupserted.DisplayName != "Alice Updated" {
		t.Fatalf("profile should be updated, got %+v", reupserted)
	}

	// Lookups by ID, email, and RSS token.
	byID, err := s.GetUserByID(ctx, created.ID)
	if err != nil || byID.Email != "alice+new@example.com" {
		t.Fatalf("GetUserByID failed: %+v, err=%v", byID, err)
	}
	byEmail, err := s.GetUserByEmail(ctx, "alice+new@example.com")
	if err != nil || byEmail.ID != created.ID {
		t.Fatalf("GetUserByEmail failed: %+v, err=%v", byEmail, err)
	}
	byRSS, err := s.GetUserByRSSToken(ctx, created.RSSToken)
	if err != nil || byRSS.ID != created.ID {
		t.Fatalf("GetUserByRSSToken failed: %+v, err=%v", byRSS, err)
	}

	// UpdateUserPlan and RotateRSSToken.
	proUser, err := s.UpdateUserPlan(ctx, created.ID, "pro")
	if err != nil || proUser.Plan != "pro" {
		t.Fatalf("UpdateUserPlan failed: %+v, err=%v", proUser, err)
	}

	newToken, err := s.RotateRSSToken(ctx, created.ID)
	if err != nil || newToken == "" || newToken == created.RSSToken {
		t.Fatalf("RotateRSSToken failed: newToken=%q old=%q err=%v", newToken, created.RSSToken, err)
	}
	if _, err := s.GetUserByRSSToken(ctx, created.RSSToken); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for old RSS token, got %v", err)
	}
	if _, err := s.GetUserByRSSToken(ctx, newToken); err != nil {
		t.Fatalf("expected new RSS token lookup to succeed: %v", err)
	}

	// TouchUserActivity clears digest_paused_at.
	if _, err := s.Pool().Exec(ctx, `UPDATE users SET digest_paused_at = NOW() WHERE id = $1`, created.ID); err != nil {
		t.Fatalf("set digest_paused_at: %v", err)
	}
	if err := s.TouchUserActivity(ctx, created.ID); err != nil {
		t.Fatalf("TouchUserActivity failed: %v", err)
	}
	afterTouch, err := s.GetUserByID(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetUserByID after touch: %v", err)
	}
	if afterTouch.DigestPausedAt != nil {
		t.Fatalf("expected digest_paused_at to be cleared, got %v", afterTouch.DigestPausedAt)
	}

	// Missing user returns ErrNotFound.
	if _, err := s.GetUserByID(ctx, 999999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}

	// Conflicting google_sub for existing email returns ErrAccountConflict.
	if _, err := s.UpsertGoogleUser(ctx, UpsertGoogleUserParams{
		GoogleSub:   "sub-different",
		Email:       "alice+new@example.com",
		DisplayName: "Imposter",
	}); !errors.Is(err, ErrAccountConflict) {
		t.Fatalf("expected ErrAccountConflict for conflicting google_sub, got %v", err)
	}

	// Email-only upsert (empty GoogleSub) MUST NOT overwrite or sign into an existing Google-linked account.
	if _, err := s.UpsertGoogleUser(ctx, UpsertGoogleUserParams{
		GoogleSub:   "",
		Email:       "alice+new@example.com",
		DisplayName: "Dev Takeover",
		AvatarURL:   "",
	}); !errors.Is(err, ErrAccountConflict) {
		t.Fatalf("expected ErrAccountConflict for email-only upsert on Google-linked account, got %v", err)
	}
	afterConflict, err := s.GetUserByID(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetUserByID after email-only conflict: %v", err)
	}
	if afterConflict.DisplayName != "Alice Updated" || afterConflict.AvatarURL != "https://example.com/a2.png" || afterConflict.GoogleSub != "sub-123" {
		t.Fatalf("Google-linked user modified on conflict: %+v", afterConflict)
	}

	// Local user (NULL google_sub) can later be linked to a Google sub.
	localUser, err := s.UpsertGoogleUser(ctx, UpsertGoogleUserParams{
		Email:       "local@example.com",
		DisplayName: "Local",
	})
	if err != nil {
		t.Fatalf("UpsertGoogleUser local create failed: %v", err)
	}
	linkedUser, err := s.UpsertGoogleUser(ctx, UpsertGoogleUserParams{
		GoogleSub:   "sub-local-linked",
		Email:       "local@example.com",
		DisplayName: "Local Linked",
	})
	if err != nil {
		t.Fatalf("UpsertGoogleUser link local user failed: %v", err)
	}
	if linkedUser.ID != localUser.ID || linkedUser.GoogleSub != "sub-local-linked" {
		t.Fatalf("unexpected linked user: got %+v, want ID=%d GoogleSub=sub-local-linked", linkedUser, localUser.ID)
	}
}

func TestSessionsRepository(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	u, err := s.UpsertGoogleUser(ctx, UpsertGoogleUserParams{
		Email:       "sessionuser@example.com",
		DisplayName: "Session User",
	})
	if err != nil {
		t.Fatalf("UpsertGoogleUser failed: %v", err)
	}

	activeID := "sha256-active-session"
	expiredID := "sha256-expired-session"

	if _, err := s.CreateSession(ctx, activeID, u.ID, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("CreateSession active failed: %v", err)
	}
	if _, err := s.CreateSession(ctx, expiredID, u.ID, time.Now().Add(-time.Minute)); err != nil {
		t.Fatalf("CreateSession expired failed: %v", err)
	}

	gotUser, err := s.GetSessionUser(ctx, activeID)
	if err != nil || gotUser.ID != u.ID {
		t.Fatalf("GetSessionUser active failed: %+v, err=%v", gotUser, err)
	}

	if _, err := s.GetSessionUser(ctx, expiredID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for expired session, got %v", err)
	}

	removed, err := s.DeleteExpiredSessions(ctx)
	if err != nil {
		t.Fatalf("DeleteExpiredSessions failed: %v", err)
	}
	if removed != 1 {
		t.Fatalf("DeleteExpiredSessions removed = %d, want 1", removed)
	}

	if err := s.DeleteSession(ctx, activeID); err != nil {
		t.Fatalf("DeleteSession failed: %v", err)
	}
	if _, err := s.GetSessionUser(ctx, activeID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after DeleteSession, got %v", err)
	}
}
