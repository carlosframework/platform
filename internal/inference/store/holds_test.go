package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// ---- helpers ----

// testPrice sells at 2.5 / 1.25 / 10 per 1M tokens. The vendor prices are
// a micro-unit off whole numbers, so a vendor cost shows its rounding.
var testPrice = PriceSnapshot{
	Version: "p1", Input: 2_500_000, CachedInput: 1_250_000, Output: 10_000_000,
	VendorVersion: "v1", VendorInput: 2_000_001, VendorCachedInput: 500_000, VendorOutput: 8_000_001,
}

var holdAt = creditAt

// creditSeq numbers funding entries so each is a new id.
var creditSeq atomic.Int64

func fund(t *testing.T, s *Store, account string, amount Micro) {
	t.Helper()
	if r := mustApply(t, s, credit(int(creditSeq.Add(1)), account, "eur", amount)); !r.applied {
		t.Fatalf("funding %s was not applied: %+v", account, r)
	}
}

// newHold is an app-key hold of amount on account in eur, open 30 minutes.
func newHold(id, account string, amount Micro) Hold {
	return Hold{
		RequestID: id, Account: account, App: "app", Alias: "alias", Vendor: "vendor",
		VendorModel: "model", Currency: "eur", Amount: amount, EstInputTokens: 100, MaxOutputTokens: 50,
		Price: testPrice, OpenedAt: holdAt, ExpiresAt: holdAt.Add(30 * time.Minute),
	}
}

func grantHold(id, account, grant string, amount Micro) Hold {
	h := newHold(id, account, amount)
	h.Grant = grant
	return h
}

func mustHold(t *testing.T, s *Store, h Hold) {
	t.Helper()
	if err := s.OpenHold(context.Background(), h); err != nil {
		t.Fatalf("OpenHold(%s, %d): %v", h.RequestID, h.Amount, err)
	}
}

// insertGrant creates an app grant through CreateGrant (newGrant's
// shape), then sets spent behind the store's back (only settlements move
// it) and revokes it when asked.
func insertGrant(t *testing.T, s *Store, id, account, app string, cap, spent Micro, revoked bool) {
	t.Helper()
	mustCreateGrant(t, s, newGrant(id, account, app, cap))
	if spent != 0 {
		rawExec(t, s, `UPDATE grants SET spent = ? WHERE id = ?`, int64(spent), id)
	}
	if revoked {
		if _, err := s.RevokeGrant(context.Background(), id, holdAt); err != nil {
			t.Fatal(err)
		}
	}
}

func grantSpent(t *testing.T, s *Store, id string) Micro {
	t.Helper()
	var spent int64
	if err := s.db.QueryRowContext(context.Background(), `SELECT spent FROM grants WHERE id = ?`, id).Scan(&spent); err != nil {
		t.Fatal(err)
	}
	return Micro(spent)
}

func wantRefusal(t *testing.T, err error, code string, remaining Micro) {
	t.Helper()
	var r *Refusal
	if !errors.As(err, &r) {
		t.Fatalf("err = %v, want a *Refusal %s", err, code)
	}
	if r.Code != code || r.Remaining != remaining {
		t.Fatalf("refusal = %+v, want code %s remaining %d", *r, code, remaining)
	}
}

func holdExists(t *testing.T, s *Store, id string) bool {
	t.Helper()
	var n int
	if err := s.db.QueryRowContext(context.Background(), `SELECT count(*) FROM holds WHERE request_id = ?`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 1
}

func mustSettle(t *testing.T, s *Store, o Outcome) (Settlement, bool) {
	t.Helper()
	st, fresh, err := s.Settle(context.Background(), o)
	if err != nil {
		t.Fatalf("Settle(%s, %s): %v", o.RequestID, o.Reason, err)
	}
	return st, fresh
}

func usageOutcome(id string, u Usage) Outcome {
	return Outcome{RequestID: id, Reason: ReasonUsage, Usage: &u, At: holdAt.Add(time.Minute)}
}

func reasonOutcome(id, reason string) Outcome {
	return Outcome{RequestID: id, Reason: reason, At: holdAt.Add(time.Minute)}
}

var atHoldReasons = []string{ReasonNoUsage, ReasonRestart, ReasonSweep, ReasonMaxStream, ReasonIdle, ReasonExit, ReasonVendorError}

var releaseReasons = []string{ReasonVendorRefused, ReasonRestartRelease, ReasonSweepRelease}

// ---- money ----

func TestChargeRoundsUp(t *testing.T) {
	one := PriceSnapshot{Input: 1, CachedInput: 1, Output: 1, VendorInput: 1, VendorCachedInput: 1, VendorOutput: 1}
	for _, u := range []Usage{{Input: 1}, {Input: 1, CachedInput: 1}, {Output: 1}} {
		c, v, err := Charge(one, u)
		if err != nil || c != 1 || v != 1 {
			t.Errorf("Charge(1 micro/1M, %+v) = %d, %d, %v; want 1, 1", u, c, v, err)
		}
	}
	if c, v, err := Charge(one, Usage{}); err != nil || c != 0 || v != 0 {
		t.Errorf("Charge of nothing = %d, %d, %v; want 0", c, v, err)
	}
	if h, err := HoldAmount(1, 0, one); err != nil || h != 1 {
		t.Errorf("HoldAmount(1 token at 1 micro/1M) = %d, %v; want 1", h, err)
	}
	if h, err := HoldAmount(0, 1, one); err != nil || h != 1 {
		t.Errorf("HoldAmount(1 output token at 1 micro/1M) = %d, %v; want 1", h, err)
	}
	// Rounded once over the sum, not per part: 0.6 + 0.6 is 2, not 1 + 1 + 0.
	p := PriceSnapshot{Input: 600_000, Output: 600_000, VendorInput: 600_000, VendorOutput: 600_000}
	if c, v, err := Charge(p, Usage{Input: 1, Output: 1}); err != nil || c != 2 || v != 2 {
		t.Errorf("Charge(0.6 + 0.6 micro) = %d, %d, %v; want 2, 2", c, v, err)
	}
	if c, _, err := Charge(p, Usage{Input: 1_000_000, Output: 1}); err != nil || c != 600_001 {
		t.Errorf("Charge(600000 + 0.6 micro) = %d, %v; want 600001", c, err)
	}
	// Exact amounts stay exact.
	if h, err := HoldAmount(1_000_000, 1_000_000, testPrice); err != nil || h != 12_500_000 {
		t.Errorf("HoldAmount(1M, 1M) = %d, %v; want 12500000", h, err)
	}
}

func TestChargeCachedAboveInput(t *testing.T) {
	// uncached = max(Input - CachedInput, 0): never a negative part.
	c, _, err := Charge(testPrice, Usage{Input: 100, CachedInput: 400})
	want := Micro((400*1_250_000 + 999_999) / 1_000_000)
	if err != nil || c != want {
		t.Fatalf("Charge(cached above input) = %d, %v; want %d", c, err, want)
	}
}

func TestHoldAmountOverflow(t *testing.T) {
	big := PriceSnapshot{Input: math.MaxInt64, Output: math.MaxInt64}
	cases := []struct {
		est, out int64
		p        PriceSnapshot
	}{
		{math.MaxInt64, math.MaxInt64, big},
		{1_000_001, 0, big},
		{0, 1_000_001, big},
		{math.MaxInt64, 0, PriceSnapshot{Input: 1_000_001}},
		{math.MaxInt64/2 + 1, math.MaxInt64/2 + 1, PriceSnapshot{Input: 1_000_000, Output: 1_000_000}}, // MaxInt64 + 1
	}
	for _, c := range cases {
		if got, err := HoldAmount(c.est, c.out, c.p); err == nil {
			t.Errorf("HoldAmount(%d, %d, %+v) = %d, nil; want an error, never a wrap", c.est, c.out, c.p, got)
		}
	}
	// The largest that fits is exact, also as a sum of two parts.
	if got, err := HoldAmount(math.MaxInt64/2, math.MaxInt64/2+1, PriceSnapshot{Input: 1_000_000, Output: 1_000_000}); err != nil || got != math.MaxInt64 {
		t.Errorf("HoldAmount summing to MaxInt64 = %d, %v", got, err)
	}
	if got, err := HoldAmount(1_000_000, 0, big); err != nil || got != math.MaxInt64 {
		t.Errorf("HoldAmount at the int64 limit = %d, %v; want MaxInt64", got, err)
	}
	for _, c := range []struct {
		est, out int64
		p        PriceSnapshot
	}{{-1, 0, testPrice}, {0, -1, testPrice}, {1, 1, PriceSnapshot{Input: -1}}} {
		if _, err := HoldAmount(c.est, c.out, c.p); err == nil {
			t.Errorf("HoldAmount(%d, %d, %+v): want an error for a negative", c.est, c.out, c.p)
		}
	}
	if _, _, err := Charge(PriceSnapshot{Output: math.MaxInt64}, Usage{Output: math.MaxInt64}); err == nil {
		t.Error("Charge overflowing: want an error")
	}
	if _, _, err := Charge(PriceSnapshot{VendorOutput: math.MaxInt64}, Usage{Output: math.MaxInt64}); err == nil {
		t.Error("Charge with the vendor cost overflowing: want an error")
	}
	if _, _, err := Charge(testPrice, Usage{Input: -1}); err == nil {
		t.Error("Charge of negative tokens: want an error")
	}
}

// ---- holds ----

func TestHoldBoundaryBalance(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	fund(t, s, "acct", 10_000_000)
	mustHold(t, s, newHold("held", "acct", 3_000_000))
	// available = 10 - 3 = 7.
	before := home(t, s).seq
	err := s.OpenHold(ctx, newHold("over", "acct", 7_000_001))
	wantRefusal(t, err, refusalInsufficientBalance, 7_000_000)
	var r *Refusal
	errors.As(err, &r)
	if r.Currency != "eur" {
		t.Fatalf("refusal currency %q, want eur", r.Currency)
	}
	if holdExists(t, s, "over") || home(t, s).seq != before {
		t.Fatal("a refused hold wrote")
	}
	mustHold(t, s, newHold("exact", "acct", 7_000_000))
	if b, _, _ := s.Available(ctx, "acct"); b.Available != 0 {
		t.Fatalf("available after the exact hold = %d, want 0", b.Available)
	}
	wantRefusal(t, s.OpenHold(ctx, newHold("one-more", "acct", 1)), refusalInsufficientBalance, 0)
	if err := s.OpenHold(ctx, newHold("zero", "acct", 0)); err != nil {
		t.Fatalf("a zero hold at available 0 = %v, want accepted", err)
	}
}

func TestHoldCountsOpenHolds(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	fund(t, s, "acct", 10_000_000)
	fund(t, s, "other", 10_000_000)
	mustHold(t, s, newHold("a", "acct", 6_000_000))
	mustHold(t, s, newHold("o", "other", 9_000_000)) // another account's hold never counts
	wantRefusal(t, s.OpenHold(ctx, newHold("b", "acct", 5_000_000)), refusalInsufficientBalance, 4_000_000)
	mustHold(t, s, newHold("c", "acct", 4_000_000))
	wantRefusal(t, s.OpenHold(ctx, newHold("d", "acct", 1)), refusalInsufficientBalance, 0)
	// Settling a hold returns its remainder to available.
	mustSettle(t, s, reasonOutcome("a", ReasonVendorRefused))
	mustHold(t, s, newHold("e", "acct", 6_000_000))
}

func TestHoldRefusesRevokedGrant(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	fund(t, s, "acct", 10_000_000)
	insertGrant(t, s, "g-revoked", "acct", "app", 5_000_000, 0, true)
	wantRefusal(t, s.OpenHold(ctx, grantHold("r1", "acct", "g-revoked", 1_000)), refusalGrantRevoked, 0)
	// Revoked is checked first: also over the balance and over the cap.
	wantRefusal(t, s.OpenHold(ctx, grantHold("r2", "acct", "g-revoked", 50_000_000)), refusalGrantRevoked, 0)
	if countRows(t, s, "holds") != 0 {
		t.Fatal("a refused hold left a row")
	}
	// The app key on the same account is not refused.
	mustHold(t, s, newHold("k", "acct", 1_000))
}

func TestHoldSpendCapBoundary(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	fund(t, s, "acct", 100_000_000)
	insertGrant(t, s, "g", "acct", "app", 5_000_000, 1_000_000, false)
	mustHold(t, s, grantHold("g1", "acct", "g", 1_000_000))
	mustHold(t, s, newHold("k1", "acct", 20_000_000)) // an app-key hold is not the grant's
	// remaining = 5 - 1 spent - 1 held = 3.
	wantRefusal(t, s.OpenHold(ctx, grantHold("g2", "acct", "g", 3_000_001)), refusalSpendCapReached, 3_000_000)
	mustHold(t, s, grantHold("g3", "acct", "g", 3_000_000))
	wantRefusal(t, s.OpenHold(ctx, grantHold("g4", "acct", "g", 1)), refusalSpendCapReached, 0)

	// The balance is checked before the cap.
	insertGrant(t, s, "g-small", "acct", "app", 1_000, 0, false)
	b, _, _ := s.Available(ctx, "acct")
	wantRefusal(t, s.OpenHold(ctx, grantHold("g5", "acct", "g-small", b.Available+1)), refusalInsufficientBalance, b.Available)

	// Spent above the cap (an overdraw) leaves a negative remainder.
	insertGrant(t, s, "g-over", "acct", "app", 1_000, 3_000, false)
	wantRefusal(t, s.OpenHold(ctx, grantHold("g6", "acct", "g-over", 0)), refusalSpendCapReached, -2_000)
}

func TestHoldNoAccountRow(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	wantRefusal(t, s.OpenHold(ctx, newHold("r1", "ghost", 1)), refusalInsufficientBalance, 0)
	// Even a zero hold: settling needs an account to debit.
	wantRefusal(t, s.OpenHold(ctx, newHold("r2", "ghost", 0)), refusalInsufficientBalance, 0)
	if countRows(t, s, "holds") != 0 || countRows(t, s, "accounts") != 0 {
		t.Fatal("a refused hold wrote")
	}
}

func TestOpenHoldRefusesMalformed(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	fund(t, s, "acct", 10_000_000)
	insertGrant(t, s, "g-other", "acct", "other-app", 5_000_000, 0, false)
	mustHold(t, s, newHold("held", "acct", 1))
	mustHold(t, s, newHold("settled", "acct", 1))
	mustSettle(t, s, reasonOutcome("settled", ReasonVendorRefused))
	mod := func(f func(*Hold)) Hold {
		h := newHold("new", "acct", 1)
		f(&h)
		return h
	}
	cases := map[string]Hold{
		"held id":          newHold("held", "acct", 1),
		"settled id":       newHold("settled", "acct", 1),
		"empty id":         mod(func(h *Hold) { h.RequestID = "" }),
		"empty account":    mod(func(h *Hold) { h.Account = "" }),
		"empty version":    mod(func(h *Hold) { h.Price.Version = "" }),
		"bad currency":     mod(func(h *Hold) { h.Currency = "jpy" }),
		"other currency":   mod(func(h *Hold) { h.Currency = "usd" }),
		"negative amount":  mod(func(h *Hold) { h.Amount = -1 }),
		"negative tokens":  mod(func(h *Hold) { h.MaxOutputTokens = -1 }),
		"negative price":   mod(func(h *Hold) { h.Price.VendorOutput = -1 }),
		"zero time":        mod(func(h *Hold) { h.OpenedAt = time.Time{} }),
		"expires first":    mod(func(h *Hold) { h.ExpiresAt = h.OpenedAt.Add(-time.Second) }),
		"unknown grant":    mod(func(h *Hold) { h.Grant = "nope" }),
		"other app grant":  mod(func(h *Hold) { h.Grant = "g-other" }),
		"vendor overflows": mod(func(h *Hold) { h.EstInputTokens = math.MaxInt64 }),
	}
	for name, h := range cases {
		err := s.OpenHold(ctx, h)
		var r *Refusal
		if err == nil || errors.As(err, &r) {
			t.Errorf("%s: OpenHold = %v, want a plain error", name, err)
		}
	}
	if !errors.Is(s.OpenHold(ctx, cases["other currency"]), ErrCurrencyMismatch) {
		t.Error("a hold in another currency: want ErrCurrencyMismatch")
	}
	if n := countRows(t, s, "holds"); n != 1 {
		t.Fatalf("holds = %d, want only the first", n)
	}
}

func TestConcurrentHoldsNeverExceedBalance(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	const balance Micro = 50_000_000
	fund(t, s, "acct", balance)
	rng := rand.New(rand.NewSource(20261130))
	amounts := make([]Micro, 64)
	for i := range amounts {
		amounts[i] = Micro(rng.Int63n(3_000_000) + 1)
	}
	var accepted atomic.Int64
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i, amt := range amounts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			err := s.OpenHold(ctx, newHold(fmt.Sprintf("req-%02d", i), "acct", amt))
			var r *Refusal
			switch {
			case err == nil:
				accepted.Add(int64(amt))
			case errors.As(err, &r) && r.Code == refusalInsufficientBalance:
			default:
				t.Errorf("OpenHold: %v", err)
			}
		}()
	}
	close(start)
	wg.Wait()
	if got := Micro(accepted.Load()); got > balance {
		t.Fatalf("accepted %d over a balance of %d", got, balance)
	}
	var asked Micro
	for _, a := range amounts {
		asked += a
	}
	if asked <= balance || accepted.Load() == 0 {
		t.Fatalf("asked %d, accepted %d: the run must both accept and refuse", asked, accepted.Load())
	}
	var held int64
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(amount), 0) FROM holds`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if held != accepted.Load() {
		t.Fatalf("held %d, accepted %d", held, accepted.Load())
	}
	if b, _, _ := s.Available(ctx, "acct"); b.Available < 0 {
		t.Fatalf("available %d below zero", b.Available)
	}
}

func TestMarkFirstByte(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	fund(t, s, "acct", 10_000_000)
	mustHold(t, s, newHold("r", "acct", 1_000))
	if err := s.MarkFirstByte(ctx, "nope", holdAt); !errors.Is(err, ErrNoHold) {
		t.Fatalf("MarkFirstByte(unknown) = %v, want ErrNoHold", err)
	}
	first := holdAt.Add(2 * time.Second)
	if err := s.MarkFirstByte(ctx, "r", first); err != nil {
		t.Fatal(err)
	}
	seq := home(t, s).seq
	if err := s.MarkFirstByte(ctx, "r", first.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if home(t, s).seq != seq {
		t.Fatal("a repeated MarkFirstByte committed")
	}
	st, _ := mustSettle(t, s, reasonOutcome("r", ReasonSweep))
	if !st.FirstByteAt.Equal(first) {
		t.Fatalf("first_byte_at = %v, want the first %v", st.FirstByteAt, first)
	}
	if err := s.MarkFirstByte(ctx, "r", first); !errors.Is(err, ErrNoHold) {
		t.Fatalf("MarkFirstByte after settle = %v, want ErrNoHold", err)
	}
}

func TestExpiredHolds(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	fund(t, s, "acct", 10_000_000)
	h := newHold("b", "acct", 1_000)
	mustHold(t, s, h)
	later := newHold("a", "acct", 1_000)
	later.ExpiresAt = h.ExpiresAt.Add(time.Hour)
	mustHold(t, s, later)

	got, err := s.ExpiredHolds(ctx, h.ExpiresAt)
	if err != nil || len(got) != 0 {
		t.Fatalf("ExpiredHolds(at expires_at) = %+v, %v; want none", got, err)
	}
	got, err = s.ExpiredHolds(ctx, h.ExpiresAt.Add(time.Second))
	want := OpenHoldRow{RequestID: "b", FirstByte: false, ExpiresAt: h.ExpiresAt}
	if err != nil || len(got) != 1 || got[0] != want {
		t.Fatalf("ExpiredHolds(a second later) = %+v, %v; want [%+v]", got, err, want)
	}
	if err := s.MarkFirstByte(ctx, "b", holdAt.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	all, err := s.OpenHolds(ctx)
	wantAll := []OpenHoldRow{{"a", false, later.ExpiresAt}, {"b", true, h.ExpiresAt}}
	if err != nil || len(all) != 2 || all[0] != wantAll[0] || all[1] != wantAll[1] {
		t.Fatalf("OpenHolds = %+v, %v; want %+v", all, err, wantAll)
	}
	mustSettle(t, s, reasonOutcome("b", ReasonSweep))
	if got, _ := s.ExpiredHolds(ctx, later.ExpiresAt.Add(time.Hour)); len(got) != 1 || got[0].RequestID != "a" {
		t.Fatalf("ExpiredHolds after settling b = %+v, want only a", got)
	}
}

// ---- settlement ----

func TestSettleUsageCharge(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	fund(t, s, "acct", 10_000_000)
	mustHold(t, s, newHold("r", "acct", 1_000_000))
	u := Usage{Input: 1_000, CachedInput: 400, Output: 200, Reasoning: 50}
	st, fresh := mustSettle(t, s, usageOutcome("r", u))
	wantCharge := Micro((600*2_500_000 + 400*1_250_000 + 200*10_000_000 + 999_999) / 1_000_000)
	// Vendor prices: 600 x 2.000001 + 400 x 0.5 + 200 x 8.000001 = 3000.0008, up to 3001.
	wantVendor := Micro((600*2_000_001 + 400*500_000 + 200*8_000_001 + 999_999) / 1_000_000)
	if wantCharge != 4_000 || wantVendor != 3_001 {
		t.Fatalf("test arithmetic: %d, %d", wantCharge, wantVendor)
	}
	if !fresh || st.Charge != wantCharge || st.VendorCostUSD != wantVendor {
		t.Fatalf("Settle = charge %d vendor %d fresh %v; want %d, %d, true", st.Charge, st.VendorCostUSD, fresh, wantCharge, wantVendor)
	}
	if st.Usage != u || st.Reason != ReasonUsage || st.Hold != 1_000_000 {
		t.Fatalf("settlement = %+v", st)
	}
	wantBalance(t, s, "acct", "eur", 10_000_000-wantCharge)
	if b, _, _ := s.Available(ctx, "acct"); b.Available != 10_000_000-wantCharge {
		t.Fatalf("available = %d, want the hold's remainder back", b.Available)
	}
	if holdExists(t, s, "r") {
		t.Fatal("the hold is still open")
	}
}

func TestSettleFirstWins(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	fund(t, s, "acct", 10_000_000)
	insertGrant(t, s, "g", "acct", "app", 5_000_000, 0, false)
	mustHold(t, s, grantHold("r", "acct", "g", 1_000_000))
	first, fresh := mustSettle(t, s, usageOutcome("r", Usage{Input: 1_000, Output: 100}))
	if !fresh {
		t.Fatal("first Settle: fresh false")
	}
	seq := home(t, s).seq
	for _, o := range []Outcome{reasonOutcome("r", ReasonSweep), usageOutcome("r", Usage{Input: 9_999}),
		reasonOutcome("r", ReasonRestartRelease)} {
		again, fresh, err := s.Settle(ctx, o)
		if err != nil || fresh || again != first {
			t.Fatalf("Settle again (%s) = %+v, %v, %v; want the first row, false", o.Reason, again, fresh, err)
		}
	}
	if home(t, s).seq != seq {
		t.Fatal("a repeated Settle committed")
	}
	wantBalance(t, s, "acct", "eur", 10_000_000-first.Charge)
	if got := grantSpent(t, s, "g"); got != first.Charge {
		t.Fatalf("spent = %d, want %d once", got, first.Charge)
	}
	if n := countRows(t, s, "settlements"); n != 1 {
		t.Fatalf("settlements = %d, want 1", n)
	}
}

func TestSettleAtHoldReasons(t *testing.T) {
	s := openStore(t, dbPath(t), OpenOptions{})
	fund(t, s, "acct", 100_000_000)
	insertGrant(t, s, "g", "acct", "app", 50_000_000, 0, false)
	balance, spent := Micro(100_000_000), Micro(0)
	// The hold's amount is the caller's and differs from the estimate's
	// price (750 at testPrice), so the charge must come from the hold.
	const amount Micro = 1_234_567
	if est, _ := HoldAmount(100, 50, testPrice); est == amount {
		t.Fatalf("test setup: the estimate's price %d must differ from the hold", est)
	}
	for _, reason := range atHoldReasons {
		if !AtHold(reason) {
			t.Fatalf("AtHold(%s) = false", reason)
		}
		h := grantHold("r-"+reason, "acct", "g", amount)
		h.EstInputTokens, h.MaxOutputTokens = 100, 50
		mustHold(t, s, h)
		// Past the first byte: exit resolves on it (TestSettleExitByFirstByte).
		if err := s.MarkFirstByte(context.Background(), h.RequestID, holdAt.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		st, fresh := mustSettle(t, s, reasonOutcome(h.RequestID, reason))
		_, wantVendor, _ := Charge(testPrice, Usage{Input: 100, Output: 50})
		if !fresh || st.Charge != 1_234_567 || st.Hold != 1_234_567 || st.Usage != (Usage{}) || st.VendorCostUSD != wantVendor {
			t.Fatalf("%s: settlement charge %d hold %d usage %+v vendor %d; want charge = hold = 1234567, tokens 0, vendor %d",
				reason, st.Charge, st.Hold, st.Usage, st.VendorCostUSD, wantVendor)
		}
		balance -= 1_234_567
		spent += 1_234_567
		wantBalance(t, s, "acct", "eur", balance)
		if got := grantSpent(t, s, "g"); got != spent {
			t.Fatalf("%s: spent %d, want %d", reason, got, spent)
		}
		if holdExists(t, s, h.RequestID) {
			t.Fatalf("%s: the hold is still open", reason)
		}
	}
	if AtHold(ReasonUsage) || AtHold("") || AtHold("Sweep") {
		t.Fatal("AtHold true for a reason that is not at the hold")
	}
}

func TestSettleReleaseReasons(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	fund(t, s, "acct", 10_000_000)
	insertGrant(t, s, "g", "acct", "app", 5_000_000, 0, false)
	for _, reason := range releaseReasons {
		if AtHold(reason) {
			t.Fatalf("AtHold(%s) = true", reason)
		}
		id := "r-" + reason
		mustHold(t, s, grantHold(id, "acct", "g", 2_000_000))
		if err := s.MarkFirstByte(ctx, id, holdAt.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		st, fresh := mustSettle(t, s, reasonOutcome(id, reason))
		if !fresh || st.Charge != 0 || st.VendorCostUSD != 0 || st.Usage != (Usage{}) || st.Hold != 2_000_000 {
			t.Fatalf("%s: settlement %+v; want charge 0, vendor 0, tokens 0, hold recorded", reason, st)
		}
		if holdExists(t, s, id) {
			t.Fatalf("%s: the hold is still open", reason)
		}
		wantBalance(t, s, "acct", "eur", 10_000_000)
		if b, _, _ := s.Available(ctx, "acct"); b.Available != 10_000_000 {
			t.Fatalf("%s: available %d, want all of it back", reason, b.Available)
		}
		if grantSpent(t, s, "g") != 0 {
			t.Fatalf("%s: spent moved", reason)
		}
	}
}

// F25 (Paul 2026-12-08, §8.5): Settle resolves exit on the hold's first
// byte in its own transaction. Before it, exit_release: charge 0, the
// balance and the grant untouched, the hold gone. Past it, exit at the
// hold. Any other reason is recorded as given, first byte or not.
func TestSettleExitByFirstByte(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	fund(t, s, "acct", 10_000_000)
	insertGrant(t, s, "g", "acct", "app", 5_000_000, 0, false)

	mustHold(t, s, grantHold("before", "acct", "g", 2_000_000))
	st, fresh := mustSettle(t, s, reasonOutcome("before", ReasonExit))
	if !fresh || st.Reason != ReasonExitRelease || st.Charge != 0 || st.VendorCostUSD != 0 ||
		st.Usage != (Usage{}) || st.Hold != 2_000_000 || !st.FirstByteAt.IsZero() {
		t.Fatalf("exit before the first byte: %+v; want exit_release, charge 0, vendor 0, hold recorded", st)
	}
	if holdExists(t, s, "before") {
		t.Fatal("exit before the first byte left the hold open")
	}
	wantBalance(t, s, "acct", "eur", 10_000_000)
	if b, _, _ := s.Available(ctx, "acct"); b.Available != 10_000_000 {
		t.Fatalf("available %d, want all of it back", b.Available)
	}
	if got := grantSpent(t, s, "g"); got != 0 {
		t.Fatalf("spent %d, want 0", got)
	}
	again, fresh, err := s.Settle(ctx, reasonOutcome("before", ReasonExit))
	if err != nil || fresh || again != st {
		t.Fatalf("Settle exit again = %+v, %v, %v; want the first row, false", again, fresh, err)
	}

	mustHold(t, s, grantHold("past", "acct", "g", 2_000_000))
	if err := s.MarkFirstByte(ctx, "past", holdAt.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	st, _ = mustSettle(t, s, reasonOutcome("past", ReasonExit))
	if st.Reason != ReasonExit || st.Charge != 2_000_000 {
		t.Fatalf("exit past the first byte: %s charge %d; want exit at the hold, 2000000", st.Reason, st.Charge)
	}
	wantBalance(t, s, "acct", "eur", 10_000_000-2_000_000)

	for _, reason := range []string{ReasonMaxStream, ReasonIdle, ReasonNoUsage} {
		id := "other-" + reason
		mustHold(t, s, grantHold(id, "acct", "g", 1_000))
		if st, _ := mustSettle(t, s, reasonOutcome(id, reason)); st.Reason != reason || st.Charge != 1_000 {
			t.Fatalf("%s before the first byte: %s charge %d; want %s at the hold", reason, st.Reason, st.Charge, reason)
		}
	}
}

// exit_release is only ever Settle's own result for exit before the first
// byte (Astra r1 P2-1): submitted directly it is refused and writes
// nothing, so it cannot release a hold that reached its first byte. The
// same hold then settles exit at the hold.
func TestSettleRefusesExitReleaseInput(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	fund(t, s, "acct", 10_000_000)
	insertGrant(t, s, "g", "acct", "app", 5_000_000, 0, false)
	mustHold(t, s, grantHold("r", "acct", "g", 2_000_000))
	if err := s.MarkFirstByte(ctx, "r", holdAt.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	seq := home(t, s).seq
	if st, fresh, err := s.Settle(ctx, reasonOutcome("r", ReasonExitRelease)); err == nil || fresh {
		t.Fatalf("Settle(exit_release) = %+v, %v, %v; want refused", st, fresh, err)
	}
	if home(t, s).seq != seq || !holdExists(t, s, "r") || countRows(t, s, "settlements") != 0 {
		t.Fatal("a refused exit_release wrote something")
	}
	wantBalance(t, s, "acct", "eur", 10_000_000)
	if st, _ := mustSettle(t, s, reasonOutcome("r", ReasonExit)); st.Reason != ReasonExit || st.Charge != 2_000_000 {
		t.Fatalf("exit after the refusal: %s charge %d, want exit at the hold", st.Reason, st.Charge)
	}
}

func TestSettleMayOverdraw(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	fund(t, s, "acct", 1_000)
	insertGrant(t, s, "g", "acct", "app", 1_000, 0, false)
	mustHold(t, s, grantHold("r", "acct", "g", 1_000))
	// The vendor's figures charge 4,000 against a hold of 1,000 (F12: uncapped).
	st, _ := mustSettle(t, s, usageOutcome("r", Usage{Output: 400}))
	if st.Charge != 4_000 {
		t.Fatalf("charge %d, want 4000", st.Charge)
	}
	wantBalance(t, s, "acct", "eur", -3_000)
	if got := grantSpent(t, s, "g"); got != 4_000 {
		t.Fatalf("spent %d, want 4000 (over the cap)", got)
	}
	wantRefusal(t, s.OpenHold(ctx, newHold("next", "acct", 0)), refusalInsufficientBalance, -3_000)
}

func TestSettleUpdatesGrantSpent(t *testing.T) {
	s := openStore(t, dbPath(t), OpenOptions{})
	fund(t, s, "acct", 100_000_000)
	insertGrant(t, s, "g", "acct", "app", 50_000_000, 1_000, false)
	insertGrant(t, s, "g2", "acct", "app", 50_000_000, 0, false)
	mustHold(t, s, grantHold("u", "acct", "g", 1_000_000))
	mustHold(t, s, grantHold("h", "acct", "g", 3_000_000))
	mustHold(t, s, newHold("k", "acct", 5_000_000))
	u, _ := mustSettle(t, s, usageOutcome("u", Usage{Input: 1_000, Output: 100}))
	h, _ := mustSettle(t, s, reasonOutcome("h", ReasonIdle))
	k, _ := mustSettle(t, s, reasonOutcome("k", ReasonMaxStream))
	if h.Charge != 3_000_000 || k.Charge != 5_000_000 {
		t.Fatalf("at-hold charges %d, %d; want the holds, 3000000 and 5000000", h.Charge, k.Charge)
	}
	if got, want := grantSpent(t, s, "g"), 1_000+u.Charge+h.Charge; got != want {
		t.Fatalf("spent %d, want %d", got, want)
	}
	if got := grantSpent(t, s, "g2"); got != 0 {
		t.Fatalf("another grant's spent moved: %d", got)
	}
	if u.Grant != "g" || k.Grant != "" {
		t.Fatalf("settlement grants %q, %q", u.Grant, k.Grant)
	}
	wantBalance(t, s, "acct", "eur", 100_000_000-u.Charge-h.Charge-k.Charge)
}

func TestSettleUnknownRequest(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	fund(t, s, "acct", 10_000_000)
	mustHold(t, s, newHold("r", "acct", 1_000))
	seq := home(t, s).seq
	if _, fresh, err := s.Settle(ctx, reasonOutcome("nope", ReasonSweep)); !errors.Is(err, ErrNoHold) || fresh {
		t.Fatalf("Settle(unknown) = %v, %v; want ErrNoHold", fresh, err)
	}
	u := Usage{Input: 1}
	malformed := map[string]Outcome{
		"unknown reason":    reasonOutcome("r", "cancelled"),
		"empty reason":      reasonOutcome("r", ""),
		"usage without":     reasonOutcome("r", ReasonUsage),
		"usage at the hold": {RequestID: "r", Reason: ReasonSweep, Usage: &u, At: holdAt},
		"negative tokens":   usageOutcome("r", Usage{Output: -1}),
		"empty id":          reasonOutcome("", ReasonSweep),
		"zero time":         {RequestID: "r", Reason: ReasonSweep},
	}
	for name, o := range malformed {
		if _, _, err := s.Settle(ctx, o); err == nil || errors.Is(err, ErrNoHold) {
			t.Errorf("%s: Settle = %v, want a malformed-outcome error", name, err)
		}
	}
	if home(t, s).seq != seq || countRows(t, s, "settlements") != 0 || !holdExists(t, s, "r") {
		t.Fatal("a refused Settle wrote")
	}
	wantBalance(t, s, "acct", "eur", 10_000_000)
}

func TestSettlementColumnsForMeters(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	fund(t, s, "acct", 100_000_000)
	insertGrant(t, s, "g", "acct", "app", 50_000_000, 0, false)
	h := grantHold("r", "acct", "g", 1_234_567)
	h.Alias, h.Vendor, h.VendorModel = "fast", "openai", "gpt-x"
	h.EstInputTokens, h.MaxOutputTokens = 1_500, 600
	firstByte := holdAt.Add(1500 * time.Millisecond)
	settledAt := holdAt.Add(42 * time.Second)
	mustHold(t, s, h)
	if err := s.MarkFirstByte(ctx, "r", firstByte); err != nil {
		t.Fatal(err)
	}
	u := Usage{Input: 1_000, CachedInput: 400, Output: 200, Reasoning: 50}
	got, _, err := s.Settle(ctx, Outcome{RequestID: "r", VendorRequestID: "chatcmpl-abc", Reason: ReasonUsage, Usage: &u, At: settledAt})
	if err != nil {
		t.Fatal(err)
	}
	charge, vendorUSD, _ := Charge(testPrice, u)
	want := Settlement{
		RequestID: "r", Account: "acct", App: "app", Grant: "g", Alias: "fast", Vendor: "openai",
		VendorModel: "gpt-x", VendorRequestID: "chatcmpl-abc", Currency: "eur", Usage: u,
		EstInputTokens: 1_500, MaxOutputTokens: 600, Price: testPrice, Hold: 1_234_567,
		Charge: charge, VendorCostUSD: vendorUSD, Reason: ReasonUsage,
		OpenedAt: holdAt, FirstByteAt: firstByte, SettledAt: settledAt,
	}
	if got != want {
		t.Fatalf("Settle returned\n%+v\nwant\n%+v", got, want)
	}
	read, ok, err := readSettlement(ctx, s.db, "r")
	if err != nil || !ok || read != want {
		t.Fatalf("read back\n%+v (%v, %v)\nwant\n%+v", read, ok, err, want)
	}
	// Every settlements column is in Settlement: the scan list covers the
	// table, so a new column without a field fails here.
	rows, err := s.db.QueryContext(ctx, `SELECT name FROM pragma_table_info('settlements')`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	ncols := 0
	for rows.Next() {
		ncols++
	}
	if ncols != 30 {
		t.Fatalf("settlements has %d columns; Settlement reads 30", ncols)
	}

	// An app key with no first byte: grant_id and first_byte_at are NULL.
	mustHold(t, s, newHold("k", "acct", 1_000))
	if _, _, err := s.Settle(ctx, reasonOutcome("k", ReasonRestartRelease)); err != nil {
		t.Fatal(err)
	}
	var grant, fb sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT grant_id, first_byte_at FROM settlements WHERE request_id = 'k'`).Scan(&grant, &fb); err != nil {
		t.Fatal(err)
	}
	if grant.Valid || fb.Valid {
		t.Fatalf("app-key settlement grant_id %v first_byte_at %v, want NULL", grant, fb)
	}
	k, _, _ := readSettlement(ctx, s.db, "k")
	if k.Grant != "" || !k.FirstByteAt.IsZero() || k.VendorRequestID != "" {
		t.Fatalf("app-key settlement read back %+v", k)
	}
}

func TestSettleAcrossReopen(t *testing.T) {
	ctx := context.Background()
	path := dbPath(t)
	s := openStore(t, path, OpenOptions{})
	fund(t, s, "acct", 10_000_000)
	mustHold(t, s, newHold("r", "acct", 1_000_000))
	first, _ := mustSettle(t, s, usageOutcome("r", Usage{Input: 10}))
	closeStore(t, s)
	s = openStore(t, path, OpenOptions{})
	again, fresh, err := s.Settle(ctx, reasonOutcome("r", ReasonRestart))
	if err != nil || fresh || again != first {
		t.Fatalf("Settle after reopen = %+v, %v, %v; want the first row", again, fresh, err)
	}
	wantBalance(t, s, "acct", "eur", 10_000_000-first.Charge)
}

func TestRequestState(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	fund(t, s, "acct", 10_000_000)
	state := func(want string, wantHeld, wantSettled bool) {
		t.Helper()
		held, settled, err := s.RequestState(ctx, "r")
		if err != nil || held != wantHeld || settled != wantSettled {
			t.Fatalf("%s: RequestState = %v %v %v, want %v %v", want, held, settled, err, wantHeld, wantSettled)
		}
	}
	state("before the hold", false, false)
	mustHold(t, s, newHold("r", "acct", 1_000))
	state("held", true, false)
	mustSettle(t, s, reasonOutcome("r", ReasonSweep))
	state("settled", false, true)
}
