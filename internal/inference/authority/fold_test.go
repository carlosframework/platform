package authority

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/inference"
	"github.com/carlosframework/platform/internal/inference/store"
	"github.com/carlosframework/platform/internal/release"
)

// applyAnswer is one ApplyCredit answer.
type applyAnswer struct {
	applied bool
	refused string
	err     error
}

// recordingState is the harness's fakeState with every fold answer kept:
// each EnsureAccountCurrency error by account, and each ApplyCredit
// answer by id. timesApplied is the ground truth for "applied once".
type recordingState struct {
	*fakeState
	mu      sync.Mutex
	ensures map[string][]error
	applies map[string][]applyAnswer
}

func (s *recordingState) EnsureAccountCurrency(ctx context.Context, account, currency string) error {
	err := s.fakeState.EnsureAccountCurrency(ctx, account, currency)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensures[account] = append(s.ensures[account], err)
	return err
}

func (s *recordingState) ApplyCredit(ctx context.Context, e store.CreditEntry) (bool, string, error) {
	applied, refused, err := s.fakeState.ApplyCredit(ctx, e)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.applies[e.ID] = append(s.applies[e.ID], applyAnswer{applied, refused, err})
	return applied, refused, err
}

// timesApplied counts the ApplyCredit calls that applied id.
func (s *recordingState) timesApplied(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, a := range s.applies[id] {
		if a.applied {
			n++
		}
	}
	return n
}

func (s *recordingState) answers(id string) []applyAnswer {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.applies[id])
}

func (s *recordingState) ensureErrs(account string) []error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.ensures[account])
}

// recordFold puts a recordingState under h's Reader.
func recordFold(h *harness) *recordingState {
	rs := &recordingState{fakeState: h.state, ensures: map[string][]error{}, applies: map[string][]applyAnswer{}}
	h.r.state = rs
	return rs
}

// restart replaces h's Reader with a new one on the same state: a
// restarted gateway, whose foldedRev is 0.
func restart(h *harness, rs *recordingState) {
	h.r = h.newReader()
	h.r.state = rs
}

// The fixture's three credits across two accounts (object_test.go).
var (
	fixID1, fixID2, fixID3 = strings.Repeat("1", 32), strings.Repeat("2", 32), strings.Repeat("3", 32)
	fixShop, fixBlog       = inference.Micro(10_000_000 - 2_000_000), inference.Micro(5_000_000)
)

// creditObject is h.obj with accounts and credits replaced.
func creditObject(h *harness, accounts map[string]AccountState, credits ...Credit) Object {
	o := h.obj
	o.Accounts = accounts
	o.Credits = credits
	mustValid(h.t, o)
	return o
}

func credit(id, account, currency string, amount inference.Micro, at time.Time) Credit {
	return Credit{ID: id, Account: account, Currency: currency, Amount: amount, At: at}
}

// logCount is how many log lines contain every one of subs.
func (h *harness) logCount(subs ...string) int {
	h.logMu.Lock()
	defer h.logMu.Unlock()
	n := 0
	for _, l := range h.logs {
		all := true
		for _, s := range subs {
			all = all && strings.Contains(l, s)
		}
		if all {
			n++
		}
	}
	return n
}

func (h *harness) wantBalance(account string, want inference.Micro) {
	h.t.Helper()
	if got := h.state.balance(account); got != want {
		h.t.Fatalf("balance of %s = %d, want %d", account, got, want)
	}
}

func (h *harness) wantNoCode(code string) {
	h.t.Helper()
	if got := h.codes(); slices.Contains(got, code) {
		h.t.Fatalf("tick codes %v, want no %s", got, code)
	}
}

// foldCalls is the number of fold calls the fake has seen.
func (h *harness) foldCalls() int {
	return h.state.count("EnsureAccountCurrency") + h.state.count("ApplyCredit")
}

// TestCreditsAppliedOnceByID (Review Focus 4): the same object folded 5
// times, then by a restarted Reader, applies each id once; after an
// inference.db restore (reset applied set and balances, and a restart,
// R13) each id is applied once more.
func TestCreditsAppliedOnceByID(t *testing.T) {
	h := newHarness(t)
	rs := recordFold(h)
	h.pub.publish(h.obj, at(0))
	ids := []string{fixID1, fixID2, fixID3}
	wantOnce := func(what string, times int) {
		t.Helper()
		for _, id := range ids {
			if n := rs.timesApplied(id); n != times {
				t.Fatalf("%s: %s applied %d times, want %d", what, id, n, times)
			}
		}
		h.wantBalance("shopacct", fixShop)
		h.wantBalance("blogacct", fixBlog)
	}
	for i := range 5 {
		h.r.foldedRev = 0 // fold the same object again
		if err := h.tickAt(at(minutes(i))); err != nil {
			t.Fatalf("tick %d: %v", i, err)
		}
		if h.r.foldedRev != 1 {
			t.Fatalf("tick %d: foldedRev %d, want 1", i, h.r.foldedRev)
		}
	}
	if n := h.state.count("ApplyCredit"); n != 15 {
		t.Fatalf("ApplyCredit calls %d, want 15 (5 folds of 3)", n)
	}
	wantOnce("5 folds", 1)

	restart(h, rs)
	if err := h.tickAt(at(minutes(5))); err != nil {
		t.Fatal(err)
	}
	if n := h.state.count("ApplyCredit"); n != 18 {
		t.Fatalf("ApplyCredit calls %d, want 18: a restarted Reader refolds", n)
	}
	wantOnce("restarted Reader", 1)

	h.state.resetApplied() // inference.db restored from before the credits
	restart(h, rs)
	if err := h.tickAt(at(minutes(6))); err != nil {
		t.Fatal(err)
	}
	wantOnce("after an inference.db restore", 2)
}

// TestConsoleRestoreThenNewCredit (§17): a restored console publishes
// N+1 with a, without b, and with a new c. Only c is applied, at the tick
// that accepts N+1; b stays applied; a second fold changes nothing.
func TestConsoleRestoreThenNewCredit(t *testing.T) {
	h := newHarness(t)
	rs := recordFold(h)
	a := credit(strings.Repeat("a", 32), "shopacct", "eur", 1_000_000, at(-2*time.Hour))
	b := credit(strings.Repeat("b", 32), "shopacct", "eur", 2_000_000, at(-time.Hour))
	c := credit(strings.Repeat("c", 32), "shopacct", "eur", 4_000_000, at(-time.Minute))
	accts := map[string]AccountState{"shopacct": {Currency: "eur"}}
	h.obj = creditObject(h, accts, a, b)
	h.accept(at(0))
	h.wantBalance("shopacct", 3_000_000)

	h.obj = creditObject(h, accts, a, c)
	h.pub.publish(h.obj, at(minutes(1)))
	if err := h.tickAt(at(minutes(1))); err != nil || h.held() != 2 {
		t.Fatalf("tick: %v, held %d", err, h.held())
	}
	for _, x := range []struct {
		id   string
		want int
	}{{a.ID, 1}, {b.ID, 1}, {c.ID, 1}} {
		if n := rs.timesApplied(x.id); n != x.want {
			t.Fatalf("%s applied %d times, want %d", x.id, n, x.want)
		}
	}
	h.wantBalance("shopacct", 7_000_000)
	if h.r.foldedRev != 2 {
		t.Fatalf("foldedRev %d, want 2", h.r.foldedRev)
	}

	h.r.foldedRev = 0
	if err := h.tickAt(at(minutes(2))); err != nil {
		t.Fatal(err)
	}
	if rs.timesApplied(a.ID)+rs.timesApplied(b.ID)+rs.timesApplied(c.ID) != 3 {
		t.Fatal("folding N+1 again applied something")
	}
	h.wantBalance("shopacct", 7_000_000)
}

// TestWrongCurrencyRefusedOnce (R14), through published objects only.
func TestWrongCurrencyRefusedOnce(t *testing.T) {
	h := newHarness(t)
	rs := recordFold(h)
	a := credit(strings.Repeat("a", 32), "shopacct", "eur", 3_000_000, at(-time.Hour))
	b := credit(strings.Repeat("b", 32), "shopacct", "usd", 5_000_000, at(-time.Minute))
	h.obj = creditObject(h, map[string]AccountState{"shopacct": {Currency: "eur"}}, a)
	h.accept(at(0))
	h.wantBalance("shopacct", a.Amount)

	// Revision 2: the account in usd, with a usd credit. Consistent by
	// shape; the store has the account fixed to eur.
	h.obj = creditObject(h, map[string]AccountState{"shopacct": {Currency: "usd"}}, b)
	h.pub.publish(h.obj, at(minutes(1)))
	if err := h.tickAt(at(minutes(1))); err != nil {
		t.Fatal(err)
	}
	if errs := rs.ensureErrs("shopacct"); len(errs) != 2 || !errors.Is(errs[1], store.ErrCurrencyMismatch) {
		t.Fatalf("EnsureAccountCurrency answers %v, want the second a mismatch", errs)
	}
	log := h.state.callLog()
	ensure, apply := slices.Index(log, "EnsureAccountCurrency(shopacct,usd)"), slices.Index(log, "ApplyCredit("+b.ID+")")
	if ensure < 0 || apply < ensure {
		t.Fatalf("call log %v: want EnsureAccountCurrency(shopacct,usd) then ApplyCredit(b)", log)
	}
	h.state.mu.Lock()
	ref, ok := h.state.refused[b.ID]
	cur := h.state.currencies["shopacct"]
	h.state.mu.Unlock()
	if !ok || ref.reason != store.RefusedCurrency {
		t.Fatalf("b refused %v (%q), want %q", ok, ref.reason, store.RefusedCurrency)
	}
	if cur != "eur" {
		t.Fatalf("account currency %s, want eur", cur)
	}
	h.wantBalance("shopacct", a.Amount)
	if h.r.foldedRev != 2 {
		t.Fatalf("foldedRev %d, want 2: a refusal is an outcome", h.r.foldedRev)
	}
	h.wantNoCode(CodeFoldFailed)

	// Revisions 3 to 5 re-sign the same content.
	for m := 2; m <= 4; m++ {
		h.pub.publish(h.obj, at(minutes(m)))
		if err := h.tickAt(at(minutes(m))); err != nil {
			t.Fatal(err)
		}
		h.wantNoCode(CodeFoldFailed)
	}
	answers := rs.answers(b.ID)
	if len(answers) != 4 {
		t.Fatalf("ApplyCredit(b) %d times, want 4 (revisions 2 to 5)", len(answers))
	}
	for i, ans := range answers {
		if ans != (applyAnswer{false, store.RefusedCurrency, nil}) {
			t.Fatalf("ApplyCredit(b) answer %d = %+v, want the stored refusal", i, ans)
		}
	}
	if h.r.foldedRev != 5 {
		t.Fatalf("foldedRev %d, want 5", h.r.foldedRev)
	}
	if n := h.logCount(b.ID, "refused"); n != 1 {
		t.Fatalf("refusal of b logged %d times, want once", n)
	}
	if n := h.logCount("shopacct", "fixed to another currency"); n != 1 {
		t.Fatalf("mismatch of shopacct logged %d times, want once", n)
	}
	h.wantBalance("shopacct", a.Amount)
}

// TestEnsureCurrencyErrorSkipsAccountOnly: an operational
// EnsureAccountCurrency error fails that account's credits for the pass
// and no other's; foldedRev holds; the next tick applies them.
func TestEnsureCurrencyErrorSkipsAccountOnly(t *testing.T) {
	h := newHarness(t)
	rs := recordFold(h)
	// Accounts fold in sorted order, so the first call is blogacct's.
	h.state.fail("EnsureAccountCurrency", errors.New("database is locked under blogacct"))
	h.pub.publish(h.obj, at(0))
	if err := h.tickAt(at(0)); err != nil {
		t.Fatal(err)
	}
	if len(rs.answers(fixID2)) != 0 {
		t.Fatal("ApplyCredit called for the failed account's credit")
	}
	if rs.timesApplied(fixID1) != 1 || rs.timesApplied(fixID3) != 1 {
		t.Fatal("the other account's credits were not applied")
	}
	h.wantBalance("shopacct", fixShop)
	h.wantBalance("blogacct", 0)
	h.wantCode(CodeFoldFailed)
	if h.r.foldedRev != 0 {
		t.Fatalf("foldedRev %d after a failed pass, want 0", h.r.foldedRev)
	}
	for _, c := range h.r.codes {
		if c.Code == CodeFoldFailed && strings.Contains(c.Err.Error(), "blogacct") {
			t.Fatalf("fold_failed detail %q names the account (preflight F17)", c.Err)
		}
	}
	if !h.logged("blogacct") {
		t.Fatal("the failed account is not in the box log")
	}

	if err := h.tickAt(at(minutes(1))); err != nil {
		t.Fatal(err)
	}
	if rs.timesApplied(fixID2) != 1 || rs.timesApplied(fixID1) != 1 {
		t.Fatal("the retry did not apply blogacct's credit exactly once")
	}
	h.wantBalance("blogacct", fixBlog)
	h.wantNoCode(CodeFoldFailed)
	if h.r.foldedRev != 1 {
		t.Fatalf("foldedRev %d, want 1", h.r.foldedRev)
	}
}

// TestApplyCreditErrorContinues (preflight F15a): an operational
// ApplyCredit error fails that credit only; the pass goes on, and
// foldedRev holds until a clean pass.
func TestApplyCreditErrorContinues(t *testing.T) {
	h := newHarness(t)
	rs := recordFold(h)
	h.state.fail("ApplyCredit", errors.New("disk I/O error")) // the first credit by At: fixID1
	h.pub.publish(h.obj, at(0))
	if err := h.tickAt(at(0)); err != nil {
		t.Fatal(err)
	}
	if rs.timesApplied(fixID1) != 0 || rs.timesApplied(fixID2) != 1 || rs.timesApplied(fixID3) != 1 {
		t.Fatal("want fixID1 failed and the rest applied")
	}
	h.wantCode(CodeFoldFailed)
	if h.r.foldedRev != 0 {
		t.Fatalf("foldedRev %d, want 0", h.r.foldedRev)
	}
	if err := h.tickAt(at(minutes(1))); err != nil {
		t.Fatal(err)
	}
	if rs.timesApplied(fixID1) != 1 || h.r.foldedRev != 1 {
		t.Fatalf("retry: fixID1 applied %d times, foldedRev %d", rs.timesApplied(fixID1), h.r.foldedRev)
	}
	h.wantBalance("shopacct", fixShop)
}

// TestFoldCallsCarryDeadlines: every fold call has the per-call bound.
func TestFoldCallsCarryDeadlines(t *testing.T) {
	h := newHarness(t)
	h.accept(at(0))
	for _, m := range []string{"EnsureAccountCurrency", "ApplyCredit"} {
		ds := h.state.deadlinesOf(m)
		if len(ds) == 0 {
			t.Fatalf("%s: no calls", m)
		}
		for _, d := range ds {
			if d <= 0 || d > stateTimeout {
				t.Fatalf("%s: deadline %v away, want within (0, %v]", m, d, stateTimeout)
			}
		}
	}
}

// TestFoldPassIsBounded: a store slow enough to spend foldBudget stops
// the pass as fold_failed, with no further call, so a slow store cannot
// hold the tick, and the next read, for minutes. The next pass resumes.
func TestFoldPassIsBounded(t *testing.T) {
	h := newHarness(t)
	rs := recordFold(h)
	h.pub.publish(h.obj, at(0))
	slow := true
	h.state.setHook(func(m string) {
		if slow && (m == "EnsureAccountCurrency" || m == "ApplyCredit") {
			h.clock.Add(8 * time.Second) // each call takes 8 s
		}
	})
	if err := h.tickAt(at(0)); err != nil {
		t.Fatal(err)
	}
	// Two currency calls (16 s), then one credit (24 s): no call starts
	// past 20 s.
	if h.state.count("EnsureAccountCurrency") != 2 || h.state.count("ApplyCredit") != 1 {
		t.Fatalf("calls: %d ensure, %d apply; want 2 and 1", h.state.count("EnsureAccountCurrency"), h.state.count("ApplyCredit"))
	}
	h.wantCode(CodeFoldFailed)
	if h.r.foldedRev != 0 || rs.timesApplied(fixID1) != 1 {
		t.Fatalf("foldedRev %d, fixID1 applied %d", h.r.foldedRev, rs.timesApplied(fixID1))
	}
	slow = false
	if err := h.tickAt(at(minutes(1))); err != nil {
		t.Fatal(err)
	}
	if h.r.foldedRev != 1 || rs.timesApplied(fixID1) != 1 || rs.timesApplied(fixID3) != 1 {
		t.Fatalf("resume: foldedRev %d", h.r.foldedRev)
	}
	h.wantBalance("shopacct", fixShop)
}

// TestFoldNeverStarvesNewestCredits (fix round 1, Astra I1, Fable I1): a
// store so slow that every pass hits foldBudget still reaches every
// credit, the newest last in the order, within ceil(N/K)+1 ticks, where
// K is the calls that fit in a pass. That holds for one object and for
// one re-signed (a new revision) every tick.
func TestFoldNeverStarvesNewestCredits(t *testing.T) {
	const n, perCall = 10, 8 * time.Second
	k := int(foldBudget/perCall) + 1 // calls start at 0, 8 and 16 s: 3
	ticks := (n+k-1)/k + 1
	for _, resign := range []bool{false, true} {
		t.Run(fmt.Sprintf("resign=%v", resign), func(t *testing.T) {
			h := newHarness(t)
			rs := recordFold(h)
			var credits []Credit
			var sum inference.Micro
			for i := range n {
				id := fmt.Sprintf("%032x", 0xc0+i)
				credits = append(credits, credit(id, "shopacct", "eur", inference.Micro(1_000_000*(i+1)), at(time.Duration(i-n)*time.Hour)))
				sum += inference.Micro(1_000_000 * (i + 1))
			}
			h.obj = creditObject(h, map[string]AccountState{"shopacct": {Currency: "eur"}}, credits...)
			h.state.setHook(func(m string) {
				if m == "EnsureAccountCurrency" || m == "ApplyCredit" {
					h.clock.Add(perCall)
				}
			})
			h.pub.publish(h.obj, at(0))
			for i := range ticks {
				if resign && i > 0 {
					h.pub.publish(h.obj, at(minutes(i)))
				}
				if err := h.tickAt(at(minutes(i))); err != nil {
					t.Fatalf("tick %d: %v", i, err)
				}
				h.wantCode(CodeFoldFailed) // every pass runs out of time
			}
			for _, c := range credits {
				if got := rs.timesApplied(c.ID); got != 1 {
					t.Fatalf("credit %s applied %d times after %d ticks of %d calls, want 1", c.ID, got, ticks, k)
				}
			}
			h.wantBalance("shopacct", sum)
		})
	}
}

// TestResumedCreditKeepsAccountPrerequisite (fix round 2): a pass that
// resumes at a credit calls its account's EnsureAccountCurrency first,
// and an operational failure there skips that account's credits for the
// pass, as a pass with no cursor does.
func TestResumedCreditKeepsAccountPrerequisite(t *testing.T) {
	h := newHarness(t)
	rs := recordFold(h)
	h.pub.publish(h.obj, at(0))
	// Tick 1: each call costs 8 s. Ensure(blogacct), Ensure(shopacct),
	// ApplyCredit(fixID1), then the budget stops the pass at fixID2,
	// blogacct's credit.
	slow := true
	h.state.setHook(func(m string) {
		if slow && (m == "EnsureAccountCurrency" || m == "ApplyCredit") {
			h.clock.Add(8 * time.Second)
		}
	})
	if err := h.tickAt(at(0)); err != nil {
		t.Fatal(err)
	}
	if h.r.foldCursor == nil || h.r.foldCursor.id != fixID2 {
		t.Fatalf("cursor %+v, want fixID2", h.r.foldCursor)
	}
	// Tick 2: blogacct's currency call fails operationally.
	slow = false
	before := len(h.state.callLog())
	h.state.fail("EnsureAccountCurrency", errors.New("database is locked"))
	if err := h.tickAt(at(minutes(1))); err != nil {
		t.Fatal(err)
	}
	log := slices.DeleteFunc(h.state.callLog()[before:], func(l string) bool {
		return !strings.HasPrefix(l, "EnsureAccountCurrency(") && !strings.HasPrefix(l, "ApplyCredit(")
	})
	if len(log) == 0 || log[0] != "EnsureAccountCurrency(blogacct,usd)" {
		t.Fatalf("tick 2 calls %v: want blogacct's currency call before its credit", log)
	}
	if slices.Contains(log, "ApplyCredit("+fixID2+")") || rs.timesApplied(fixID2) != 0 {
		t.Fatalf("tick 2 calls %v: blogacct's credit went to ApplyCredit after its currency call failed", log)
	}
	if rs.timesApplied(fixID3) != 1 {
		t.Fatal("shopacct's credit was not applied")
	}
	if n := h.state.count("EnsureAccountCurrency"); n != 4 {
		t.Fatalf("EnsureAccountCurrency calls %d, want 4: one per account per pass", n)
	}
	h.wantCode(CodeFoldFailed)
	h.wantBalance("blogacct", 0)
	if h.r.foldedRev != 0 {
		t.Fatalf("foldedRev %d, want 0", h.r.foldedRev)
	}
	// Tick 3: clean.
	if err := h.tickAt(at(minutes(2))); err != nil {
		t.Fatal(err)
	}
	if rs.timesApplied(fixID2) != 1 || h.r.foldedRev != 1 {
		t.Fatalf("tick 3: fixID2 applied %d, foldedRev %d", rs.timesApplied(fixID2), h.r.foldedRev)
	}
	h.wantBalance("blogacct", fixBlog)
	h.wantBalance("shopacct", fixShop)
}

// TestNotYetKeepsFoldFailed (fix round 1, Astra I2): an operational
// failure met before a not-yet stop is still reported as fold_failed.
func TestNotYetKeepsFoldFailed(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(h *harness, cancel func())
		codes []string
	}{
		{"restore pending", func(h *harness, _ func()) {
			h.state.fail("ApplyCredit", fmt.Errorf("fake: %w", store.ErrRestorePending))
		}, []string{CodeRestorePending, CodeFoldFailed}},
		{"expiry", func(h *harness, _ func()) {
			h.state.setHook(func(m string) {
				if m == "EnsureAccountCurrency" && h.state.count(m) == 1 {
					h.clock.Set(at(Lifetime)) // inside shopacct's call
				}
			})
		}, []string{CodeFoldFailed}},
		{"shutdown", func(h *harness, cancel func()) {
			h.state.setHook(func(m string) {
				if m == "EnsureAccountCurrency" && h.state.count(m) == 1 {
					cancel()
				}
			})
		}, []string{CodeFoldFailed}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.pub.publish(h.obj, at(0))
			// blogacct, the first account, fails operationally.
			h.state.fail("EnsureAccountCurrency", errors.New("database is locked"))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			tc.setup(h, cancel)
			h.clock.Set(at(0))
			_ = h.r.tick(ctx, h.cut)
			for _, c := range tc.codes {
				h.wantCode(c)
			}
			var ff *foldFailure
			for _, c := range h.r.codes {
				if c.Code == CodeFoldFailed && !errors.As(c.Err, &ff) {
					t.Fatalf("fold_failed cause %v", c.Err)
				}
			}
			if ff == nil || ff.accounts != 1 || ff.credits != 0 || ff.outOfTime {
				t.Fatalf("fold_failed %+v, want 1 account", ff)
			}
			if h.r.foldedRev != 0 {
				t.Fatalf("foldedRev %d, want 0", h.r.foldedRev)
			}
			if h.r.foldCursor == nil {
				t.Fatal("a not-yet stop left no cursor")
			}
		})
	}
}

// TestUnsignedNeverFolded (Review Focus 4, §17): nothing is folded that
// the console did not sign, and the Reader reads no key but Key and its
// heartbeat key.
func TestUnsignedNeverFolded(t *testing.T) {
	h := newHarness(t)
	rs := recordFold(h)
	h.accept(at(0)) // a held, signed object, refolded every tick below
	accts := map[string]AccountState{"shopacct": {Currency: "eur"}}
	otherKey, unsigned := strings.Repeat("e", 32), strings.Repeat("f", 32)
	elsewhere1, elsewhere2 := strings.Repeat("6", 32), strings.Repeat("7", 32)

	// Signed by another key.
	_, priv2 := testKey(2)
	foreign := newTestPublisher(t, priv2, newDirWriter(release.NewDirStore(t.TempDir())))
	foreign.rev = 10
	wireOther := foreign.sign(creditObject(h, accts, credit(otherKey, "shopacct", "eur", 9_000_000, at(-time.Minute))), at(0), Lifetime)

	// Well-formed, unsigned.
	o := creditObject(h, accts, credit(unsigned, "shopacct", "eur", 9_000_000, at(-time.Minute)))
	o.Revision, o.SignedAt, o.ExpiresAt = 11, at(0), at(Lifetime)
	payload, err := encodePayload(o)
	if err != nil {
		t.Fatal(err)
	}
	wireUnsigned, err := json.Marshal(signedWrapper{Payload: base64.StdEncoding.EncodeToString(payload)})
	if err != nil {
		t.Fatal(err)
	}

	// Credit-shaped JSON elsewhere in the bucket.
	w := newDirWriter(h.bucket.ds)
	for key, id := range map[string]string{
		"ledgers/shopacct/inference.json": elsewhere1,
		"control/inference/credits.json":  elsewhere2,
	} {
		body := fmt.Sprintf(`{"credits":[{"id":%q,"account":"shopacct","currency":"eur","amount":"9000000","at":"2026-12-01T09:00:00Z"}]}`, id)
		w.write(t, key, []byte(body))
	}

	for i := 1; i <= 10; i++ {
		wire := wireOther
		if i > 5 {
			wire = wireUnsigned
		}
		h.pub.replay(wire)
		h.r.foldedRev = 0 // the held object folds on every tick
		_ = h.tickAt(at(minutes(i)))
		h.wantCode(CodeUnverifiable)
	}
	for _, id := range []string{otherKey, unsigned, elsewhere1, elsewhere2} {
		if n := len(rs.answers(id)); n != 0 {
			t.Fatalf("ApplyCredit called %d times for %s, which no accepted object signed", n, id)
		}
	}
	if rs.timesApplied(fixID1) != 1 || len(rs.answers(fixID1)) != 11 {
		t.Fatalf("the held object's credit: applied %d, calls %d; want 1 and 11", rs.timesApplied(fixID1), len(rs.answers(fixID1)))
	}
	h.wantBalance("shopacct", fixShop)
	// Bucket has no List; every read and write was of Key or the
	// heartbeat key.
	h.bucket.mu.Lock()
	defer h.bucket.mu.Unlock()
	for k := range h.bucket.counts {
		if k.key != Key && k.key != HeartbeatPrefix+testBox+".json" {
			t.Fatalf("the Reader touched %s %s", k.op, k.key)
		}
	}
}

// TestFoldRestorePendingIsNotYet (R6): ErrRestorePending from a fold
// call stops the pass; foldedRev holds; the next tick, with it cleared,
// applies the credit.
func TestFoldRestorePendingIsNotYet(t *testing.T) {
	for _, method := range []string{"ApplyCredit", "EnsureAccountCurrency"} {
		t.Run(method, func(t *testing.T) {
			h := newHarness(t)
			rs := recordFold(h)
			h.state.fail(method, fmt.Errorf("fake: %w", store.ErrRestorePending))
			h.pub.publish(h.obj, at(0))
			if err := h.tickAt(at(0)); err != nil {
				t.Fatal(err)
			}
			if h.r.foldedRev != 0 {
				t.Fatalf("foldedRev %d, want 0", h.r.foldedRev)
			}
			for _, id := range []string{fixID1, fixID2, fixID3} {
				if rs.timesApplied(id) != 0 {
					t.Fatalf("%s applied after the pass stopped", id)
				}
			}
			if method == "ApplyCredit" && h.state.count("ApplyCredit") != 1 {
				t.Fatalf("ApplyCredit calls %d, want 1: the pass stops", h.state.count("ApplyCredit"))
			}
			if method == "EnsureAccountCurrency" && (h.state.count("EnsureAccountCurrency") != 1 || h.state.count("ApplyCredit") != 0) {
				t.Fatal("the pass went on after a pending EnsureAccountCurrency")
			}
			h.wantCode(CodeRestorePending)
			h.wantNoCode(CodeFoldFailed)

			if err := h.tickAt(at(minutes(1))); err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{fixID1, fixID2, fixID3} {
				if rs.timesApplied(id) != 1 {
					t.Fatalf("%s applied %d times after the retry, want 1", id, rs.timesApplied(id))
				}
			}
			if h.r.foldedRev != 1 {
				t.Fatalf("foldedRev %d, want 1", h.r.foldedRev)
			}
		})
	}
}

// TestNoFoldOnExpiredView: a held view folds a nanosecond before its
// ExpiresAt and not at it, quietly.
func TestNoFoldOnExpiredView(t *testing.T) {
	const life = 5 * time.Minute
	setup := func(t *testing.T) *harness {
		h := newHarness(t)
		h.pub.publishFor(h.obj, at(0), life)
		h.state.fail("EnsureAccountCurrency", errors.New("database is locked")) // the first pass fails
		if err := h.tickAt(at(0)); err != nil || h.r.foldedRev != 0 {
			t.Fatalf("tick: %v, foldedRev %d", err, h.r.foldedRev)
		}
		return h
	}
	t.Run("a nanosecond before", func(t *testing.T) {
		h := setup(t)
		before := h.foldCalls()
		_ = h.tickAt(at(life - time.Nanosecond))
		if h.foldCalls() == before || h.r.foldedRev != 1 {
			t.Fatalf("no fold before ExpiresAt (foldedRev %d)", h.r.foldedRev)
		}
	})
	t.Run("at ExpiresAt", func(t *testing.T) {
		h := setup(t)
		before := h.foldCalls()
		h.r.foldedRev = 0
		_ = h.tickAt(at(life))
		h.wantCode(CodeExpired)
		if n := h.foldCalls() - before; n != 0 || h.r.foldedRev != 0 {
			t.Fatalf("%d fold calls on an expired view (foldedRev %d)", n, h.r.foldedRev)
		}
		if h.logged("not folded yet") {
			t.Fatal("an expired view is gated before the pass, not stopped inside it")
		}
	})
}

// TestWrongBoxAllFiveEffects (Review Focus 5, §7).
func TestWrongBoxAllFiveEffects(t *testing.T) {
	for _, box := range []string{"other-box", ""} {
		t.Run(fmt.Sprintf("gateway_box=%q", box), func(t *testing.T) {
			h := newHarness(t)
			o := h.obj
			o.GatewayBox = box
			h.pub.publish(o, at(0))
			if err := h.tickAt(at(0)); err != nil {
				t.Fatal(err)
			}
			// 1. Serving refuses, with the error plan 5 checks for.
			if !errors.Is(h.r.Serving(), ErrWrongBox) {
				t.Fatalf("Serving = %v, want ErrWrongBox", h.r.Serving())
			}
			// 2. Every flight is cut, for every parent.
			if len(h.cut.calls("box")) != 1 || len(h.cut.live()) != 0 {
				t.Fatalf("box cuts %v, live %v", h.cut.calls("box"), h.cut.live())
			}
			// 4. The heartbeat, under this box's label, written by the first
			//    tick: read before 3's retry ticks again (Task 4 Astra 3).
			t.Run("heartbeat", func(t *testing.T) {
				body, _, err := h.bucket.ds.Get(context.Background(), HeartbeatPrefix+testBox+".json")
				if err != nil {
					t.Fatalf("no heartbeat: %v", err)
				}
				var hb struct {
					Box            string `json:"box"`
					AuthorityError string `json:"authority_error"`
				}
				if err := json.Unmarshal(body, &hb); err != nil || hb.Box != testBox || !strings.Contains(hb.AuthorityError, CodeWrongBox) {
					t.Fatalf("heartbeat %s (%v), want box %s with %s", body, err, testBox, CodeWrongBox)
				}
			})
			// 3. Nothing is folded, however often it is retried.
			h.r.foldedRev = 0
			_ = h.tickAt(at(minutes(1)))
			if n := h.foldCalls(); n != 0 {
				t.Fatalf("%d fold calls on a wrong box", n)
			}
			// 5. The right box: the next tick folds and serves.
			h.pub.publish(h.obj, at(minutes(2)))
			if err := h.tickAt(at(minutes(2))); err != nil {
				t.Fatal(err)
			}
			h.wantServing(nil)
			h.wantBalance("shopacct", fixShop)
			h.wantBalance("blogacct", fixBlog)
		})
	}
}
