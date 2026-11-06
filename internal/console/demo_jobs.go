package console

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/release"
)

var errDemoJob = errors.New("demo-build: unavailable or fenced job")
var errDemoQueueFull = errors.New("demo-build: queue full")

type demoJobHub struct {
	mu       sync.Mutex
	peers    map[string]*demoPeer
	observed map[string]uint64
	publish  sync.Mutex
	dispatch sync.Mutex
	wake     chan struct{}
}
type demoJobRow struct {
	Job        demobuild.Job
	Wire       []byte
	State      string
	Result     []byte
	ResultHash string
	ResultBy   int64
}

func (s *Store) migrateDemoJobs() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS demo_jobs (
 id TEXT PRIMARY KEY, demo_id TEXT NOT NULL, generation INTEGER NOT NULL,
 attempt INTEGER NOT NULL, box TEXT NOT NULL, deadline INTEGER NOT NULL,
 state TEXT NOT NULL CHECK(state IN ('queued','picked','ready','failed','published')),
 wire BLOB NOT NULL, job BLOB NOT NULL, result_by INTEGER NOT NULL DEFAULT 0,
 result BLOB NOT NULL DEFAULT X'', result_hash TEXT NOT NULL DEFAULT '',
 spool_path TEXT NOT NULL DEFAULT '', binary_sha256 TEXT NOT NULL DEFAULT '', binary_size INTEGER NOT NULL DEFAULT 0
 );
 CREATE UNIQUE INDEX IF NOT EXISTS demo_jobs_active ON demo_jobs(demo_id) WHERE state IN ('queued','picked','ready');
 CREATE TABLE IF NOT EXISTS demo_job_outbox (job_id TEXT PRIMARY KEY, source BLOB NOT NULL);`)
	if err != nil {
		return err
	}
	for _, column := range []struct{ name, ddl string }{
		{"publish_stage", "TEXT NOT NULL DEFAULT ''"}, {"starting_until", "INTEGER NOT NULL DEFAULT 0"}, {"settlement_until", "INTEGER NOT NULL DEFAULT 0"}, {"spool_path", "TEXT NOT NULL DEFAULT ''"}, {"binary_sha256", "TEXT NOT NULL DEFAULT ''"}, {"binary_size", "INTEGER NOT NULL DEFAULT 0"},
	} {
		var n int
		if err := s.db.QueryRow(`SELECT count(*) FROM pragma_table_info('demo_jobs') WHERE name=?`, column.name).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			if _, err := s.db.Exec(`ALTER TABLE demo_jobs ADD COLUMN ` + column.name + ` ` + column.ddl); err != nil {
				return err
			}
		}
	}
	var legacy int
	if err := s.db.QueryRow(`SELECT count(*) FROM pragma_table_info('demo_jobs') WHERE name='binary'`).Scan(&legacy); err != nil {
		return err
	}
	if legacy != 0 {
		// Pre-spool ready rows have no durable local output and fail recovery.
		_, err = s.db.Exec(`ALTER TABLE demo_jobs DROP COLUMN binary`)
	}
	return err
}

func demoJobKey(j demobuild.Job) string {
	return "apps/" + j.Account + "/" + j.App + "/demo-build/current.json"
}
func demoSourceKey(j demobuild.Job) string {
	return "apps/" + j.Account + "/" + j.App + "/demo-build-data/" + j.ID + "/source.tar.gz"
}

// insertDemoJob runs inside the admission/update writer transaction, including
// placement load and the global queue check. No store write happens here.
func (s *Server) insertDemoJob(ctx context.Context, tx *sql.Tx, d DemoRow, life AppLife, src demobuild.Source) (demobuild.Job, error) {
	var j demobuild.Job
	if err := demoClaimSourceGuard(ctx, tx, d.ID); err != nil {
		return j, err
	}
	if !s.cfg.Demo.EdgeProtections || !demoServingEnabled(ctx, tx) || !s.cfg.Demo.Enabled || s.cfg.HostClaim || len(s.cfg.Key) != ed25519.PrivateKeySize || !demoLifeValid(d, &life, time.Now()) || d.ActiveJobID != "" {
		return j, errDemoJob
	}
	sum := sha256.Sum256(src.Archive)
	if len(src.Archive) == 0 || len(src.Archive) > demo.SourceMaxBytes || src.SHA256 != hex.EncodeToString(sum[:]) {
		return j, errDemoJob
	}
	desc := demo.Descriptor{ID: d.ID, Host: d.Host, Lifetime: life.Lifetime, ExpiresAt: life.ExpiresAt}
	if err := s.cfg.Demo.ValidateBinding(desc, d.AccountSqid, d.App, d.Host, life.Lifetime, d.Fleet); err != nil {
		return j, err
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM demo_jobs WHERE state IN ('queued','picked','ready')`).Scan(&n); err != nil {
		return j, err
	}
	if n >= demobuild.QueueLimit {
		return j, errDemoQueueFull
	}
	peers := s.demoEligiblePeers()
	best, load := "", int(^uint(0)>>1)
	var ready demobuild.WorkerReady
	for _, p := range peers {
		if d.AssignedBox != "" && d.AssignedBox != p.box() {
			continue
		}
		var assigned, pending int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM demo_apps d WHERE d.assigned_box=? AND d.purged_at=0 AND EXISTS (SELECT 1 FROM demo_jobs j WHERE j.demo_id=d.demo_id AND j.state='published')`, p.box()).Scan(&assigned); err != nil {
			return j, err
		}
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM demo_jobs WHERE box=? AND state IN ('queued','picked','ready')`, p.box()).Scan(&pending); err != nil {
			return j, err
		}
		if assigned+pending < load {
			best, load, ready = p.box(), assigned+pending, p.ready
		}
	}
	if best == "" {
		return j, errDemoJob
	}
	id, err := demobuild.NewJobID()
	if err != nil {
		return j, err
	}
	deadline := time.Now().Add(demobuild.PickupWindow)
	if end := time.Unix(life.ExpiresAt, 0); end.Before(deadline) {
		deadline = end
	}
	j = demobuild.Job{ID: id, DemoID: d.ID, Account: d.AccountSqid, App: d.App, Host: d.Host, Lifetime: life.Lifetime, Fleet: d.Fleet, Box: best, SourceSHA256: src.SHA256, BundleSHA256: ready.BundleSHA256, Generation: uint64(d.Generation), Attempt: 1, Deadline: deadline}
	wire, err := demobuild.SignJob(s.cfg.Key, j)
	if err != nil {
		return j, err
	}
	raw, _ := json.Marshal(j)
	if _, err = tx.ExecContext(ctx, `INSERT INTO demo_jobs(id,demo_id,generation,attempt,box,deadline,state,wire,job) VALUES(?,?,?,?,?,?,'queued',?,?)`, id, d.ID, d.Generation, j.Attempt, best, j.Deadline.UnixNano(), wire, raw); err != nil {
		return j, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO demo_job_outbox(job_id,source) VALUES(?,?)`, id, src.Archive); err != nil {
		return j, err
	}
	if best != d.AssignedBox {
		if _, err = tx.ExecContext(ctx, `UPDATE demo_serving SET revision=revision+1 WHERE id=1`); err != nil {
			return j, err
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE demo_apps SET assigned_box=?,active_job_id=?,source_sha256=? WHERE demo_id=?`, best, id, sum[:], d.ID)
	return j, err
}

func (s *Server) readDemoJob(ctx context.Context, id string) (demoJobRow, error) {
	return scanDemoJob(s.store.db.QueryRowContext(ctx, `SELECT job,wire,state,result,result_hash,result_by FROM demo_jobs WHERE id=?`, id))
}
func scanDemoJob(row interface{ Scan(...any) error }) (demoJobRow, error) {
	var r demoJobRow
	var raw []byte
	err := row.Scan(&raw, &r.Wire, &r.State, &r.Result, &r.ResultHash, &r.ResultBy)
	if err == nil {
		err = json.Unmarshal(raw, &r.Job)
	}
	return r, err
}

// enqueueDemo delivers an already reserved first job, or reserves an update
// under the app lock. A failed object write leaves the same durable outbox row.
func (s *Server) enqueueDemo(ctx context.Context, d DemoRow, src demobuild.Source) (demobuild.Job, error) {
	var job demobuild.Job
	err := s.withDemoLocked(ctx, d.ID, func(current DemoRow, life AppLife) error {
		if current.Generation != d.Generation {
			return errDemoJob
		}
		if current.ActiveJobID != "" {
			// Only the reservation's returned slot can resume its initial outbox.
			if d.ActiveJobID == "" || d.ActiveJobID != current.ActiveJobID {
				return ErrDemoBusy
			}
			r, err := s.readDemoJob(ctx, current.ActiveJobID)
			if err != nil {
				return err
			}
			if r.Job.SourceSHA256 != src.SHA256 || r.State != "queued" {
				return errDemoJob
			}
			job = r.Job
			return nil
		}
		tx, err := s.store.demoTx(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		cur, life, err := demoJobLife(ctx, tx, current.ID)
		if err != nil {
			return err
		}
		if cur.Generation != d.Generation || cur.ActiveJobID != "" {
			return ErrDemoBusy
		}
		cur.Generation++
		if _, err = tx.ExecContext(ctx, `UPDATE demo_apps SET generation=? WHERE demo_id=?`, cur.Generation, cur.ID); err != nil {
			return err
		}
		job, err = s.insertDemoJob(ctx, tx, cur, life, src)
		if err != nil {
			return err
		}
		return tx.Commit()
	})
	if err != nil {
		return job, err
	}
	s.signalDemoJobs()
	if err := s.flushDemoOutbox(ctx, job.ID); err != nil {
		log.Printf("console: demo outbox pending: %v", err)
	}
	return job, nil
}

func demoJobLife(ctx context.Context, tx *sql.Tx, id string) (DemoRow, AppLife, error) {
	d, err := scanDemo(tx.QueryRowContext(ctx, `SELECT `+demoCols+` FROM demo_apps WHERE demo_id=?`, id))
	if err != nil {
		return d, AppLife{}, err
	}
	life, err := scanAppLife(tx.QueryRowContext(ctx, `SELECT `+appLifeCols+` FROM apps WHERE account_id=? AND app=?`, d.AccountID, d.App))
	if err == nil && !demoLifeValid(d, &life, time.Now()) {
		err = errDemoJob
	}
	return d, life, err
}
func demoJobMatches(d DemoRow, life AppLife, j demobuild.Job) bool {
	return d.ID == j.DemoID && d.AccountSqid == j.Account && d.App == j.App && d.Host == j.Host && d.Fleet == j.Fleet && d.AssignedBox == j.Box && d.Generation == int64(j.Generation) && d.ActiveJobID == j.ID && life.Lifetime == j.Lifetime
}

func (s *Server) flushDemoOutbox(ctx context.Context, id string) error {
	r, err := s.readDemoJob(ctx, id)
	if err != nil {
		return err
	}
	return s.withDemoLocked(ctx, r.Job.DemoID, func(d DemoRow, life AppLife) error {
		r, err = s.readDemoJob(ctx, id)
		if err != nil {
			return err
		}
		if !demoJobMatches(d, life, r.Job) || r.State != "queued" || !time.Now().Before(r.Job.Deadline) {
			return errDemoJob
		}
		var source []byte
		if err := s.store.db.QueryRowContext(ctx, `SELECT source FROM demo_job_outbox WHERE job_id=?`, id).Scan(&source); errors.Is(err, sql.ErrNoRows) {
			return nil
		} else if err != nil {
			return err
		}
		if err := s.putDemoObject(ctx, demoSourceKey(r.Job), source, false); err != nil {
			return err
		}
		if err := s.putDemoObject(ctx, demoJobKey(r.Job), r.Wire, true); err != nil {
			return err
		}
		if _, err := s.store.db.ExecContext(ctx, `DELETE FROM demo_job_outbox WHERE job_id=?`, id); err != nil {
			return err
		}
		s.wakeDemoBox(r.Job.Box)
		return nil
	})
}

// DispatchDemoChanges receives app scopes before any route filtering. It never
// lists apps or polls the watch. SQL remains authoritative over the object hint.
func (s *Server) DispatchDemoChanges(ctx context.Context, scopes []string) error {
	if !s.cfg.Demo.Enabled {
		return nil
	}
	seen := map[string]bool{}
	for _, scope := range scopes {
		parts := strings.Split(scope, "/")
		if len(parts) != 3 || parts[0] != "apps" || parts[1] != s.cfg.Demo.Account || seen[scope] {
			continue
		}
		seen[scope] = true
		var id string
		err := s.store.db.QueryRowContext(ctx, `SELECT active_job_id FROM demo_apps WHERE account_sqid=? AND app=? AND active_job_id!=''`, parts[1], parts[2]).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		r, err := s.readDemoJob(ctx, id)
		if err != nil {
			return err
		}
		if r.State != "queued" {
			continue
		}
		wire, _, err := s.cfg.Releases.Get(ctx, demoJobKey(r.Job))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !bytes.Equal(wire, r.Wire) {
			continue
		}
		s.wakeDemoBox(r.Job.Box)
	}
	return nil
}

func (s *Server) pickupDemo(ctx context.Context, id string, attempt uint32, fleet, box string) ([]byte, error) {
	r, err := s.readDemoJob(ctx, id)
	if err != nil {
		return nil, err
	}
	var wire []byte
	err = s.withDemoLocked(ctx, r.Job.DemoID, func(_ DemoRow, _ AppLife) error {
		tx, err := s.store.demoTx(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		r, err = scanDemoJob(tx.QueryRowContext(ctx, `SELECT job,wire,state,result,result_hash,result_by FROM demo_jobs WHERE id=?`, id))
		if err != nil {
			return err
		}
		d, life, err := demoJobLife(ctx, tx, r.Job.DemoID)
		if err != nil {
			return err
		}
		if !demoJobMatches(d, life, r.Job) || r.Job.Attempt != attempt || r.Job.Fleet != fleet || r.Job.Box != box || r.State != "queued" || !time.Now().Before(r.Job.Deadline) {
			return errDemoJob
		}
		var outbox int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM demo_job_outbox WHERE job_id=?`, id).Scan(&outbox); err != nil {
			return err
		}
		if outbox != 0 {
			return errDemoJob
		}
		// Pickup's new signed deadline is the build deadline. A queued grant never
		// authorizes a build; the worker must use this one returned by atomic pickup.
		r.Job.Deadline = time.Now().Add(demobuild.BuildWindow)
		if end := time.Unix(life.ExpiresAt, 0); end.Before(r.Job.Deadline) {
			r.Job.Deadline = end
		}
		wire, err = demobuild.SignJob(s.cfg.Key, r.Job)
		if err != nil {
			return err
		}
		raw, _ := json.Marshal(r.Job)
		_, err = tx.ExecContext(ctx, `UPDATE demo_jobs SET state='picked',job=?,wire=?,deadline=?,result_by=? WHERE id=?`, raw, wire, r.Job.Deadline.UnixNano(), r.Job.Deadline.Add(demobuild.ResultGrace).UnixNano(), id)
		if err != nil {
			return err
		}
		return tx.Commit()
	})
	if err == nil {
		s.signalDemoJobs()
	}
	return wire, err
}

// ReconcileDemoJobs uses SQL, including apps without routes. Restart fails
// picked work lacking a committed result; ready bytes remain for Task 7.
func (s *Server) ReconcileDemoJobs(ctx context.Context, restart bool) error {
	if err := s.ReconcileDemoClaims(ctx, restart); err != nil {
		log.Printf("console: %s: %v", demoClaimPending, err)
	}
	if !s.cfg.Demo.Enabled {
		return nil
	}
	if err := s.reconcileDemoJobState(ctx, restart); err != nil {
		return err
	}
	if err := s.cleanDemoSpools(ctx, restart); err != nil {
		return err
	}
	rows, err := s.store.db.QueryContext(ctx, `SELECT job_id FROM demo_job_outbox ORDER BY job_id`)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	var errs []error
	for _, id := range ids {
		if err := s.flushDemoOutbox(ctx, id); err != nil {
			errs = append(errs, err)
		}
	}
	if restart && len(errs) > 0 {
		// SQL recovery committed before the outbox replay. Let the console
		// serve and retry these same queued jobs during a store outage.
		log.Printf("console: demo recovery outbox pending: %v", errors.Join(errs...))
		return nil
	}
	return errors.Join(errs...)
}

// ObserveDemoJobs reads only the existing watch's memory. Failed dispatches
// retain their old generation. It adds no Poll or object-store timer.
func (s *Server) ObserveDemoJobs(ctx context.Context, watch *release.ChangeWatch) error {
	if watch == nil {
		return nil
	}
	s.demoJobs.dispatch.Lock()
	defer s.demoJobs.dispatch.Unlock()
	obs, ok := watch.Observed()
	if !ok {
		return nil
	}
	if s.demoJobs.observed == nil {
		s.demoJobs.observed = map[string]uint64{}
	}
	var scopes []string
	for scope, gen := range obs {
		if gen > s.demoJobs.observed[scope] {
			scopes = append(scopes, scope)
		}
	}
	sort.Strings(scopes)
	for _, scope := range scopes {
		if err := s.dispatchDemoClaimChanges(ctx, scope, obs[scope]); err != nil {
			return err
		}
		if err := s.DispatchDemoChanges(ctx, []string{scope}); err != nil {
			return err
		}
		s.demoJobs.observed[scope] = obs[scope]
	}
	return nil
}

// RunDemoJobs observes the existing watch and schedules only pending deadlines.
// Outbox retry/recovery belongs to the existing console backstop.
func (s *Server) RunDemoJobs(ctx context.Context, watch *release.ChangeWatch) {
	if !s.cfg.Demo.Enabled && !s.cfg.Demo.BoxMode() {
		return
	}
	defer s.closeDemoPeers()
	wake := s.demoJobsWake()
	for {
		var changed <-chan struct{}
		if watch != nil {
			changed = watch.Changes()
		}
		if err := s.ObserveDemoJobs(ctx, watch); err != nil {
			log.Printf("console: demo changes: %v", err)
		}
		if s.cfg.Demo.Enabled {
			if err := s.publishReadyDemos(ctx); err != nil {
				log.Printf("console: demo publication: %v", err)
			}
		}
		if err := s.ReconcileDemoClaims(ctx, false); err != nil {
			log.Printf("console: %s: %v", demoClaimPending, err)
		}
		var claimNext sql.NullInt64
		_ = s.store.db.QueryRowContext(ctx, `SELECT min(max(coalesce(p.retry_at,0),?)) FROM demo_claim_ops o LEFT JOIN demo_claim_progress p ON p.operation_id=o.id WHERE o.phase NOT IN ('done','aborted')`, time.Now().Add(time.Second).UnixNano()).Scan(&claimNext)
		if claimNext.Valid {
			// A busy upload may leave an overdue operation for the next pass.
			claimNext.Int64 = max(claimNext.Int64, time.Now().Add(time.Second).UnixNano())
		}
		next, err := s.nextDemoJobDeadline(ctx)
		if claimNext.Valid && (!next.Valid || claimNext.Int64 < next.Int64) {
			next = claimNext
		}
		var timer *time.Timer
		var due <-chan time.Time
		if err == nil && next.Valid {
			timer = time.NewTimer(max(time.Until(time.Unix(0, next.Int64)), time.Millisecond))
			due = timer.C
		}
		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return
		case <-wake:
		case <-changed:
		case <-due:
			if err := s.reconcileDemoJobState(ctx, false); err != nil {
				log.Printf("console: demo deadlines: %v", err)
			}
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

// Admission controls build publication and its timer; claim recovery has its own timer.
func (s *Server) nextDemoJobDeadline(ctx context.Context) (sql.NullInt64, error) {
	var next sql.NullInt64
	if !s.cfg.Demo.Enabled {
		return next, nil
	}
	err := s.store.db.QueryRowContext(ctx, `SELECT min(CASE state WHEN 'queued' THEN deadline WHEN 'ready' THEN ? ELSE result_by END) FROM demo_jobs WHERE state IN ('queued','picked','ready')`, time.Now().Add(time.Second).UnixNano()).Scan(&next)
	return next, err
}

func (s *Server) demoJobsWake() chan struct{} {
	s.demoJobs.mu.Lock()
	defer s.demoJobs.mu.Unlock()
	if s.demoJobs.wake == nil {
		s.demoJobs.wake = make(chan struct{}, 1)
	}
	return s.demoJobs.wake
}
func (s *Server) signalDemoJobs() {
	select {
	case s.demoJobsWake() <- struct{}{}:
	default:
	}
}

// NotifyDemoBox is shared by publication and retirement. The peer's normal
// pass validates all state; the message itself is never authority to start.
func (s *Server) NotifyDemoBox(box string) {
	s.demoJobs.mu.Lock()
	defer s.demoJobs.mu.Unlock()
	if p := s.demoJobs.peers[box]; p != nil {
		p.reconcile = true
		select {
		case p.wake <- struct{}{}:
		default:
		}
	}
}

// demoResultDiagnostics never exposes unchecked worker messages on status.
func demoResultDiagnostics(raw []byte) []demobuild.Diagnostic {
	diagnostics, _ := demoResultDiagnosticStatus(raw)
	return diagnostics
}

func demoResultDiagnosticStatus(raw []byte) ([]demobuild.Diagnostic, bool) {
	var r demobuild.Result
	if json.Unmarshal(raw, &r) != nil {
		return nil, false
	}
	var lines strings.Builder
	for _, d := range r.Diagnostics {
		fmt.Fprintf(&lines, "%s:%d:%s\n", d.File, d.Line, d.Message)
	}
	diagnostics, truncated := demobuild.TrimDiagnosticsWithStatus([]byte(lines.String()))
	return diagnostics, truncated || r.DiagnosticsTruncated
}

// putDemoObject is idempotent after partial or uncertain writes. Source is
// immutable; only the app's current job may replace an existing object, with
// the ETag just read. The caller holds the app lock and has rechecked SQL.
func (s *Server) putDemoObject(ctx context.Context, key string, body []byte, replace bool) error {
	if _, err := s.cfg.Releases.Put(ctx, key, body, ""); err != nil {
		current, etag, readErr := s.cfg.Releases.Get(ctx, key)
		if readErr != nil {
			return err
		}
		if bytes.Equal(current, body) {
			return nil
		}
		if !replace || etag == "" {
			return errDemoJob
		}
		_, err = s.cfg.Releases.Put(ctx, key, body, etag)
		return err
	}
	return nil
}
