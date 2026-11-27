package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/chitudorin/viewthen/internal/timeproj"
	"github.com/jackc/pgx/v5"
)

// ErrAccountConflict is returned when an email is already linked to a different Google account.
var ErrAccountConflict = errors.New("store: email already linked to another Google account")

// User represents an authenticated or self-hosted ViewThen user account.
type User struct {
	ID             int64
	GoogleSub      string
	Email          string
	DisplayName    string
	AvatarURL      string
	Plan           string
	SelectedYear   int16
	Timezone       string
	DigestEnabled  bool
	DigestHour     int16
	RSSToken       string
	LastActiveAt     time.Time
	DigestPausedAt   *time.Time
	ReplayStartDate  *time.Time
	ReplayAnchorDate *time.Time
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// ReplaySchedule returns the time projection schedule for u.
func (u User) ReplaySchedule() timeproj.ReplaySchedule {
	return timeproj.ReplaySchedule{
		TargetYear: int(u.SelectedYear),
		StartDate:  u.ReplayStartDate,
		AnchorDate: u.ReplayAnchorDate,
	}
}

// UpsertGoogleUserParams holds identity attributes for creating or updating a user.
type UpsertGoogleUserParams struct {
	GoogleSub   string
	Email       string
	DisplayName string
	AvatarURL   string
}

// UpdateUserPreferencesParams holds user-editable feed and digest settings.
type UpdateUserPreferencesParams struct {
	UserID           int64
	SelectedYear     int16
	Timezone         string
	DigestEnabled    bool
	DigestHour       int16
	ReplayStartDate  *time.Time
	ReplayAnchorDate *time.Time
}

const userSelectCols = `
	id,
	COALESCE(google_sub, ''),
	email,
	display_name,
	avatar_url,
	plan,
	selected_year,
	timezone,
	digest_enabled,
	digest_hour,
	rss_token,
	last_active_at,
	digest_paused_at,
	replay_start_date,
	replay_anchor_date,
	created_at,
	updated_at
`

func scanUser(row pgx.Row) (User, error) {
	var u User
	err := row.Scan(
		&u.ID,
		&u.GoogleSub,
		&u.Email,
		&u.DisplayName,
		&u.AvatarURL,
		&u.Plan,
		&u.SelectedYear,
		&u.Timezone,
		&u.DigestEnabled,
		&u.DigestHour,
		&u.RSSToken,
		&u.LastActiveAt,
		&u.DigestPausedAt,
		&u.ReplayStartDate,
		&u.ReplayAnchorDate,
		&u.CreatedAt,
		&u.UpdatedAt,
	)
	if err != nil {
		return User{}, mapNotFound(err)
	}
	return u, nil
}

// UpsertGoogleUser creates a user or updates their Google profile attributes while
// preserving plan, preferences, and RSS token.
func (s *Store) UpsertGoogleUser(ctx context.Context, p UpsertGoogleUserParams) (User, error) {
	if p.Email == "" {
		return User{}, errors.New("upsert google user: email is required")
	}

	rssToken, err := generateRandomHex(32)
	if err != nil {
		return User{}, err
	}

	if p.GoogleSub != "" {
		row := s.pool.QueryRow(ctx, `
			UPDATE users
			SET email = $2,
				display_name = $3,
				avatar_url = $4,
				last_active_at = NOW(),
				digest_paused_at = NULL,
				updated_at = NOW()
			WHERE google_sub = $1
			RETURNING `+userSelectCols,
			p.GoogleSub, p.Email, p.DisplayName, p.AvatarURL,
		)
		u, err := scanUser(row)
		if err == nil {
			return u, nil
		}
		if !errors.Is(err, ErrNotFound) {
			return User{}, fmt.Errorf("update user by google_sub: %w", err)
		}

		row = s.pool.QueryRow(ctx, `
			INSERT INTO users (google_sub, email, display_name, avatar_url, rss_token)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (email) DO UPDATE
			SET google_sub = EXCLUDED.google_sub,
				display_name = EXCLUDED.display_name,
				avatar_url = EXCLUDED.avatar_url,
				last_active_at = NOW(),
				digest_paused_at = NULL,
				updated_at = NOW()
			WHERE users.google_sub IS NULL OR users.google_sub = EXCLUDED.google_sub
			RETURNING `+userSelectCols,
			p.GoogleSub, p.Email, p.DisplayName, p.AvatarURL, rssToken,
		)
		u, err = scanUser(row)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				return User{}, ErrAccountConflict
			}
			return User{}, fmt.Errorf("insert/link google user: %w", err)
		}
		return u, nil
	}

	row := s.pool.QueryRow(ctx, `
		INSERT INTO users (google_sub, email, display_name, avatar_url, rss_token)
		VALUES (NULL, $1, $2, $3, $4)
		ON CONFLICT (email) DO UPDATE
		SET display_name = EXCLUDED.display_name,
			avatar_url = EXCLUDED.avatar_url,
			last_active_at = NOW(),
			digest_paused_at = NULL,
			updated_at = NOW()
		RETURNING `+userSelectCols,
		p.Email, p.DisplayName, p.AvatarURL, rssToken,
	)
	u, err := scanUser(row)
	if err != nil {
		return User{}, fmt.Errorf("upsert user by email: %w", err)
	}
	return u, nil
}

// GetUserByID fetches a user by primary key.
func (s *Store) GetUserByID(ctx context.Context, id int64) (User, error) {
	row := s.pool.QueryRow(ctx, `SELECT `+userSelectCols+` FROM users WHERE id = $1`, id)
	return scanUser(row)
}

// GetUserByEmail fetches a user by email address.
func (s *Store) GetUserByEmail(ctx context.Context, email string) (User, error) {
	row := s.pool.QueryRow(ctx, `SELECT `+userSelectCols+` FROM users WHERE email = $1`, email)
	return scanUser(row)
}

// GetUserByRSSToken fetches a user by their private RSS token.
func (s *Store) GetUserByRSSToken(ctx context.Context, token string) (User, error) {
	row := s.pool.QueryRow(ctx, `SELECT `+userSelectCols+` FROM users WHERE rss_token = $1`, token)
	return scanUser(row)
}

// UpdateUserPreferences updates year, timezone, digest, and optional replay schedule preferences for a user.
func (s *Store) UpdateUserPreferences(ctx context.Context, p UpdateUserPreferencesParams) (User, error) {
	startDate := normalizeCalendarDate(p.ReplayStartDate)
	anchorDate := normalizeCalendarDate(p.ReplayAnchorDate)
	if (startDate == nil) != (anchorDate == nil) {
		return User{}, errors.New("update user preferences: replay_start_date and replay_anchor_date must both be set or both nil")
	}

	row := s.pool.QueryRow(ctx, `
		UPDATE users
		SET selected_year = $2,
			timezone = $3,
			digest_enabled = $4,
			digest_hour = $5,
			digest_paused_at = CASE WHEN $4 THEN NULL ELSE digest_paused_at END,
			replay_start_date = $6,
			replay_anchor_date = $7,
			updated_at = NOW()
		WHERE id = $1
		RETURNING `+userSelectCols,
		p.UserID, p.SelectedYear, p.Timezone, p.DigestEnabled, p.DigestHour, startDate, anchorDate,
	)
	return scanUser(row)
}

func normalizeCalendarDate(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	d := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	return &d
}

// UpdateUserPlan updates the subscription plan ('free' or 'pro') for a user.
func (s *Store) UpdateUserPlan(ctx context.Context, userID int64, plan string) (User, error) {
	row := s.pool.QueryRow(ctx, `
		UPDATE users
		SET plan = $2,
			updated_at = NOW()
		WHERE id = $1
		RETURNING `+userSelectCols,
		userID, plan,
	)
	return scanUser(row)
}

// RotateRSSToken generates and stores a new private RSS token for userID.
func (s *Store) RotateRSSToken(ctx context.Context, userID int64) (string, error) {
	token, err := generateRandomHex(32)
	if err != nil {
		return "", err
	}

	var updated string
	err = s.pool.QueryRow(ctx, `
		UPDATE users
		SET rss_token = $2,
			updated_at = NOW()
		WHERE id = $1
		RETURNING rss_token
	`, userID, token).Scan(&updated)
	if err != nil {
		return "", mapNotFound(err)
	}
	return updated, nil
}

// TouchUserActivity refreshes last_active_at and clears any inactivity digest pause.
func (s *Store) TouchUserActivity(ctx context.Context, userID int64) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE users
		SET last_active_at = NOW(),
			digest_paused_at = NULL,
			updated_at = NOW()
		WHERE id = $1
	`, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// PauseInactiveDigestUsers disables daily digests and marks digest_paused_at for users
// whose last_active_at is older than inactiveDays before now.
func (s *Store) PauseInactiveDigestUsers(ctx context.Context, now time.Time, inactiveDays int) (int64, error) {
	if inactiveDays <= 0 {
		return 0, fmt.Errorf("pause inactive digest users: inactiveDays must be positive, got %d", inactiveDays)
	}
	if now.IsZero() {
		now = time.Now()
	}
	nowUTC := now.UTC()
	cutoff := nowUTC.AddDate(0, 0, -inactiveDays)
	tag, err := s.pool.Exec(ctx, `
		UPDATE users
		SET digest_enabled = FALSE,
			digest_paused_at = $1,
			updated_at = NOW()
		WHERE digest_enabled = TRUE
		  AND last_active_at < $2
	`, nowUTC, cutoff)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// ListDigestEligibleUsers returns users with active, unpaused daily digests who are
// eligible under the hosted ('pro') or self-hosted (all users) policy.
func (s *Store) ListDigestEligibleUsers(ctx context.Context, selfHosted bool) ([]User, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+userSelectCols+`
		FROM users
		WHERE digest_enabled = TRUE
		  AND digest_paused_at IS NULL
		  AND (plan = 'pro' OR $1 = TRUE)
		ORDER BY id ASC
	`, selfHosted)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// DisableUserDigest turns off daily email digests for userID.
func (s *Store) DisableUserDigest(ctx context.Context, userID int64) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE users
		SET digest_enabled = FALSE,
			updated_at = NOW()
		WHERE id = $1
	`, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
