package console

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	inferencestore "github.com/carlosframework/platform/internal/inference/store"
	sqlite "modernc.org/sqlite"
)

var inferenceTables = []string{"inference_apps", "inference_aliases", "inference_prices",
	"inference_credits", "inference_accounts", "inference_publish"}

// inferenceTestAccount creates an account and returns it.
func inferenceTestAccount(t *testing.T, s *Store) *Account {
	t.Helper()
	id := testAccountID()
	sqid := fmt.Sprintf("inf%d", id)
	if err := s.CreateAccount(id, sqid, sqid, "owner@example.com", time.Unix(1_700_000_000, 0)); err != nil {
		t.Fatal(err)
	}
	return &Account{ID: id, Sqid: sqid}
}

// inferenceBilling sets the account's billing currency through billing's
// own writer, as a first purchase would.
func inferenceBilling(t *testing.T, s *Store, acct *Account, currency string) {
	t.Helper()
	if err := s.SetBillingCustomer(acct.ID, "cus_"+acct.Sqid, time.Unix(1_700_000_000, 0), currency); err != nil {
		t.Fatal(err)
	}
}

// inferenceCreditOnce reads the billing currency, as the door does, then
// runs insertInferenceCreditTx in its own transaction and commits.
func inferenceCreditOnce(t *testing.T, s *Store, acct *Account, amount inferencestore.Micro, currency string) (inferenceCredit, error) {
	t.Helper()
	billing := ""
	b, err := s.BillingAccount(acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	if b != nil {
		billing = b.Currency
	}
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	c, err := insertInferenceCreditTx(ctx, tx, inferenceCreditIn{AccountSqid: acct.Sqid, Amount: amount,
		Currency: currency, Operator: "ops@example.com", Note: "test"}, billing, time.Unix(1_700_000_100, 123))
	if err != nil {
		return c, err
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return c, nil
}

func inferenceCount(t *testing.T, s *Store, q string, args ...any) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// inferenceRowBytes renders every column of the rows q returns, so a test
// can show a row unchanged byte for byte.
func inferenceRowBytes(t *testing.T, s *Store, q string, args ...any) string {
	t.Helper()
	rows, err := s.db.Query(q, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		for i, c := range cols {
			fmt.Fprintf(&b, "%s=%#v;", c, vals[i])
		}
		b.WriteString("\n")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestMigrateInferenceIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "console.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	acct := inferenceTestAccount(t, s)
	if _, err := inferenceCreditOnce(t, s, acct, 1_000_000, "usd"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE inference_publish SET revision = 7, publish_due = 2`); err != nil {
		t.Fatal(err)
	}
	if err := s.migrateInference(); err != nil {
		t.Fatalf("second migrateInference: %v", err)
	}
	s.Close()

	s, err = Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s.Close()
	for _, name := range inferenceTables {
		if n := inferenceCount(t, s, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, name); n != 1 {
			t.Errorf("table %s: %d after reopening, want 1", name, n)
		}
	}
	if n := inferenceCount(t, s, `SELECT count(*) FROM inference_publish`); n != 1 {
		t.Fatalf("inference_publish has %d rows, want exactly 1", n)
	}
	st, err := s.inferencePublishStateContext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if st.Revision != 7 || st.PublishDue != 2 {
		t.Errorf("publish state after reopen = %+v, want revision 7 and publish_due 2 kept", st)
	}
	if n := inferenceCount(t, s, `SELECT count(*) FROM inference_credits`); n != 1 {
		t.Errorf("credits after reopen = %d, want 1", n)
	}
	if _, err := s.db.Exec(`INSERT INTO inference_publish (id) VALUES (2)`); err == nil {
		t.Error("a second inference_publish row was accepted; the CHECK keeps it to one")
	}
}

// TestMigrateInferenceRowsRoundTrip pins the reads later tasks build on.
func TestMigrateInferenceRowsRoundTrip(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	acct := inferenceTestAccount(t, s)
	now := time.Unix(1_700_000_000, 0)
	for _, app := range []string{"shop", "blog", "bare"} {
		if _, err := s.CreateAppIn(acct.ID, app, "owner@example.com", now); err != nil {
			t.Fatal(err)
		}
	}
	shop := inferenceAppLifetime(t, s, acct.ID, "shop")
	blog := inferenceAppLifetime(t, s, acct.ID, "blog")
	inferenceInsertApp(t, s, shop, acct.ID, "shop", 1, inferencePhaseDone,
		`[{"generation":"0123456789abcdef","hash":"`+strings.Repeat("a", 64)+`","issued_at":5,"retire_after":0}]`)
	inferenceInsertApp(t, s, blog, acct.ID, "blog", 0, inferencePhaseConfig, `[]`)

	row, lt, err := s.inferenceAppByName(ctx, acct.ID, "shop")
	if err != nil || row == nil || lt != shop {
		t.Fatalf("inferenceAppByName(shop) = %+v, %q, %v; want the row at %q", row, lt, err, shop)
	}
	if row.Sqid != acct.Sqid || !row.Enabled || row.Phase != inferencePhaseDone || len(row.Credentials) != 1 ||
		row.Credentials[0].Generation != "0123456789abcdef" || row.Credentials[0].IssuedAt != 5 {
		t.Errorf("shop row = %+v", row)
	}
	if row, lt, err := s.inferenceAppByName(ctx, acct.ID, "bare"); err != nil || row != nil || lt == "" {
		t.Errorf("inferenceAppByName(bare) = %+v, %q, %v; want no row and the live lifetime", row, lt, err)
	}
	if row, lt, err := s.inferenceAppByName(ctx, acct.ID, "nope"); err != nil || row != nil || lt != "" {
		t.Errorf("inferenceAppByName(nope) = %+v, %q, %v; want nothing", row, lt, err)
	}
	if err := s.claimRawTrashAppRow(context.Background(), acct.ID, "shop", now); err != nil {
		t.Fatal(err)
	}
	if row, lt, err := s.inferenceAppByName(ctx, acct.ID, "shop"); err != nil || row != nil || lt != "" {
		t.Errorf("inferenceAppByName(trashed shop) = %+v, %q, %v; want no live app", row, lt, err)
	}

	notDone, err := s.inferenceAppsNotDone(ctx)
	if err != nil || len(notDone) != 1 || notDone[0].Lifetime != blog {
		t.Errorf("inferenceAppsNotDone = %+v, %v; want blog only", notDone, err)
	}
	enabled, err := s.inferenceEnabledApps(ctx)
	if err != nil || len(enabled) != 1 || enabled[0].Lifetime != shop {
		t.Errorf("inferenceEnabledApps = %+v, %v; want shop only (the projection's join decides liveness)", enabled, err)
	}
}

func inferenceAppLifetime(t *testing.T, s *Store, accountID int64, app string) string {
	t.Helper()
	var lt string
	if err := s.db.QueryRow(`SELECT lifetime FROM apps WHERE account_id = ? AND app = ?`, accountID, app).Scan(&lt); err != nil || lt == "" {
		t.Fatalf("lifetime of %s: %q, %v", app, lt, err)
	}
	return lt
}

func inferenceInsertApp(t *testing.T, s *Store, lifetime string, accountID int64, app string, enabled int, phase, creds string) {
	t.Helper()
	if _, err := s.db.Exec(`INSERT INTO inference_apps (lifetime, account_id, app, enabled, incarnation, credentials, op, phase)
VALUES (?, ?, ?, ?, '00112233445566ff', ?, 1, ?)`, lifetime, accountID, app, enabled, creds, phase); err != nil {
		t.Fatal(err)
	}
}

func TestInferenceTablesClassified(t *testing.T) {
	s := openGatedStore(t)
	present, err := claimSQLCensus(s.bootDB(), claimSQLTables)
	if err != nil {
		t.Fatal(err)
	}
	apps, ok := present["inference_apps"]
	if !ok || apps.NonApp != "" || apps.Account != "account_id" || apps.App != "app" ||
		apps.Sqid != "" || apps.AppID != "" || apps.Refuse != "" || apps.PurgeMonotone != "" || apps.Via != nil {
		t.Errorf("inference_apps classified as %+v (present %v); want gated on account_id and app, as plan_lapse_items", apps, ok)
	}
	for _, name := range inferenceTables[1:] {
		if sp, ok := present[name]; !ok || sp.NonApp == "" {
			t.Errorf("%s classified as %+v (present %v), want NonApp", name, sp, ok)
		}
	}
	if claimWriterReasons["sql/inference_apps"] == "" {
		t.Error("claimWriterReasons has no reason for sql/inference_apps")
	}
}

func TestInferenceCreditFirstFixesCurrency(t *testing.T) {
	s := openTestStore(t)

	// Billing eur and no -currency: the first credit takes eur.
	a := inferenceTestAccount(t, s)
	inferenceBilling(t, s, a, "eur")
	c, err := inferenceCreditOnce(t, s, a, 5_000_000, "")
	if err != nil {
		t.Fatal(err)
	}
	if c.Currency != "eur" || !validInferenceCreditID(c.ID) || c.Amount != 5_000_000 || c.ImportedFrom != 0 {
		t.Errorf("first credit = %+v, want eur", c)
	}
	inferenceAssertStored(t, s, c.ID, a.Sqid, 5_000_000, "eur")
	if got := inferenceRowBytes(t, s, `SELECT account_sqid, currency FROM inference_accounts`); got != fmt.Sprintf("account_sqid=%q;currency=\"eur\";\n", a.Sqid) {
		t.Errorf("inference_accounts = %s", got)
	}

	// Then -currency usd: refused, naming the fixed currency, nothing written.
	before := inferenceRowBytes(t, s, `SELECT * FROM inference_credits ORDER BY id`) +
		inferenceRowBytes(t, s, `SELECT * FROM inference_accounts ORDER BY account_sqid`)
	_, err = inferenceCreditOnce(t, s, a, 1_000_000, "usd")
	var ce *inferenceCurrencyError
	if !errors.Is(err, errInferenceCurrencyFixed) || !errors.As(err, &ce) || ce.Currency != "eur" {
		t.Fatalf("-currency usd on an eur account: %v, want errInferenceCurrencyFixed naming eur", err)
	}
	after := inferenceRowBytes(t, s, `SELECT * FROM inference_credits ORDER BY id`) +
		inferenceRowBytes(t, s, `SELECT * FROM inference_accounts ORDER BY account_sqid`)
	if before != after {
		t.Errorf("a refused credit wrote:\nbefore %s\nafter  %s", before, after)
	}
	// Naming the fixed currency, or none, is fine.
	// Negative entries (corrections) keep their sign in the row.
	for _, tc := range []struct {
		cur    string
		amount inferencestore.Micro
	}{{"eur", -750_000}, {"", -1}} {
		c, err := inferenceCreditOnce(t, s, a, tc.amount, tc.cur)
		if err != nil || c.Currency != "eur" {
			t.Fatalf("credit with -currency %q = %+v, %v; want eur", tc.cur, c, err)
		}
		inferenceAssertStored(t, s, c.ID, a.Sqid, int64(tc.amount), "eur")
	}

	// No billing currency and no -currency: refused, nothing written.
	b := inferenceTestAccount(t, s)
	if _, err := inferenceCreditOnce(t, s, b, 1_000_000, ""); !errors.Is(err, errInferenceCurrencyNeeded) {
		t.Fatalf("no currency anywhere: %v, want errInferenceCurrencyNeeded", err)
	}
	if n := inferenceCount(t, s, `SELECT count(*) FROM inference_accounts WHERE account_sqid = ?`, b.Sqid) +
		inferenceCount(t, s, `SELECT count(*) FROM inference_credits WHERE account_sqid = ?`, b.Sqid); n != 0 {
		t.Errorf("a refused first credit left %d rows", n)
	}
	// An unoffered currency, requested or inherited, is refused.
	if _, err := inferenceCreditOnce(t, s, b, 1_000_000, "jpy"); !errors.Is(err, errInferenceCurrencyUnoffered) {
		t.Errorf("-currency jpy: %v, want errInferenceCurrencyUnoffered", err)
	}

	// -currency gbp against billing eur on a fresh account: gbp, and the
	// billing row is unchanged byte for byte (spec §8.1: never written).
	g := inferenceTestAccount(t, s)
	inferenceBilling(t, s, g, "eur")
	billingBefore := inferenceRowBytes(t, s, `SELECT * FROM billing_accounts WHERE account_id = ?`, g.ID)
	if billingBefore == "" {
		t.Fatal("no billing row to compare")
	}
	c, err = inferenceCreditOnce(t, s, g, 2_500_000, "gbp")
	if err != nil || c.Currency != "gbp" {
		t.Fatalf("-currency gbp on a billing-eur account = %+v, %v; want gbp", c, err)
	}
	inferenceAssertStored(t, s, c.ID, g.Sqid, 2_500_000, "gbp")
	if got := inferenceRowBytes(t, s, `SELECT * FROM billing_accounts WHERE account_id = ?`, g.ID); got != billingBefore {
		t.Errorf("billing_accounts changed:\nbefore %s\nafter  %s", billingBefore, got)
	}
	c, err = inferenceCreditOnce(t, s, g, 1, "")
	if err != nil || c.Currency != "gbp" {
		t.Fatalf("second credit with no -currency = %+v, %v; want the fixed gbp, not billing's eur", c, err)
	}
	inferenceAssertStored(t, s, c.ID, g.Sqid, 1, "gbp")
}

// inferenceAssertStored reads the committed credit row back by id and
// checks every column against literals: what the table holds is what the
// projection signs, so the returned struct alone proves nothing. operator,
// note and created_at are inferenceCreditOnce's fixed inputs; created_at is
// time.Unix(1_700_000_100, 123) to the nanosecond.
func inferenceAssertStored(t *testing.T, s *Store, id, wantSqid string, wantAmount int64, wantCurrency string) {
	t.Helper()
	var gotID, sqid, currency, operator, note string
	var amount, createdAt, importedFrom int64
	err := s.db.QueryRow(`SELECT id, account_sqid, amount, currency, operator, note, created_at, imported_from
FROM inference_credits WHERE id = ?`, id).Scan(&gotID, &sqid, &amount, &currency, &operator, &note, &createdAt, &importedFrom)
	if err != nil {
		t.Fatalf("credit %s not stored: %v", id, err)
	}
	if gotID != id || sqid != wantSqid || amount != wantAmount || currency != wantCurrency ||
		operator != "ops@example.com" || note != "test" || createdAt != 1_700_000_100_000_000_123 || importedFrom != 0 {
		t.Errorf("stored credit = id %q account %q amount %d currency %q operator %q note %q created_at %d imported_from %d;\n"+
			"want id %q account %q amount %d currency %q operator \"ops@example.com\" note \"test\" created_at 1700000100000000123 imported_from 0",
			gotID, sqid, amount, currency, operator, note, createdAt, importedFrom, id, wantSqid, wantAmount, wantCurrency)
	}
}

// inferenceStmtLog records every statement text a connection is handed
// while on.
type inferenceStmtLog struct {
	mu sync.Mutex
	on bool
	qs []string
}

func (l *inferenceStmtLog) add(q string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.on {
		l.qs = append(l.qs, q)
	}
}

func (l *inferenceStmtLog) set(on bool) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.on = on
	out := l.qs
	l.qs = nil
	return out
}

type inferenceRecConnector struct {
	d   *sqlite.Driver
	dsn string
	log *inferenceStmtLog
}

func (k inferenceRecConnector) Driver() driver.Driver { return k.d }

func (k inferenceRecConnector) Connect(context.Context) (driver.Conn, error) {
	raw, err := k.d.Open(k.dsn)
	if err != nil {
		return nil, err
	}
	inner, ok := raw.(claimInnerConn)
	if !ok {
		raw.Close()
		return nil, errors.New("sqlite connection lacks the context interfaces")
	}
	return &inferenceRecConn{claimInnerConn: inner, log: k.log}, nil
}

// inferenceRecConn is a sqlite connection that logs every statement it
// prepares, executes or queries.
type inferenceRecConn struct {
	claimInnerConn
	log *inferenceStmtLog
}

func (c *inferenceRecConn) Prepare(q string) (driver.Stmt, error) {
	c.log.add(q)
	return c.claimInnerConn.Prepare(q)
}

func (c *inferenceRecConn) PrepareContext(ctx context.Context, q string) (driver.Stmt, error) {
	c.log.add(q)
	return c.claimInnerConn.PrepareContext(ctx, q)
}

func (c *inferenceRecConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	c.log.add(q)
	return c.claimInnerConn.ExecContext(ctx, q, args)
}

func (c *inferenceRecConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	c.log.add(q)
	return c.claimInnerConn.QueryContext(ctx, q, args)
}

func TestInferenceCreditNeverWritesBilling(t *testing.T) {
	log := &inferenceStmtLog{}
	db := sql.OpenDB(inferenceRecConnector{d: &sqlite.Driver{}, dsn: filepath.Join(t.TempDir(), "console.db"), log: log})
	db.SetMaxOpenConns(1)
	s := newStore(db)
	t.Cleanup(func() { s.Close() })
	if err := s.migrate(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, tc := range []struct {
		name, billing, currency string
	}{
		{"first credit takes billing's currency", "eur", ""},
		{"first credit names its own", "eur", "gbp"},
		{"first credit with no billing row", "", "usd"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			acct := inferenceTestAccount(t, s)
			if tc.billing != "" {
				inferenceBilling(t, s, acct, tc.billing)
			}
			for i := range 2 { // the first credit fixes the currency; the second reads it
				billing := ""
				if b, err := s.BillingAccount(acct.ID); err != nil {
					t.Fatal(err)
				} else if b != nil {
					billing = b.Currency
				}
				log.set(true)
				tx, err := s.db.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				_, err = insertInferenceCreditTx(ctx, tx, inferenceCreditIn{AccountSqid: acct.Sqid, Amount: 1_000_000,
					Currency: tc.currency}, billing, time.Now())
				if err == nil {
					err = tx.Commit()
				} else {
					tx.Rollback()
				}
				qs := log.set(false)
				if err != nil {
					t.Fatalf("credit %d: %v", i, err)
				}
				sawCredit := false
				for _, q := range qs {
					if strings.Contains(strings.ToLower(q), "billing_accounts") {
						t.Errorf("credit %d ran a statement naming billing_accounts inside its transaction: %s", i, q)
					}
					sawCredit = sawCredit || strings.Contains(q, "INSERT INTO inference_credits")
				}
				if !sawCredit {
					t.Fatalf("credit %d: the recorder saw no credit insert (%d statements); it is not recording", i, len(qs))
				}
			}
		})
	}
}

func TestInferenceCreditRefusedWhileBehind(t *testing.T) {
	s := openTestStore(t)
	acct := inferenceTestAccount(t, s)
	inferenceBilling(t, s, acct, "usd")
	if _, err := s.db.Exec(`UPDATE inference_publish SET behind_since = 1700000000, behind_seen_at = 1700000000`); err != nil {
		t.Fatal(err)
	}
	if _, err := inferenceCreditOnce(t, s, acct, 1_000_000, ""); !errors.Is(err, errInferenceBehind) {
		t.Fatalf("credit while behind: %v, want errInferenceBehind", err)
	}
	if n := inferenceCount(t, s, `SELECT count(*) FROM inference_credits`) + inferenceCount(t, s, `SELECT count(*) FROM inference_accounts`); n != 0 {
		t.Errorf("a credit refused while behind left %d rows; the currency must not be fixed either", n)
	}
	if _, err := s.db.Exec(`UPDATE inference_publish SET behind_since = 0`); err != nil {
		t.Fatal(err)
	}
	if c, err := inferenceCreditOnce(t, s, acct, 1_000_000, ""); err != nil || c.Currency != "usd" {
		t.Errorf("credit after recover = %+v, %v", c, err)
	}
}

func TestInferenceCreditID(t *testing.T) {
	hex32 := regexp.MustCompile(`^[0-9a-f]{32}$`)
	seen := make(map[string]bool, 10_000)
	for range 10_000 {
		id, err := newInferenceCreditID()
		if err != nil {
			t.Fatal(err)
		}
		if !hex32.MatchString(id) {
			t.Fatalf("credit id %q is not 32 lowercase hex", id)
		}
		if seen[id] {
			t.Fatalf("duplicate credit id %q", id)
		}
		seen[id] = true
	}

	s := openTestStore(t)
	insert := func(id string) error {
		_, err := s.db.Exec(`INSERT INTO inference_credits (id, account_sqid, amount, currency, created_at) VALUES (?, 'k3x9a', 1, 'usd', 1)`, id)
		return err
	}
	for _, id := range []string{strings.Repeat("a", 31), strings.Repeat("a", 33), strings.Repeat("A", 32), strings.Repeat("g", 32), ""} {
		if err := insert(id); err == nil {
			t.Errorf("id %q passed the table's CHECK", id)
		}
	}
	if err := insert(strings.Repeat("a", 32)); err != nil {
		t.Errorf("a 32-hex id failed the CHECK: %v", err)
	}

	// The Go-side shape check refuses the same before the table does.
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	err = insertInferenceCreditRowTx(ctx, tx, inferenceCredit{ID: strings.Repeat("b", 31), AccountSqid: "k3x9a",
		Amount: 1, Currency: "usd", CreatedAt: time.Unix(1, 0)})
	if !errors.Is(err, errInferenceCreditShape) {
		t.Errorf("31-character id through insertInferenceCreditRowTx: %v, want errInferenceCreditShape", err)
	}
}

func TestInferenceCreditBounds(t *testing.T) {
	s := openTestStore(t)
	acct := inferenceTestAccount(t, s)
	const maxAmt = inferencestore.Micro(1_000_000_000_000)
	for _, tc := range []struct {
		amount inferencestore.Micro
		want   error
	}{
		{0, errInferenceAmountZero},
		{maxAmt + 1, errInferenceAmountTooLarge},
		{-(maxAmt + 1), errInferenceAmountTooLarge},
	} {
		if _, err := inferenceCreditOnce(t, s, acct, tc.amount, "usd"); !errors.Is(err, tc.want) {
			t.Errorf("amount %d: %v, want %v", tc.amount, err, tc.want)
		}
	}
	if n := inferenceCount(t, s, `SELECT count(*) FROM inference_credits`) + inferenceCount(t, s, `SELECT count(*) FROM inference_accounts`); n != 0 {
		t.Errorf("refused amounts left %d rows", n)
	}
	for _, m := range []inferencestore.Micro{maxAmt, -maxAmt, 1, -1} {
		if _, err := inferenceCreditOnce(t, s, acct, m, "usd"); err != nil {
			t.Errorf("amount %d refused: %v", m, err)
		}
	}
	// The table holds the same bounds.
	for _, m := range []int64{0, int64(maxAmt) + 1, -int64(maxAmt) - 1} {
		if _, err := s.db.Exec(`INSERT INTO inference_credits (id, account_sqid, amount, currency, created_at) VALUES (?, 'k3x9a', ?, 'usd', 1)`,
			strings.Repeat("c", 32), m); err == nil {
			t.Errorf("amount %d passed the table's CHECK", m)
		}
	}
}

// TestInferenceCreditCreatedAtRoundTrips: created_at holds the credit's
// time to the nanosecond (preflight F21).
func TestInferenceCreditCreatedAtRoundTrips(t *testing.T) {
	s := openTestStore(t)
	acct := inferenceTestAccount(t, s)
	c, err := inferenceCreditOnce(t, s, acct, 1, "usd")
	if err != nil {
		t.Fatal(err)
	}
	var stamp int64
	if err := s.db.QueryRow(`SELECT created_at FROM inference_credits WHERE id = ?`, c.ID).Scan(&stamp); err != nil {
		t.Fatal(err)
	}
	if want := time.Unix(1_700_000_100, 123); !inferenceCreditAt(stamp).Equal(want) || !c.CreatedAt.Equal(want) {
		t.Errorf("created_at %d reads as %v (credit %v), want %v", stamp, inferenceCreditAt(stamp), c.CreatedAt, want)
	}
}

func TestInferenceDeleteOrphans(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	acct := inferenceTestAccount(t, s)
	now := time.Unix(1_700_000_000, 0)
	for _, app := range []string{"live", "trashed", "gone"} {
		if _, err := s.CreateAppIn(acct.ID, app, "owner@example.com", now); err != nil {
			t.Fatal(err)
		}
		inferenceInsertApp(t, s, inferenceAppLifetime(t, s, acct.ID, app), acct.ID, app, 1, inferencePhaseDone, `[]`)
	}
	live, trashed := inferenceAppLifetime(t, s, acct.ID, "live"), inferenceAppLifetime(t, s, acct.ID, "trashed")
	inferenceInsertApp(t, s, "ffffffffffffffff", acct.ID, "never", 0, inferencePhaseDone, `[]`)
	if err := s.claimRawTrashAppRow(context.Background(), acct.ID, "trashed", now); err != nil {
		t.Fatal(err)
	}
	if n := inferenceCount(t, s, `SELECT count(*) FROM apps WHERE account_id = ? AND app = 'trashed' AND deleted_at != 0`, acct.ID); n != 1 {
		t.Fatal("trashed app is not trashed")
	}
	// A delete that skips forgetAppTx: the apps row is gone, its inference row stays.
	if _, err := s.db.Exec(`DELETE FROM apps WHERE account_id = ? AND app = 'gone'`, acct.ID); err != nil {
		t.Fatal(err)
	}

	n, err := s.inferenceDeleteOrphansContext(ctx)
	if err != nil || n != 2 {
		t.Fatalf("inferenceDeleteOrphansContext = %d, %v; want 2 (gone and never)", n, err)
	}
	if got := inferenceRowBytes(t, s, `SELECT lifetime FROM inference_apps ORDER BY app`); got != fmt.Sprintf("lifetime=%q;\nlifetime=%q;\n", live, trashed) {
		t.Errorf("rows left = %s; want live and trashed", got)
	}
	if n, err := s.inferenceDeleteOrphansContext(ctx); err != nil || n != 0 {
		t.Errorf("second pass = %d, %v; want 0", n, err)
	}
}
