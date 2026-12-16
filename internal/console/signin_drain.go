package console

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"slices"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/signin"
)

// The sign-in revocation drain (#852, spec §6.2): for an account with
// queued removals, stamp and read in one transaction, sign, CAS the list
// (publishSigninList, signin_publish.go), then release.BumpSerial with its
// own deadline. A row is done only when a snapshot that included it was
// written and a bump after that write returned nil; otherwise it stays
// open and is retried with backoff (attempts, next_at), each retry a fresh
// stamp and read. Accounts drain side by side. The drain runs at once for a removal this process
// committed (wakeSigninDrain), and a due-row scan every 5 s picks up
// removals other processes committed (cmd/console member). An account
// with neither a protected gate row nor a signin_lists row has its rows
// stamped and kept, not published: if it turns a gate on later, its first
// snapshot includes them.

var (
	// signinDrainScanEvery is the due-row scan's interval.
	signinDrainScanEvery = 5 * time.Second
	// signinBumpBudget is the deadline of one sign-in BumpSerial.
	signinBumpBudget = 10 * time.Second
	// signinDrainBackoff is the first retry's delay; each further attempt
	// doubles it, up to signinDrainBackoffMax.
	signinDrainBackoff    = 5 * time.Second
	signinDrainBackoffMax = time.Minute
	// signinDrainSQLBudget bounds the drain's scan and its bookkeeping
	// statements, each.
	signinDrainSQLBudget = 5 * time.Second
)

// signinStoreNotAtomicLog is the sign-in workers' one line on a store
// without atomic conditional writes, where they publish nothing.
const signinStoreNotAtomicLog = "the deployment store has no atomic conditional writes, so no member list is published here" // copy: NEW

// wakeSigninDrain asks this process's drain to run for the account now: a
// removal it committed, or a publish refused on an unstamped row.
func (s *Server) wakeSigninDrain(accountID int64) {
	st := s.signin
	st.noteWoken(accountID)
	select {
	case st.wake <- struct{}{}:
	default:
	}
}

func (st *signinState) noteWoken(accountID int64) {
	st.wokenMu.Lock()
	defer st.wokenMu.Unlock()
	if st.woken == nil {
		st.woken = map[int64]bool{}
	}
	st.woken[accountID] = true
}

// takeWoken returns and forgets the accounts woken since the last call,
// in account order.
func (st *signinState) takeWoken() []int64 {
	st.wokenMu.Lock()
	defer st.wokenMu.Unlock()
	out := make([]int64, 0, len(st.woken))
	for id := range st.woken {
		out = append(out, id)
	}
	st.woken = nil
	slices.Sort(out)
	return out
}

// signinDrainParallel is how many accounts drain at a time: the sign-in
// accounts one box holds the seconds bound for (spec §6.3, N <= 32). An
// attempt's store calls end within signinPublishBudget + signinBumpBudget,
// 20 s, so if this many accounts hang at once, the next waits at most that
// (and at most signinDrainSQLBudget for its bookkeeping) for a place; each
// further signinDrainParallel hung accounts queued ahead of it adds the
// same. They then back off, up to a minute, and need no place. Whatever the
// queue, an account whose removal waits is not renewed either, so its last
// list stops admitting within the bound of spec §6.3.
const signinDrainParallel = 32

// signinDrainer is the drain worker: each account drains in its own
// goroutine, never two at once, so an account whose store calls hang holds
// up no other.
type signinDrainer struct {
	s     *Server
	slots chan struct{}
	wg    sync.WaitGroup

	mu sync.Mutex
	// busy is the accounts waiting for a slot or draining; the value is
	// whether one was woken meanwhile, and so drains again.
	busy map[int64]bool
}

// StartSigninDrain runs the drain: the due rows at once, then every
// signinDrainScanEvery, and each woken account when it is woken. Off on a
// host-claim console (R14), where it logs that and returns; on a store
// without atomic conditional writes it logs that once and returns, leaving
// every removal queued (fail closed).
func (s *Server) StartSigninDrain(ctx context.Context) {
	if s.cfg.HostClaim {
		signinWorkerOff("SigninDrain")
		return
	}
	if s.cfg.Releases == nil || len(s.cfg.Key) == 0 {
		return
	}
	if !s.signinStoreAtomic() {
		log.Printf("console: %s: %s", jobLabels["SigninDrain"], signinStoreNotAtomicLog)
		return
	}
	d := &signinDrainer{s: s, slots: make(chan struct{}, signinDrainParallel), busy: map[int64]bool{}}
	defer d.wg.Wait()
	t := time.NewTicker(signinDrainScanEvery)
	defer t.Stop()
	d.woken(ctx)
	d.scan(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.signin.wake:
			d.woken(ctx)
		case <-t.C:
			d.scan(ctx)
		}
	}
}

// woken starts the drain of every account woken since the last call.
func (d *signinDrainer) woken(ctx context.Context) {
	for _, a := range d.s.signin.takeWoken() {
		d.start(ctx, a, true)
	}
}

// scan starts the drain of every account with a due row. One already
// draining is left to it: a row it does not cover is due at the next scan.
func (d *signinDrainer) scan(ctx context.Context) {
	_ = d.s.jobs.Run(ctx, "SigninDrain", func(ctx context.Context) error {
		sctx, cancel := context.WithTimeout(ctx, signinDrainSQLBudget)
		defer cancel()
		due, err := d.s.store.signinDueAccounts(sctx, lifetimesNow())
		if err != nil {
			return err
		}
		for _, a := range due {
			d.start(ctx, a, false)
		}
		return nil
	})
	signinDrainPassed()
}

// start drains the account in its own goroutine, or, when it is busy and
// woken, has that goroutine drain it again.
func (d *signinDrainer) start(ctx context.Context, accountID int64, woken bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if again, busy := d.busy[accountID]; busy {
		d.busy[accountID] = again || woken
		return
	}
	d.busy[accountID] = false
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		for {
			select {
			case d.slots <- struct{}{}:
			case <-ctx.Done():
				return
			}
			d.run(ctx, accountID)
			if !d.again(accountID) {
				return
			}
		}
	}()
}

// run is one drain in the slot its goroutine took.
func (d *signinDrainer) run(ctx context.Context, accountID int64) {
	defer func() { <-d.slots }()
	d.s.signinDrainRun(ctx, accountID)
}

// again reports whether the account was woken since its drain started, and
// otherwise ends its turn.
func (d *signinDrainer) again(accountID int64) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.busy[accountID] {
		d.busy[accountID] = false
		return true
	}
	delete(d.busy, accountID)
	return false
}

// signinDrainRun is one drain of the account, as a run of the SigninDrain
// job.
func (s *Server) signinDrainRun(ctx context.Context, accountID int64) {
	_ = s.jobs.Run(ctx, "SigninDrain", func(ctx context.Context) error {
		err := s.signinDrainAccount(ctx, accountID)
		if err != nil && ctx.Err() == nil {
			log.Printf("console: sign-in drain for account %d: %v; it is retried", accountID, err) // copy: NEW
			jobFailed(ctx, err)
		}
		return err
	})
	signinDrainPassed()
}

func signinDrainPassed() {
	if signinSweptHook != nil {
		signinSweptHook("SigninDrain")
	}
}

// signinDrainAccount is one drain of the account.
func (s *Server) signinDrainAccount(ctx context.Context, accountID int64) error {
	if err := s.signinPublishRefusal(signinByDrain); err != nil {
		return err
	}
	pctx, cancel := context.WithTimeout(ctx, signinPublishBudget)
	defer cancel()
	tgt, err := s.store.signinDrainTarget(pctx, accountID)
	if err != nil {
		return err
	}
	if tgt.through == 0 {
		return nil // every row is done
	}
	if !tgt.publish || signin.ListKey(tgt.sqid) == "" {
		// Nothing to publish to: stamped and kept for a later snapshot.
		return s.store.signinStampOnly(pctx, accountID)
	}
	res, err := s.publishSigninList(pctx, accountID, tgt.sqid, signinByDrain)
	cancel()
	if err != nil {
		// The attempt covered the rows open when it began and those its
		// snapshot read: no others wait out its backoff.
		return errors.Join(err, s.store.signinDrainRetry(ctx, accountID, max(tgt.through, res.Through), lifetimesNow()))
	}
	if err := s.signinBump(ctx); err != nil {
		return errors.Join(fmt.Errorf("console: sign-in list %s: revision %d is out, but the serial bump failed: %w", tgt.sqid, res.Revision, err),
			s.store.signinDrainRetry(ctx, accountID, res.Through, lifetimesNow()))
	}
	return s.store.signinDrainDone(ctx, accountID, res.Through, lifetimesNow())
}

// signinBumps shares serial bumps: the drains of many accounts at once
// would otherwise race one another for the one serial object, and
// BumpSerial gives up after four lost races.
type signinBumps struct {
	lead chan struct{} // held by the caller making a bump
	mu   sync.Mutex
	next *signinBumpRound // the bump not yet started, which callers join
}

type signinBumpRound struct {
	done chan struct{}
	err  error // set before done is closed
}

// join is the round not yet started, made if there is none.
func (b *signinBumps) join() *signinBumpRound {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.next == nil {
		b.next = &signinBumpRound{done: make(chan struct{})}
	}
	return b.next
}

// claim starts r, for the holder of the lead, unless another has: later
// callers' writes need a later bump.
func (b *signinBumps) claim(r *signinBumpRound) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.next != r {
		return false
	}
	b.next = nil
	return true
}

// signinBump returns nil once a release.BumpSerial that started after this
// call began has succeeded, whichever caller made it. Within
// signinBumpBudget. A caller whose shared bump failed makes or joins
// another while its own time lasts, so one caller's deadline fails no
// other. A bump that panics fails every caller that shares it
// (errSigninBumpPanicked) and panics on in the one that made it.
func (s *Server) signinBump(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, signinBumpBudget)
	defer cancel()
	b := &s.signin.bumps
	for {
		r := b.join()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-r.done:
		case b.lead <- struct{}{}:
			if b.claim(r) {
				return s.signinLeadBump(ctx, r)
			}
			<-b.lead
			<-r.done // ended before this caller got the lead
		}
		if r.err == nil || errors.Is(r.err, errSigninBumpPanicked) {
			return r.err
		}
	}
}

var errSigninBumpPanicked = errors.New("console: sign-in list: the shared serial bump panicked") // copy: NEW

// signinLeadBump makes the round's bump, completes the round and gives up
// the lead, in that order and on a panic too: the job runner recovers one
// and the console serves on, so nothing may be left held.
func (s *Server) signinLeadBump(ctx context.Context, r *signinBumpRound) error {
	r.err = errSigninBumpPanicked // until the bump returns
	defer func() {
		close(r.done)
		<-s.signin.bumps.lead
	}()
	r.err = release.BumpSerial(ctx, s.cfg.Releases, lifetimesNow())
	return r.err
}

// signinDueAccounts is the accounts the scan drains: those with an open
// row due by now that is unstamped, or whose account publishes (a
// protected gate row or a signin_lists row). A next_at further off than a
// backoff can be was set before the clock was set back: due now.
func (s *Store) signinDueAccounts(ctx context.Context, now time.Time) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT r.account_id FROM signin_revocations r
WHERE r.done_at IS NULL AND (r.next_at <= ? OR r.next_at > ?) AND (r.at IS NULL
  OR EXISTS (SELECT 1 FROM signin_gates g WHERE g.account_id = r.account_id AND `+signinProtectedSQL+`)
  OR EXISTS (SELECT 1 FROM signin_lists l WHERE l.account_id = r.account_id))
ORDER BY r.account_id`, now.Unix(), now.Add(signinDrainBackoffMax).Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// signinDrainTarget is what a drain of an account starts from.
type signinDrainTarget struct {
	sqid string // its list's, else its account row's, else its newest queued row's
	// publish: it has a protected gate row or has published before (so a
	// reaped account's final cutoff still goes out).
	publish bool
	through int64 // its newest open row; 0 with none open
}

func (s *Store) signinDrainTarget(ctx context.Context, accountID int64) (signinDrainTarget, error) {
	var (
		gated                       bool
		listSqid, acctSqid, rowSqid sql.NullString
		through                     int64
	)
	err := s.db.QueryRowContext(ctx, `SELECT
  EXISTS (SELECT 1 FROM signin_gates WHERE account_id = ? AND `+signinProtectedSQL+`),
  (SELECT sqid FROM signin_lists WHERE account_id = ?),
  (SELECT sqid FROM accounts WHERE id = ?),
  (SELECT sqid FROM signin_revocations WHERE account_id = ? AND sqid != '' ORDER BY id DESC LIMIT 1),
  (SELECT COALESCE(MAX(id), 0) FROM signin_revocations WHERE account_id = ? AND done_at IS NULL)`,
		accountID, accountID, accountID, accountID, accountID).Scan(&gated, &listSqid, &acctSqid, &rowSqid, &through)
	if err != nil {
		return signinDrainTarget{}, err
	}
	sqid := listSqid.String
	if sqid == "" {
		sqid = acctSqid.String
	}
	if sqid == "" {
		sqid = rowSqid.String
	}
	return signinDrainTarget{sqid: sqid, publish: gated || listSqid.Valid, through: through}, nil
}

// signinStampOnly stamps the account's unstamped rows and publishes
// nothing. The transaction's first statement is a write, so it holds the
// write lock before the stamp time is read.
func (s *Store) signinStampOnly(ctx context.Context, accountID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE signin_revocations SET attempts = attempts WHERE account_id = ? AND at IS NULL`, accountID); err != nil {
		return err
	}
	if err := signinStampTx(ctx, tx, accountID); err != nil {
		return err
	}
	return tx.Commit()
}

// signinDrainRetry counts a failed drain on the open rows it covered, those
// up to through, and sets each one's next_at from its own count. A removal
// queued since is due as it was.
func (s *Store) signinDrainRetry(ctx context.Context, accountID, through int64, now time.Time) error {
	// The bookkeeping of a drain that ran out of time.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), signinDrainSQLBudget)
	defer cancel()
	_, err := s.db.ExecContext(ctx, `UPDATE signin_revocations
SET attempts = attempts + 1, next_at = ? + MIN(? << MIN(attempts, 16), ?)
WHERE account_id = ? AND id <= ? AND done_at IS NULL`,
		now.Unix(), int64(signinDrainBackoff/time.Second), int64(signinDrainBackoffMax/time.Second), accountID, through)
	return err
}

// signinDrainDone marks done the rows of a published and announced
// snapshot: every row of the account up to through, which is exactly what
// the snapshot read (signinPublished.Through), in one statement whatever
// their number.
func (s *Store) signinDrainDone(ctx context.Context, accountID, through int64, now time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, signinDrainSQLBudget)
	defer cancel()
	_, err := s.db.ExecContext(ctx, `UPDATE signin_revocations SET done_at = ?
WHERE account_id = ? AND id <= ? AND at IS NOT NULL AND done_at IS NULL`, now.Unix(), accountID, through)
	return err
}
