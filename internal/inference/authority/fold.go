package authority

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/carlosframework/platform/internal/inference/store"
)

// foldBudget bounds one fold pass, on the Reader's clock. Each call
// carries stateTimeout, but a pass makes one call per account and one per
// 90-day credit, so a slow store could otherwise hold the tick, and the
// next read with it, for many minutes. No call starts once the pass has
// run this long, so a pass lasts at most foldBudget + stateTimeout.
//
// A pass cut short is a failed pass, and it leaves foldCursor at the item
// it did not finish. The next pass starts there and wraps around, so the
// newest credits, last in the order, are never starved by replays of the
// oldest. A credit costs at most two calls in a pass (its account's
// currency call, then its own), and every call ends within stateTimeout,
// so a pass starts at least foldBudget/stateTimeout = 4 calls and
// finishes at least one item: every item is attempted within
// ceil(items / items per pass) ticks however slow the store.
const foldBudget = 20 * time.Second

// errFoldNotYet is a pass that stopped early for a reason that is not a
// failure: the object expired, a restore became pending (R6), or the
// Reader is stopping. foldedRev holds and the next tick folds again.
var errFoldNotYet = errors.New("not folded yet")

// errFoldBudget is a pass that ran out of foldBudget.
var errFoldBudget = errors.New("the fold pass ran out of time")

// foldFailure is a pass with operational failures. Its text is counts
// only, never a store error's text: store errors name accounts, and the
// tick's codes reach authority_error (preflight F17). Unwrap gives the
// causes.
type foldFailure struct {
	accounts, credits int
	outOfTime         bool
	errs              []error
}

func (f *foldFailure) Error() string {
	s := fmt.Sprintf("%d accounts and %d credits failed", f.accounts, f.credits)
	if f.outOfTime {
		s += "; the pass ran out of time"
	}
	return s
}

func (f *foldFailure) Unwrap() []error { return f.errs }

func (f *foldFailure) failed() bool { return f.accounts+f.credits > 0 || f.outOfTime }

// foldKey orders a pass's items: every account's currency, by account,
// then every credit, by (At, ID). foldCursor holds one, so a pass can
// resume at the same place in the next object too: a re-signed object
// keeps its items and their order, and new credits sort last.
type foldKey struct {
	credit  bool
	account string    // an account item's account
	at      time.Time // a credit item's At
	id      string    // a credit item's ID
}

func (a foldKey) compare(b foldKey) int {
	switch {
	case a.credit != b.credit:
		if a.credit {
			return 1
		}
		return -1
	case !a.credit:
		return cmp.Compare(a.account, b.account)
	}
	return cmp.Or(a.at.Compare(b.at), cmp.Compare(a.id, b.id))
}

// foldItem is one item of a pass: an account, or a credit.
type foldItem struct {
	key foldKey
	c   Credit // a credit item's credit
}

// foldItems is o's items in foldKey order.
func foldItems(o *Object) []foldItem {
	items := make([]foldItem, 0, len(o.Accounts)+len(o.Credits))
	for _, acct := range slices.Sorted(maps.Keys(o.Accounts)) {
		items = append(items, foldItem{key: foldKey{account: acct}})
	}
	credits := make([]foldItem, 0, len(o.Credits))
	for _, c := range o.Credits {
		credits = append(credits, foldItem{key: foldKey{credit: true, account: c.Account, at: c.At, id: c.ID}, c: c})
	}
	slices.SortFunc(credits, func(a, b foldItem) int { return a.key.compare(b.key) })
	return append(items, credits...)
}

// foldPass is one pass's working state.
type foldPass struct {
	ctx   context.Context
	o     *Object
	start time.Time
	// ensured holds the accounts whose EnsureAccountCurrency this pass has
	// called; failed, those whose call failed operationally.
	ensured, failed map[string]bool
	ff              foldFailure
}

// fold applies the held object's currencies and credits to the store
// (§8.8). pending is the tick's RestorePending sample. It runs inside the
// tick, with r.mu held, after commit. It never takes heldMu and never
// changes the held state.
//
// The gate: a view is held, it names this box, its revision is above
// foldedRev, pending is false, and r.now(), sampled here, is before its
// ExpiresAt. The lease does not gate the fold: a verified, unexpired
// object is authentic, and folding only adds what the console signed.
// The expiry is checked again before every store call.
//
// The items are visited in foldKey order: currencies first, then
// credits. A pass starts at foldCursor, the item the last pass did not
// finish, and wraps around. Whatever item it starts at, each account's
// currency call comes before any of its credits in the pass (foldStep).
// A currency mismatch and a refused credit are outcomes, not failures.
// Any other store error fails that account or credit for this pass, and
// the pass goes on with the rest (preflight F15); a failed account's
// credits are skipped for the pass. foldedRev moves to the object's
// revision only when one pass visited every item with no failure.
// Otherwise the next tick folds again, and the store answers the ids it
// has from its applied set.
func (r *Reader) fold(ctx context.Context, pending bool) error {
	v := r.snap.Load().view()
	if v == nil || pending {
		return nil
	}
	o := &v.obj
	start := r.now()
	if o.GatewayBox != r.box || o.Revision <= r.foldedRev || !start.Before(o.ExpiresAt) {
		return nil
	}
	p := &foldPass{ctx: ctx, o: o, start: start, ensured: map[string]bool{}, failed: map[string]bool{}}
	err := r.runPass(p)
	switch {
	case errors.Is(err, errFoldNotYet):
		// Not a failure itself, but a failure the pass already met is
		// still one: the tick reports it.
		if p.ff.failed() {
			r.record(CodeFoldFailed, &p.ff)
		}
		return fmt.Errorf("revision %d: %w", o.Revision, err)
	case errors.Is(err, errFoldBudget):
		p.ff.outOfTime = true
	}
	// The pass visited every item, or ran out of time. Either way the
	// logged sets keep only what this object carries.
	r.pruneLogged(o)
	if p.ff.failed() {
		r.record(CodeFoldFailed, &p.ff)
		return fmt.Errorf("revision %d: %w", o.Revision, &p.ff)
	}
	r.foldedRev = o.Revision
	return nil
}

// runPass runs one pass from foldCursor, wrapping around. A pass that
// stops early leaves foldCursor at the item it did not finish; one that
// visits every item clears it.
func (r *Reader) runPass(p *foldPass) error {
	items := foldItems(p.o)
	first := 0
	if r.foldCursor != nil {
		first, _ = slices.BinarySearchFunc(items, *r.foldCursor, func(it foldItem, k foldKey) int { return it.key.compare(k) })
	}
	for n := range len(items) {
		it := items[(first+n)%len(items)]
		if err := r.foldStep(p, it); err != nil {
			r.foldCursor = &it.key
			return err
		}
	}
	r.foldCursor = nil
	return nil
}

// foldStep folds one item. An account's currency call is the
// prerequisite of its credits in every pass: the first item of an
// account a pass reaches, an account item or a credit after a resume,
// makes that account's EnsureAccountCurrency call, and the account's
// item then makes no second one. An operational failure there skips
// every credit of the account for the rest of the pass, so a pass that
// resumes at a credit keeps the rule a pass from the start has; a
// mismatch still sends the credits to ApplyCredit (R14).
func (r *Reader) foldStep(p *foldPass, it foldItem) error {
	acct := it.key.account
	if !p.ensured[acct] {
		if err := r.foldGate(p); err != nil {
			return err
		}
		p.ensured[acct] = true
		if err := r.foldEnsure(p, acct); err != nil {
			return err
		}
	}
	if !it.key.credit || p.failed[acct] {
		return nil
	}
	if err := r.foldGate(p); err != nil {
		return err
	}
	return r.foldApply(p, it.c)
}

// foldGate is checked, on a fresh clock, before every store call of a
// pass.
func (r *Reader) foldGate(p *foldPass) error {
	t := r.now()
	switch {
	case !t.Before(p.o.ExpiresAt):
		return fmt.Errorf("%w: the object expired during the pass", errFoldNotYet)
	case p.ctx.Err() != nil:
		return fmt.Errorf("%w: %w", errFoldNotYet, p.ctx.Err())
	case t.Sub(p.start) >= foldBudget:
		return errFoldBudget
	}
	return nil
}

// foldNotYet records a restore that became pending after the tick's
// sample (R6) and stops the pass.
func (r *Reader) foldNotYet(err error) error {
	r.record(CodeRestorePending, err)
	return fmt.Errorf("%w: %w", errFoldNotYet, err)
}

// foldEnsure and foldApply make one store call each. They return an
// error only to stop the pass; an operational failure is counted in p and
// the pass goes on.

// foldEnsure is acct's EnsureAccountCurrency call, in the currency o
// gives it (valid() puts every credit's account in Accounts).
func (r *Reader) foldEnsure(p *foldPass, acct string) error {
	cur := p.o.Accounts[acct].Currency
	sctx, cancel := context.WithTimeout(p.ctx, stateTimeout)
	defer cancel()
	return r.foldCurrency(p, acct, r.state.EnsureAccountCurrency(sctx, acct, cur), cur)
}

// foldApply is c's ApplyCredit call.
func (r *Reader) foldApply(p *foldPass, c Credit) error {
	sctx, cancel := context.WithTimeout(p.ctx, stateTimeout)
	defer cancel()
	applied, refused, err := r.state.ApplyCredit(sctx, store.CreditEntry{
		ID: c.ID, Account: c.Account, Currency: c.Currency, Amount: c.Amount, At: c.At,
	})
	switch {
	case errors.Is(err, store.ErrRestorePending):
		return r.foldNotYet(err)
	case err != nil:
		p.ff.credits++
		p.ff.errs = append(p.ff.errs, err)
		r.logf("authority: fold: credit %s for account %s: %v", c.ID, c.Account, err)
	case refused != "":
		// The store returns its stored refusal on every replay, so the
		// answer cannot tell a first refusal from a replay. This set keeps
		// the log to one line per id per Reader life; the durable record
		// is the store's.
		if !r.refusalLogged[c.ID] {
			r.refusalLogged[c.ID] = true
			r.logf("authority: credit %s for account %s refused: %s", c.ID, c.Account, refused)
		}
	case applied:
		r.logf("authority: credit %s applied to account %s", c.ID, c.Account)
	}
	return nil
}

// foldCurrency handles one EnsureAccountCurrency answer.
func (r *Reader) foldCurrency(p *foldPass, acct string, err error, cur string) error {
	switch {
	case err == nil:
	case errors.Is(err, store.ErrCurrencyMismatch):
		// An outcome (R14): the account keeps its currency, and its
		// credits still go to ApplyCredit, which refuses them durably.
		if !r.mismatchLogged[acct] {
			r.mismatchLogged[acct] = true
			r.logf("authority: account %s is fixed to another currency; its %s credits are refused (%v)", acct, cur, err)
		}
	case errors.Is(err, store.ErrRestorePending):
		return r.foldNotYet(err)
	default:
		p.failed[acct] = true
		p.ff.accounts++
		p.ff.errs = append(p.ff.errs, err)
		r.logf("authority: fold: account %s: %v; its credits wait for the next pass", acct, err)
	}
	return nil
}

// pruneLogged keeps the logged sets to the ids and accounts o carries, so
// they stay bounded by the 90-day credit list and the account list.
func (r *Reader) pruneLogged(o *Object) {
	ids := make(map[string]bool, len(o.Credits))
	for _, c := range o.Credits {
		ids[c.ID] = true
	}
	maps.DeleteFunc(r.refusalLogged, func(id string, _ bool) bool { return !ids[id] })
	maps.DeleteFunc(r.mismatchLogged, func(acct string, _ bool) bool {
		_, ok := o.Accounts[acct]
		return !ok
	})
}
