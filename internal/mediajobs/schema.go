package mediajobs

// Schema creates the media_jobs table: one row per job, changed only in
// transactions (spec §5.3). Times are Unix milliseconds; task_stopped
// starts 1 so a queued row never counts toward capacity. weight_tenths is
// the weight a settled row was charged at (media.ChargeWeightTenths, spec
// §11 A7), written in the transaction that settles a charged row, or that makes it
// done before its task stopped (spec §11 A11); 0 on any other unsettled
// row, on one settled with no charge, and on a row settled
// before the column existed, which is charged at its preset's weight
// (metering.go). prior_execution and prior_cleanup_due are the cleanup
// duty of an execution the row gave up when it went back to queued after
// its task was asked for and never started (spec §11 A8), empty and 0
// for none. They are read only by Cleanup and Prune, never by jobColumns.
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
  weight_tenths INTEGER NOT NULL DEFAULT 0,
  prior_execution TEXT NOT NULL DEFAULT '', prior_cleanup_due INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (account, app, incarnation, job_id))`,
	`CREATE INDEX IF NOT EXISTS media_jobs_live ON media_jobs (task_stopped, state)`,
	`CREATE INDEX IF NOT EXISTS media_jobs_by_account ON media_jobs (account, ended_at)`,
	`CREATE INDEX IF NOT EXISTS media_jobs_queue ON media_jobs (state, class, submitted_at)`,
}

// Migrations bring a media_jobs table made by an earlier Schema up to
// this one: additive columns, each failing with "duplicate column" once
// it is there, which the caller ignores (the console's additive list).
var Migrations = []string{
	`ALTER TABLE media_jobs ADD COLUMN weight_tenths INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE media_jobs ADD COLUMN prior_execution TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE media_jobs ADD COLUMN prior_cleanup_due INTEGER NOT NULL DEFAULT 0`,
}
