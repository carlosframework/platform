package console

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The finisher (#852, spec §5.2, "Completion"): what makes a committed set or
// clear take effect, and the one thing that says it has. One run of one row:
//
//	0. From memory, before any write: the store must promise atomic
//	   conditional writes, and, for on, the console must run the lifetimes
//	   mode. A console still starting is asked again later.
//	1. The converge, under the shape lock shared (signin_converge.go).
//	2. With no lock: for on, the account's member list is published; for off,
//	   a trash marker left on the app is removed. Then the change index is
//	   bumped past the clock and the serial bumped, announce_pending cleared
//	   once both are confirmed, and the record read back.
//	3. Under the exclusive side, tried once, one SQL transaction: done_gen =
//	   gen, only for the generation converged.
//
// done_gen = gen is what lets a gate issue passes and what ends its
// protection, so it is written last and nowhere else. A run that stops
// anywhere before it leaves the row protected, and the next run starts again
// from step 0; every step is safe to repeat. A failure that trying again
// would not mend sets the row's cause, which the app's members see, and a run
// that passes clears it.
//
// Runs of one row never overlap. They follow a set, a clear and a reopen at
// once, and every unfinished row is run at console start, when the lifetimes
// gate turns on, and every signinFinishEvery. A run that stops for something
// that passes (the exclusive side taken, a member removal not stamped yet, a
// failed read or write) is also tried again signinFinishRetryAfter later,
// since its app is closed to its members meanwhile. One that recorded a cause
// is not.

var (
	signinFinishEvery = 5 * time.Minute
	// signinFinishModePoll is how often the worker asks whether the lifetimes
	// gate has turned on, and whether a row is due to be tried again: memory
	// only.
	signinFinishModePoll = 5 * time.Second
	// signinFinishRetryAfter is how long after a run that may pass next time
	// the row is run again, to within signinFinishModePoll.
	signinFinishRetryAfter = 30 * time.Second
	// signinFinishAlertAfter is how long a row stays unfinished before an
	// operator is paged, and signinFinishAlertEvery how often after that.
	signinFinishAlertAfter = 10 * time.Minute
	signinFinishAlertEvery = time.Hour
)

// signinFinishParallel is how many rows finish at a time. A run's store calls
// end within signinConvergeWithin, signinPublishBudget and two
// signinBumpBudgets.
const signinFinishParallel = 8

// signinFinishStage, when set (tests only), is called before each stage of a
// run: "converge", "publish", "marker", "index", "serial", "readback",
// "finish" (before the exclusive side is tried) and "commit" (in its
// transaction). An error fails the stage.
var signinFinishStage func(app, stage string) error

func signinFinishAt(app, stage string) error {
	if signinFinishStage == nil {
		return nil
	}
	return signinFinishStage(app, stage)
}

// The causes a member sees.
const (
	signinCauseMode   = "the console is running in a mode that cannot hold a sign-in gate"                          // copy: cause.mode
	signinCauseRecord = "the app's instance could not be switched over. an operator should check the console's log" // copy: cause.record
)

const signinFinishAlertMsg = "sign-in gate for %s/%s still switching after %s" // copy: ops.finisher_alert

// errSigninFinishLater is a run that stopped for something that passes on its
// own: the console starting, or the exclusive side taken.
var errSigninFinishLater = errors.New("console: sign-in gate: not finished yet")

// signinFinishing is the finisher's in-memory state, in signinState.
type signinFinishing struct {
	mu    sync.Mutex
	woken map[signinApp]bool
	since map[signinApp]time.Time // first seen unfinished, lifetimes clock
	paged map[signinApp]time.Time
	wake  chan struct{}
}

// wakeSigninFinish asks this process's finisher to run the app's row now.
func (s *Server) wakeSigninFinish(accountID int64, app string) {
	f := &s.signinShape().finish
	f.note(signinApp{accountID, app})
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

func (f *signinFinishing) note(a signinApp) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.woken == nil {
		f.woken = map[signinApp]bool{}
	}
	f.woken[a] = true
}

func (f *signinFinishing) take() []signinApp {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]signinApp, 0, len(f.woken))
	for a := range f.woken {
		out = append(out, a)
	}
	f.woken = nil
	return out
}

// overdue notes the rows unfinished now and answers those to page about, with
// how long each has been unfinished as this process has seen it.
func (f *signinFinishing) overdue(unfinished []signinApp, now time.Time) map[signinApp]time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	since, paged := map[signinApp]time.Time{}, map[signinApp]time.Time{}
	out := map[signinApp]time.Duration{}
	for _, a := range unfinished {
		at, seen := f.since[a]
		if !seen {
			at = now
		}
		since[a] = at
		last, was := f.paged[a]
		if was {
			paged[a] = last
		}
		if d := now.Sub(at); d > signinFinishAlertAfter && (!was || now.Sub(last) >= signinFinishAlertEvery) {
			out[a], paged[a] = d, now
		}
	}
	f.since, f.paged = since, paged
	return out
}

// signinFinisher is the worker: each row runs in its own goroutine, never two
// of one row at once, so a row whose store calls hang holds up no other.
type signinFinisher struct {
	s     *Server
	slots chan struct{}
	wg    sync.WaitGroup

	mu    sync.Mutex
	busy  map[signinApp]bool      // running; true when woken meanwhile, so runs again
	retry map[signinApp]time.Time // when to run again; one time per row
}

// StartSigninFinish is the finisher's worker. Off on a host-claim console
// (R14), where it logs that and returns.
func (s *Server) StartSigninFinish(ctx context.Context) {
	if s.cfg.HostClaim {
		signinWorkerOff("SigninFinish")
		return
	}
	f := &signinFinisher{s: s, slots: make(chan struct{}, signinFinishParallel), busy: map[signinApp]bool{}, retry: map[signinApp]time.Time{}}
	defer f.wg.Wait()
	every, mode := time.NewTicker(signinFinishEvery), time.NewTicker(signinFinishModePoll)
	defer every.Stop()
	defer mode.Stop()
	on := s.lifetimesOn()
	f.sweep(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.signin.finish.wake:
			for _, a := range s.signin.finish.take() {
				f.start(ctx, a, true)
			}
		case <-mode.C:
			if was := on; !was {
				if on = s.lifetimesOn(); on {
					f.sweep(ctx)
				}
			}
			for _, a := range f.due(time.Now()) {
				f.start(ctx, a, false)
			}
		case <-every.C:
			f.sweep(ctx)
		}
	}
}

// sweep starts a run of every unfinished row, and pages for the overdue.
func (f *signinFinisher) sweep(ctx context.Context) {
	_ = f.s.jobs.Run(ctx, "SigninFinish", func(ctx context.Context) error {
		apps, err := f.s.signinFinishSweep(ctx)
		for _, a := range apps {
			f.start(ctx, a, false)
		}
		return err
	})
	signinFinishPassed()
}

// start runs the row in its own goroutine, or, when it is running and was
// woken, has that goroutine run it again.
func (f *signinFinisher) start(ctx context.Context, a signinApp, woken bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if again, busy := f.busy[a]; busy {
		f.busy[a] = again || woken
		return
	}
	f.busy[a] = false
	delete(f.retry, a) // this run stands in for it
	f.wg.Add(1)
	go func() {
		defer f.wg.Done()
		for {
			select {
			case f.slots <- struct{}{}:
			case <-ctx.Done():
				return
			}
			if !f.again(a, f.run(ctx, a)) {
				return
			}
		}
	}()
}

// run is one run in the slot its goroutine took.
func (f *signinFinisher) run(ctx context.Context, a signinApp) (passing bool) {
	defer func() { <-f.slots }()
	return f.s.signinFinishRun(ctx, a)
}

// again reports whether the row was woken since its run started, and
// otherwise ends its turn, to be tried again soon when passing.
func (f *signinFinisher) again(a signinApp, passing bool) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.busy[a] {
		f.busy[a] = false
		return true
	}
	delete(f.busy, a)
	if passing {
		f.retry[a] = time.Now().Add(signinFinishRetryAfter)
	}
	return false
}

// due takes the rows whose time to run again has come.
func (f *signinFinisher) due(now time.Time) []signinApp {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []signinApp
	for a, at := range f.retry {
		if !now.Before(at) {
			out = append(out, a)
			delete(f.retry, a)
		}
	}
	return out
}

func signinFinishPassed() {
	if signinSweptHook != nil {
		signinSweptHook("SigninFinish")
	}
}

// signinFinishSweep lists the rows to run and pages about the overdue. On a
// console that can hold no gate (signinFinishHeld) every on row is run, the
// finished ones too, so that each says why its sign-in stopped.
func (s *Server) signinFinishSweep(ctx context.Context) ([]signinApp, error) {
	where := signinUnfinishedSQL
	if cause, _ := s.signinFinishHeld(signinOn); cause != "" {
		where += ` OR state = 'on'`
	}
	lctx, cancel := context.WithTimeout(ctx, signinSQLHoldWithin)
	rows, err := s.store.signinGates(lctx, where)
	cancel()
	if err != nil {
		return nil, err
	}
	var apps, pending []signinApp
	for _, r := range rows {
		a := signinApp{r.AccountID, r.App}
		apps = append(apps, a)
		if r.pending() {
			pending = append(pending, a)
		}
	}
	for a, d := range s.signinShape().finish.overdue(pending, lifetimesNow()) {
		msg := fmt.Sprintf(signinFinishAlertMsg, accountSqid(a.AccountID), a.App, d.Round(time.Minute))
		log.Printf("console: %s", msg)
		if perr := alerting.Page(ctx, alerting.LevelWarning, msg, msg); perr != nil {
			log.Printf("console: %s: page: %v", jobLabels["SigninFinish"], perr)
			jobFailed(ctx, perr)
		}
	}
	return apps, nil
}

// signinUnfinishedSQL is the rows a finisher has work on: signinGate's
// unfinished.
const signinUnfinishedSQL = `(done_gen < gen OR announce_pending != 0 OR cause != '')`

func (g signinGate) unfinished() bool { return g.pending() || g.Announce || g.Cause != "" }

// signinGates is the rows where holds, in key order.
func (s *Store) signinGates(ctx context.Context, where string, args ...any) ([]signinGate, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+signinGateCols+` FROM signin_gates WHERE `+where+` ORDER BY account_id, app`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []signinGate
	for rows.Next() {
		g, err := scanSigninGate(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// signinFinishRun is one run of one row, as a run of the SigninFinish job.
// passing reports that it stopped for something that may pass on its own: an
// error, with no cause recorded for it, other than a record the converge
// cannot switch over (an off records no cause for that).
func (s *Server) signinFinishRun(ctx context.Context, a signinApp) (passing bool) {
	later := false
	err := s.jobs.Run(ctx, "SigninFinish", func(ctx context.Context) error {
		err := s.signinFinish(ctx, a)
		if errors.Is(err, errSigninFinishLater) {
			later = true
			return nil
		}
		if err != nil && ctx.Err() == nil {
			log.Printf("console: sign-in gate %s/%s: %v; it is tried again", accountSqid(a.AccountID), a.App, err) // copy: NEW
			jobFailed(ctx, err)
		}
		return err
	})
	signinFinishPassed()
	// From what the job runner answers, so a recovered panic counts too.
	var lasting signinCauseError
	return later || err != nil && !errors.As(err, &lasting) && !errors.Is(err, errSigninConvergeRecord)
}

// signinCauseError is a run that ended with a cause recorded for the row:
// trying again soon would not mend it.
type signinCauseError struct{ error }

func (e signinCauseError) Unwrap() error { return e.error }

// signinFinish is one run (above). nil: the row is finished, or there is
// none. errSigninFinishLater: it waits for something that passes. Any other
// error is a failed run, with the row's cause set when trying again would not
// mend it.
func (s *Server) signinFinish(ctx context.Context, a signinApp) error {
	rctx, cancel := context.WithTimeout(ctx, signinSQLHoldWithin)
	row, err := signinGateRow(rctx, s.store.db, a.AccountID, a.App)
	cancel()
	if err != nil || row == nil {
		return err
	}
	// 0. The gate, before any write. A finished on is held to it too.
	cause, why := s.signinFinishHeld(row.State)
	if cause != "" && (row.State == signinOn || row.unfinished()) {
		return s.signinFinishCause(ctx, *row, cause, why)
	}
	if !row.unfinished() {
		return nil
	}
	// Each record read and write below is an admitted unit's, as set's is. A
	// console still starting admits none; nor does an on run as legacy work,
	// should the mode have changed since the check above.
	u, ok, _ := s.lifetimesAdmit(ctx, true)
	if !ok {
		return errSigninFinishLater
	}
	defer u.done()
	if row.State == signinOn && u.mode != cutoverOn {
		return errSigninFinishLater
	}
	ctx = context.WithValue(s.recordCtx(ctx, u), admittedUnitKey{}, u)
	if !row.Announce {
		if err := s.store.signinAnnounce(ctx, *row, true); err != nil {
			return err
		}
	}
	err = s.signinFinishSteps(ctx, *row)
	if row.State == signinOn && errors.Is(err, errSigninConvergeRecord) {
		return s.signinFinishCause(ctx, *row, signinCauseRecord, err)
	}
	return err
}

// signinFinishHeld is step 0's lasting refusals, from memory: the cause a
// gate in state gets on this console, "" when it may be finished here.
func (s *Server) signinFinishHeld(state string) (cause string, why error) {
	switch {
	case !s.signinStoreAtomic():
		return signinStoreMsg, errSigninStoreNotAtomic
	case state == signinOn && s.signinWrongMode():
		return signinCauseMode, errSigninWrongMode
	case state == signinOn && len(s.cfg.Key) != ed25519.PrivateKeySize:
		// Nothing to sign the account's list with. It stays until the
		// console runs with its key; the sweep asks again, not the quick
		// retry.
		return signinNoKeysMsg, errSigninNoKey
	}
	return "", nil
}

// signinFinishSteps is steps 1 to 3.
func (s *Server) signinFinishSteps(ctx context.Context, row signinGate) error {
	sqid := accountSqid(row.AccountID)
	// 1. The converge.
	if err := signinFinishAt(row.App, "converge"); err != nil {
		return err
	}
	now, cleared, err := s.signinFinishConverge(ctx, row)
	if err != nil {
		return err
	}
	if now == nil || now.Gen != row.Gen {
		return errSigninFinishLater // a newer change, which has its own run
	}
	// 2. The list, or the stale trash marker; then the announcement.
	if row.State == signinOn {
		if err := s.signinFinishPublish(ctx, row, sqid); err != nil {
			return err
		}
	} else if row.pending() {
		if err := s.signinClearMarker(ctx, sqid, row.App); err != nil {
			return err
		}
	}
	if err := s.signinFinishAnnounce(ctx, row, sqid); err != nil {
		return err
	}
	if err := signinFinishAt(row.App, "readback"); err != nil {
		return err
	}
	rctx, cancel := context.WithTimeout(ctx, signinTouchReadWithin)
	obs := s.observeRecord(rctx, sqid, row.App, row.Host)
	cancel()
	agrees, err := s.signinRecordAgrees(obs, row)
	if err != nil {
		return err
	}
	// What this run cleared is open: the hash it removed went with the gate.
	ungated := row.State == signinOn || !cleared || !obs.Present || obs.Rec.Gate == ""
	if !agrees || !ungated {
		return fmt.Errorf("%w: it was rewritten since", errSigninConvergeRecord)
	}
	// 3. The finish.
	return s.signinFinishHold(ctx, row, sqid)
}

// signinFinishConverge is the converge under the shape lock shared, which a
// panic in it releases too: the job runner recovers one, and the console goes
// on setting and clearing gates.
func (s *Server) signinFinishConverge(ctx context.Context, row signinGate) (*signinGate, bool, error) {
	hold, unhold := s.holdSigninShape()
	defer unhold()
	return s.convergeSigninGate(ctx, hold, row.AccountID, row.App)
}

// signinFinishPublish publishes the account's member list, in a publish whose
// SQL read begins after the row's generation was written: a gate never
// issues a pass without a current list for the edges to judge it by.
func (s *Server) signinFinishPublish(ctx context.Context, row signinGate, sqid string) error {
	if err := signinFinishAt(row.App, "publish"); err != nil {
		return err
	}
	pctx, cancel := context.WithTimeout(ctx, signinPublishBudget)
	defer cancel()
	_, err := s.publishSigninList(pctx, row.AccountID, sqid, signinByGateOn)
	return err
}

// signinFinishAnnounce makes every box read the record again: the change
// index past the clock first (the store's own bump after the converge is best
// effort, and +1 would not move a box ahead of a recreated index), then the
// serial.
func (s *Server) signinFinishAnnounce(ctx context.Context, row signinGate, sqid string) error {
	if err := signinFinishAt(row.App, "index"); err != nil {
		return err
	}
	bctx, cancel := context.WithTimeout(ctx, signinBumpBudget)
	defer cancel()
	key := provision.RecordKey(sqid, row.App, row.Host)
	if _, err := release.BumpChangeIndexPast(bctx, s.cfg.Releases, key, uint64(lifetimesNow().UnixNano())); err != nil {
		return fmt.Errorf("bump the change index: %w", err)
	}
	if err := signinFinishAt(row.App, "serial"); err != nil {
		return err
	}
	if err := s.signinBump(ctx); err != nil {
		return fmt.Errorf("bump the serial: %w", err)
	}
	return s.store.signinAnnounce(ctx, row, false)
}

// signinClearMarker removes a trash marker from an app whose gate is going
// off. The console's doors trash no protected app, so one here was written
// straight to the bucket while the console went on showing the app as live;
// once the gate is off, the hourly sweep would purge the app on the marker's
// own old date, with no time in the Trash. So it goes first, while the row is
// still protected and the sweep leaves the app alone.
//
// It runs only for a clear that has not finished. Once one has, a marker is
// its owner's: the trash door takes an ungated app, and nothing here may undo
// that. Until then every marker goes, one written since the clear included.
// The console refuses to trash a protected app, so such a marker passed no
// door and the console shows no trace of it; removing it costs a second
// trash, where keeping it could cost the app. One written after this step is
// left, and is a new marker: the app goes to the Trash when the clear
// finishes, with the whole cooloff ahead of it.
func (s *Server) signinClearMarker(ctx context.Context, sqid, app string) error {
	if err := signinFinishAt(app, "marker"); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, signinConvergeWithin)
	defer cancel()
	marked, err := release.AppTombstoneExists(ctx, s.cfg.Releases, sqid, app)
	if err != nil {
		return fmt.Errorf("read the trash marker: %w", err)
	}
	if !marked {
		return nil
	}
	written := "at an unknown time"
	if tomb, err := release.ReadAppTombstone(ctx, s.cfg.Releases, sqid, app); err == nil && tomb != nil {
		by, _ := json.Marshal(tomb.Actor)
		written = fmt.Sprintf("%s by %s", tomb.DeletedAt.UTC().Format(time.RFC3339), by)
	}
	if err := release.RestoreApp(ctx, s.cfg.Releases, sqid, app); err != nil {
		return fmt.Errorf("remove the trash marker: %w", err)
	}
	log.Printf("console: sign-in gate %s/%s: turning off; removed a trash marker written %s while the gate was on, so the app is not purged on it. trash the app again if it should go", sqid, app, written) // copy: NEW
	return nil
}

// signinFinishHold is step 3: the exclusive side, tried once, and one
// transaction. A failing predicate commits its cause instead.
func (s *Server) signinFinishHold(ctx context.Context, row signinGate, sqid string) error {
	if err := signinFinishAt(row.App, "finish"); err != nil {
		return err
	}
	_, unhold, ok := s.trySigninShapeExclusive()
	if !ok {
		return errSigninFinishLater
	}
	defer unhold()
	if !s.signinStoreAtomic() || row.State == signinOn && !s.lifetimesOn() {
		return errSigninFinishLater // step 0 judges it on the next run
	}
	hctx, cancel := context.WithTimeout(ctx, signinSQLHoldWithin)
	defer cancel()
	tx, err := s.store.db.BeginTx(hctx, nil)
	if err != nil {
		return fmt.Errorf("finish: %w", err)
	}
	defer tx.Rollback()
	cause, done, err := signinFinishHoldTx(hctx, tx, row, sqid)
	if err != nil {
		return fmt.Errorf("finish: %w", err)
	}
	if err := signinFinishAt(row.App, "commit"); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("finish: %w", err)
	}
	if cause != "" {
		return signinCauseError{errors.New(cause)}
	}
	if !done {
		return errSigninFinishLater // a newer change won
	}
	return nil
}

// signinFinishHoldTx is the finish's SQL: for an on row the app still
// permanent and with no pending work, then done_gen = gen and no cause, for
// this generation alone and only once announced. A predicate that fails
// answers the cause it wrote; done false with none is a newer generation.
// Like set's and clear's, it takes the transaction and no store.
func signinFinishHoldTx(ctx context.Context, tx *sql.Tx, row signinGate, sqid string) (cause string, done bool, err error) {
	now, err := signinGateLockedTx(ctx, tx, row.AccountID, row.App)
	if err != nil || now == nil || now.Gen != row.Gen {
		return "", false, err
	}
	if row.State == signinOn {
		pending, err := signinPendingWork(ctx, tx, sqid, row.App)
		if err != nil {
			return "", false, err
		}
		permanent, err := signinPermanentApp(ctx, tx, row.AccountID, row.App)
		if err != nil {
			return "", false, err
		}
		switch {
		case pending:
			cause = signinPendingWorkMsg
		case !permanent:
			cause = signinTemporaryMsg
		}
	}
	if cause != "" {
		_, err := tx.ExecContext(ctx, signinCauseSQL, cause, row.AccountID, row.App, row.Gen)
		return cause, false, err
	}
	res, err := tx.ExecContext(ctx, `UPDATE signin_gates SET done_gen = gen, cause = ''
WHERE account_id = ? AND app = ? AND gen = ? AND state = ? AND announce_pending = 0`, row.AccountID, row.App, row.Gen, row.State)
	if err != nil {
		return "", false, err
	}
	n, err := res.RowsAffected()
	return "", n == 1, err
}

const signinCauseSQL = `UPDATE signin_gates SET cause = ? WHERE account_id = ? AND app = ? AND gen = ?`

// signinFinishCause records why the row's run stopped, and answers why.
func (s *Server) signinFinishCause(ctx context.Context, row signinGate, cause string, why error) error {
	if row.Cause == cause {
		return signinCauseError{why}
	}
	ctx, cancel := context.WithTimeout(ctx, signinSQLHoldWithin)
	defer cancel()
	_, err := s.store.db.ExecContext(ctx, signinCauseSQL, cause, row.AccountID, row.App, row.Gen)
	if err != nil {
		return errors.Join(why, err) // not recorded: the next run tries to
	}
	return signinCauseError{why}
}

// signinAnnounce sets or clears the row's announce_pending, for the
// generation it was read at.
func (s *Store) signinAnnounce(ctx context.Context, row signinGate, pending bool) error {
	ctx, cancel := context.WithTimeout(ctx, signinSQLHoldWithin)
	defer cancel()
	_, err := s.db.ExecContext(ctx, `UPDATE signin_gates SET announce_pending = ? WHERE account_id = ? AND app = ? AND gen = ?`,
		pending, row.AccountID, row.App, row.Gen)
	return err
}

// signinCheckWithin is how long one pass over an account's records may take:
// no read starts without signinTouchReadWithin of it left, so every read that
// starts has its whole time, and one always does.
var signinCheckWithin = 10 * time.Second

// signinChecks is the last app each account's record check came to, in
// memory: where the next pass goes on from.
type signinChecks struct {
	mu   sync.Mutex
	last map[int64]string
}

// turn is rows, which are in app order, from the first after the account's
// last, and round to it again.
func (c *signinChecks) turn(accountID int64, rows []signinGate) []signinGate {
	c.mu.Lock()
	defer c.mu.Unlock()
	at := slices.IndexFunc(rows, func(g signinGate) bool { return g.App > c.last[accountID] })
	if at < 0 {
		at = 0
	}
	return slices.Concat(rows[at:], rows[:at])
}

func (c *signinChecks) reached(accountID int64, app string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.last == nil {
		c.last = map[int64]string{}
	}
	c.last[accountID] = app
}

// signinReopenDropped runs after each renewal of the account's list, once the
// attempt and its deadline are over: a finished gate whose record no longer
// carries it (rewritten by a binary that dropped signin, or no longer vouched
// for by its host's slot) has done_gen put behind, so it issues nothing until
// the finisher has seen to it. It judges a record as the finisher does.
//
// A pass takes at most signinCheckWithin and goes on from where the last one
// stopped, counting an app as done when its read starts: records whose reads
// time out every time cost their own turn and nobody else's.
func (s *Server) signinReopenDropped(ctx context.Context, accountID int64) error {
	u, ok, _ := s.lifetimesAdmit(ctx, false)
	if !ok {
		return nil // still starting, with no judge yet; the next renewal checks
	}
	defer u.done()
	ctx = context.WithValue(s.recordCtx(ctx, u), admittedUnitKey{}, u)
	lctx, cancel := context.WithTimeout(ctx, signinSQLHoldWithin)
	rows, err := s.store.signinGates(lctx, `account_id = ? AND `+signinIssuableSQL, accountID)
	cancel()
	if err != nil {
		return err
	}
	checks := &s.signinShape().checks
	end := time.Now().Add(signinCheckWithin)
	var errs []error
	for _, row := range checks.turn(accountID, rows) {
		if ctx.Err() != nil || time.Until(end) < signinTouchReadWithin {
			break
		}
		checks.reached(accountID, row.App)
		errs = append(errs, s.signinReopenIfDropped(ctx, row))
	}
	return errors.Join(errs...)
}

// signinReopenIfDropped is one gate's check.
func (s *Server) signinReopenIfDropped(ctx context.Context, row signinGate) error {
	sqid := accountSqid(row.AccountID)
	rctx, cancel := context.WithTimeout(ctx, signinTouchReadWithin)
	obs := s.observeRecord(rctx, sqid, row.App, row.Host)
	cancel()
	agrees, err := s.signinRecordAgrees(obs, row)
	if err != nil && !errors.Is(err, errSigninConvergeRecord) {
		return fmt.Errorf("%s/%s: %w", sqid, row.App, err)
	}
	if agrees {
		return nil
	}
	wctx, cancel := context.WithTimeout(ctx, signinSQLHoldWithin)
	defer cancel()
	if _, err := s.store.db.ExecContext(wctx, `UPDATE signin_gates SET done_gen = gen - 1
WHERE account_id = ? AND app = ? AND gen = ? AND `+signinIssuableSQL, row.AccountID, row.App, row.Gen); err != nil {
		return err
	}
	log.Printf("console: sign-in gate %s/%s: its record no longer carries the gate; writing it again", sqid, row.App) // copy: NEW
	s.wakeSigninFinish(row.AccountID, row.App)
	return nil
}

// signinGateAnswer is what set and clear answer (pre-flight ruling F12).
type signinGateAnswer struct {
	State   string `json:"state"`
	Pending bool   `json:"pending"`
	Cause   string `json:"cause"`
}

func (g signinGate) answer() signinGateAnswer {
	return signinGateAnswer{State: g.State, Pending: g.pending(), Cause: g.Cause}
}
