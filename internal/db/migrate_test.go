package db

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const defaultTestDatabaseURL = "postgres://viewthen:viewthen@127.0.0.1:5432/viewthen_test?sslmode=disable"

func testDatabaseURL() string {
	if v := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL")); v != "" {
		return v
	}
	return defaultTestDatabaseURL
}

func TestOpenRejectsEmptyOrInvalidURL(t *testing.T) {
	ctx := context.Background()
	if _, err := Open(ctx, ""); err == nil {
		t.Fatal("expected error for empty database URL")
	}
	if _, err := Open(ctx, "://not-a-valid-url"); err == nil {
		t.Fatal("expected error for invalid database URL")
	}
}

func TestOpenAndMigrateIdempotent(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	dsn := testDatabaseURL()
	adminPool, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("Open(%q) failed: %v", dsn, err)
	}
	defer adminPool.Close()

	schemaName := fmt.Sprintf("db_migrate_test_%d", time.Now().UnixNano())
	if _, err := adminPool.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{schemaName}.Sanitize()); err != nil {
		t.Fatalf("create isolated schema: %v", err)
	}
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanCancel()
		_, _ = adminPool.Exec(cleanCtx, "DROP SCHEMA IF EXISTS "+pgx.Identifier{schemaName}.Sanitize()+" CASCADE")
	})

	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("ParseConfig failed: %v", err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schemaName

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("NewWithConfig failed: %v", err)
	}
	defer pool.Close()

	// Run Migrate twice to verify both fresh application and idempotency.
	if err := Migrate(ctx, pool); err != nil {
		t.Fatalf("first Migrate failed: %v", err)
	}
	if err := Migrate(ctx, pool); err != nil {
		t.Fatalf("second Migrate failed: %v", err)
	}

	var appliedCount int
	if err := pool.QueryRow(ctx, "SELECT COUNT(*) FROM schema_migrations WHERE version IN ('0001_initial_schema.sql', '0002_dynamic_year_range.sql')").Scan(&appliedCount); err != nil {
		t.Fatalf("query schema_migrations: %v", err)
	}
	if appliedCount != 2 {
		t.Fatalf("appliedCount = %d, want 2", appliedCount)
	}

	expectedTables := []string{
		"users",
		"sessions",
		"channels",
		"videos",
		"user_subscriptions",
		"watch_state",
		"watch_later",
		"quota_usage",
		"index_jobs",
		"digest_logs",
		"discovery_impressions",
		"channel_similarities",
	}
	for _, tbl := range expectedTables {
		var exists bool
		err := pool.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM information_schema.tables
				WHERE table_schema = $1 AND table_name = $2
			)
		`, schemaName, tbl).Scan(&exists)
		if err != nil {
			t.Fatalf("check table %s: %v", tbl, err)
		}
		if !exists {
			t.Errorf("expected table %q to exist in schema %q", tbl, schemaName)
		}
	}

	expectedIndexes := []string{
		"idx_sessions_user_id",
		"idx_sessions_expires_at",
		"idx_channels_topic_categories",
		"idx_channels_metadata_refreshed_at",
		"idx_videos_channel_published_at",
		"idx_videos_published_ymd",
		"idx_videos_metadata_refreshed_at",
		"idx_user_subscriptions_channel_user",
		"idx_watch_later_user_created_at",
		"idx_index_jobs_active_unique",
		"idx_index_jobs_dequeue",
		"idx_digest_logs_daily_unique",
		"idx_discovery_impressions_user_shown_at",
	}
	for _, idx := range expectedIndexes {
		var exists bool
		err := pool.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM pg_indexes
				WHERE schemaname = $1 AND indexname = $2
			)
		`, schemaName, idx).Scan(&exists)
		if err != nil {
			t.Fatalf("check index %s: %v", idx, err)
		}
		if !exists {
			t.Errorf("expected index %q to exist in schema %q", idx, schemaName)
		}
	}

	// Verify key constraints are enforced.
	if _, err := pool.Exec(ctx, `
		INSERT INTO users (email, rss_token, selected_year)
		VALUES ('badyear@example.com', 'tok-bad-year', 2008)
	`); err == nil {
		t.Error("expected CHECK constraint failure for selected_year=2008")
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO users (email, rss_token, selected_year)
		VALUES ('y2025@example.com', 'tok-2025-year', 2025)
	`); err != nil {
		t.Errorf("expected selected_year=2025 to succeed after 0002 migration, got: %v", err)
	}

	if _, err := pool.Exec(ctx, `
		INSERT INTO channels (id, title) VALUES ('UC_B', 'B'), ('UC_A', 'A')
	`); err != nil {
		t.Fatalf("insert test channels: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO channel_similarities (channel_a, channel_b, shared_users, ochiai_score)
		VALUES ('UC_B', 'UC_A', 1, 0.5)
	`); err == nil {
		t.Error("expected CHECK (channel_a < channel_b) failure")
	}
}
