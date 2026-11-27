-- 0003_custom_replay_start_date.sql
-- Allow users to pick an optional custom replay start date (anchored to the real date when saved).

ALTER TABLE users
  ADD COLUMN IF NOT EXISTS replay_start_date DATE NULL,
  ADD COLUMN IF NOT EXISTS replay_anchor_date DATE NULL;

ALTER TABLE users DROP CONSTRAINT IF EXISTS users_replay_date_pair_check;
ALTER TABLE users ADD CONSTRAINT users_replay_date_pair_check
  CHECK ((replay_start_date IS NULL) = (replay_anchor_date IS NULL));
