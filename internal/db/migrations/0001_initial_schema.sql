-- 0001_initial_schema.sql
-- Initial ViewThen Postgres schema (12 tables + indexes).

CREATE TABLE users (
    id BIGSERIAL PRIMARY KEY,
    google_sub TEXT UNIQUE,
    email TEXT UNIQUE NOT NULL,
    display_name TEXT NOT NULL DEFAULT '',
    avatar_url TEXT NOT NULL DEFAULT '',
    plan TEXT NOT NULL DEFAULT 'free' CHECK (plan IN ('free', 'pro')),
    selected_year SMALLINT NOT NULL DEFAULT 2013 CHECK (selected_year BETWEEN 2009 AND 2016),
    timezone TEXT NOT NULL DEFAULT 'UTC',
    digest_enabled BOOLEAN NOT NULL DEFAULT FALSE,
    digest_hour SMALLINT NOT NULL DEFAULT 7 CHECK (digest_hour BETWEEN 0 AND 23),
    rss_token TEXT UNIQUE NOT NULL,
    last_active_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    digest_paused_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE sessions (
    id TEXT PRIMARY KEY,
    user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    expires_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_sessions_user_id ON sessions (user_id);
CREATE INDEX idx_sessions_expires_at ON sessions (expires_at);

CREATE TABLE channels (
    id TEXT PRIMARY KEY,
    title TEXT NOT NULL DEFAULT '',
    uploads_playlist_id TEXT NOT NULL DEFAULT '',
    thumbnail_url TEXT NOT NULL DEFAULT '',
    country TEXT NOT NULL DEFAULT '',
    default_language TEXT NOT NULL DEFAULT '',
    topic_categories TEXT[] NOT NULL DEFAULT '{}',
    published_at TIMESTAMPTZ,
    video_count BIGINT NOT NULL DEFAULT 0,
    subscriber_count BIGINT NOT NULL DEFAULT 0,
    is_curated_seed BOOLEAN NOT NULL DEFAULT FALSE,
    index_status TEXT NOT NULL DEFAULT 'pending' CHECK (index_status IN ('pending', 'indexing', 'ready', 'skipped_post_era', 'skipped_mega', 'error')),
    next_page_token TEXT NOT NULL DEFAULT '',
    pages_fetched INT NOT NULL DEFAULT 0,
    last_indexed_at TIMESTAMPTZ,
    metadata_refreshed_at TIMESTAMPTZ,
    last_error TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_channels_topic_categories ON channels USING GIN (topic_categories);
CREATE INDEX idx_channels_metadata_refreshed_at ON channels (metadata_refreshed_at);

CREATE TABLE videos (
    id TEXT PRIMARY KEY,
    channel_id TEXT NOT NULL REFERENCES channels(id) ON DELETE CASCADE,
    title TEXT NOT NULL,
    published_at TIMESTAMPTZ NOT NULL,
    published_year SMALLINT NOT NULL,
    published_month SMALLINT NOT NULL CHECK (published_month BETWEEN 1 AND 12),
    published_day SMALLINT NOT NULL CHECK (published_day BETWEEN 1 AND 31),
    duration_seconds INT NOT NULL DEFAULT 0 CHECK (duration_seconds >= 0),
    definition TEXT NOT NULL DEFAULT '',
    has_captions BOOLEAN NOT NULL DEFAULT FALSE,
    view_count BIGINT NOT NULL DEFAULT 0,
    is_trending_pick BOOLEAN NOT NULL DEFAULT FALSE,
    metadata_refreshed_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_videos_channel_published_at ON videos (channel_id, published_at DESC);
CREATE INDEX idx_videos_published_ymd ON videos (published_year, published_month, published_day);
CREATE INDEX idx_videos_metadata_refreshed_at ON videos (metadata_refreshed_at);

CREATE TABLE user_subscriptions (
    user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    channel_id TEXT NOT NULL REFERENCES channels(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (user_id, channel_id)
);

CREATE INDEX idx_user_subscriptions_channel_user ON user_subscriptions (channel_id, user_id);

CREATE TABLE watch_state (
    user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    video_id TEXT NOT NULL REFERENCES videos(id) ON DELETE CASCADE,
    watched BOOLEAN NOT NULL DEFAULT FALSE,
    hidden BOOLEAN NOT NULL DEFAULT FALSE,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (user_id, video_id)
);

CREATE TABLE watch_later (
    user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    video_id TEXT NOT NULL REFERENCES videos(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (user_id, video_id)
);

CREATE INDEX idx_watch_later_user_created_at ON watch_later (user_id, created_at DESC);

CREATE TABLE quota_usage (
    usage_date DATE PRIMARY KEY,
    units_used INT NOT NULL DEFAULT 0 CHECK (units_used >= 0),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE index_jobs (
    id BIGSERIAL PRIMARY KEY,
    channel_id TEXT NOT NULL REFERENCES channels(id) ON DELETE CASCADE,
    job_type TEXT NOT NULL CHECK (job_type IN ('backfill', 'refresh')),
    priority SMALLINT NOT NULL CHECK (priority IN (1, 2)),
    target_year SMALLINT NOT NULL DEFAULT 2013 CHECK (target_year BETWEEN 2009 AND 2016),
    status TEXT NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'running', 'done', 'failed')),
    next_page_token TEXT NOT NULL DEFAULT '',
    pages_fetched INT NOT NULL DEFAULT 0,
    attempts INT NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    run_after TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    locked_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX idx_index_jobs_active_unique ON index_jobs (channel_id, job_type) WHERE status IN ('queued', 'running');
CREATE INDEX idx_index_jobs_dequeue ON index_jobs (priority ASC, run_after ASC, id ASC) WHERE status = 'queued';

CREATE TABLE digest_logs (
    id BIGSERIAL PRIMARY KEY,
    user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    digest_date DATE NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('daily', 'sample')),
    video_count INT NOT NULL DEFAULT 0,
    status TEXT NOT NULL CHECK (status IN ('sent', 'skipped_empty', 'failed')),
    provider_message_id TEXT NOT NULL DEFAULT '',
    error_message TEXT NOT NULL DEFAULT '',
    sent_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX idx_digest_logs_daily_unique ON digest_logs (user_id, digest_date) WHERE kind = 'daily';

CREATE TABLE discovery_impressions (
    user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    channel_id TEXT NOT NULL REFERENCES channels(id) ON DELETE CASCADE,
    shown_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (user_id, channel_id)
);

CREATE INDEX idx_discovery_impressions_user_shown_at ON discovery_impressions (user_id, shown_at);

CREATE TABLE channel_similarities (
    channel_a TEXT NOT NULL REFERENCES channels(id) ON DELETE CASCADE,
    channel_b TEXT NOT NULL REFERENCES channels(id) ON DELETE CASCADE,
    shared_users INT NOT NULL CHECK (shared_users >= 0),
    ochiai_score DOUBLE PRECISION NOT NULL CHECK (ochiai_score >= 0),
    computed_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (channel_a, channel_b),
    CHECK (channel_a < channel_b)
);
