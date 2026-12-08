package console

// Platform inference: carlos inference authority recover (plan 4 Task 7;
// spec §6.3 "Recovery", §16 decision 11).
//
// Recover is the only way out of "behind", and mandatory after any
// console.db restore or console move. Nothing in the bucket can prove a
// restored database is current, because a box can replay an older signed
// object, so recover trusts no credential it cannot re-issue:
//
//  1. Read. The bucket's object is opened with authority.Open: its
//     signature is checked and its expiry is not, because the signature is
//     what makes it authentic. An object that does not open is reported and
//     treated as none.
//  2. Plan, read-only: every inference_apps row enabled or not done is
//     retired; the object's account currencies the tables lack, and its
//     credits whose id the tables lack, are imported; aliases and prices are
//     the tables' own, signed as they stand.
//  3. Refuse up front. A currency that differs between the tables and the
//     object, or a credit id on both sides with different content, refuses
//     the whole recover and writes nothing: a partial recover would sign an
//     accounts map the gateway disagrees with (plan ambiguity 4, preflight
//     F23).
//  4. One write transaction, under the account locks in sqid order and each
//     retiree's inferenceAppLock: every retiree goes through the disable
//     lifecycle's own retirement (inferenceRetireRowTx), the imports land,
//     the revision is set to max(bucket, database), behind_since is cleared,
//     recovered_at is set, and the publication is owed (inferenceOweTx), so
//     the next held tick Puts even when nothing else changed (R2 P1-1).
//  5. A forced publication. Its failure is reported; step 4's obligation
//     stands for the worker.
//  6. The worker's half, at once: inferenceResume unsets each retired app's
//     var and moves its row to publish, and a second publication marks the
//     rows done (R3 P1-1). Failures here are the worker's to retry.
//
// New credits are frozen until recover has run: the credit door refuses
// while behind_since is set (insertInferenceCreditTx), and only step 4
// clears it (plan ambiguity 3: "has not recovered" is behind_since set).

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/inference"
	"github.com/carlosframework/platform/internal/inference/authority"
)

var (
	// errInferenceRecoverConflict refuses the whole recover: a currency or
	// a credit differs between the tables and the signed object. Nothing is
	// written; the plan names each difference (409).
	errInferenceRecoverConflict = errors.New("console: inference: recover refused: the console and the signed list disagree")
	// errInferenceRecoverMoved is a row to retire that appeared or moved
	// between the plan and the write, outside the locks taken; recover
	// plans again (inferenceRecoverAttempts) before giving up.
	errInferenceRecoverMoved = errors.New("console: inference: recover: an app's inference row changed while recover ran; nothing changed")
	// errInferenceRecoverBusy is a lock recover could not take within its
	// budget (Fable Task 7 r1 I1): every lock it held is released and
	// nothing is written. The door answers it, and errInferenceRecoverMoved,
	// with 503 b.recover_busy: try again.
	errInferenceRecoverBusy = errors.New("console: inference: recover: an account or app lock stayed held past recover's budget; nothing changed")
)

// inferenceRecoverAttempts bounds recover's plan-and-write rounds when a row
// moves under it (errInferenceRecoverMoved).
const inferenceRecoverAttempts = 3

// inferenceRecoverOperator is the operator recover names on each credit it
// imports.
const inferenceRecoverOperator = "recover"

// inferenceRetiree is one row recover retires: every row enabled or not
// done. Account is the account's sqid ("" when the account row is gone).
type inferenceRetiree struct {
	Account     string `json:"account"`
	App         string `json:"app"`
	Incarnation string `json:"incarnation"`
	Enabled     bool   `json:"enabled"`

	lifetime string
	op       int64
}

// inferenceCurrencyConflict is an account whose currency differs between
// the tables and the signed object.
type inferenceCurrencyConflict struct {
	Account string `json:"account"`
	Tables  string `json:"tables"`
	Object  string `json:"object"`
}

// inferenceRecoverPlan is what recover does, or did. The bucket side is
// read from the object; the table side in one read (plan) or the write
// transaction (recover).
type inferenceRecoverPlan struct {
	BucketRevision, DatabaseRevision, PublishRevision uint64
	// Retire is every row enabled or not done, in (account, app) order.
	Retire []inferenceRetiree
	// Import is every object credit whose id is not in the tables.
	Import []authority.Credit
	// Accounts is every object account the tables lack, with its currency.
	Accounts map[string]string
	// Conflicts and Clashes refuse the recover: an account whose currency
	// differs, and a credit id on both sides with different content.
	Conflicts []inferenceCurrencyConflict
	Clashes   []string
	// Aliases and Prices are the tables', as the projection signs them.
	Aliases []inference.Alias
	Prices  authority.Prices
	// ObjectFound is an object in the bucket that opened under this
	// console's key. ObjectError is why the one there did not ("" when it
	// did, or when there is none); it is then treated as none.
	ObjectFound bool
	ObjectError string

	// Published is the revision step 5 published, 0 when it did not;
	// PublishErr is why not (recover.publish_failed). Set by
	// inferenceRecover only.
	Published  uint64
	PublishErr error

	obj authority.Object // the opened object; zero when none
}

// refused reports whether the plan refuses the recover (step 3).
func (p *inferenceRecoverPlan) refused() bool { return len(p.Conflicts) > 0 || len(p.Clashes) > 0 }

// inferenceRecoverPlan reads the bucket's object and plans recover against
// the tables, writing nothing, within the door's budget. A zero hold is the dry run's: a plain Get
// with no holding (preflight F22, acquiring the lease is a bucket write);
// otherwise the Get runs under policyAttempt of hold.
func (s *Server) inferenceRecoverPlan(ctx context.Context, hold policyHolding) (inferenceRecoverPlan, error) {
	if err := s.inferenceConfigured(); err != nil {
		return inferenceRecoverPlan{}, err
	}
	// The read and the plan end within the door's budget (Astra Task 7 r1
	// I1): a stalled store cannot hold the dry run open.
	ctx, cancel := context.WithTimeout(ctx, s.inferenceDoorWait())
	defer cancel()
	p, err := s.inferenceRecoverRead(ctx, hold)
	if err != nil {
		return inferenceRecoverPlan{}, err
	}
	tx, err := s.store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return inferenceRecoverPlan{}, err
	}
	defer tx.Rollback()
	if err := inferenceRecoverTablesTx(ctx, tx, &p); err != nil {
		return inferenceRecoverPlan{}, err
	}
	return p, nil
}

// inferenceRecoverRead is step 1: the bucket's object, opened under the
// console's own public key with its expiry ignored. Absent is none; one
// that does not open is none, with ObjectError saying why.
func (s *Server) inferenceRecoverRead(ctx context.Context, hold policyHolding) (inferenceRecoverPlan, error) {
	var p inferenceRecoverPlan
	held := hold.sole || hold.n != 0
	gctx, done := ctx, func() {}
	if held {
		actx, d, ref := s.policyAttempt(ctx, hold)
		if ref != nil {
			return p, errInferenceLeaseLost
		}
		gctx, done = actx, d
	}
	wire, _, err := s.cfg.Releases.Get(gctx, authority.Key)
	ended := held && !hold.sole && gctx.Err() != nil && ctx.Err() == nil
	done()
	switch {
	case ended:
		return p, errInferenceLeaseLost
	case errors.Is(err, os.ErrNotExist):
		return p, nil
	case err != nil:
		return p, fmt.Errorf("console: inference: recover: read %s: %w", authority.Key, err)
	}
	pub, _ := s.cfg.Key.Public().(ed25519.PublicKey)
	o, why := authority.Open(pub, wire)
	if why != nil {
		p.ObjectError = strings.TrimPrefix(why.Error(), "authority: ")
		return p, nil
	}
	p.obj, p.ObjectFound, p.BucketRevision = o, true, o.Revision
	return p, nil
}

// inferenceRecoverTablesTx fills p's table side inside tx, against the
// object p carries: the revisions, the rows to retire, the accounts and
// credits to import or that differ, and the settings as they stand.
func inferenceRecoverTablesTx(ctx context.Context, tx *sql.Tx, p *inferenceRecoverPlan) error {
	st, err := inferencePublishStateTx(ctx, tx)
	if err != nil {
		return err
	}
	p.DatabaseRevision = st.Revision
	p.PublishRevision = max(p.BucketRevision, p.DatabaseRevision) + 1
	if p.Retire, err = inferenceRetireesTx(ctx, tx); err != nil {
		return err
	}
	if err := inferenceRecoverAccountsTx(ctx, tx, p); err != nil {
		return err
	}
	if err := inferenceRecoverCreditsTx(ctx, tx, p); err != nil {
		return err
	}
	o, err := inferenceSettingsTx(ctx, tx)
	if err != nil {
		return err
	}
	p.Aliases = make([]inference.Alias, 0, len(o.Aliases))
	for _, name := range slices.Sorted(maps.Keys(o.Aliases)) {
		p.Aliases = append(p.Aliases, o.Aliases[name])
	}
	p.Prices = o.Prices
	return nil
}

// inferenceRetireesTx is every row enabled or not done: the disabled rows
// whose last operation has not finished are walked to done too (R3 P1-1).
func inferenceRetireesTx(ctx context.Context, tx *sql.Tx) ([]inferenceRetiree, error) {
	rows, err := tx.QueryContext(ctx, `SELECT ia.lifetime, ia.op, COALESCE(acc.sqid, ''), ia.app, ia.incarnation, ia.enabled
FROM inference_apps ia LEFT JOIN accounts acc ON acc.id = ia.account_id
WHERE ia.enabled = 1 OR ia.phase <> ? ORDER BY COALESCE(acc.sqid, ''), ia.app, ia.lifetime`, inferencePhaseDone)
	if err != nil {
		return nil, fmt.Errorf("console: inference: recover: rows to retire: %w", err)
	}
	defer rows.Close()
	out := []inferenceRetiree{}
	for rows.Next() {
		var r inferenceRetiree
		var enabled int64
		if err := rows.Scan(&r.lifetime, &r.op, &r.Account, &r.App, &r.Incarnation, &enabled); err != nil {
			return nil, err
		}
		r.Enabled = enabled != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

// inferenceRecoverAccountsTx compares the object's durable accounts map
// with inference_accounts: an account the tables lack is imported with the
// object's currency; one whose currency differs is a conflict.
func inferenceRecoverAccountsTx(ctx context.Context, tx *sql.Tx, p *inferenceRecoverPlan) error {
	p.Accounts, p.Conflicts = map[string]string{}, []inferenceCurrencyConflict{}
	for _, sqid := range slices.Sorted(maps.Keys(p.obj.Accounts)) {
		want := p.obj.Accounts[sqid].Currency
		var have string
		err := tx.QueryRowContext(ctx, `SELECT currency FROM inference_accounts WHERE account_sqid = ?`, sqid).Scan(&have)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			p.Accounts[sqid] = want
		case err != nil:
			return fmt.Errorf("console: inference: recover: account %s: %w", sqid, err)
		case have != want:
			p.Conflicts = append(p.Conflicts, inferenceCurrencyConflict{Account: sqid, Tables: have, Object: want})
		}
	}
	return nil
}

// inferenceRecoverCreditsTx compares the object's credits with
// inference_credits by id (§8.8): an id the tables lack is imported; one
// both sides carry must agree on account, currency, amount and time to the
// nanosecond (preflight F21), or it is a clash.
func inferenceRecoverCreditsTx(ctx context.Context, tx *sql.Tx, p *inferenceRecoverPlan) error {
	p.Import, p.Clashes = []authority.Credit{}, []string{}
	for _, c := range p.obj.Credits {
		var account, currency string
		var amount, at int64
		err := tx.QueryRowContext(ctx, `SELECT account_sqid, currency, amount, created_at FROM inference_credits WHERE id = ?`, c.ID).
			Scan(&account, &currency, &amount, &at)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			p.Import = append(p.Import, c)
		case err != nil:
			return fmt.Errorf("console: inference: recover: credit %s: %w", c.ID, err)
		case account != c.Account || currency != c.Currency || amount != int64(c.Amount) || at != inferenceCreditStamp(c.At):
			p.Clashes = append(p.Clashes, c.ID)
		}
	}
	return nil
}

// inferenceRecover runs recover under hold (the door's policy writer
// holding), by the operator by. The plan comes back with the outcome:
// errInferenceRecoverConflict with nothing written; any other error before
// the write commits with nothing written; after it, nil, with Published or
// PublishErr saying how step 5 went. Steps 5 and 6 run on a context the
// caller cannot cancel, each bounded by the door's publication budget, so a
// client that goes away cannot cut a recovered console's publication short.
func (s *Server) inferenceRecover(ctx context.Context, hold policyHolding, by string) (inferenceRecoverPlan, error) {
	p, err := s.inferenceRecoverCommit(ctx, hold, by)
	if err != nil {
		return p, err
	}

	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.inferenceDoorWait())
	res, perr := s.publishInference(pctx, hold, true)
	cancel()
	switch {
	case perr != nil:
		p.PublishErr = perr
		log.Printf("console: inference: recovered; publishing failed (the publisher retries every minute): %v", perr)
	case res.Wrote:
		p.Published = res.Revision
	default:
		// Unreachable after step 4's obligation; never report success
		// without a write.
		p.PublishErr = errors.New("console: inference: the forced publication wrote nothing")
	}

	// Step 6: the worker's half, now. Each failure stays the worker's.
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.inferenceDoorWait())
	defer cancel()
	rerr := s.inferenceResume(fctx, hold, false)
	if !errors.Is(rerr, errInferenceLeaseLost) {
		if _, err := s.publishInference(fctx, hold, false); err != nil {
			rerr = errors.Join(rerr, err)
		}
	}
	if rerr != nil {
		log.Printf("console: inference: recovered; finishing the retired apps continues at the next tick: %v", rerr)
	}
	return p, nil
}

// inferenceDoorWait is an operator door's publication budget.
func (s *Server) inferenceDoorWait() time.Duration {
	if s.inferenceDoorBudget > 0 {
		return s.inferenceDoorBudget
	}
	return doorKeyPublishBudget
}

// inferenceRecoverCommit is steps 1 to 4, within the door's budget: read
// under hold, plan, refuse up front, then the write transaction and the
// audit. It publishes nothing; a
// console stopped right after it has the obligation step 4 raised.
func (s *Server) inferenceRecoverCommit(ctx context.Context, hold policyHolding, by string) (inferenceRecoverPlan, error) {
	if err := s.inferenceConfigured(); err != nil {
		return inferenceRecoverPlan{}, err
	}
	// Steps 1 to 4 end within the door's budget (Astra Task 7 r1 I1, Fable
	// r1 I1): the bucket read, every lock wait and the write transaction.
	// A wait that runs out releases what it held and writes nothing. The
	// door's ctx already carries that budget from before its holding
	// (Astra final P2-3); this bound is for any other caller.
	ctx, cancel := context.WithTimeout(ctx, s.inferenceDoorWait())
	defer cancel()
	read, err := s.inferenceRecoverRead(ctx, hold)
	if err != nil {
		return inferenceRecoverPlan{}, err
	}
	for attempt := 1; ; attempt++ {
		p, err := s.inferenceRecoverWrite(ctx, read)
		if errors.Is(err, errInferenceRecoverMoved) && attempt < inferenceRecoverAttempts {
			continue
		}
		if err != nil {
			return p, err
		}
		if s.inferenceAfterRecoverWrite != nil {
			s.inferenceAfterRecoverWrite()
		}
		s.auditSystem(by, "inference-recover", fmt.Sprintf(
			"recovered from bucket revision %d (object found: %v): retired %d app keys, imported %d credits and %d account currencies; publishing as revision %d",
			p.BucketRevision, p.ObjectFound, len(p.Retire), len(p.Import), len(p.Accounts), p.PublishRevision))
		return p, nil
	}
}

// inferenceRecoverWrite plans against the tables, refuses a conflict, takes
// the account locks (sqid order) and each retiree's app lock, then plans
// again inside the write transaction and writes step 4. A retiree the locks
// do not cover (a row enabled meanwhile) is errInferenceRecoverMoved, and
// nothing is written.
func (s *Server) inferenceRecoverWrite(ctx context.Context, read inferenceRecoverPlan) (inferenceRecoverPlan, error) {
	planned, err := s.inferenceRecoverTables(ctx, read)
	if err != nil {
		return inferenceRecoverPlan{}, err
	}
	if planned.refused() {
		return planned, errInferenceRecoverConflict
	}
	unlock, err := s.inferenceRecoverLock(ctx, planned.Retire)
	if err != nil {
		return planned, err
	}
	defer unlock()
	if s.inferenceRecoverLocked != nil {
		s.inferenceRecoverLocked()
	}

	tx, err := s.store.db.BeginTx(ctx, nil)
	if err != nil {
		return planned, err
	}
	defer tx.Rollback()
	p := read
	if err := inferenceRecoverTablesTx(ctx, tx, &p); err != nil {
		return planned, err
	}
	if p.refused() {
		return p, errInferenceRecoverConflict
	}
	for _, r := range p.Retire {
		if !slices.ContainsFunc(planned.Retire, func(q inferenceRetiree) bool {
			return q.lifetime == r.lifetime && q.Account == r.Account
		}) {
			return p, errInferenceRecoverMoved
		}
	}
	if err := s.inferenceRecoverApplyTx(ctx, tx, &p); err != nil {
		return p, err
	}
	if err := tx.Commit(); err != nil {
		return p, fmt.Errorf("console: inference: recover: %w", err)
	}
	return p, nil
}

// inferenceRecoverTables is the table side of the plan in its own read
// transaction, against read's object.
func (s *Server) inferenceRecoverTables(ctx context.Context, read inferenceRecoverPlan) (inferenceRecoverPlan, error) {
	tx, err := s.store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return inferenceRecoverPlan{}, err
	}
	defer tx.Rollback()
	p := read
	if err := inferenceRecoverTablesTx(ctx, tx, &p); err != nil {
		return inferenceRecoverPlan{}, err
	}
	return p, nil
}

// inferenceRecoverLock takes the lock order every inference operation keeps
// (account, then app): each retiree's account lock in sqid order, then each
// retiree's inferenceAppLock in lifetime order, every wait ending with ctx
// (recover's budget). A wait that ends releases every lock already held
// and is errInferenceRecoverBusy, so no earlier lock outlives a blocked
// later one. It returns the release of all of them.
func (s *Server) inferenceRecoverLock(ctx context.Context, retire []inferenceRetiree) (func(), error) {
	var held []func()
	release := func() {
		for i := len(held) - 1; i >= 0; i-- {
			held[i]()
		}
	}
	var sqids, lifetimes []string
	for _, r := range retire {
		if r.Account != "" && !slices.Contains(sqids, r.Account) {
			sqids = append(sqids, r.Account)
		}
		lifetimes = append(lifetimes, r.lifetime)
	}
	slices.Sort(sqids)
	slices.Sort(lifetimes)
	for _, sqid := range sqids {
		unlock, err := inferenceLockWithin(ctx, func() func() { return s.lockAccount(sqid) })
		if err != nil {
			release()
			return nil, fmt.Errorf("%w: account %s: %w", errInferenceRecoverBusy, sqid, err)
		}
		held = append(held, unlock)
	}
	for _, lt := range lifetimes {
		mu := s.inferenceAppLock(lt)
		unlock, err := inferenceLockWithin(ctx, func() func() { mu.Lock(); return mu.Unlock })
		if err != nil {
			release()
			return nil, fmt.Errorf("%w: an app lock: %w", errInferenceRecoverBusy, err)
		}
		held = append(held, unlock)
	}
	return release, nil
}

// inferenceRecoverApplyTx is step 4's writes inside tx: retire each row
// through the disable lifecycle's retirement, import the accounts and
// credits, step the revision to max(bucket, database), clear behind_since,
// stamp recovered_at, and owe the publication.
func (s *Server) inferenceRecoverApplyTx(ctx context.Context, tx *sql.Tx, p *inferenceRecoverPlan) error {
	now := s.inferenceTime()
	for _, r := range p.Retire {
		if err := inferenceRetireRowTx(ctx, tx, r.lifetime, r.op, now); err != nil {
			return err
		}
	}
	for _, sqid := range slices.Sorted(maps.Keys(p.Accounts)) {
		if _, err := tx.ExecContext(ctx, `INSERT INTO inference_accounts (account_sqid, currency, fixed_at) VALUES (?, ?, ?)`,
			sqid, p.Accounts[sqid], now.Unix()); err != nil {
			return fmt.Errorf("console: inference: recover: import account %s: %w", sqid, err)
		}
	}
	note := fmt.Sprintf("imported from revision %d", p.BucketRevision)
	for _, c := range p.Import {
		if err := insertInferenceCreditRowTx(ctx, tx, inferenceCredit{ID: c.ID, AccountSqid: c.Account, Amount: c.Amount,
			Currency: c.Currency, Operator: inferenceRecoverOperator, Note: note, CreatedAt: c.At,
			ImportedFrom: p.BucketRevision}); err != nil {
			return fmt.Errorf("console: inference: recover: import credit %s: %w", c.ID, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE inference_publish SET revision = ?, behind_since = 0, recovered_at = ? WHERE id = 1`,
		int64(max(p.BucketRevision, p.DatabaseRevision)), now.Unix()); err != nil {
		return fmt.Errorf("console: inference: recover: step the revision: %w", err)
	}
	return inferenceOweTx(ctx, tx, "recover")
}
