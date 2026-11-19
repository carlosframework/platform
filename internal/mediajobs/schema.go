package mediajobs

// Schema creates the media_jobs table: one row per job, changed only in
// transactions (spec §5.3). Times are Unix milliseconds; task_stopped
// starts 1 so a queued row never counts toward capacity.
var Schema = []string{
	`CREATE TABLE IF NOT EXISTS media_jobs (
  account TEXT NOT NULL, app TEXT NOT NULL, incarnation TEXT NOT NULL, job_id TEXT NOT NULL,
  key TEXT NOT NULL, etag TEXT NOT NULL, bytes INTEGER NOT NULL, preset TEXT NOT NULL,
  class TEXT NOT NULL, bucket TEXT NOT NULL, state TEXT NOT NULL, submitted_at INTEGER NOT NULL,
  execution_id TEXT NOT NULL DEFAULT '', task_arn TEXT NOT NULL DEFAULT '',
  dispatched_at INTEGER NOT NULL DEFAULT 0, granted_s INTEGER NOT NULL DEFAULT 0,
  deadline_s INTEGER NOT NULL DEFAULT 0, task_stopped INTEGER NOT NULL DEFAULT 1,
  start_failures INTEGER NOT NULL DEFAULT 0, charged_ms INTEGER NOT NULL DEFAULT 0,
  settled INTEGER NOT NULL DEFAULT 0, source_ms INTEGER NOT NULL DEFAULT 0,
  result TEXT NOT NULL DEFAULT '', error TEXT NOT NULL DEFAULT '',
  cleanup_due INTEGER NOT NULL DEFAULT 0, retired_at INTEGER NOT NULL DEFAULT 0,
  ended_at INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (account, app, incarnation, job_id))`,
	`CREATE INDEX IF NOT EXISTS media_jobs_live ON media_jobs (task_stopped, state)`,
	`CREATE INDEX IF NOT EXISTS media_jobs_by_account ON media_jobs (account, ended_at)`,
	`CREATE INDEX IF NOT EXISTS media_jobs_queue ON media_jobs (state, class, submitted_at)`,
}
