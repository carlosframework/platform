package console

import (
	"context"
	"crypto/ed25519"
	"fmt"
	"log"
	"sync"
	"time"
)

// The sign-in list renewal (#852, spec §6.1 "Renewal", R12.5). Every
// account with a protected signin_gates row is renewed:
//
//   - at console start, before the first wait, followed by one
//     release.BumpSerial when at least one account has a protected row, so
//     the edges read the new lists in seconds rather than at their 30 s
//     backstop;
//   - then 3 minutes after the account's last successful published_at;
//   - a renewal that fails or is refused is retried 15 seconds after it
//     ended, until one succeeds;
//   - at most 4 accounts at a time.
//
// One attempt is everything from the moment it is due to the recording of
// its published_at (the slot wait, the publication mutex, the GET, the SQL
// reserve, the PUT, the published_at statement), all under one 10-second
// deadline. A renewal bumps no serial. It stops in another record-lifecycle
// mode (logged once; it resumes when the mode is right), never runs on a
// store without atomic conditional writes, and is off on a host-claim
// console: the lists then expire and the sign-in apps close (fail closed).
// There is no mutation-classifier entry for control/signin/ (R14): a claims
// console writes nothing there.
//
// The scheduler (signinRenewer) is one state per account and one loop. An
// account is waiting for its due time or has one attempt in flight, and
// these hold, each kept in the one place named:
//
//	a. begin alone makes an attempt. Under r.mu, held since the pass chose
//	   the account, it marks the account in flight and fixes the deadline:
//	   its due time + 10 s, wall time. Nothing sets the deadline again;
//	   signinAttempt.context runs the attempt under it as it stands.
//	b. An account with an attempt in flight keeps its state until the
//	   attempt ends, whatever a refresh reads. forget alone deletes one, and
//	   an attempt holds its own, so its end never looks one up.
//	c. Every attempt ends exactly once, by run's one call of end: run is
//	   started by begin, and signinRenewAttempt returns at the deadline
//	   whether the publish answers, fails, panics or never returns. One whose
//	   deadline passed before it could start is a failure like any other,
//	   and the next is due at once. One cut off by the console's shutdown
//	   is no failure.
//	d. No account holds up another but by the 4 slots: the pass only reads
//	   memory, each attempt has a goroutine of its own, and a publish that
//	   outlives its deadline gives its slot back. loop runs the pass, and
//	   refreshLoop the refresh, each so that a panic ends that pass alone.
//	e. A due time is never earlier than the moment the account became owed
//	   renewals: when a refresh first reads it, the start-up round, or the
//	   console's return from another mode (owed). So time in which none was
//	   owed fails nothing.
//	f. Every time kept here is wall time (signinWallNow). A due time further
//	   off than the account's interval was set before the clock was set
//	   back, and is due now (pass).

var (
	signinRenewEvery    = 3 * time.Minute
	signinRenewRetry    = 15 * time.Second
	signinRenewDeadline = 10 * time.Second
	// signinRenewPoll bounds how long the scheduler goes without reading
	// which accounts have protected rows (a new gate is picked up within it).
	signinRenewPoll = 5 * time.Second
	// signinRenewUnwind is how long past its deadline an attempt waits for
	// its publish to say what it was doing. Every call in it ends with the
	// context, so this passes only when one does not.
	signinRenewUnwind = 100 * time.Millisecond
)

// signinRenewParallel is how many accounts are renewed at a time.
const signinRenewParallel = 4

// signinRenewFailuresClose is the consecutive failures after which, in the
// worst case, the account's lists reach their admission limit before a
// renewal is read (spec §6.1): logged.
const signinRenewFailuresClose = 3

// signinRenewEvent, when set (tests only), sees the scheduler's events:
// "wrong-mode" (it stopped renewing) and "startup-done" (the start-up round
// and its bump are over).
var signinRenewEvent func(string)

func signinRenewNote(e string) {
	if signinRenewEvent != nil {
		signinRenewEvent(e)
	}
}

// signinRenewAccount is one account the renewal keeps current.
type signinRenewAccount struct {
	ID          int64
	Sqid        string
	PublishedAt time.Time // zero before its first publish
}

// signinRenewAccounts is every account with a protected gate row, with its
// list's last published_at.
func (s *Store) signinRenewAccounts(ctx context.Context) ([]signinRenewAccount, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT g.account_id, COALESCE(l.sqid, a.sqid, ''), COALESCE(l.published_at, 0)
FROM (SELECT DISTINCT account_id FROM signin_gates WHERE `+signinProtectedSQL+`) g
LEFT JOIN signin_lists l ON l.account_id = g.account_id
LEFT JOIN accounts a ON a.id = g.account_id
ORDER BY g.account_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []signinRenewAccount
	for rows.Next() {
		var a signinRenewAccount
		var published int64
		if err := rows.Scan(&a.ID, &a.Sqid, &published); err != nil {
			return nil, err
		}
		if published > 0 {
			a.PublishedAt = time.Unix(published, 0)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// signinRenewer is the scheduler. The accounts and their schedule are in
// memory, and a pass reads only that: a database held by someone else
// delays the refresh, never an attempt that is due.
type signinRenewer struct {
	s     *Server
	slots chan struct{}
	kick  chan struct{} // an attempt ended or a refresh was read: look again
	wg    sync.WaitGroup
	// observe, when set (tests only), sees "pass" (a pass starts), "start"
	// (an attempt's goroutine does), and, with mu held, "begin" and "end".
	observe func(event string, a *signinAttempt)

	paused bool // in another mode (the loop's goroutine only)

	mu      sync.Mutex
	state   map[int64]*signinRenewState
	read    bool // one refresh has succeeded
	started bool // the start-up round has begun
}

// signinRenewState is one account's schedule.
type signinRenewState struct {
	id        int64
	sqid      string
	protected bool           // as of the last refresh
	attempt   *signinAttempt // the one in flight, or nil
	due       time.Time      // of the next attempt
	published time.Time      // the newest published_at known
	fails     int            // in a row; above 0, due is a retry's
}

// signinAttempt is one renewal attempt. Only begin makes one, and nothing
// changes it.
type signinAttempt struct {
	st       *signinRenewState
	sqid     string
	deadline time.Time     // its due time + signinRenewDeadline, wall time
	done     chan struct{} // closed once it has ended
}

// signinWrongModeLog is the renewal's one line when it stops in another
// record-lifecycle mode.
const signinWrongModeLog = "this console is not in the lifetimes record mode, so member lists are not renewed and sign-in apps close when their lists run out" // copy: NEW

// StartSigninRenew is the renewal scheduler (above).
func (s *Server) StartSigninRenew(ctx context.Context) {
	if s.cfg.HostClaim {
		signinWorkerOff("SigninRenew")
		return
	}
	if len(s.cfg.Key) != ed25519.PrivateKeySize || s.cfg.Releases == nil {
		return // nothing to sign with, or nowhere to publish
	}
	if !s.signinStoreAtomic() {
		log.Printf("console: %s: %s", jobLabels["SigninRenew"], signinStoreNotAtomicLog)
		return
	}
	newSigninRenewer(s).loop(ctx)
}

func newSigninRenewer(s *Server) *signinRenewer {
	return &signinRenewer{s: s, slots: make(chan struct{}, signinRenewParallel), kick: make(chan struct{}, 1),
		state: map[int64]*signinRenewState{}}
}

func (r *signinRenewer) note(event string, a *signinAttempt) {
	if r.observe != nil {
		r.observe(event, a)
	}
}

// loop runs a pass whenever an account is due, an attempt ended or a
// refresh was read, until ctx ends; then it waits for what it started.
func (r *signinRenewer) loop(ctx context.Context) {
	defer r.wg.Wait()
	r.wg.Add(1)
	go func() { defer r.wg.Done(); r.refreshLoop(ctx) }()
	for {
		wait := signinRenewPoll // when the pass panics
		_ = runRecovered(ctx, "SigninRenew", func(ctx context.Context) error {
			wait = r.pass(ctx)
			return nil
		})
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		case <-r.kick:
			t.Stop()
		}
	}
}

func (r *signinRenewer) wakeUp() {
	select {
	case r.kick <- struct{}{}:
	default:
	}
}

// pass begins every attempt that is due and answers how long until the next
// one is, at most a poll. The first in the right mode with the accounts read
// is the start-up round: every account is due, and one serial bump follows
// when all have ended.
func (r *signinRenewer) pass(ctx context.Context) time.Duration {
	r.note("pass", nil)
	if ctx.Err() != nil {
		return signinRenewPoll
	}
	if r.s.signinWrongMode() {
		if !r.paused {
			r.paused = true
			log.Printf("console: %s: %s", jobLabels["SigninRenew"], signinWrongModeLog)
			signinRenewNote("wrong-mode")
		}
		return signinRenewPoll
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.read {
		return signinRenewPoll
	}
	now := signinWallNow()
	wait := signinRenewPoll
	for _, st := range r.state {
		if st.attempt != nil {
			continue
		}
		if !r.started {
			st.due = now
		}
		if r.paused {
			st.owed(now)
		}
		every := signinRenewEvery
		if st.fails > 0 {
			every = signinRenewRetry
		}
		if st.due.After(now.Add(every)) {
			st.due = now
		}
		if left := st.due.Sub(now); left > 0 {
			wait = min(wait, left)
			continue
		}
		r.begin(ctx, st)
	}
	r.paused = false
	if !r.started {
		r.startup(ctx)
		r.started = true
	}
	return wait
}

// owed says the account is owed renewals from now on, and was not until now.
func (st *signinRenewState) owed(now time.Time) { st.due = signinLater(st.due, now) }

func signinLater(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// begin makes the account's due attempt and starts it. Called with r.mu held
// since the account was found due with none in flight.
func (r *signinRenewer) begin(ctx context.Context, st *signinRenewState) {
	a := &signinAttempt{st: st, sqid: st.sqid, deadline: st.due.Add(signinRenewDeadline), done: make(chan struct{})}
	st.attempt = a
	r.wg.Add(1)
	r.note("begin", a)
	go r.run(ctx, a)
}

// context is parent under the attempt's deadline, put on the clock the
// context's timer runs on. That clock is read before the wall clock, so a
// pause between the two can only bring the deadline forward. A wall clock set
// back since begin would leave more than a whole deadline to go; the attempt
// gets no more than that.
func (a *signinAttempt) context(parent context.Context) (context.Context, context.CancelFunc) {
	base := time.Now()
	return context.WithDeadline(parent, base.Add(min(a.deadline.Sub(signinWallNow()), signinRenewDeadline)))
}

// run is the attempt's whole life after begin.
func (r *signinRenewer) run(ctx context.Context, a *signinAttempt) {
	defer r.wg.Done()
	r.note("start", a)
	actx, cancel := a.context(ctx)
	defer cancel()
	missed := actx.Err() != nil
	res, err := r.s.signinRenewAttempt(actx, a.st.id, a.sqid, r.slots)
	ok := r.end(ctx, a, res, err, missed)
	close(a.done)
	r.wakeUp()
	if ok {
		if err := runRecovered(ctx, "SigninRenew", func(ctx context.Context) error {
			return r.s.signinReopenDropped(ctx, a.st.id)
		}); err != nil && ctx.Err() == nil {
			log.Printf("console: %s: checking the records of %s: %v; they are checked again after its next renewal", jobLabels["SigninRenew"], a.sqid, err) // copy: NEW
		}
	}
}

// signinRenewAttempt is one renewal attempt's work, as one run of the
// SigninRenew job. It returns by ctx's deadline (signinRenewUnwind past it
// at most), even when the publish does not: the publish is then left to
// itself, holding no slot, and the account's next one waits for the
// publication mutex under a deadline of its own.
func (s *Server) signinRenewAttempt(ctx context.Context, accountID int64, sqid string, slots chan struct{}) (signinPublished, error) {
	type outcome struct {
		res signinPublished
		err error
	}
	var got outcome
	err := s.jobs.Run(ctx, "SigninRenew", func(ctx context.Context) error {
		slotErr := func() error {
			return fmt.Errorf("console: sign-in list %s: waiting for a renewal slot: %w", sqid, ctx.Err())
		}
		if ctx.Err() != nil {
			return slotErr() // its deadline passed before it could start
		}
		if err := signinStage(ctx, sqid, "slot"); err != nil {
			return err
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return slotErr()
		}
		defer func() { <-slots }()
		out := make(chan outcome, 1)
		go func() {
			var o outcome
			o.err = runRecovered(ctx, "SigninRenew", func(ctx context.Context) (err error) {
				o.res, err = s.publishSigninList(ctx, accountID, sqid, signinByRenewal)
				return err
			})
			out <- o
		}()
		select {
		case got = <-out:
			return got.err
		case <-ctx.Done():
		}
		unwind := time.NewTimer(signinRenewUnwind)
		defer unwind.Stop()
		select {
		case got = <-out:
			return got.err
		case <-unwind.C:
			return fmt.Errorf("console: sign-in list %s: %w", sqid, ctx.Err())
		}
	})
	return got.res, err
}

// end records the attempt's outcome and frees the account for its next, and
// reports whether it succeeded. The next is due 3 minutes after the
// published_at a success recorded, 15 seconds after a failure, or at once when
// the attempt missed its deadline before it could start.
func (r *signinRenewer) end(ctx context.Context, a *signinAttempt, res signinPublished, err error, missed bool) bool {
	now := signinWallNow()
	if err == nil && now.After(a.deadline) {
		err = fmt.Errorf("console: sign-in list %s: %w", a.sqid, context.DeadlineExceeded)
	}
	stopping := err != nil && ctx.Err() != nil // not failing to publish
	r.mu.Lock()
	st := a.st
	st.attempt = nil
	switch {
	case err == nil:
		st.fails, st.published, st.due = 0, res.PublishedAt, res.PublishedAt.Add(signinRenewEvery)
	case stopping:
	default:
		st.fails++
		st.due = now
		if !missed {
			st.due = now.Add(signinRenewRetry)
		}
	}
	fails, retry := st.fails, st.due.Sub(now)
	r.forget(st)
	r.note("end", a)
	r.mu.Unlock()
	if err != nil && !stopping {
		log.Printf("console: sign-in list renewal for %s failed: %v; retrying in %d s", a.sqid, err, int(retry/time.Second)) // copy: NEW
		if fails == signinRenewFailuresClose {
			log.Printf("console: sign-in list for %s not renewed %d times in a row; its sign-in apps close when the current list runs out", a.sqid, fails) // copy: NEW
		}
	}
	return err == nil
}

// forget deletes the state of an account no longer protected, unless it has
// an attempt in flight, whose end asks again. Called with r.mu held.
func (r *signinRenewer) forget(st *signinRenewState) {
	if !st.protected && st.attempt == nil {
		delete(r.state, st.id)
	}
}

// refreshLoop reads the accounts to renew now and every signinRenewPoll, on
// its own goroutine. A failed read leaves the known accounts on schedule.
func (r *signinRenewer) refreshLoop(ctx context.Context) {
	failing := false
	for {
		err := runRecovered(ctx, "SigninRenew", func(ctx context.Context) error {
			rctx, cancel := context.WithTimeout(ctx, signinRenewDeadline)
			defer cancel()
			accts, err := r.s.store.signinRenewAccounts(rctx)
			if err == nil {
				r.refreshed(accts)
			}
			return err
		})
		if ctx.Err() != nil {
			return
		}
		if err != nil && !failing {
			log.Printf("console: %s: reading the accounts to renew: %v", jobLabels["SigninRenew"], err) // copy: NEW
		}
		failing = err != nil
		t := time.NewTimer(signinRenewPoll)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

// refreshed takes the accounts a refresh read: a new one is owed renewals
// from now, one published since by another caller is next due 3 minutes
// after that (a retry stands, until one succeeds), and one gone is
// forgotten.
func (r *signinRenewer) refreshed(accts []signinRenewAccount) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := signinWallNow()
	for _, st := range r.state {
		st.protected = false
	}
	for _, a := range accts {
		st := r.state[a.ID]
		if st == nil {
			st = &signinRenewState{id: a.ID}
			st.owed(now)
			r.state[a.ID] = st
		}
		st.sqid, st.protected = a.Sqid, true
		if st.fails == 0 && a.PublishedAt.After(st.published) {
			st.published = a.PublishedAt
			st.due = signinLater(st.due, a.PublishedAt.Add(signinRenewEvery))
		}
	}
	for _, st := range r.state {
		r.forget(st)
	}
	r.read = true
	r.wakeUp()
}

// startup follows the start-up round's attempts, every one now in flight,
// with one serial bump when there were any, on its own goroutine: a slow
// account or bump holds up no other account's schedule. Called with r.mu
// held.
func (r *signinRenewer) startup(ctx context.Context) {
	var round []*signinAttempt
	for _, st := range r.state {
		if st.attempt != nil {
			round = append(round, st.attempt)
		}
	}
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		defer signinRenewNote("startup-done")
		for _, a := range round {
			<-a.done
		}
		if ctx.Err() != nil || len(round) == 0 || r.s.signinWrongMode() || !r.s.signinStoreAtomic() {
			return
		}
		// As a run of the job, so that a panic is recovered there.
		if err := r.s.jobs.Run(ctx, "SigninRenew", r.s.signinBump); err != nil && ctx.Err() == nil {
			log.Printf("console: %s: the start-up serial bump failed: %v; edges read the lists at their 30 s backstop", jobLabels["SigninRenew"], err) // copy: NEW
		}
	}()
}
