package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ---- helpers ----

var creditAt = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

// creditID is a well-formed entry id (32 lower-case hex) built from n.
func creditID(n int) string { return fmt.Sprintf("%032x", n) }

func credit(n int, account, currency string, amount Micro) CreditEntry {
	return CreditEntry{ID: creditID(n), Account: account, Currency: currency, Amount: amount,
		At: creditAt.Add(time.Duration(n) * time.Second)}
}

type applyResult struct {
	applied bool
	refused string
}

func mustApply(t *testing.T, s *Store, e CreditEntry) applyResult {
	t.Helper()
	applied, refused, err := s.ApplyCredit(context.Background(), e)
	if err != nil {
		t.Fatalf("ApplyCredit(%s): %v", e.ID, err)
	}
	return applyResult{applied, refused}
}

func mustEnsure(t *testing.T, s *Store, account, currency string) {
	t.Helper()
	if err := s.EnsureAccountCurrency(context.Background(), account, currency); err != nil {
		t.Fatalf("EnsureAccountCurrency(%s, %s): %v", account, currency, err)
	}
}

// accountRow reads the account row directly: currency, balance, present.
func accountRow(t *testing.T, s *Store, account string) (string, Micro, bool) {
	t.Helper()
	var cur string
	var bal int64
	err := s.db.QueryRowContext(context.Background(),
		`SELECT currency, balance FROM accounts WHERE account = ?`, account).Scan(&cur, &bal)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return cur, Micro(bal), true
}

func wantBalance(t *testing.T, s *Store, account, currency string, want Micro) {
	t.Helper()
	cur, bal, ok := accountRow(t, s, account)
	if !ok || cur != currency || bal != want {
		t.Fatalf("account %s = (%q, %d, %v), want (%q, %d, true)", account, cur, bal, ok, currency, want)
	}
}

// creditRows counts credits_applied rows for id, and returns the last
// refused reason seen.
func creditRows(t *testing.T, s *Store, id string) (int, string) {
	t.Helper()
	rows, err := s.db.QueryContext(context.Background(), `SELECT refused FROM credits_applied WHERE id = ?`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n, refused := 0, ""
	for rows.Next() {
		n++
		if err := rows.Scan(&refused); err != nil {
			t.Fatal(err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return n, refused
}

func countRows(t *testing.T, s *Store, table string) int {
	t.Helper()
	var n int
	if err := s.db.QueryRowContext(context.Background(), `SELECT count(*) FROM `+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// rawExec changes the database behind the store's back, on the store's own
// connection, outside write. Tests only.
func rawExec(t *testing.T, s *Store, q string, args ...any) {
	t.Helper()
	if _, err := s.db.ExecContext(context.Background(), q, args...); err != nil {
		t.Fatal(err)
	}
}

// insertTestHold puts an open hold row in place before Task 4's OpenHold
// exists (preflight: allowed by the plan).
func insertTestHold(t *testing.T, s *Store, requestID, account, currency string, amount Micro) {
	t.Helper()
	at := creditAt.UnixNano()
	rawExec(t, s, `INSERT INTO holds (request_id, account, app, grant_id, alias, vendor, vendor_model,
		currency, amount, est_input_tokens, max_output_tokens, price_version, price_input,
		price_cached_input, price_output, vendor_prices_version, vendor_input, vendor_cached_input,
		vendor_output, opened_at, expires_at)
		VALUES (?, ?, 'app', NULL, 'alias', 'vendor', 'model', ?, ?, 10, 10, 'p1', 1, 1, 1, 'v1', 1, 1, 1, ?, ?)`,
		requestID, account, currency, int64(amount), at, at+int64(30*time.Minute))
}

// ---- currencies ----

func TestCurrenciesList(t *testing.T) {
	want := []string{"usd", "eur", "gbp"}
	if fmt.Sprint(Currencies) != fmt.Sprint(want) {
		t.Fatalf("Currencies = %v, want %v", Currencies, want)
	}
	for _, c := range want {
		if !validCurrency(c) {
			t.Errorf("validCurrency(%q) = false", c)
		}
	}
	for _, c := range []string{"", "jpy", "EUR", "Usd", "eur ", "euro"} {
		if validCurrency(c) {
			t.Errorf("validCurrency(%q) = true", c)
		}
	}
}

func TestEnsureAccountCurrencyImmutable(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	mustEnsure(t, s, "acct", "eur")
	wantBalance(t, s, "acct", "eur", 0)
	mustEnsure(t, s, "acct", "eur") // the same again is nil
	mustApply(t, s, credit(1, "acct", "eur", 7_000_000))

	err := s.EnsureAccountCurrency(ctx, "acct", "gbp")
	if !errors.Is(err, ErrCurrencyMismatch) {
		t.Fatalf("EnsureAccountCurrency(gbp) on a eur account = %v, want ErrCurrencyMismatch", err)
	}
	if err == ErrCurrencyMismatch {
		t.Fatal("ErrCurrencyMismatch returned bare; want it wrapped with the account's detail")
	}
	wantBalance(t, s, "acct", "eur", 7_000_000)
	if cur, ok, err := s.Currency(ctx, "acct"); err != nil || !ok || cur != "eur" {
		t.Fatalf("Currency = (%q, %v, %v), want (eur, true, nil)", cur, ok, err)
	}
}

func TestEnsureAccountCurrencyRefusesUnknown(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	for _, c := range []struct{ account, currency string }{
		{"acct", "jpy"}, {"acct", "EUR"}, {"acct", ""}, {"", "eur"},
	} {
		err := s.EnsureAccountCurrency(ctx, c.account, c.currency)
		if err == nil || errors.Is(err, ErrCurrencyMismatch) {
			t.Errorf("EnsureAccountCurrency(%q, %q) = %v, want a refusal that is not a mismatch", c.account, c.currency, err)
		}
	}
	if n := countRows(t, s, "accounts"); n != 0 {
		t.Fatalf("%d account rows after refusals, want 0", n)
	}
	if _, ok, err := s.Currency(ctx, "acct"); ok || err != nil {
		t.Fatalf("Currency after refusals = (%v, %v), want absent", ok, err)
	}
}

// TestMismatchThenCreditRefusedDurably is plan 2's fold sequence (R14):
// the account is in eur, the object names it in gbp, the fold still calls
// ApplyCredit, and the refusal is stored and survives a reopen.
func TestMismatchThenCreditRefusedDurably(t *testing.T) {
	ctx := context.Background()
	path := dbPath(t)
	s := openStore(t, path, OpenOptions{})
	mustEnsure(t, s, "acct", "eur")
	if r := mustApply(t, s, credit(1, "acct", "eur", 5_000_000)); r != (applyResult{true, ""}) {
		t.Fatalf("eur credit = %+v, want applied", r)
	}

	if err := s.EnsureAccountCurrency(ctx, "acct", "gbp"); !errors.Is(err, ErrCurrencyMismatch) {
		t.Fatalf("EnsureAccountCurrency(gbp) = %v, want ErrCurrencyMismatch", err)
	}
	gbp := credit(2, "acct", "gbp", 9_000_000)
	if r := mustApply(t, s, gbp); r != (applyResult{false, RefusedCurrency}) {
		t.Fatalf("gbp credit = %+v, want (false, currency)", r)
	}
	wantBalance(t, s, "acct", "eur", 5_000_000)

	closeStore(t, s)
	s = openStore(t, path, OpenOptions{})
	if isPending(t, s) {
		t.Fatal("reopened in place: pending")
	}
	for i := 0; i < 2; i++ {
		if r := mustApply(t, s, gbp); r != (applyResult{false, RefusedCurrency}) {
			t.Fatalf("replay %d after reopen = %+v, want (false, currency)", i, r)
		}
	}
	wantBalance(t, s, "acct", "eur", 5_000_000)
	if n, refused := creditRows(t, s, gbp.ID); n != 1 || refused != RefusedCurrency {
		t.Fatalf("credits_applied for the gbp entry: %d rows, refused %q; want one, %q", n, refused, RefusedCurrency)
	}
}

// ---- credits ----

func TestApplyCreditOnceByID(t *testing.T) {
	s := openStore(t, dbPath(t), OpenOptions{})
	e := credit(1, "acct", "eur", 2_500_000)
	want := []applyResult{{true, ""}, {false, ""}, {false, ""}}
	for i, w := range want {
		if r := mustApply(t, s, e); r != w {
			t.Fatalf("call %d = %+v, want %+v", i+1, r, w)
		}
	}
	wantBalance(t, s, "acct", "eur", 2_500_000)
	if n, refused := creditRows(t, s, e.ID); n != 1 || refused != "" {
		t.Fatalf("credits_applied: %d rows, refused %q; want one applied row", n, refused)
	}
}

// TestReplaysCommitNothing: a call that changes nothing rolls back, so a
// refold of 90 days of credits is not a commit (and an fsync) per entry.
func TestReplaysCommitNothing(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	mustEnsure(t, s, "acct", "eur")
	mustApply(t, s, credit(1, "acct", "eur", 1))
	mustApply(t, s, credit(2, "acct", "gbp", 1))
	if err := s.RecordRevision(ctx, 3); err != nil {
		t.Fatal(err)
	}
	before := home(t, s).seq
	mustEnsure(t, s, "acct", "eur")
	mustApply(t, s, credit(1, "acct", "eur", 1))
	mustApply(t, s, credit(2, "acct", "gbp", 1))
	if err := s.RecordRevision(ctx, 3); err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureAccountCurrency(ctx, "acct", "gbp"); !errors.Is(err, ErrCurrencyMismatch) {
		t.Fatal(err)
	}
	if got := home(t, s).seq; got != before {
		t.Fatalf("write_seq %d -> %d across calls that change nothing, want unchanged", before, got)
	}
}

func TestApplyCreditNegative(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	mustApply(t, s, credit(1, "acct", "usd", 3_000_000))
	if r := mustApply(t, s, credit(2, "acct", "usd", -5_000_000)); r != (applyResult{true, ""}) {
		t.Fatalf("correction = %+v, want applied", r)
	}
	wantBalance(t, s, "acct", "usd", -2_000_000)
	b, ok, err := s.Available(ctx, "acct")
	if err != nil || !ok || b != (Balance{Currency: "usd", Available: -2_000_000}) {
		t.Fatalf("Available = (%+v, %v, %v), want usd -2000000", b, ok, err)
	}
}

func TestApplyCreditCreatesAccount(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	if _, ok, err := s.Currency(ctx, "acct"); ok || err != nil {
		t.Fatalf("Currency before = (%v, %v), want absent", ok, err)
	}
	if r := mustApply(t, s, credit(1, "acct", "gbp", 4_000_000)); r != (applyResult{true, ""}) {
		t.Fatalf("first credit = %+v, want applied", r)
	}
	wantBalance(t, s, "acct", "gbp", 4_000_000)
	if cur, ok, err := s.Currency(ctx, "acct"); err != nil || !ok || cur != "gbp" {
		t.Fatalf("Currency = (%q, %v, %v), want (gbp, true, nil)", cur, ok, err)
	}
	// The account is now fixed: a different currency is a mismatch.
	if err := s.EnsureAccountCurrency(ctx, "acct", "eur"); !errors.Is(err, ErrCurrencyMismatch) {
		t.Fatalf("EnsureAccountCurrency(eur) = %v, want ErrCurrencyMismatch", err)
	}
}

// TestApplyCreditWrongCurrencyRefusedOnce (Review Focus 5): a wrong-currency
// entry is refused once and never retried.
func TestApplyCreditWrongCurrencyRefusedOnce(t *testing.T) {
	s := openStore(t, dbPath(t), OpenOptions{})
	mustApply(t, s, credit(1, "acct", "eur", 10_000_000))
	wrong := credit(2, "acct", "gbp", 3_000_000)
	for i := 0; i < 3; i++ {
		if r := mustApply(t, s, wrong); r != (applyResult{false, RefusedCurrency}) {
			t.Fatalf("call %d = %+v, want (false, currency)", i+1, r)
		}
	}
	wantBalance(t, s, "acct", "eur", 10_000_000)
	if n, refused := creditRows(t, s, wrong.ID); n != 1 || refused != RefusedCurrency {
		t.Fatalf("credits_applied: %d rows, refused %q; want one, %q", n, refused, RefusedCurrency)
	}
	// Never retried: even with the account's currency changed behind the
	// store's back (which nothing in the store does), the replay returns the
	// stored refusal and applies nothing. Only the stored row decides.
	rawExec(t, s, `UPDATE accounts SET currency = 'gbp' WHERE account = 'acct'`)
	if r := mustApply(t, s, wrong); r != (applyResult{false, RefusedCurrency}) {
		t.Fatalf("replay after the currency moved = %+v, want the stored (false, currency)", r)
	}
	wantBalance(t, s, "acct", "gbp", 10_000_000)
}

// TestApplyCreditAfterRestore (Review Focus 5): restore a copy taken before
// two of four entries applied, replay all four, and exactly the missing two
// apply.
func TestApplyCreditAfterRestore(t *testing.T) {
	path := dbPath(t)
	a, b := credit(1, "acct", "eur", 1_000_000), credit(2, "acct", "eur", 20_000_000)
	c, d := credit(3, "acct", "eur", 300_000_000), credit(4, "acct", "eur", -4_000)
	sum := a.Amount + b.Amount + c.Amount + d.Amount

	s := openStore(t, path, OpenOptions{})
	mustApply(t, s, a)
	mustApply(t, s, b)
	closeStore(t, s)
	aside := filepath.Join(t.TempDir(), "aside.db")
	copyFile(t, path, aside)
	copyFile(t, path+".home", aside+".home")

	s = openStore(t, path, OpenOptions{})
	mustApply(t, s, c)
	mustApply(t, s, d)
	wantBalance(t, s, "acct", "eur", sum)
	closeStore(t, s)

	placeDB(t, aside, path)
	copyFile(t, aside+".home", path+".home")
	s = openStore(t, path, OpenOptions{})
	if isPending(t, s) {
		t.Fatal("test setup: the copy with its own sidecar should not be pending")
	}
	wantBalance(t, s, "acct", "eur", a.Amount+b.Amount)
	got := map[string]applyResult{}
	for _, e := range []CreditEntry{a, b, c, d} {
		got[e.ID] = mustApply(t, s, e)
	}
	want := map[string]applyResult{a.ID: {false, ""}, b.ID: {false, ""}, c.ID: {true, ""}, d.ID: {true, ""}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("replay after restore = %v, want %v", got, want)
	}
	wantBalance(t, s, "acct", "eur", sum)
	for _, e := range []CreditEntry{a, b, c, d} {
		if r := mustApply(t, s, e); r.applied {
			t.Fatalf("second replay applied %s", e.ID)
		}
	}
	wantBalance(t, s, "acct", "eur", sum)
}

func TestApplyCreditAcrossReopen(t *testing.T) {
	path := dbPath(t)
	s := openStore(t, path, OpenOptions{})
	a := credit(1, "acct", "usd", 1_500_000)
	mustApply(t, s, a)
	closeStore(t, s)

	s = openStore(t, path, OpenOptions{})
	if r := mustApply(t, s, a); r != (applyResult{false, ""}) {
		t.Fatalf("replay after reopen = %+v, want (false, \"\")", r)
	}
	if r := mustApply(t, s, credit(2, "acct", "usd", 500_000)); !r.applied {
		t.Fatal("a new entry after reopen was not applied")
	}
	wantBalance(t, s, "acct", "usd", 2_000_000)
}

// TestApplyCreditRefusesMalformed: a malformed entry is an error and
// records nothing, not even the account.
func TestApplyCreditRefusesMalformed(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	good := credit(1, "acct", "eur", 1_000_000)
	bad := map[string]func(e *CreditEntry){
		"empty id":          func(e *CreditEntry) { e.ID = "" },
		"short id":          func(e *CreditEntry) { e.ID = e.ID[1:] },
		"long id":           func(e *CreditEntry) { e.ID += "0" },
		"upper-case id":     func(e *CreditEntry) { e.ID = strings.Repeat("A", 32) },
		"non-hex id":        func(e *CreditEntry) { e.ID = strings.Repeat("g", 32) },
		"id with newline":   func(e *CreditEntry) { e.ID = e.ID[:31] + "\n" },
		"unknown currency":  func(e *CreditEntry) { e.Currency = "jpy" },
		"upper currency":    func(e *CreditEntry) { e.Currency = "EUR" },
		"empty currency":    func(e *CreditEntry) { e.Currency = "" },
		"empty account":     func(e *CreditEntry) { e.Account = "" },
		"over the maximum":  func(e *CreditEntry) { e.Amount = MaxAmount + 1 },
		"under the minimum": func(e *CreditEntry) { e.Amount = -MaxAmount - 1 },
		"min int64":         func(e *CreditEntry) { e.Amount = math.MinInt64 },
		"zero time":         func(e *CreditEntry) { e.At = time.Time{} },
	}
	for name, mutate := range bad {
		t.Run(name, func(t *testing.T) {
			e := good
			mutate(&e)
			applied, refused, err := s.ApplyCredit(ctx, e)
			if err == nil || applied || refused != "" {
				t.Fatalf("ApplyCredit = (%v, %q, %v), want an error", applied, refused, err)
			}
			if n := countRows(t, s, "credits_applied") + countRows(t, s, "accounts"); n != 0 {
				t.Fatalf("%d rows after a malformed entry, want none", n)
			}
		})
	}
	// The limits themselves are accepted.
	for i, amount := range []Micro{MaxAmount, -MaxAmount, 0} {
		if r := mustApply(t, s, credit(10+i, "acct", "eur", amount)); !r.applied {
			t.Fatalf("amount %d not applied", amount)
		}
	}
	wantBalance(t, s, "acct", "eur", 0)
}

// TestApplyCreditAtomic: the id and the amount land in one transaction. A
// balance that cannot take the amount fails the whole call, and the id is
// not recorded, so the next fold retries it.
func TestApplyCreditAtomic(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	mustApply(t, s, credit(1, "acct", "eur", 1))
	rawExec(t, s, `UPDATE accounts SET balance = ? WHERE account = 'acct'`, int64(math.MaxInt64-10))
	e := credit(2, "acct", "eur", MaxAmount)
	applied, refused, err := s.ApplyCredit(ctx, e)
	if err == nil || applied || refused != "" {
		t.Fatalf("ApplyCredit overflowing the balance = (%v, %q, %v), want an error", applied, refused, err)
	}
	if n, _ := creditRows(t, s, e.ID); n != 0 {
		t.Fatal("the id was recorded though its amount was not added")
	}
	wantBalance(t, s, "acct", "eur", math.MaxInt64-10)

	// Once the balance can take it, the same entry applies.
	rawExec(t, s, `UPDATE accounts SET balance = 0 WHERE account = 'acct'`)
	if r := mustApply(t, s, e); !r.applied {
		t.Fatal("the entry did not apply once the balance could take it")
	}
	wantBalance(t, s, "acct", "eur", MaxAmount)
}

// TestCreditsWhilePending (R2, R6): while restore-pending every credit,
// currency and revision write is ErrRestorePending, replays included, and
// changes nothing; reads still answer. After ConfirmRestore the stored
// outcomes come back and a new entry applies.
func TestCreditsWhilePending(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	a, b, c := credit(1, "acct", "eur", 4_000_000), credit(2, "acct", "gbp", 1), credit(3, "acct", "eur", 1_000_000)
	mustApply(t, s, a)
	mustApply(t, s, b)
	if err := s.RecordRevision(ctx, 3); err != nil {
		t.Fatal(err)
	}
	if err := s.SetRestorePending(ctx); err != nil {
		t.Fatal(err)
	}
	before := home(t, s).seq
	for _, e := range []CreditEntry{a, b, c} {
		applied, refused, err := s.ApplyCredit(ctx, e)
		if !errors.Is(err, ErrRestorePending) || applied || refused != "" {
			t.Fatalf("ApplyCredit(%s) while pending = (%v, %q, %v), want ErrRestorePending", e.ID, applied, refused, err)
		}
	}
	if err := s.RecordRevision(ctx, 4); !errors.Is(err, ErrRestorePending) {
		t.Fatalf("RecordRevision while pending = %v, want ErrRestorePending", err)
	}
	if err := s.EnsureAccountCurrency(ctx, "acct", "eur"); !errors.Is(err, ErrRestorePending) {
		t.Fatalf("EnsureAccountCurrency while pending = %v, want ErrRestorePending", err)
	}
	if got := home(t, s).seq; got != before {
		t.Fatalf("write_seq %d -> %d while pending", before, got)
	}
	if bal, ok, err := s.Available(ctx, "acct"); err != nil || !ok || bal.Available != 4_000_000 {
		t.Fatalf("Available while pending = (%+v, %v, %v)", bal, ok, err)
	}
	if rev, err := s.SeenRevision(ctx); err != nil || rev != 3 {
		t.Fatalf("SeenRevision while pending = %d, %v; want 3", rev, err)
	}

	if err := s.ConfirmRestore(ctx); err != nil {
		t.Fatal(err)
	}
	got := []applyResult{mustApply(t, s, a), mustApply(t, s, b), mustApply(t, s, c)}
	want := []applyResult{{false, ""}, {false, RefusedCurrency}, {true, ""}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("after confirm = %v, want %v", got, want)
	}
	wantBalance(t, s, "acct", "eur", 5_000_000)
}

// ---- the seen revision ----

func TestRecordRevisionRefusesRollback(t *testing.T) {
	ctx := context.Background()
	path := dbPath(t)
	s := openStore(t, path, OpenOptions{})
	seen := func(want uint64) {
		t.Helper()
		got, err := s.SeenRevision(ctx)
		if err != nil || got != want {
			t.Fatalf("SeenRevision = %d, %v; want %d", got, err, want)
		}
	}
	seen(0)
	if err := s.RecordRevision(ctx, 5); err != nil {
		t.Fatal(err)
	}
	err := s.RecordRevision(ctx, 4)
	if !errors.Is(err, ErrRevisionRollback) {
		t.Fatalf("RecordRevision(4) after 5 = %v, want ErrRevisionRollback", err)
	}
	seen(5)
	for _, rev := range []uint64{5, 6} {
		if err := s.RecordRevision(ctx, rev); err != nil {
			t.Fatalf("RecordRevision(%d) = %v, want nil", rev, err)
		}
	}
	seen(6)
	if err := s.RecordRevision(ctx, math.MaxInt64+1); err == nil || errors.Is(err, ErrRevisionRollback) {
		t.Fatalf("RecordRevision(2^63) = %v, want a refusal", err)
	}
	seen(6)

	closeStore(t, s)
	s = openStore(t, path, OpenOptions{})
	seen(6)
	if err := s.RecordRevision(ctx, 5); !errors.Is(err, ErrRevisionRollback) {
		t.Fatalf("RecordRevision(5) after reopen = %v, want ErrRevisionRollback", err)
	}
	if err := s.RecordRevision(ctx, 7); err != nil {
		t.Fatal(err)
	}
	seen(7)
}

// ---- available ----

func TestAvailableSubtractsOpenHolds(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	if b, ok, err := s.Available(ctx, "acct"); ok || err != nil || b != (Balance{}) {
		t.Fatalf("Available of an absent account = (%+v, %v, %v), want zero, false", b, ok, err)
	}
	mustApply(t, s, credit(1, "acct", "eur", 10_000_000))
	mustApply(t, s, credit(2, "other", "eur", 50_000_000))
	insertTestHold(t, s, "req-1", "acct", "eur", 2_000_000)
	insertTestHold(t, s, "req-2", "acct", "eur", 500_000)
	insertTestHold(t, s, "req-3", "other", "eur", 7_000_000)

	b, ok, err := s.Available(ctx, "acct")
	if err != nil || !ok || b != (Balance{Currency: "eur", Available: 7_500_000}) {
		t.Fatalf("Available = (%+v, %v, %v), want eur 7500000", b, ok, err)
	}
	wantBalance(t, s, "acct", "eur", 10_000_000) // holds do not move the balance

	insertTestHold(t, s, "req-4", "acct", "eur", 9_000_000)
	b, _, err = s.Available(ctx, "acct")
	if err != nil || b.Available != -1_500_000 {
		t.Fatalf("Available with holds above the balance = (%+v, %v), want -1500000", b, err)
	}
}
