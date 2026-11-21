package registry

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

// route_paths generation (path routes across boxes, spec §6 cost budget).
//
// A box may hold 10 hosts × 10,000 path rows. Hashing every one of them on
// Fingerprint's two-second poll, and reading every one of them on each
// reconcile pass, is what the budget rules out. So route_paths carries a
// one-row generation counter that SQLite triggers bump on every INSERT,
// UPDATE and DELETE of a row. A trigger lives in the database file, so no
// writer can forget it: not a new registry method, not an older binary, not
// a hand edit in the sqlite3 shell.
//
// The counter row also carries an epoch: a random value written once, when
// the row is created, so a generation names one registry file as well as a
// point in its history. Two files whose counters happen to be equal (a
// replaced or restored file, a reconnect by path) never answer the same
// generation, and a reuse keyed on it cannot carry one file's rows over to
// the other.
//
// The schema is additive (CREATE ... IF NOT EXISTS, INSERT OR IGNORE, and
// migratePathsGen's epoch column), so an existing registry migrates on
// open. Its counter starts at 0 with whatever rows it already holds, which
// is fine: the generation only has to MOVE when a row changes, never to
// equal anything on another box.
const routePathsGenSchema = `
CREATE TRIGGER IF NOT EXISTS route_paths_gen_insert AFTER INSERT ON route_paths
BEGIN UPDATE route_paths_gen SET gen = gen + 1 WHERE id = 1; END;
CREATE TRIGGER IF NOT EXISTS route_paths_gen_update AFTER UPDATE ON route_paths
BEGIN UPDATE route_paths_gen SET gen = gen + 1 WHERE id = 1; END;
CREATE TRIGGER IF NOT EXISTS route_paths_gen_delete AFTER DELETE ON route_paths
BEGIN UPDATE route_paths_gen SET gen = gen + 1 WHERE id = 1; END;`

// newEpochSQL is a fresh epoch: 128 random bits, in hex.
const newEpochSQL = `lower(hex(randomblob(16)))`

const (
	upsertPathSQL = `
INSERT INTO route_paths (host, prefix, target, account, app)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT(host, prefix) DO UPDATE SET
  target=excluded.target, account=excluded.account, app=excluded.app`
	deletePathSQL   = `DELETE FROM route_paths WHERE host = ? AND prefix = ?`
	pathsGenSQL     = `SELECT gen, epoch FROM route_paths_gen WHERE id = 1`
	pathsTriggerSQL = `SELECT count(*) FROM sqlite_master WHERE type = 'trigger'
AND name IN ('route_paths_gen_insert', 'route_paths_gen_update', 'route_paths_gen_delete')`
)

// migratePathsGen creates route_paths' counter table, row and triggers, and
// gives a counter row from before the epoch column one. Run by migrate,
// after route_paths exists.
func migratePathsGen(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS route_paths_gen (
  id    INTEGER PRIMARY KEY CHECK (id = 1),
  gen   INTEGER NOT NULL,
  epoch TEXT NOT NULL DEFAULT ''
)`); err != nil {
		return err
	}
	var hasEpoch int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('route_paths_gen') WHERE name = 'epoch'`).Scan(&hasEpoch); err != nil {
		return err
	}
	if hasEpoch == 0 {
		if _, err := db.ExecContext(ctx, `ALTER TABLE route_paths_gen ADD COLUMN epoch TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT OR IGNORE INTO route_paths_gen (id, gen, epoch) VALUES (1, 0, `+newEpochSQL+`);
UPDATE route_paths_gen SET epoch = `+newEpochSQL+` WHERE id = 1 AND epoch = '';`+routePathsGenSchema); err != nil {
		return err
	}
	return nil
}

// PathsGen is route_paths' generation: N moves on every row insert, update
// and delete, by any writer; Epoch names the registry file (see above).
// Equal generations mean the same rows.
type PathsGen struct {
	Epoch string
	N     int64
}

// ErrPathsGenerationUnavailable is PathsGeneration's answer when the
// registry cannot vouch for its generation: a trigger is missing, so the
// counter does not move on every write, or the counter row has no epoch.
// A caller then reads the rows.
var ErrPathsGenerationUnavailable = errors.New("route_paths generation unavailable")

// PathsGeneration returns route_paths' generation. It errors when the
// generation cannot be trusted (ErrPathsGenerationUnavailable) or read; a
// caller never keys a reuse on an error.
func (r *Registry) PathsGeneration() (PathsGen, error) {
	if r.remote != nil {
		out, err := r.remote.call(context.Background(), remoteRequest{Method: "PathsGeneration"}, nil)
		return out.PathGen, err
	}
	var g PathsGen
	var triggers int
	// No caller context: like every other registry read without one.
	err := r.sql.QueryRowContext(context.Background(), `SELECT (`+pathsTriggerSQL+`), gen, epoch FROM route_paths_gen WHERE id = 1`).Scan(&triggers, &g.N, &g.Epoch)
	if err != nil {
		return PathsGen{}, err
	}
	if triggers != 3 || g.Epoch == "" {
		return PathsGen{}, fmt.Errorf("%w: %d of 3 triggers, epoch %q", ErrPathsGenerationUnavailable, triggers, g.Epoch)
	}
	return g, nil
}

// ApplyPaths writes one reconcile pass's route_paths changes, the upserts
// then the deletes (each a (host, prefix) pair; a row already gone is a
// success, as with DeletePath), in one BEGIN IMMEDIATE transaction: a
// 10,000-row first derivation is one commit, not 10,000. All or nothing: a
// failure leaves the table as it was.
//
// before and after are the generation inside the transaction, before the
// first write and after the last. A caller that read the generation itself
// before deciding these writes knows, when its reading equals before, that
// no other writer moved the table in between, and that after names exactly
// the table it decided.
func (r *Registry) ApplyPaths(upserts []RoutePath, deletes [][2]string) (before, after PathsGen, err error) {
	if r.remote != nil {
		out, err := r.remote.call(context.Background(), remoteRequest{Method: "ApplyPaths", PathUpserts: upserts, PathDeletes: deletes}, nil)
		return out.PathGens[0], out.PathGens[1], err
	}
	ctx := context.Background() // no caller context: as PathsGeneration
	tx, err := r.beginClaimTransaction(ctx, false)
	if err != nil {
		return before, after, err
	}
	defer tx.Rollback()
	if err := tx.QueryRowContext(ctx, pathsGenSQL).Scan(&before.N, &before.Epoch); err != nil {
		return PathsGen{}, PathsGen{}, err
	}
	// Many rows per statement: each statement costs a prepare and, because
	// the generation triggers fire inside it, a statement journal of every
	// page it touches, so one statement per row made a 100,000-row first
	// derivation take seconds even in one transaction.
	for chunk := range slices.Chunk(upserts, applyPathsChunk) {
		args := make([]any, 0, 5*len(chunk))
		for _, p := range chunk {
			args = append(args, p.Host, p.Prefix, p.Target, p.Account, p.App)
		}
		q := `INSERT INTO route_paths (host, prefix, target, account, app) VALUES ` + groupPlaceholders("(?, ?, ?, ?, ?)", len(chunk)) + `
ON CONFLICT(host, prefix) DO UPDATE SET
  target=excluded.target, account=excluded.account, app=excluded.app`
		if _, err := tx.ExecContext(ctx, q, args...); err != nil {
			return PathsGen{}, PathsGen{}, fmt.Errorf("upsert %d path rows from %s/%s: %w", len(chunk), chunk[0].Host, chunk[0].Prefix, err)
		}
	}
	for chunk := range slices.Chunk(deletes, applyPathsChunk) {
		args := make([]any, 0, 2*len(chunk))
		for _, d := range chunk {
			args = append(args, d[0], d[1])
		}
		q := `DELETE FROM route_paths WHERE (host, prefix) IN (VALUES ` + groupPlaceholders("(?, ?)", len(chunk)) + `)`
		if _, err := tx.ExecContext(ctx, q, args...); err != nil {
			return PathsGen{}, PathsGen{}, fmt.Errorf("remove %d path rows from %s/%s: %w", len(chunk), chunk[0][0], chunk[0][1], err)
		}
	}
	if err := tx.QueryRowContext(ctx, pathsGenSQL).Scan(&after.N, &after.Epoch); err != nil {
		return PathsGen{}, PathsGen{}, err
	}
	return before, after, tx.Commit()
}

// dispatchRemotePaths serves route_paths' remote methods for dispatchRemote.
func (r *Registry) dispatchRemotePaths(q remoteRequest, out *remoteResponse) (err error) {
	switch q.Method {
	case "ListPaths":
		out.Paths, err = r.ListPaths()
	case "UpsertPath":
		err = r.UpsertPath(q.P)
	case "DeletePath":
		err = r.DeletePath(q.Host, q.Prefix)
	case "ApplyPaths":
		out.PathGens[0], out.PathGens[1], err = r.ApplyPaths(q.PathUpserts, q.PathDeletes)
	case "PathsGeneration":
		out.PathGen, err = r.PathsGeneration()
	default:
		err = errRemoteMethod
	}
	return err
}

// applyPathsChunk is how many rows one ApplyPaths statement writes: 2,500
// bound parameters for an upsert, well under SQLite's limit of 32,766.
const applyPathsChunk = 500

// groupPlaceholders is n copies of group, comma-separated.
func groupPlaceholders(group string, n int) string {
	return strings.TrimSuffix(strings.Repeat(group+", ", n), ", ")
}

// hashRoutePaths writes Fingerprint's route_paths section to h.
//
// With the generation triggers in place it hashes the generation, its epoch
// and the row count (a belt), not the rows: every row change moves the generation, so the
// digest moves with it. A registry with no rows and a generation of 0 adds
// nothing after the marker, so it digests exactly as an empty table always
// has (the pinned digests in ratelimit_fingerprint_test.go).
//
// Without them (a read-only reader on a registry no read-write open has
// migrated yet, a counter row someone deleted, a missing epoch) it hashes every row, as
// before the counter existed: slower, never blind.
func hashRoutePaths(ctx context.Context, db *sql.DB, h io.Writer) error {
	fmt.Fprint(h, "\x1droute_paths\x1e")
	var triggers, epochColumn int
	if err := db.QueryRowContext(ctx, `SELECT (`+pathsTriggerSQL+`), (SELECT count(*) FROM pragma_table_info('route_paths_gen') WHERE name = 'epoch')`).Scan(&triggers, &epochColumn); err != nil {
		return err
	}
	if triggers == 3 && epochColumn == 1 {
		var gen sql.NullInt64
		var epoch sql.NullString
		var n int64
		if err := db.QueryRowContext(ctx, `SELECT (SELECT gen FROM route_paths_gen WHERE id = 1), (SELECT epoch FROM route_paths_gen WHERE id = 1), (SELECT count(*) FROM route_paths)`).Scan(&gen, &epoch, &n); err != nil {
			return err
		}
		if gen.Valid && epoch.String != "" {
			if gen.Int64 != 0 || n != 0 {
				fmt.Fprintf(h, "gen=%d\x1fepoch=%s\x1fcount=%d\x1e", gen.Int64, epoch.String, n)
			}
			return nil
		}
	}
	rows, err := db.QueryContext(ctx, `SELECT host, prefix, target, account, app
FROM route_paths ORDER BY host, prefix`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var host, prefix, target, account, app string
		if err := rows.Scan(&host, &prefix, &target, &account, &app); err != nil {
			return err
		}
		fmt.Fprintf(h, "%s\x1f%s\x1f%s\x1f%s\x1f%s\x1e", host, prefix, target, account, app)
	}
	return rows.Err()
}
