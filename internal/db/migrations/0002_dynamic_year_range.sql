-- 0002_dynamic_year_range.sql
-- Relax year bounds in users and index_jobs to support 2009 through currentYear - 1.

ALTER TABLE users DROP CONSTRAINT IF EXISTS users_selected_year_check;
ALTER TABLE users ADD CONSTRAINT users_selected_year_check CHECK (selected_year BETWEEN 2009 AND 2100);

ALTER TABLE index_jobs DROP CONSTRAINT IF EXISTS index_jobs_target_year_check;
ALTER TABLE index_jobs ADD CONSTRAINT index_jobs_target_year_check CHECK (target_year BETWEEN 2009 AND 2100);
