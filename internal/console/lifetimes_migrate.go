package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The lazy migration (self-serve moves plan 1, Task 5): a fieldless record
// whose hostname has no slot moves into a slot-governed lifetime at
// incarnation 1 through a persisted intent (record_migrations):
//
//	(1) the record marked by CAS: incarnation_migrating = the operation id;
//	    from here WriteRecord refuses every writer but this migration;
//	(2) the slot {1, live, this key, "migration " + op} bound to the marked
//	    ETag, create-only (If-Match over this migration's own slot);
//	(3) the record rewritten at incarnation 1 with the marker removed.
//
// The judge vouches for the record at every step: marked with no slot,
// marked under its own migration slot bound to its ETag, and at incarnation 1
// under that slot. migrationDispatch is the only way into the steps: at the
// first entry, after every CAS conflict and at every recovery, so a marker
// that lands late (a crashed console's PUT) is always recognised as this
// operation's and finished, never stranded.

const (
	// lifetimesMigrateInterval is the pass's cadence while it finds work;
	// lifetimesMigrateIdleInterval after a pass that found no candidate.
	lifetimesMigrateInterval     = 60 * time.Second
	lifetimesMigrateIdleInterval = 10 * time.Minute
	// migrationPassLimit is how many records one pass migrates at most.
	migrationPassLimit = 50
	// migrationMarkRounds bounds an unbound migration's marker CAS retries
	// within one entry; past it the row stays pending.
	migrationMarkRounds = 5
	// migrationRounds bounds the dispatcher loop of one entry.
	migrationRounds = 12
)

// migrationIntent is the slot intent of a migration.
func migrationIntent(m Migration) string { return "migration " + m.OpID }

// migrationSlot is the slot a migration writes, bound to the marked ETag.
func migrationSlot(m Migration, markedETag string) provision.HostIncarnation {
	return provision.HostIncarnation{Incarnation: 1, State: provision.SlotLive, Account: m.Account, App: m.App,
		Intent: migrationIntent(m), RecordETag: markedETag}
}

// migrationOwnsSlot reports whether slot is this migration's, whatever body
// it is bound to.
func migrationOwnsSlot(slot *provision.HostIncarnation, m Migration) bool {
	return slot != nil && slot.Incarnation == 1 && slot.State == provision.SlotLive &&
		slotOwnedBy(slot, m.Account, m.App) && slot.Intent == migrationIntent(m)
}

// fieldless reports whether rec is a legacy record: no incarnation, no
// marker, not a tombstone.
func fieldless(rec *provision.Record) bool {
	return rec != nil && rec.Incarnation == 0 && rec.IncarnationMigrating == "" && !rec.Retired
}

// preLifetime reports whether rec has no lifetime yet: no incarnation, not a
// tombstone, marked or not. The pass selects these; a marker on one it is
// admitted for belongs to an operation whose row is gone, and the migration
// adopts it.
func preLifetime(rec *provision.Record) bool {
	return rec != nil && rec.Incarnation == 0 && !rec.Retired
}

// migrationAction is what the dispatcher chose.
type migrationAction int

const (
	migrateOwnMarker  migrationAction = iota + 1 // the record carries this migration's marker: (2), (3)
	migrateDone                                  // incarnation 1 under this migration's slot: committed
	migrateMark                                  // eligible: (1)
	migrateAdopt                                 // another operation's marker and no slot: (1) over it
	migrateMoved                                 // bound, eligible at another ETag: fence, superseded, a CAS conflict
	migrateWait                                  // unreadable: pending
	migrateQuarantine                            // a corrupt body and no slot: copy it aside, delete it, superseded
	migrateSupersede                             // anything else: fence a present record, superseded
)

// migrationDispatch chooses m's next step from obs alone.
func migrationDispatch(obs provision.Observation, m Migration) migrationAction {
	switch {
	case obs.Verdict == provision.LifetimeUnreadable:
		return migrateWait
	case obs.Verdict == provision.LifetimeCorrupt && obs.Slot == nil:
		return migrateQuarantine
	case !obs.Present || obs.Rec == nil:
		return migrateSupersede
	}
	rec := obs.Rec
	switch {
	case !rec.Retired && rec.IncarnationMigrating == m.OpID:
		return migrateOwnMarker
	case !rec.Retired && rec.IncarnationMigrating == "" && rec.Incarnation == 1 && migrationOwnsSlot(obs.Slot, m):
		return migrateDone
	case preLifetime(rec) && obs.Slot == nil:
		// Unmarked, or marked by another operation: admitted under the
		// hostname lock, no other operation of the hostname is pending, so
		// that marker's row is gone and nothing will finish it but us.
		if m.ExpectETag != "" && obs.ETag != m.ExpectETag {
			return migrateMoved
		}
		if rec.IncarnationMigrating != "" {
			return migrateAdopt
		}
		return migrateMark
	}
	return migrateSupersede
}

// migrateHostLifetimeLocked migrates acct/app/host's fieldless record. The
// caller holds s.lockApp then the hostname lock (the lock table).
// expectETag == "" is unbound: the migration retries from whatever record is
// current. A real ETag binds the marker CAS to that read: a record that moved
// since is release.ErrCASConflict with the migration superseded.
//
// It returns the record as written (state committed); or state superseded
// (another lifetime, a gone or corrupt body; nil error); or errLifetimePending
// (state pending: recovery owns the row); or, before the row is durable,
// errLifetimeSettling or an ordinary error with nothing persisted.
func (s *Server) migrateHostLifetimeLocked(ctx context.Context, h signinHold, acct, app, host, expectETag string) (*provision.Record, []byte, string, string, error) {
	if err := s.admit(host, ""); err != nil {
		return nil, nil, "", "", err
	}
	opID, err := newLifetimeOpID()
	if err != nil {
		return nil, nil, "", "", err
	}
	m := Migration{OpID: opID, Account: acct, App: app, Host: host, ExpectETag: expectETag, State: lifetimePending}
	if err := s.store.BeginMigration(m); err != nil {
		return nil, nil, "", "", fmt.Errorf("console: lifetimes: begin the migration of %s: %w", host, err)
	}
	// Durable from here: pending, terminal or the record.
	return s.migrationStepsLocked(ctx, h, m)
}

// migrationPending is the answer for a row left pending.
func migrationPending() (*provision.Record, []byte, string, string, error) {
	return nil, nil, "", lifetimePending, errLifetimePending
}

// settleMigration moves m to a terminal state: done when written,
// errLifetimePending when not.
func (s *Server) settleMigration(ctx context.Context, m Migration, state string, done error) (*provision.Record, []byte, string, string, error) {
	if err := s.store.SetMigrationState(m.OpID, state); err != nil {
		log.Printf("console: lifetimes: migration %s of %s: mark %s: %v (pending)", m.OpID, m.Host, state, err)
		jobFailed(ctx, fmt.Errorf("lifetimes: migration %s of %s: mark %s: %w (pending)", m.OpID, m.Host, state, err))
		return migrationPending()
	}
	return nil, nil, "", state, done
}

// migrationJobFailed fails the run ctx carries (jobFailed) when a
// migration step's log line carries an error. A line with no error (the
// record is unreadable, or superseded) is a state, not a failure.
func migrationJobFailed(ctx context.Context, m Migration, args []any) {
	for _, a := range args {
		if err, ok := a.(error); ok && err != nil {
			jobFailed(ctx, fmt.Errorf("lifetimes: migration %s of %s: %w", m.OpID, m.Host, err))
			return
		}
	}
}

// migrationStepsLocked is the dispatcher loop: classify, dispatch, act, and
// classify again after every step that may have changed what is there.
func (s *Server) migrationStepsLocked(ctx context.Context, h signinHold, m Migration) (*provision.Record, []byte, string, string, error) {
	key := provision.RecordKey(m.Account, m.App, m.Host)
	logf := func(format string, args ...any) {
		log.Printf("console: lifetimes: migration %s of %s: "+format, append([]any{m.OpID, m.Host}, args...)...)
		migrationJobFailed(ctx, m, args)
	}
	marks := 0
	for round := 0; round < migrationRounds; round++ {
		obs, err := s.classifyLocked(ctx, m.Account, m.App, m.Host)
		if err != nil {
			logf("%v (pending)", err)
			return migrationPending()
		}
		switch migrationDispatch(obs, m) {
		case migrateWait:
			logf("unreadable (pending)")
			return migrationPending()
		case migrateDone:
			if err := s.store.SetMigrationState(m.OpID, lifetimeCommitted); err != nil {
				logf("commit: %v (pending; the record stands)", err)
				return migrationPending()
			}
			return obs.Rec, obs.Raw, obs.ETag, lifetimeCommitted, nil
		case migrateOwnMarker:
			return s.migrationFinishLocked(ctx, m, obs)
		case migrateMark, migrateAdopt:
			if marks == migrationMarkRounds {
				logf("the record kept changing under %d marker writes (pending)", marks)
				return migrationPending()
			}
			marks++
			marked, err := s.migrationMarkLocked(ctx, m, obs)
			if errors.Is(err, release.ErrCASConflict) {
				continue // dispatch again from what is there now
			}
			if err != nil {
				logf("mark the record: %v (pending)", err)
				return migrationPending()
			}
			if err := s.store.SetMigrationMarkedETag(m.OpID, marked); err != nil {
				logf("persist the marked ETag: %v (pending)", err)
				return migrationPending()
			}
			m.MarkedETag = marked
		case migrateMoved:
			_, redispatch, err := s.terminateFenced(ctx, m.Account, m.App, m.Host, fenceOwner{MarkerID: m.OpID}, func() error {
				return s.store.SetMigrationState(m.OpID, lifetimeSuperseded)
			})
			switch {
			case err != nil:
				return migrationPending()
			case redispatch:
				continue
			}
			return nil, nil, "", lifetimeSuperseded,
				fmt.Errorf("console: lifetimes: %s changed since it was read: %w", key, release.ErrCASConflict)
		case migrateQuarantine:
			if err := s.quarantineCopy(ctx, m.Account, m.App, m.Host, obs.Raw, obs.ETag); err != nil {
				logf("quarantine the corrupt body: %v (pending)", err)
				return migrationPending()
			}
			err := s.deleteRecordIfMatch(ctx, h, m.Account, m.App, key, obs.ETag)
			if errors.Is(err, release.ErrCASConflict) {
				continue
			}
			if err != nil {
				logf("remove the corrupt body: %v (pending)", err)
				return migrationPending()
			}
			return s.settleMigration(ctx, m, lifetimeSuperseded, nil)
		case migrateSupersede:
			if !obs.Present {
				return s.settleMigration(ctx, m, lifetimeSuperseded, nil)
			}
			if obs.Verdict == provision.LifetimeCorrupt {
				s.lifetimeLogHourly("migration-corrupt "+m.OpID, "console: lifetimes: migration %s: the body at %s is corrupt under a slot and needs operator attention", m.OpID, key)
				jobFailed(ctx, fmt.Errorf("lifetimes: migration %s: the body at %s is corrupt under a slot and needs operator attention", m.OpID, key))
			}
			_, redispatch, err := s.terminateFenced(ctx, m.Account, m.App, m.Host, fenceOwner{MarkerID: m.OpID}, func() error {
				return s.store.SetMigrationState(m.OpID, lifetimeSuperseded)
			})
			switch {
			case err != nil:
				return migrationPending()
			case redispatch:
				continue
			}
			return nil, nil, "", lifetimeSuperseded, nil
		}
	}
	logf("no settled step after %d rounds (pending)", migrationRounds)
	return migrationPending()
}

// migrationMarkLocked is step (1): the observed bytes with this migration's
// marker set, by CAS from the observed ETag, the record sequence on. Over
// another operation's marker (an adoption) the write carries that marker's
// id, the one writer the marker admits. It returns the marked ETag.
func (s *Server) migrationMarkLocked(ctx context.Context, m Migration, obs provision.Observation) (string, error) {
	writer, err := provision.RecordMarker(obs.Raw)
	if err != nil {
		return "", err
	}
	if writer == "" {
		writer = m.OpID
	}
	marked, err := provision.MarkMigrating(obs.Raw, m.OpID)
	if err != nil {
		return "", err
	}
	wctx := provision.WithMigration(provision.WithRecordSequence(ctx), writer)
	etag, _, err := provision.WriteRecord(wctx, s.cfg.Releases, provision.RecordKey(m.Account, m.App, m.Host), obs.Raw, marked, obs.ETag)
	return etag, err
}

// migrationFinishLocked continues from a record carrying m's marker: the
// marked ETag persisted when the row lacks it, (2) unless the slot is already
// this migration's bound to that ETag, then (3) and committed.
func (s *Server) migrationFinishLocked(ctx context.Context, m Migration, obs provision.Observation) (*provision.Record, []byte, string, string, error) {
	key := provision.RecordKey(m.Account, m.App, m.Host)
	logf := func(format string, args ...any) {
		log.Printf("console: lifetimes: migration %s of %s: "+format, append([]any{m.OpID, m.Host}, args...)...)
		migrationJobFailed(ctx, m, args)
	}
	if m.MarkedETag != obs.ETag {
		if err := s.store.SetMigrationMarkedETag(m.OpID, obs.ETag); err != nil {
			logf("persist the marked ETag: %v (pending)", err)
			return migrationPending()
		}
		m.MarkedETag = obs.ETag
	}
	// (2)
	if !migrationOwnsSlot(obs.Slot, m) || obs.Slot.RecordETag != obs.ETag {
		ifMatch := ""
		if migrationOwnsSlot(obs.Slot, m) {
			ifMatch = obs.SlotETag
		}
		_, err := provision.WriteHostIncarnation(ctx, s.cfg.Releases, m.Host, migrationSlot(m, obs.ETag), ifMatch)
		if errors.Is(err, release.ErrCASConflict) {
			slot, _, rerr := provision.ReadHostIncarnation(ctx, s.cfg.Releases, m.Host)
			switch {
			case rerr != nil:
				logf("re-read the slot: %v (pending)", rerr)
				return migrationPending()
			case !migrationOwnsSlot(slot, m):
				// Another lifetime took the hostname: under its slot the
				// marked record is stale, and no write of ours is left.
				logf("the slot is %+v, not this migration's (superseded)", slot)
				return s.settleMigration(ctx, m, lifetimeSuperseded, nil)
			}
		} else if err != nil {
			logf("write the slot: %v (pending)", err)
			return migrationPending()
		}
	}
	// (3)
	final, err := provision.FinishMigration(obs.Raw)
	if err != nil {
		logf("the final body: %v (pending)", err)
		return migrationPending()
	}
	wctx := provision.WithMigration(provision.WithRecordSequence(ctx), m.OpID)
	etag, _, err := provision.WriteRecord(wctx, s.cfg.Releases, key, obs.Raw, final, obs.ETag)
	if errors.Is(err, release.ErrCASConflict) {
		again, rerr := s.classifyLocked(ctx, m.Account, m.App, m.Host)
		if rerr != nil || migrationDispatch(again, m) != migrateDone {
			logf("the final write lost (%v; pending)", rerr)
			return migrationPending()
		}
		obs, etag = again, again.ETag
		final = nil
	} else if err != nil {
		logf("write the final record: %v (pending)", err)
		return migrationPending()
	}
	rec, raw := obs.Rec, obs.Raw
	if final != nil {
		// The bytes WriteRecord put: the final body with record_seq advanced.
		if raw, err = provision.AdvanceRecordSequence(obs.Raw, final); err == nil {
			var decoded provision.Record
			decoded, err = provision.DecodeRecord(raw)
			rec = &decoded
		}
		if err != nil {
			logf("decode the final record: %v (pending; the record stands)", err)
			return migrationPending()
		}
	}
	if err := s.store.SetMigrationState(m.OpID, lifetimeCommitted); err != nil {
		logf("commit: %v (pending; the record stands)", err)
		return migrationPending()
	}
	return rec, raw, etag, lifetimeCommitted, nil
}

// quarantineCopy copies a corrupt record body to
// control/quarantine/<account>/<app>/<host>.<unix nanos>.json, create-only,
// and does not touch the record key.
func (s *Server) quarantineCopy(ctx context.Context, acct, app, host string, raw []byte, etag string) error {
	key := fmt.Sprintf("control/quarantine/%s/%s/%s.%d.json", acct, app, host, time.Now().UnixNano())
	if _, err := s.cfg.Releases.Put(ctx, key, raw, ""); err != nil {
		return fmt.Errorf("console: lifetimes: quarantine %s/%s/%s: %w", acct, app, host, err)
	}
	log.Printf("console: lifetimes: the corrupt record %s/%s/%s (ETag %s) is copied to %s", acct, app, host, etag, key)
	return nil
}

// recoverMigrationLocked is the migration table: admitted against every other
// pending operation of the hostname, then the dispatcher from a fresh
// classification.
func (s *Server) recoverMigrationLocked(ctx context.Context, h signinHold, m Migration) {
	logKey := "migration " + m.OpID
	if err := s.admit(m.Host, m.OpID); err != nil {
		s.lifetimeLogHourly(logKey, "console: lifetime recovery: migration %s of %s waits: %v", m.OpID, m.Host, err)
		return
	}
	if _, _, _, state, _ := s.migrationStepsLocked(ctx, h, m); state == lifetimePending {
		s.lifetimeLogHourly(logKey, "console: lifetime recovery: migration %s of %s stays pending", m.OpID, m.Host)
	}
}

// ---- the pass ----------------------------------------------------------------

// StartIncarnationMigrationPass migrates fieldless records now and every 60
// seconds for the life of the process, behind CARLOS_LIFETIMES_MIGRATE=1.
// Each iteration is a unit of record work admitted as a writer, and it does
// work only when admitted on. A host-claim console has no lifetimes.
func (s *Server) StartIncarnationMigrationPass(ctx context.Context) {
	if s.cfg.HostClaim {
		log.Printf("console: incarnation migration pass: off on a host-claim console, where lifetimes are not for it")
		return
	}
	if !s.cfg.LifetimesMigrate {
		log.Printf("console: incarnation migration pass: off (CARLOS_LIFETIMES_MIGRATE is not 1)")
		return
	}
	if !s.lifetimesGoverned() {
		return
	}
	// Task 0's worker lifecycle, paced: it never returns because of the
	// gate's state, and each iteration admits for itself.
	for {
		ran, attempted := s.incarnationMigrationPass(ctx)
		t := time.NewTimer(migrationPassInterval(ran, attempted))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

// migrationPassInterval is the wait before the next pass: ten minutes after
// a pass that ran and attempted no migration, 60 seconds otherwise. A
// candidate the pass skipped (refused admission, or no longer eligible) is
// not an attempt, so a candidate a pending operation blocks does not keep
// the full judged walk on the short cadence.
func migrationPassInterval(ran bool, attempted int) time.Duration {
	if ran && attempted == 0 {
		return lifetimesMigrateIdleInterval
	}
	return lifetimesMigrateInterval
}

// incarnationMigrationIteration is one pass as a unit: skipped unless the
// flag is set and the unit is admitted on. It reports whether the pass ran.
func (s *Server) incarnationMigrationIteration(ctx context.Context) bool {
	ran, _ := s.incarnationMigrationPass(ctx)
	return ran
}

// incarnationMigrationPass is incarnationMigrationIteration with the number
// of migrations the pass attempted.
func (s *Server) incarnationMigrationPass(ctx context.Context) (ran bool, attempted int) {
	if !s.cfg.LifetimesMigrate {
		return false, 0
	}
	ran, off := s.lifetimesIterationWhy(ctx, "incarnation migration", true, true, func(ctx context.Context) {
		if err := s.jobs.Run(ctx, "StartIncarnationMigrationPass", func(ctx context.Context) error {
			var err error
			attempted, err = s.migratePreLifetimeRecords(ctx)
			return err
		}); err != nil {
			log.Printf("console: incarnation migration pass: %v", err)
		}
	})
	if off {
		s.jobs.Skipped("StartIncarnationMigrationPass", JobSkipWaiting, jobNoteLifetimesOff)
	}
	return ran, attempted
}

// migrationPassWalked, when set (a test seam), runs after the pass's record
// walk with its Coverage and the candidates in the order the pass takes
// them, before any candidate's locks.
var migrationPassWalked func(cov provision.Coverage, candidates []provision.Record)

// migrationSelector is the idle walk's judged selection (S3 polling part 4,
// spec §3.2): the keys whose body has no lifetime yet (preLifetime:
// Incarnation 0 and not retired, marked or not). The pass's candidates are
// exactly the judged records that are preLifetime, and a record the judge
// returns is its body, so a body that is not preLifetime is never one. A
// body that did not read or decode is judged whatever this returns
// (provision.selectJudged), as today.
func migrationSelector(listed []provision.ListedRecord) map[string]bool {
	out := map[string]bool{}
	for _, lr := range listed {
		if preLifetime(lr.Rec) {
			out[lr.Key] = true
		}
	}
	return out
}

// migratePreLifetimeRecords is one pass: at most migrationPassLimit records
// with no lifetime yet (fieldless, or carrying a marker whose operation is
// gone), oldest first, each under s.lockApp then the hostname lock,
// admitted, and migrated unbound only while it still has no lifetime and no
// slot for its hostname. It returns how many migrations it attempted: a
// candidate skipped under its locks is not one.
//
// The walk judges only pre-lifetime bodies (migrationSelector, S3 polling
// part 4 spec §3.2): the pass acts on nothing else, and re-observes each
// candidate under its locks (classifyLocked) before acting. The tolerant
// walk has no whole-set gate: complete and the Coverage go unused.
func (s *Server) migratePreLifetimeRecords(ctx context.Context) (int, error) {
	recs, _, _, cov, err := provision.ListAllRecordsSelected(ctx, s.cfg.Releases, s.judge, false, nil, migrationSelector)
	if err != nil {
		return 0, fmt.Errorf("list the records: %w", err)
	}
	var candidates []provision.Record
	for i := range recs {
		if preLifetime(&recs[i]) {
			candidates = append(candidates, recs[i])
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if !a.CreatedAt.Equal(b.CreatedAt) {
			return a.CreatedAt.Before(b.CreatedAt)
		}
		return provision.RecordKey(a.Account, a.App, a.Host) < provision.RecordKey(b.Account, b.App, b.Host)
	})
	if migrationPassWalked != nil {
		migrationPassWalked(cov, candidates)
	}
	attempted := 0
	for _, rec := range candidates {
		if attempted == migrationPassLimit {
			break
		}
		// Each candidate is an operation: the sign-in shape lock, shared,
		// before its first lock (spec §4.3).
		_ = s.withSigninShape(func(h signinHold) error {
			return s.withAppHost(rec.Account, rec.App, rec.Host, func() error {
				if s.admit(rec.Host, "") != nil {
					return nil
				}
				obs, err := s.classifyLocked(ctx, rec.Account, rec.App, rec.Host)
				if err != nil || !obs.Present || !preLifetime(obs.Rec) || obs.Slot != nil {
					return nil
				}
				attempted++
				_, _, _, state, err := s.migrateHostLifetimeLocked(ctx, h, rec.Account, rec.App, rec.Host, "")
				if err != nil || state != lifetimeCommitted {
					log.Printf("console: incarnation migration pass: %s/%s/%s: %s %v", rec.Account, rec.App, rec.Host, state, err)
					jobFailed(ctx, fmt.Errorf("incarnation migration pass: %s/%s/%s: %s %v", rec.Account, rec.App, rec.Host, state, err))
				}
				return nil
			})
		})
	}
	return attempted, nil
}
