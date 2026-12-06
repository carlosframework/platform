package console

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/interactive"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/runs"
)

const (
	runSweepInterval = 30 * time.Second
	// runSweepHousekeepingEvery: expiry and lost-run closing run on every
	// pass, because a caller waits on them; retention and orphans have 24
	// hour thresholds, so they run on every 20th pass (about 10 minutes).
	runSweepHousekeepingEvery = 20
	// orphanCandidateWindow: with the record view armed, orphan
	// housekeeping lists runs/ only for apps with a run-start row this
	// recent, the window in which a run's objects can still be live or
	// awaiting cleanup (S3 change-index design §4.6, codex R2-1).
	orphanCandidateWindow = 48 * time.Hour
	// orphanFullSweepEvery: and once this often it lists every app with
	// records, as it always did, as the backstop.
	orphanFullSweepEvery = 24 * time.Hour
)

// runSweepTimeout bounds one pass, so a hung list or read cannot stall the
// sweep for good. A variable so a test can shorten it.
var runSweepTimeout = 5 * time.Minute

// StartRunSweep runs the run sweep every 30 seconds (run spec §5.8). The
// console has no deadline-sweep loop to join (index item 1), so this is a
// claim worker of its own, started from cmd/console like the others.
func (s *Server) StartRunSweep(ctx context.Context) {
	if s.cfg.HostClaim {
		log.Printf("console: run sweep: off on a host-claim console, where carlos run is refused")
		return
	}
	pass := 0
	lifetimesWorker(ctx, runSweepInterval, func(ctx context.Context) {
		// Each pass is a unit of record work (lifetimes_cutover.go). The
		// housekeeping count advances only on a pass that ran.
		if s.lifetimesIteration(ctx, "run sweep", true, false, func(ctx context.Context) {
			_ = s.jobs.Run(ctx, "StartRunSweep", func(ctx context.Context) error {
				s.runSweepPass(ctx, time.Now(), pass%runSweepHousekeepingEvery == 0)
				return nil
			})
		}) {
			pass++
		}
	})
}

// runSweep is one full pass: every phase.
func (s *Server) runSweep(ctx context.Context, now time.Time) { s.runSweepPass(ctx, now, true) }

// runSweepPass is one pass. Every transition is a CAS on the record, so a box
// or a CLI that acts first wins and the sweep changes nothing: a queued run
// a box picked in the meantime stays picked, a run a box finished stays
// finished. housekeeping adds the terminal-retention and orphan phases to the
// expiry and lost-run phases every pass runs. It is called from one goroutine.
//
// The records are read tolerantly: one account or record that will not read
// must not stop expiry and lost-run closing for the rest of the fleet, and
// each of those acts on a record it read. The orphan phase is the exception:
// a run directory no record names is deleted, so it runs only on a read that
// saw every record. Between housekeeping passes only the records with a run
// or a session marker are judged (runSweepSelector); a housekeeping pass
// judges them all.
//
// With the record view armed the records are read from it (recordWalkStore);
// every write, and the orphan phase's listing of runs/, stays on the bucket,
// and so does the re-read of an orphan's owning record before it is deleted
// (orphanConfirmed).
//
// Interactive sessions (rootfs apps Plan 6, Task 11) ride the same pass:
// first the ends the draining gate refused (finishPendingInteractiveEnds),
// then every pass the markers of dead sessions (interactiveSweep), and with
// housekeeping, on a complete read as the run orphan phase, once a day per
// app, the grants no record names (scanOrphanGrants).
func (s *Server) runSweepPass(ctx context.Context, now time.Time, housekeeping bool) {
	if s.cfg.Releases == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, runSweepTimeout)
	defer cancel()
	if housekeeping {
		// The interactive policy's and approvals' console-DB housekeeping
		// (interactivepolicy.go): no bucket read, so it runs even when the
		// record listing below fails.
		if err := s.store.SweepInteractive(ctx, now); err != nil {
			log.Printf("console: run sweep: interactive approvals: %v", err)
			jobFailed(ctx, fmt.Errorf("run sweep: interactive approvals: %w", err))
		}
	}
	// Approvals that expired, or that the app's lifecycle or a restart
	// cancelled, get their activity row (§8) on every pass, so it follows
	// within the sweep interval; after the housekeeping above, so its
	// expiries get theirs on the same pass.
	if err := s.store.AuditEndedApprovals(ctx, now); err != nil {
		log.Printf("console: run sweep: audit ended approvals: %v", err)
		jobFailed(ctx, fmt.Errorf("run sweep: audit ended approvals: %w", err))
	}
	// Interactive sessions whose end the draining gate refused (rootfs
	// apps Plan 6, PF-4): their writes, under this pass's unit.
	s.finishPendingInteractiveEnds(ctx, now)
	// Fleet runs no box attached to by their pickup deadline (Task 16):
	// forgotten here, and expired below like any queued run.
	s.runRelays.prune(now)
	src, viewed := s.recordWalkStore(ctx, s.cfg.Releases)
	recs, complete, _, cov, err := provision.ListAllRecordsSelected(ctx, src, provision.JudgeFrom(ctx), false, nil, runSweepSelector(housekeeping))
	if runSweepWalked != nil {
		runSweepWalked(recs, complete, cov, err)
	}
	if err != nil {
		log.Printf("console: run sweep: list records: %v", err)
		jobFailed(ctx, fmt.Errorf("run sweep: list records: %w", err))
		return
	}
	if !complete {
		log.Printf("console: run sweep: some records could not be read; their runs wait for a later pass, and no orphan run is deleted on this one")
	}
	s.interactiveSweep(ctx, recs, now)
	named := map[string]bool{}
	grants := map[string]bool{}
	apps := map[[2]string]bool{}
	for _, rec := range recs {
		if ctx.Err() != nil {
			log.Printf("console: run sweep: pass cut short: %v", ctx.Err())
			return
		}
		apps[[2]string{rec.Account, rec.App}] = true
		if m := rec.Interactive; m != nil {
			grants[interactive.GrantKey(rec.Account, rec.App, m.ID)] = true
		}
		r := rec.ActiveRun
		if r == nil {
			continue
		}
		named[runs.Prefix(rec.Account, rec.App, r.ID)] = true
		acct, err := s.store.AccountBySqid(rec.Account)
		if err != nil {
			log.Printf("console: run sweep: account %s: %v", rec.Account, err)
			jobFailed(ctx, fmt.Errorf("run sweep: account %s: %w", rec.Account, err))
			continue
		}
		if acct == nil {
			continue
		}
		c := runCall{acct: acct, app: rec.App, host: rec.Host, id: r.ID}
		switch {
		case r.State == provision.RunQueued && now.After(r.Deadline):
			s.sweepExpireQueued(ctx, c)
		case (r.State == provision.RunPicked || r.State == provision.RunCancel) && now.After(r.Deadline.Add(runs.LostAfter)):
			s.sweepLostRun(ctx, c, r, now)
		case !r.Open() && housekeeping:
			s.sweepTerminalRun(ctx, c, r, now)
		}
	}
	// The orphan phase deletes what no record names, so it needs the whole
	// record set: a housekeeping pass (which judges every record) whose
	// walk was complete. Coverage.Certifies is the one place that is
	// decided (S3 polling part 4, spec §3.1).
	if !housekeeping || !cov.Certifies(complete) {
		return
	}
	candidates, full := s.orphanCandidates(ctx, apps, now)
	for app := range candidates {
		if ctx.Err() != nil {
			log.Printf("console: run sweep: pass cut short: %v", ctx.Err())
			return
		}
		s.sweepOrphanRuns(ctx, app[0], app[1], named, now, viewed)
	}
	if full && s.recordView != nil {
		s.lastOrphanFull = now
	}
	s.scanOrphanGrants(ctx, apps, grants, now)
}

// runSweepSelector is the run sweep's judged selection (S3 polling part 4,
// spec §3.2). A housekeeping pass judges every record (nil): it builds the
// app set and the named runs and grants the orphan phase deletes against.
// Every other pass judges only the records whose body carries an ActiveRun
// or an Interactive marker: there the app set and completeness are not
// consulted (the orphan phase returns first; complete only logs), the
// marker phase acts only on records with Interactive, and the run phase
// only on records with ActiveRun. A body that did not read or decode is
// judged whatever this returns (provision.selectJudged).
func runSweepSelector(housekeeping bool) provision.Selector {
	if housekeeping {
		return nil
	}
	return func(listed []provision.ListedRecord) map[string]bool {
		out := map[string]bool{}
		for _, lr := range listed {
			if lr.Rec != nil && (lr.Rec.ActiveRun != nil || lr.Rec.Interactive != nil) {
				out[lr.Key] = true
			}
		}
		return out
	}
}

// runSweepWalked, set only by tests, is told what each pass's record walk
// returned.
var runSweepWalked func(recs []provision.Record, complete bool, cov provision.Coverage, err error)

// orphanGrantScanEvery is how often each app's interactive/ is scanned for
// orphan grants, whatever the record view's mode (fix round 1, P2 4).
const orphanGrantScanEvery = 24 * time.Hour

// scanOrphanGrants runs sweepOrphanGrants for each app in apps whose last
// scan is a day old (or that this process has not scanned), and forgets the
// apps that no longer have records. A scan that did not list (an error, or
// a store without modification times) is not counted, so the next
// housekeeping pass tries again.
func (s *Server) scanOrphanGrants(ctx context.Context, apps map[[2]string]bool, grants map[string]bool, now time.Time) {
	if s.lastGrantScan == nil {
		s.lastGrantScan = map[[2]string]time.Time{}
	}
	for app := range s.lastGrantScan {
		if !apps[app] {
			delete(s.lastGrantScan, app)
		}
	}
	for app := range apps {
		if last, ok := s.lastGrantScan[app]; ok && now.Sub(last) < orphanGrantScanEvery {
			continue
		}
		if ctx.Err() != nil {
			log.Printf("console: run sweep: pass cut short: %v", ctx.Err())
			return
		}
		if s.sweepOrphanGrants(ctx, app[0], app[1], grants, now) {
			s.lastGrantScan[app] = now
		}
	}
}

// orphanCandidates is the apps whose runs/ the orphan phase lists, out of
// apps, every app with records, and whether that is all of them. Disarmed it
// is all of them, as before the index. Armed (S3 change-index design §4.6,
// codex R2-1) it is only those with a run-start row in the last
// orphanCandidateWindow, except on the first housekeeping after start and
// then once every orphanFullSweepEvery, which take every app, as does a
// failed read of the rows. Orphans are still found by age, not by index
// movement: runs/ is outside every scope. The narrowed set is always a
// subset of apps, so it never lists an app the full sweep would not.
func (s *Server) orphanCandidates(ctx context.Context, apps map[[2]string]bool, now time.Time) (map[[2]string]bool, bool) {
	if s.recordView == nil || s.lastOrphanFull.IsZero() || now.Sub(s.lastOrphanFull) >= orphanFullSweepEvery {
		return apps, true
	}
	recent, err := s.store.AppsWithActionSince("run-start", now.Add(-orphanCandidateWindow))
	if err != nil {
		log.Printf("console: run sweep: recent runs: %v (every app's runs are swept this pass)", err)
		jobFailed(ctx, fmt.Errorf("run sweep: recent runs: %w (every app's runs are swept this pass)", err))
		return apps, true
	}
	out := map[[2]string]bool{}
	for _, r := range recent {
		if app := [2]string{r.Sqid, r.App}; apps[app] {
			out[app] = true
		}
	}
	return out, false
}

// sweepExpireQueued expires a queued run past its pickup deadline. The
// deadline is the record's, stamped at admission after the upload, never
// request.json's requested_at. A box that picked it first wins the CAS, and
// then nothing is written. The result.json and the run-end row are the ones
// the expire route writes.
func (s *Server) sweepExpireQueued(ctx context.Context, c runCall) {
	ctx, cancel := runWriteCtx(ctx)
	defer cancel()
	if _, err := provision.SetRecordRun(ctx, s.cfg.Releases, c.acct.Sqid, c.app, c.host, provision.RunExpire(c.id)); err != nil {
		if !errors.Is(err, provision.ErrRunConflict) && !errors.Is(err, os.ErrNotExist) {
			log.Printf("console: run sweep: %s %s: expire: %v", c.host, c.id, err)
			jobFailed(ctx, fmt.Errorf("run sweep: %s %s: expire: %w", c.host, c.id, err))
		}
		return
	}
	if err := s.endUnpicked(ctx, c, provision.RunExpired); err != nil {
		// The record says expired; the next sweep finds the missing result.
		log.Printf("console: run sweep: %s %s: end after expire: %v", c.host, c.id, err)
		jobFailed(ctx, fmt.Errorf("run sweep: %s %s: end after expire: %w", c.host, c.id, err))
	}
}

// sweepLostRun ends a picked or cancelling run whose box has not reported an
// hour past its deadline. The lost result is create-only, so a result the
// box wrote first stands; the run-end row then says what the result says.
func (s *Server) sweepLostRun(ctx context.Context, c runCall, r *provision.RunState, now time.Time) {
	ctx, cancel := runWriteCtx(ctx)
	defer cancel()
	rel := s.cfg.Releases
	// The ack refuses a last_seq that is not the result's, so a lost result
	// that guessed 0 would let the CLI acknowledge a run with chunks left.
	last, err := runs.LastChunkSeq(ctx, rel, c.acct.Sqid, c.app, c.id)
	if err != nil {
		log.Printf("console: run sweep: %s %s: list chunks: %v", c.host, c.id, err)
		jobFailed(ctx, fmt.Errorf("run sweep: %s %s: list chunks: %w", c.host, c.id, err))
		return
	}
	lost := runs.Result{Interrupted: runs.InterruptedLost, Box: r.Box, LastSeq: last, Ended: now.UTC()}
	if err := runs.WriteResult(ctx, rel, c.acct.Sqid, c.app, c.id, lost); err != nil {
		log.Printf("console: run sweep: %s %s: lost result: %v", c.host, c.id, err)
		jobFailed(ctx, fmt.Errorf("run sweep: %s %s: lost result: %w", c.host, c.id, err))
		return
	}
	if _, err := provision.SetRecordRun(ctx, rel, c.acct.Sqid, c.app, c.host, provision.RunFinish(c.id)); err != nil {
		if !errors.Is(err, provision.ErrRunConflict) && !errors.Is(err, os.ErrNotExist) {
			log.Printf("console: run sweep: %s %s: finish: %v", c.host, c.id, err)
			jobFailed(ctx, fmt.Errorf("run sweep: %s %s: finish: %w", c.host, c.id, err))
		}
		return
	}
	res, err := runs.ReadResult(ctx, rel, c.acct.Sqid, c.app, c.id)
	if err != nil || res == nil {
		return // the run is done; the terminal phase writes the row
	}
	s.auditRunEnd(ctx, c.acct, c.app, c.host, c.id, runEndOutcome(res), res)
}

// sweepTerminalRun clears a terminal run and deletes its objects once its
// result is a day old, or, with no result (a run the record has as done),
// once its deadline is. The record is cleared first and the objects deleted
// only if that landed, as the ack does: a run the record still names keeps
// its objects. A delete cut short leaves request.json, which the orphan pass
// finishes from.
func (s *Server) sweepTerminalRun(ctx context.Context, c runCall, r *provision.RunState, now time.Time) {
	ctx, cancel := runWriteCtx(ctx)
	defer cancel()
	rel := s.cfg.Releases
	res, err := runs.ReadResult(ctx, rel, c.acct.Sqid, c.app, c.id)
	if err != nil {
		return
	}
	ended := r.Deadline
	switch {
	case res != nil && !res.Ended.IsZero():
		ended = res.Ended
	case res == nil && (r.State == provision.RunCancelled || r.State == provision.RunExpired):
		// The console that ended this run died before it wrote the result
		// and the run-end row. Write them now (both create-only); the day
		// starts from here.
		if _, err := runs.ReadRequest(ctx, rel, c.acct.Sqid, c.app, c.id); err == nil {
			if err := s.endUnpicked(ctx, c, r.State); err != nil {
				log.Printf("console: run sweep: %s %s: end %s run: %v", c.host, c.id, r.State, err)
				jobFailed(ctx, fmt.Errorf("run sweep: %s %s: end %s run: %w", c.host, c.id, r.State, err))
			}
			return
		}
	}
	if res != nil {
		// The run-end row for any terminal run with a result, before anything
		// is cleared: a run nobody followed or acked (a box's own finish), or
		// one whose sweep died after the done CAS, has no row yet. The marker
		// makes this a no-op when the row exists.
		s.auditRunEnd(ctx, c.acct, c.app, c.host, c.id, runEndOutcome(res), res)
	}
	if now.Sub(ended) <= runs.KeepFor {
		return
	}
	if _, err := provision.SetRecordRun(ctx, rel, c.acct.Sqid, c.app, c.host, provision.RunClear(c.id)); err != nil {
		if !errors.Is(err, provision.ErrRunConflict) && !errors.Is(err, os.ErrNotExist) {
			log.Printf("console: run sweep: %s %s: clear: %v", c.host, c.id, err)
			jobFailed(ctx, fmt.Errorf("run sweep: %s %s: clear: %w", c.host, c.id, err))
		}
		return
	}
	if err := runs.DeleteRun(ctx, rel, c.acct.Sqid, c.app, c.id); err != nil {
		log.Printf("console: run sweep: %s %s: delete: %v", c.host, c.id, err)
		jobFailed(ctx, fmt.Errorf("run sweep: %s %s: delete: %w", c.host, c.id, err))
	}
}

// sweepOrphanRuns deletes run directories no record names: acknowledged
// runs whose delete was cut short, runs replaced by a later admission,
// admissions that lost their CAS or whose outcome was unknown, runs of
// deleted hosts. With a request.json the directory goes once the request is
// a day old, after its run-end row (orphanRunEnd). Without one it is a stray
// (request.json is written first and deleted last but for the audited
// marker, so it is neither a create in flight nor a run anyone can read): it
// goes once its newest object is a day old, and stays when the store cannot
// say.
func (s *Server) sweepOrphanRuns(ctx context.Context, acct, app string, named map[string]bool, now time.Time, confirm bool) {
	rel := s.cfg.Releases
	dirs, err := rel.ListDirs(ctx, runs.RunsPrefix(acct, app))
	if err != nil {
		return
	}
	var account *Account
	accountRead := false
	for _, dir := range dirs {
		if named[dir] {
			continue
		}
		id := strings.TrimSuffix(strings.TrimPrefix(dir, runs.RunsPrefix(acct, app)), "/")
		if !runs.ValidID(id) {
			continue
		}
		req, err := runs.ReadRequest(ctx, rel, acct, app, id)
		switch {
		case err == nil:
			if now.Sub(req.RequestedAt) <= runs.KeepFor {
				continue
			}
			if confirm && !s.orphanConfirmed(ctx, acct, app, req.Host, id) {
				continue
			}
			if !accountRead {
				if account, err = s.store.AccountBySqid(acct); err != nil {
					log.Printf("console: run sweep: account %s: %v", acct, err)
					jobFailed(ctx, fmt.Errorf("run sweep: account %s: %w", acct, err))
					return // no run of it is deleted before its row can be written
				}
				accountRead = true
			}
			if account != nil && !s.orphanRunEnd(ctx, account, app, req.Host, id, now) {
				continue
			}
		case errors.Is(err, os.ErrNotExist):
			if !s.strayIsOld(ctx, dir, now) {
				continue
			}
		default:
			continue
		}
		if err := runs.DeleteRun(ctx, rel, acct, app, id); err != nil {
			log.Printf("console: run sweep: %s/%s %s: delete orphan: %v", acct, app, id, err)
			jobFailed(ctx, fmt.Errorf("run sweep: %s/%s %s: delete orphan: %w", acct, app, id, err))
		}
	}
}

// orphanConfirmed reads the run's owning record from the bucket, judged,
// before an orphan the record view's walk found is deleted. The judged walk
// over a snapshot omits a record migrated after the snapshot was taken (its
// old body beside the bucket's newer slot reads stale), so the walk's
// absence is not the bucket's. The run is an orphan only when the bucket has
// no valid record for its host or that record names another run; a read
// that fails keeps it for a later pass.
func (s *Server) orphanConfirmed(ctx context.Context, acct, app, host, id string) bool {
	rec, _, err := s.readRecord(ctx, acct, app, host)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return true
	case err != nil:
		log.Printf("console: run sweep: %s/%s %s: re-read the owning record %s: %v (kept this pass)", acct, app, id, host, err)
		jobFailed(ctx, fmt.Errorf("run sweep: %s/%s %s: re-read the owning record %s: %w (kept this pass)", acct, app, id, host, err))
		return false
	}
	return rec.ActiveRun == nil || rec.ActiveRun.ID != id
}

// orphanRunEnd writes an orphan run's run-end row before its objects go
// (run spec §6). A run that ended with no follower and was replaced by a
// later admission before a housekeeping pass, or whose record let it go,
// has none yet. With a result the row says what it says; without one the
// run never came back, so it gets a lost result (create-only: a result the
// box writes first stands) and the row says that. The audited marker makes
// this a no-op for a run that has its row. It reports whether the run may
// be deleted.
func (s *Server) orphanRunEnd(ctx context.Context, acct *Account, app, host, id string, now time.Time) bool {
	rel := s.cfg.Releases
	res, err := runs.ReadResult(ctx, rel, acct.Sqid, app, id)
	if err != nil {
		log.Printf("console: run sweep: %s/%s %s: read orphan result: %v", acct.Sqid, app, id, err)
		jobFailed(ctx, fmt.Errorf("run sweep: %s/%s %s: read orphan result: %w", acct.Sqid, app, id, err))
		return false
	}
	if res == nil {
		last, err := runs.LastChunkSeq(ctx, rel, acct.Sqid, app, id)
		if err != nil {
			log.Printf("console: run sweep: %s/%s %s: list orphan chunks: %v", acct.Sqid, app, id, err)
			jobFailed(ctx, fmt.Errorf("run sweep: %s/%s %s: list orphan chunks: %w", acct.Sqid, app, id, err))
			return false
		}
		lost := runs.Result{Interrupted: runs.InterruptedLost, LastSeq: last, Ended: now.UTC()}
		if err := runs.WriteResult(ctx, rel, acct.Sqid, app, id, lost); err != nil {
			log.Printf("console: run sweep: %s/%s %s: orphan lost result: %v", acct.Sqid, app, id, err)
			jobFailed(ctx, fmt.Errorf("run sweep: %s/%s %s: orphan lost result: %w", acct.Sqid, app, id, err))
			return false
		}
		if res, err = runs.ReadResult(ctx, rel, acct.Sqid, app, id); err != nil || res == nil {
			log.Printf("console: run sweep: %s/%s %s: read orphan result back: %v", acct.Sqid, app, id, err)
			jobFailed(ctx, fmt.Errorf("run sweep: %s/%s %s: read orphan result back: %w", acct.Sqid, app, id, cmp.Or(err, os.ErrNotExist)))
			return false
		}
	}
	s.auditRunEnd(ctx, acct, app, host, id, runEndOutcome(res), res)
	// The marker stands only once the row has had its chance; a marker the
	// bucket refused leaves the run for the next pass.
	if _, _, err := rel.Get(ctx, runs.AuditedKey(acct.Sqid, app, id)); err != nil {
		log.Printf("console: run sweep: %s/%s %s: no audit marker yet, delete left for a later pass: %v", acct.Sqid, app, id, err)
		jobFailed(ctx, fmt.Errorf("run sweep: %s/%s %s: no audit marker yet, delete left for a later pass: %w", acct.Sqid, app, id, err))
		return false
	}
	return true
}

// strayIsOld reports whether a run directory with no request.json has had
// nothing written to it for a day. A store that cannot list modification
// times (both real stores can) leaves strays alone.
func (s *Server) strayIsOld(ctx context.Context, dir string, now time.Time) bool {
	ml, ok := s.cfg.Releases.(release.ModLister)
	if !ok {
		return false
	}
	objs, err := ml.ListMod(ctx, dir)
	if err != nil || len(objs) == 0 {
		return false
	}
	newest := objs[0].Mod
	for _, o := range objs[1:] {
		if o.Mod.After(newest) {
			newest = o.Mod
		}
	}
	return now.Sub(newest) > runs.KeepFor
}

// ---- interactive sessions (rootfs apps Plan 6, Task 11) ---------------------

// interactiveSweep is the marker phase: it clears the marker of every dead
// session in recs and deletes its grant. A marker is dead when another
// console process admitted it (Console is not this boot: its hub is gone
// with it), or when its PickupBy has passed and this console's hub does not
// hold its id. An id the hub holds in endPending is left to
// finishPendingInteractiveEnds, which ran first in this pass with the
// session's own End, and an id whose end step's writes are in flight
// (ending) to that step: the hub owns their rows. An interactive-end row
// with reason lost is written for each other marker it clears, or finds
// replaced, unless the session has an end row already.
func (s *Server) interactiveSweep(ctx context.Context, recs []provision.Record, now time.Time) {
	h := s.interactive
	if h == nil {
		return
	}
	for _, rec := range recs {
		m := rec.Interactive
		if m == nil {
			continue
		}
		if ctx.Err() != nil {
			log.Printf("console: run sweep: interactive phase cut short: %v", ctx.Err())
			return
		}
		state := h.stateOf(m.ID)
		if state == hubPending || state == hubEnding {
			continue
		}
		if m.Console == s.bootID && (state == hubHeld || !now.After(m.PickupBy)) {
			continue
		}
		s.clearDeadMarker(ctx, rec, *m, now, state == hubEnded)
	}
}

// clearDeadMarker clears one dead session's marker (InteractiveClear), then
// deletes its grant, then writes its lost row unless ended. A marker that
// changed since the read (another session replaced it, or it was cleared,
// or the record went) is not this phase's to clear: the old grant is still
// deleted, and its lost row is written unless the session has an end row
// (fix round 1, P2 3), checked in the audit table (auditInteractiveEnd). A
// grant delete that fails after the clear landed leaves the rest to
// finishPendingInteractiveEnds (endPending), so the row is written once,
// after the delete.
func (s *Server) clearDeadMarker(ctx context.Context, rec provision.Record, m provision.InteractiveState, now time.Time, ended bool) {
	acct, err := s.store.AccountBySqid(rec.Account)
	if err != nil {
		log.Printf("console: run sweep: account %s: %v", rec.Account, err)
		jobFailed(ctx, fmt.Errorf("run sweep: account %s: %w", rec.Account, err))
		return // no marker is cleared before its row can be written
	}
	if acct == nil {
		return
	}
	sess := &hubSession{id: m.ID, acct: rec.Account, app: rec.App, host: rec.Host, by: m.By, account: acct, pickupBy: m.PickupBy}
	ctx, cancel := runWriteCtx(ctx)
	defer cancel()
	_, err = provision.SetRecordInteractive(ctx, s.cfg.Releases, rec.Account, rec.App, rec.Host, provision.InteractiveClear(m.ID))
	switch {
	case errors.Is(err, provision.ErrInteractiveConflict) || errors.Is(err, os.ErrNotExist):
		if err := s.deleteGrant(ctx, sess); err != nil {
			log.Printf("console: run sweep: %s/%s/%s: interactive %s grant: %v", rec.Account, rec.App, rec.Host, m.ID, err)
			jobFailed(ctx, fmt.Errorf("run sweep: %s/%s/%s: interactive %s grant: %w", rec.Account, rec.App, rec.Host, m.ID, err))
		}
		if !ended {
			s.sweepEndRow(ctx, acct, rec, m, now)
		}
		return
	case err != nil:
		log.Printf("console: run sweep: %s/%s/%s: clear interactive %s: %v", rec.Account, rec.App, rec.Host, m.ID, err)
		jobFailed(ctx, fmt.Errorf("run sweep: %s/%s/%s: clear interactive %s: %w", rec.Account, rec.App, rec.Host, m.ID, err))
		return
	}
	e := interactive.End{Reason: interactive.EndLost, Ended: now.UTC()}
	if err := s.deleteGrant(ctx, sess); err != nil {
		log.Printf("console: run sweep: %s/%s/%s: interactive %s grant waits for a later pass: %v", rec.Account, rec.App, rec.Host, m.ID, err)
		jobFailed(ctx, fmt.Errorf("run sweep: %s/%s/%s: interactive %s grant: %w", rec.Account, rec.App, rec.Host, m.ID, err))
		if ended {
			s.interactive.pendGrant(sess)
		} else {
			s.interactive.pend(sess, e)
		}
		return
	}
	if ended {
		return
	}
	s.sweepEndRow(ctx, acct, rec, m, now)
}

// sweepEndRow writes a dead session's lost row, unless it has an end row.
// A check that fails leaves the row in endPending for the next pass (fix
// round 2): the marker it came from is gone by now.
func (s *Server) sweepEndRow(ctx context.Context, acct *Account, rec provision.Record, m provision.InteractiveState, now time.Time) {
	e := interactive.End{Reason: interactive.EndLost, Ended: now.UTC()}
	err := s.auditInteractiveEnd(acct, rec.App, rec.Host, m.By, m.ID, e)
	if err != nil {
		log.Printf("console: run sweep: %s/%s/%s: interactive %s end row waits for a later pass: %v", rec.Account, rec.App, rec.Host, m.ID, err)
		jobFailed(ctx, fmt.Errorf("run sweep: %s/%s/%s: interactive %s end row: %w", rec.Account, rec.App, rec.Host, m.ID, err))
		s.interactive.pendRow(&hubSession{id: m.ID, acct: rec.Account, app: rec.App, host: rec.Host, by: m.By, account: acct, pickupBy: m.PickupBy}, e)
	}
}

// sweepOrphanGrants deletes the session grants under acct/app's interactive/
// that no record names and that are older than runs.KeepFor: grants of
// sessions whose end was cut short, of admissions that lost their CAS, of
// markers a later admission replaced. Only keys of the grant shape
// (interactive.GrantKey of a valid id, which holds no slash) are touched.
// Age is the object's modification time, from the one listing; a store
// that cannot list modification times leaves every grant alone. A session
// lasts at most its pickup window and MaxDuration and a minute, so a
// day-old grant is never a live one, whatever a stale record view says,
// and an endPending grant it deletes first is one the pending pass then
// finds already gone. It reports whether it listed. Its requests: the
// listing's pages (ListMod pages at 1000 keys) and, per orphan, a DELETE
// and its change-index GET and PUT.
func (s *Server) sweepOrphanGrants(ctx context.Context, acct, app string, named map[string]bool, now time.Time) bool {
	ml, ok := s.cfg.Releases.(release.ModLister)
	if !ok {
		return false
	}
	prefix := interactive.Prefix(acct, app)
	objs, err := ml.ListMod(ctx, prefix)
	if err != nil {
		log.Printf("console: run sweep: %s/%s: list interactive grants: %v", acct, app, err)
		jobFailed(ctx, fmt.Errorf("run sweep: %s/%s: list interactive grants: %w", acct, app, err))
		return false
	}
	for _, o := range objs {
		id, ok := strings.CutSuffix(strings.TrimPrefix(o.Key, prefix), ".json")
		if !ok || !interactive.ValidID(id) || named[o.Key] || now.Sub(o.Mod) <= runs.KeepFor {
			continue
		}
		if err := s.cfg.Releases.Delete(ctx, o.Key); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("console: run sweep: %s/%s: delete orphan grant %s: %v", acct, app, id, err)
			jobFailed(ctx, fmt.Errorf("run sweep: %s/%s: delete orphan grant %s: %w", acct, app, id, err))
		}
	}
	return true
}
