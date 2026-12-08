package authority

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/inference"
	"github.com/carlosframework/platform/internal/inference/store"
)

// The contract with plan 1. The first assertion is also in reader.go;
// here it sits beside the other two seams the Reader is wired through.
var (
	_ inference.Authority = (*Reader)(nil)
	_ State               = (*store.Store)(nil)
	_ Cutter              = (*inference.Server)(nil)
)

// openStore opens plan 1's real store at path and closes it at cleanup.
// Close is idempotent, so a test may close it earlier itself.
func openStore(t *testing.T, path string) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), path, store.OpenOptions{})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// countedState is a State with every fold answer kept: each
// EnsureAccountCurrency error by account and each ApplyCredit answer by
// id. The inner State can be swapped for a reopened store.
type countedState struct {
	State
	mu      sync.Mutex
	ensures map[string][]error
	applies map[string][]applyAnswer
}

func newCountedState(s State) *countedState {
	return &countedState{State: s, ensures: map[string][]error{}, applies: map[string][]applyAnswer{}}
}

func (s *countedState) EnsureAccountCurrency(ctx context.Context, account, currency string) error {
	err := s.State.EnsureAccountCurrency(ctx, account, currency)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensures[account] = append(s.ensures[account], err)
	return err
}

func (s *countedState) ApplyCredit(ctx context.Context, e store.CreditEntry) (bool, string, error) {
	applied, refused, err := s.State.ApplyCredit(ctx, e)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.applies[e.ID] = append(s.applies[e.ID], applyAnswer{applied, refused, err})
	return applied, refused, err
}

func (s *countedState) answers(id string) []applyAnswer {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.applies[id])
}

func (s *countedState) ensureErrs(account string) []error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.ensures[account])
}

// wantAppliedOnce requires each id to have been applied by exactly one
// ApplyCredit call, out of calls calls in all.
func (s *countedState) wantAppliedOnce(t *testing.T, what string, calls int, ids ...string) {
	t.Helper()
	for _, id := range ids {
		answers := s.answers(id)
		n := 0
		for _, a := range answers {
			if a.err != nil {
				t.Fatalf("%s: ApplyCredit(%s) failed: %v", what, id, a.err)
			}
			if a.applied {
				n++
			}
		}
		if n != 1 || len(answers) != calls {
			t.Fatalf("%s: %s applied %d times in %d calls, want once in %d", what, id, n, len(answers), calls)
		}
	}
}

// wantFacts requires st's HeartbeatFacts at now to show exactly these
// balances and credit ids.
func wantFacts(t *testing.T, st *store.Store, now time.Time, balances map[string]store.Balance, applied, refused map[string][]string) {
	t.Helper()
	f, err := st.HeartbeatFacts(context.Background(), now)
	if err != nil {
		t.Fatalf("HeartbeatFacts: %v", err)
	}
	if !reflect.DeepEqual(f.Balances, balances) {
		t.Fatalf("store balances %v, want %v", f.Balances, balances)
	}
	if !reflect.DeepEqual(f.CreditsApplied, applied) {
		t.Fatalf("store credits applied %v, want %v", f.CreditsApplied, applied)
	}
	if !reflect.DeepEqual(f.CreditsRefused, refused) {
		t.Fatalf("store credits refused %v, want %v", f.CreditsRefused, refused)
	}
}

func wantSeen(t *testing.T, st *store.Store, want uint64) {
	t.Helper()
	got, err := st.SeenRevision(context.Background())
	if err != nil || got != want {
		t.Fatalf("store SeenRevision = %d, %v; want %d", got, err, want)
	}
}

// TestReaderAgainstRealStore runs the Reader on plan 1's real store, a
// DirStore bucket and a fake cutter: credits applied once by id across a
// store reopen and a new Reader, the store's revision floor refusing a
// replayed lower revision to that new Reader, and a wrong-currency credit
// refused durably and reported.
func TestReaderAgainstRealStore(t *testing.T) {
	h := newHarness(t)
	path := t.TempDir() + "/inference.db"
	st := openStore(t, path)
	cs := newCountedState(st)
	h.r.state = cs
	ids := []string{fixID1, fixID2, fixID3}
	balances := map[string]store.Balance{
		"shopacct": {Currency: "eur", Available: fixShop},
		"blogacct": {Currency: "usd", Available: fixBlog},
	}
	applied := map[string][]string{"shopacct": {fixID1, fixID3}, "blogacct": {fixID2}}
	none := map[string][]string{}

	// Two accounts, three credits: revision 1 applies them; revision 2,
	// the same content re-signed, replays them.
	h.accept(at(0))
	wire1 := h.pub.wires[1]
	h.wantNoCode(CodeFoldFailed)
	wantFacts(t, st, h.clock.Now(), balances, applied, none)
	wantSeen(t, st, 1)
	h.accept(at(minutes(1)))
	if h.r.foldedRev != 2 {
		t.Fatalf("foldedRev %d, want 2", h.r.foldedRev)
	}
	cs.wantAppliedOnce(t, "revisions 1 and 2", 2, ids...)
	wantFacts(t, st, h.clock.Now(), balances, applied, none)

	// Close and reopen the store: a restarted gateway, with a new Reader.
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	st = openStore(t, path)
	if p, err := st.RestorePending(context.Background()); err != nil || p {
		t.Fatalf("reopened store pending %v, %v; want false", p, err)
	}
	wantSeen(t, st, 2)
	cs.State = st
	h.r = h.newReader()
	h.r.state = cs

	// The new Reader holds nothing, so only the store's floor refuses a
	// replayed revision 1.
	h.pub.replay(wire1)
	if err := h.tickAt(at(minutes(2))); !errors.Is(err, ErrRollback) {
		t.Fatalf("new Reader's tick on replayed revision 1: %v, want ErrRollback", err)
	}
	h.wantCode(CodeRollback)
	h.wantServing(ErrNoAuthority)
	wantSeen(t, st, 2)

	h.accept(at(minutes(3))) // revision 3: the new Reader folds it all again
	h.wantNoCode(CodeFoldFailed)
	cs.wantAppliedOnce(t, "after reopen", 3, ids...)
	wantFacts(t, st, h.clock.Now(), balances, applied, none)
	wantSeen(t, st, 3)

	// Revision 4: shopacct in usd with a usd credit, as in
	// TestWrongCurrencyRefusedOnce. The store has shopacct fixed to eur.
	b := credit(strings.Repeat("b", 32), "shopacct", "usd", 5_000_000, at(minutes(3)))
	blogCredit := fixture().Credits[1]
	h.obj = creditObject(h, map[string]AccountState{"shopacct": {Currency: "usd"}, "blogacct": {Currency: "usd"}},
		blogCredit, b)
	h.accept(at(minutes(4)))
	if errs := cs.ensureErrs("shopacct"); len(errs) == 0 || !errors.Is(errs[len(errs)-1], store.ErrCurrencyMismatch) {
		t.Fatalf("EnsureAccountCurrency(shopacct) answers %v, want the last a currency mismatch", errs)
	}
	h.wantNoCode(CodeFoldFailed)
	if h.r.foldedRev != 4 {
		t.Fatalf("foldedRev %d, want 4: a refusal is an outcome", h.r.foldedRev)
	}
	refused := map[string][]string{"shopacct": {b.ID}}
	wantFacts(t, st, h.clock.Now(), balances, applied, refused)

	// A refold (revision 5), then a reopen and a new Reader (revision 6):
	// the store answers its stored refusal each time.
	h.accept(at(minutes(5)))
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	st = openStore(t, path)
	cs.State = st
	h.r = h.newReader()
	h.r.state = cs
	h.accept(at(minutes(6)))
	h.wantNoCode(CodeFoldFailed)
	answers := cs.answers(b.ID)
	if len(answers) != 3 {
		t.Fatalf("ApplyCredit(b) %d times, want 3 (revisions 4 to 6)", len(answers))
	}
	for i, a := range answers {
		if a != (applyAnswer{false, store.RefusedCurrency, nil}) {
			t.Fatalf("ApplyCredit(b) answer %d = %+v, want the refusal", i, a)
		}
	}
	if cur, ok, err := st.Currency(context.Background(), "shopacct"); err != nil || !ok || cur != "eur" {
		t.Fatalf("shopacct currency %q, %v, %v; want eur", cur, ok, err)
	}
	wantFacts(t, st, h.clock.Now(), balances, applied, refused)

	hb := readHeartbeat(t, h)
	if !reflect.DeepEqual(hb.CreditsRefused, refused) {
		t.Fatalf("heartbeat credits_refused %v, want %v", hb.CreditsRefused, refused)
	}
	if !reflect.DeepEqual(hb.CreditsApplied, applied) {
		t.Fatalf("heartbeat credits_applied %v, want %v", hb.CreditsApplied, applied)
	}
	if got := hb.Balances["shopacct"]; got != (HeartbeatBalance{Currency: "eur", Available: fixShop}) {
		t.Fatalf("heartbeat shopacct balance %+v", got)
	}
	if hb.AuthorityRevision != 6 || hb.AuthorityError != "" {
		t.Fatalf("heartbeat revision %d, error %q; want 6 and none", hb.AuthorityRevision, hb.AuthorityError)
	}
}

// contractState is State plus the restore flag's two writers, which
// only plan 3's tooling calls; the contract script sets and clears the
// flag through them.
type contractState interface {
	State
	SetRestorePending(ctx context.Context) error
	ConfirmRestore(ctx context.Context) error
}

// fakeContract gives fakeState the flag's writers.
type fakeContract struct{ *fakeState }

func (f fakeContract) SetRestorePending(context.Context) error { f.setPending(); return nil }
func (f fakeContract) ConfirmRestore(context.Context) error    { f.confirm(); return nil }

// stepResult is one call's answer: the booleans, the reason, the number
// and the error's class (errClass).
type stepResult struct {
	applied bool
	refused string
	n       uint64
	flag    bool
	class   string
}

// errClass names err by the sentinel it wraps; "error" is any other.
func errClass(err error) string {
	switch {
	case err == nil:
		return "nil"
	case errors.Is(err, store.ErrRestorePending):
		return "restore_pending"
	case errors.Is(err, store.ErrCurrencyMismatch):
		return "currency_mismatch"
	case errors.Is(err, store.ErrRevisionRollback):
		return "revision_rollback"
	case errors.Is(err, store.ErrAmount):
		return "amount"
	}
	return "error"
}

// contractStep is one call of the script and plan 1's answer to it.
type contractStep struct {
	name string
	call func(context.Context, contractState) stepResult
	want stepResult
}

func ensureStep(account, currency, class string) contractStep {
	return contractStep{
		name: "EnsureAccountCurrency(" + account + "," + currency + ")",
		call: func(ctx context.Context, s contractState) stepResult {
			return stepResult{class: errClass(s.EnsureAccountCurrency(ctx, account, currency))}
		},
		want: stepResult{class: class},
	}
}

func applyStep(label string, e store.CreditEntry, applied bool, refused, class string) contractStep {
	return contractStep{
		name: "ApplyCredit(" + label + ")",
		call: func(ctx context.Context, s contractState) stepResult {
			a, r, err := s.ApplyCredit(ctx, e)
			return stepResult{applied: a, refused: r, class: errClass(err)}
		},
		want: stepResult{applied: applied, refused: refused, class: class},
	}
}

func recordStep(label string, rev uint64, class string) contractStep {
	return contractStep{
		name: "RecordRevision(" + label + ")",
		call: func(ctx context.Context, s contractState) stepResult {
			return stepResult{class: errClass(s.RecordRevision(ctx, rev))}
		},
		want: stepResult{class: class},
	}
}

func seenStep(want uint64) contractStep {
	return contractStep{
		name: "SeenRevision",
		call: func(ctx context.Context, s contractState) stepResult {
			n, err := s.SeenRevision(ctx)
			return stepResult{n: n, class: errClass(err)}
		},
		want: stepResult{n: want, class: "nil"},
	}
}

func pendingStep(want bool) contractStep {
	return contractStep{
		name: "RestorePending",
		call: func(ctx context.Context, s contractState) stepResult {
			p, err := s.RestorePending(ctx)
			return stepResult{flag: p, class: errClass(err)}
		},
		want: stepResult{flag: want, class: "nil"},
	}
}

func flagStep(name string, f func(contractState, context.Context) error) contractStep {
	return contractStep{
		name: name,
		call: func(ctx context.Context, s contractState) stepResult { return stepResult{class: errClass(f(s, ctx))} },
		want: stepResult{class: "nil"},
	}
}

// contractScript is TestStateContract's call script (Task 7 Step 2b,
// preflight F16): plan 1's answers in order, malformed input refused
// before the restore gate, and the gate before every other check.
func contractScript() []contractStep {
	const x, y = "shopacct", "blogacct"
	id := func(c byte) string { return strings.Repeat(string(c), 32) }
	entry := func(c byte, account, currency string, amount inference.Micro) store.CreditEntry {
		return store.CreditEntry{ID: id(c), Account: account, Currency: currency, Amount: amount, At: at(-time.Hour)}
	}
	eurC := entry('a', x, "eur", 3_000_000)
	usdC := entry('b', x, "usd", 5_000_000)
	yC := entry('c', y, "usd", 2_000_000)
	negC := entry('d', x, "eur", -1_000_000)
	overC := entry('e', x, "eur", store.MaxAmount+1)
	eC := entry('e', x, "eur", 1_000_000)
	badID := entry('A', x, "eur", 1)
	badTime := entry('f', x, "eur", 1)
	badTime.At = time.Time{}
	pendC := entry('9', x, "eur", 1_000_000)
	const outOfRange = math.MaxInt64 + 1
	return []contractStep{
		// Accounts: the first write fixes the currency (R14).
		ensureStep(x, "eur", "nil"),
		ensureStep(x, "usd", "currency_mismatch"),
		ensureStep(x, "eur", "nil"),
		ensureStep(x, "jpy", "error"),
		ensureStep("", "eur", "error"),
		// Credits: once by id; a wrong currency refused, then the stored
		// refusal; an absent account created in the credit's currency.
		applyStep("eur", eurC, true, "", "nil"),
		applyStep("eur again", eurC, false, "", "nil"),
		applyStep("usd on eur account", usdC, false, store.RefusedCurrency, "nil"),
		applyStep("usd on eur account again", usdC, false, store.RefusedCurrency, "nil"),
		applyStep("usd on absent account", yC, true, "", "nil"),
		ensureStep(y, "eur", "currency_mismatch"),
		ensureStep(y, "usd", "nil"),
		applyStep("negative", negC, true, "", "nil"),
		// Malformed entries are errors and record nothing.
		applyStep("over the maximum", overC, false, "", "amount"),
		applyStep("same id, in range", eC, true, "", "nil"),
		applyStep("upper-case id", badID, false, "", "error"),
		applyStep("zero time", badTime, false, "", "error"),
		// The revision floor.
		seenStep(0),
		recordStep("5", 5, "nil"),
		recordStep("5 again", 5, "nil"),
		recordStep("4", 4, "revision_rollback"),
		recordStep("out of range", outOfRange, "error"),
		seenStep(5),
		// The restore gate (R6, R7): malformed input first, then the gate.
		pendingStep(false),
		flagStep("SetRestorePending", contractState.SetRestorePending),
		flagStep("SetRestorePending again", contractState.SetRestorePending),
		pendingStep(true),
		applyStep("new, pending", pendC, false, "", "restore_pending"),
		applyStep("eur replay, pending", eurC, false, "", "restore_pending"),
		applyStep("refused replay, pending", usdC, false, "", "restore_pending"),
		applyStep("upper-case id, pending", badID, false, "", "error"),
		recordStep("6, pending", 6, "restore_pending"),
		recordStep("5, pending", 5, "restore_pending"),
		recordStep("4, pending", 4, "restore_pending"),
		recordStep("out of range, pending", outOfRange, "error"),
		ensureStep(x, "eur", "restore_pending"),
		ensureStep(x, "usd", "restore_pending"),
		ensureStep("newacct", "gbp", "restore_pending"),
		ensureStep(x, "jpy", "error"),
		seenStep(5),
		flagStep("ConfirmRestore", contractState.ConfirmRestore),
		pendingStep(false),
		recordStep("6", 6, "nil"),
		seenStep(6),
		applyStep("new, confirmed", pendC, true, "", "nil"),
		ensureStep("newacct", "gbp", "nil"),
	}
}

// TestStateContract pins fakeState, which the fold and tick tests run
// on, to plan 1's real store: one call script run against both, every
// answer compared (booleans and reasons equal, errors by errors.Is
// class), and then the heartbeat facts each holds.
func TestStateContract(t *testing.T) {
	ctx := context.Background()
	script := contractScript()
	run := func(s contractState) []stepResult {
		out := make([]stepResult, len(script))
		for i, step := range script {
			out[i] = step.call(ctx, s)
		}
		return out
	}
	fake := fakeContract{newFakeState()}
	st := openStore(t, t.TempDir()+"/inference.db")
	gotFake, gotReal := run(fake), run(st)
	for i, step := range script {
		if gotFake[i] != gotReal[i] {
			t.Errorf("step %d %s: fake %+v, store %+v", i, step.name, gotFake[i], gotReal[i])
		}
		if gotReal[i] != step.want {
			t.Errorf("step %d %s: store %+v, want %+v", i, step.name, gotReal[i], step.want)
		}
	}

	ff, ferr := fake.HeartbeatFacts(ctx, at(0))
	rf, rerr := st.HeartbeatFacts(ctx, at(0))
	if ferr != nil || rerr != nil {
		t.Fatalf("HeartbeatFacts: fake %v, store %v", ferr, rerr)
	}
	want := store.HeartbeatFacts{
		Balances: map[string]store.Balance{
			"shopacct": {Currency: "eur", Available: 3_000_000 - 1_000_000 + 1_000_000 + 1_000_000},
			"blogacct": {Currency: "usd", Available: 2_000_000},
			"newacct":  {Currency: "gbp"},
		},
		CreditsApplied: map[string][]string{
			"shopacct": {strings.Repeat("9", 32), strings.Repeat("a", 32), strings.Repeat("d", 32), strings.Repeat("e", 32)},
			"blogacct": {strings.Repeat("c", 32)},
		},
		CreditsRefused: map[string][]string{"shopacct": {strings.Repeat("b", 32)}},
		OpenGrants:     map[string]int{},
	}
	if !reflect.DeepEqual(ff, rf) {
		t.Errorf("heartbeat facts: fake %+v, store %+v", ff, rf)
	}
	if !reflect.DeepEqual(rf, want) {
		t.Errorf("store heartbeat facts %+v, want %+v", rf, want)
	}
}

// TestConcurrentLookupsDuringTicks (Step 3, for -race): 8 goroutines
// call every inference.Authority lookup and Serving while ticks swap
// between two views and the lease lapses and is renewed, with the
// watchdog armed. Each answer must come from one view: every Offer is
// one view's complete offer (R22: a request is never priced from two
// views), and what both views carry is always found.
func TestConcurrentLookupsDuringTicks(t *testing.T) {
	h := newHarness(t)
	full := readerObject(t)
	slim := slimObject(t)
	views := []Object{full, slim}
	offers := lookupOffers{
		fast:  []inference.Offer{viewOffer(full, "fast", "usd"), viewOffer(slim, "fast", "usd")},
		think: viewOffer(full, "think", "eur"),
	}
	// The views differ in every part of fast's offer, so an Offer mixed
	// from two views matches neither.
	mixed := offers.fast[0]
	mixed.Sell, mixed.Vendor, mixed.VendorVersion = offers.fast[1].Sell, offers.fast[1].Vendor, offers.fast[1].VendorVersion
	if offers.oneView(mixed) {
		t.Fatal("an Offer with full's alias and slim's prices passes as one view")
	}

	h.obj = full
	h.accept(at(0))
	h.r.startWatch(h.cut)
	defer h.r.stopWatch()

	// Workers only report (t.Errorf); every Fatal is the test
	// goroutine's. The deferred stop runs on every exit, a Fatal's
	// runtime.Goexit included, so no worker outlives the test.
	stop := make(chan struct{})
	var started, done sync.WaitGroup
	stopWorkers := sync.OnceFunc(func() {
		close(stop)
		done.Wait()
	})
	defer stopWorkers()
	for range 8 {
		started.Add(1)
		done.Add(1)
		go func() {
			defer done.Done()
			first := true
			for {
				if msg := lookupOnce(h.r, offers); msg != "" {
					t.Errorf("lookup: %s", msg)
					if first {
						started.Done()
					}
					return
				}
				if first {
					started.Done()
					first = false
				}
				select {
				case <-stop:
					return
				default:
				}
			}
		}()
	}
	started.Wait()

	now := at(0)
	lapses := 0
	for i := 1; i <= 48; i++ {
		now = now.Add(time.Minute)
		if i%8 == 0 { // reads fail past the lease: the watchdog cuts at the lapse
			h.bucket.failNextN("get", 1)
			now = now.Add(LeaseMaxAge)
			if err := h.tickAt(now); err == nil {
				t.Fatalf("round %d: a failed read installed a state", i)
			}
			h.wantServing(ErrLeaseLapsed)
			lapses++
			continue
		}
		h.obj = views[i%2]
		h.accept(now)
		h.wantServing(nil)
	}
	stopWorkers()
	if got := h.r.watchCuts; got != lapses {
		t.Fatalf("watchdog cut %d times, want %d", got, lapses)
	}
}

// slimObject is the second view: no "think", shop with only its first
// key, and fast with its own limits, price version and prices.
func slimObject(t *testing.T) Object {
	t.Helper()
	o := readerObject(t)
	delete(o.Aliases, "think")
	delete(o.Prices.ByAlias, "think")
	o.Apps[0].Credentials = o.Apps[0].Credentials[:1]
	const version = "2026-12-01.2"
	fast := o.Aliases["fast"]
	fast.MaxTokensDefault, fast.MaxTokensCap = 2_048, 8_192
	o.Aliases["fast"] = fast
	o.Prices.Version = version
	o.Prices.ByAlias["fast"] = AliasPrices{
		VendorUSD: inference.VendorPrice{Input: 250_000, CachedInput: 125_000, Output: 900_000},
		Sell: map[string]inference.Price{
			"eur": {Version: version, Input: 500_000, CachedInput: 250_000, Output: 1_800_000},
			"usd": {Version: version, Input: 520_000, CachedInput: 260_000, Output: 1_900_000},
		},
	}
	mustValid(t, o)
	return o
}

// viewOffer is o's complete offer of alias in currency, built from the
// object, not through the view under test.
func viewOffer(o Object, alias, currency string) inference.Offer {
	ap := o.Prices.ByAlias[alias]
	sell := ap.Sell[currency]
	sell.Version = o.Prices.Version
	return inference.Offer{Alias: o.Aliases[alias], Sell: sell, Sold: true,
		Vendor: ap.VendorUSD, VendorVersion: o.Prices.Version, Priced: true}
}

// lookupOffers are the offers lookupOnce accepts: fast in usd from
// either view, think in eur from the one view that has it.
type lookupOffers struct {
	fast  []inference.Offer
	think inference.Offer
}

// oneView reports whether o is one view's complete fast offer.
func (w lookupOffers) oneView(o inference.Offer) bool {
	return slices.ContainsFunc(w.fast, func(v inference.Offer) bool { return reflect.DeepEqual(o, v) })
}

// lookupOnce calls every lookup once and returns what was inconsistent,
// or "".
func lookupOnce(r *Reader, want lookupOffers) string {
	if _, ok := r.AppCredential("shopacct", "shop", genA); !ok {
		return "shop's first key not found"
	}
	r.AppCredential("shopacct", "shop", genB) // in one view only
	if !r.ParentLive(shopParent) {
		return "shop not live"
	}
	if a, ok := r.Alias("fast"); !ok || a.Name != "fast" {
		return "alias fast not found"
	}
	if names := r.AliasNames(); !slices.Contains(names, "fast") {
		return "alias names lack fast"
	}
	if _, ok := r.SellPrice("fast", "eur"); !ok {
		return "fast has no eur price"
	}
	if _, v, ok := r.VendorPrice("fast"); !ok || v == "" {
		return "fast has no vendor price"
	}
	if o, ok := r.Offer("fast", "usd"); !ok || !want.oneView(o) {
		return fmt.Sprintf("fast's offer is not one view's: %+v", o)
	}
	if o, ok := r.Offer("think", "eur"); ok && !reflect.DeepEqual(o, want.think) {
		return fmt.Sprintf("think's offer is not one view's: %+v", o)
	}
	if err := r.Serving(); err != nil && !errors.Is(err, ErrLeaseLapsed) {
		return "serving: " + err.Error()
	}
	return ""
}
