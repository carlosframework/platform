-- The routes table as the first registry release created it: nine columns.
-- Every later column, runtime included, arrived through migrate's ALTER
-- list. Copied from git show 15a85ddf:internal/registry/registry.go.
CREATE TABLE IF NOT EXISTS routes (
  host         TEXT PRIMARY KEY,
  kind         TEXT NOT NULL,
  socket       TEXT NOT NULL DEFAULT '',
  status       TEXT NOT NULL DEFAULT 'ready',
  last_error   TEXT NOT NULL DEFAULT '',
  db_path      TEXT NOT NULL DEFAULT '',
  version      TEXT NOT NULL DEFAULT '',
  prev_version TEXT NOT NULL DEFAULT '',
  created_at   INTEGER NOT NULL
);
