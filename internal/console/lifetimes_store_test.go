package console

import (
	"database/sql"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"math"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
)

func testAllocation(op, host string, inc uint64) Allocation {
	return Allocation{
		OpID: op, Account: "bab", App: "shop", Host: host, Incarnation: inc,
		Body: []byte(`{"app":"shop"}`), PredecessorETag: `"p-` + op + `"`, StaleETag: `"s-` + op + `"`,
		AppLifetime: "00112233aabbccdd",
	}
}

func TestLifetimeTablesRoundTrip(t *testing.T) {
	s := openTestStore(t)

	a := testAllocation("op-a", "shop.example.com", 2)
	if err := s.BeginAllocation(a); err != nil {
		t.Fatal(err)
	}
	if err := s.BeginAllocation(a); err == nil {
		t.Fatal("a second allocation under the same op id was accepted")
	}
	a.State = "pending"
	got, err := s.PendingAllocations()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []Allocation{a}) {
		t.Fatalf("pending allocations = %+v, want %+v", got, []Allocation{a})
	}
	if err := s.SetAllocationState("op-a", "committed"); err != nil {
		t.Fatal(err)
	}
	if got, _ = s.PendingAllocations(); len(got) != 0 {
		t.Fatalf("a committed allocation is still pending: %+v", got)
	}
	if err := s.SetAllocationState("op-a", "bogus"); err == nil {
		t.Fatal("an unknown state was accepted")
	}
	if err := s.SetAllocationState("op-missing", "void"); err == nil {
		t.Fatal("a state change on a missing op reported success")
	}

	r := Retirement{OpID: "op-r", Kind: "normal", Account: "bab", App: "shop", Host: "shop.example.com",
		Incarnation: 2, RecordETag: `"r"`, SlotETag: `"sl"`, SlotIntent: "retire"}
	if err := s.BeginRetirement(r); err != nil {
		t.Fatal(err)
	}
	r.State = "pending"
	rs, err := s.PendingRetirements()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rs, []Retirement{r}) {
		t.Fatalf("pending retirements = %+v, want %+v", rs, []Retirement{r})
	}
	if err := s.BeginRetirement(Retirement{OpID: "op-bad", Kind: "weird", Account: "bab", App: "shop", Host: "h", Incarnation: 1}); err == nil {
		t.Fatal("an unknown retirement kind was accepted")
	}
	if err := s.BeginRetirement(Retirement{OpID: "op-bad2", Kind: "orphan", Account: "bab", App: "shop", Host: "h", Incarnation: 1, Cancels: "op-a"}); err == nil {
		t.Fatal("BeginRetirement accepted a Cancels; only BeginCancellingRetirement may set it")
	}
	if err := s.SetRetirementState("op-r", "committed"); err != nil {
		t.Fatal(err)
	}
	if rs, _ = s.PendingRetirements(); len(rs) != 0 {
		t.Fatalf("a committed retirement is still pending: %+v", rs)
	}

	m := Migration{OpID: "op-m", Account: "bab", App: "shop", Host: "shop.example.com", ExpectETag: `"e"`}
	if err := s.BeginMigration(m); err != nil {
		t.Fatal(err)
	}
	if err := s.SetMigrationMarkedETag("op-m", `"marked"`); err != nil {
		t.Fatal(err)
	}
	m.MarkedETag, m.State = `"marked"`, "pending"
	ms, err := s.PendingMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(ms, []Migration{m}) {
		t.Fatalf("pending migrations = %+v, want %+v", ms, []Migration{m})
	}
	if err := s.SetMigrationMarkedETag("op-missing", "x"); err == nil {
		t.Fatal("a marked etag on a missing migration reported success")
	}
	if err := s.SetMigrationState("op-m", "superseded"); err != nil {
		t.Fatal(err)
	}
	if ms, _ = s.PendingMigrations(); len(ms) != 0 {
		t.Fatalf("a superseded migration is still pending: %+v", ms)
	}
}

func TestLifetimeIncarnationBeyondInt64IsRefusedBeforeAnyWrite(t *testing.T) {
	s := openTestStore(t)
	over := uint64(math.MaxInt64) + 1
	if err := s.BeginAllocation(testAllocation("op-big", "shop.example.com", over)); !errors.Is(err, provision.ErrLifetimeExhausted) {
		t.Fatalf("allocation err = %v, want ErrLifetimeExhausted", err)
	}
	if err := s.BeginRetirement(Retirement{OpID: "op-big-r", Kind: "normal", Account: "bab", App: "shop", Host: "shop.example.com", Incarnation: over}); !errors.Is(err, provision.ErrLifetimeExhausted) {
		t.Fatalf("retirement err = %v, want ErrLifetimeExhausted", err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT (SELECT count(*) FROM host_allocations) + (SELECT count(*) FROM record_retirements)`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rows written = %d (%v), want none", n, err)
	}
	// The largest representable value is accepted and read back whole.
	if err := s.BeginAllocation(testAllocation("op-max", "shop.example.com", math.MaxInt64)); err != nil {
		t.Fatal(err)
	}
	if got, err := s.LastIncarnation("shop.example.com"); err != nil || got != math.MaxInt64 {
		t.Fatalf("LastIncarnation = %d, %v, want MaxInt64", got, err)
	}
}

func TestLastIncarnationSkipsVoid(t *testing.T) {
	s := openTestStore(t)
	h := "shop.example.com"
	if got, err := s.LastIncarnation(h); err != nil || got != 0 {
		t.Fatalf("LastIncarnation with nothing = %d, %v, want 0", got, err)
	}
	for _, a := range []Allocation{testAllocation("op-1", h, 1), testAllocation("op-2", h, 2), testAllocation("op-3", h, 3),
		testAllocation("op-other", "other.example.com", 9)} {
		if err := s.BeginAllocation(a); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetAllocationState("op-3", "void"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.LastIncarnation(h); err != nil || got != 2 {
		t.Fatalf("LastIncarnation = %d, %v, want 2 (pending 2 beats void 3)", got, err)
	}
	// Every other state counts.
	for _, st := range []string{"committed", "superseded", "refused"} {
		op := "op-" + st
		if err := s.BeginAllocation(testAllocation(op, h, 5)); err != nil {
			t.Fatal(err)
		}
		if err := s.SetAllocationState(op, st); err != nil {
			t.Fatal(err)
		}
		if got, _ := s.LastIncarnation(h); got != 5 {
			t.Fatalf("LastIncarnation with a %s 5 = %d, want 5", st, got)
		}
		if _, err := s.db.Exec(`DELETE FROM host_allocations WHERE op_id = ?`, op); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPendingForHostCountsAllThreeExceptOwn(t *testing.T) {
	s := openTestStore(t)
	h := "shop.example.com"
	if err := s.BeginAllocation(testAllocation("op-a", h, 1)); err != nil {
		t.Fatal(err)
	}
	if err := s.BeginRetirement(Retirement{OpID: "op-r", Kind: "normal", Account: "bab", App: "shop", Host: h, Incarnation: 1}); err != nil {
		t.Fatal(err)
	}
	if err := s.BeginMigration(Migration{OpID: "op-m", Account: "bab", App: "shop", Host: h}); err != nil {
		t.Fatal(err)
	}
	// Another host's intents never count.
	if err := s.BeginAllocation(testAllocation("op-x", "other.example.com", 1)); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		except string
		want   int
	}{{"", 3}, {"op-a", 2}, {"op-r", 2}, {"op-m", 2}, {"op-unknown", 3}} {
		if got, err := s.PendingForHost(h, c.except); err != nil || got != c.want {
			t.Fatalf("PendingForHost(except %q) = %d, %v, want %d", c.except, got, err, c.want)
		}
	}
	// Terminal rows stop counting.
	if err := s.SetAllocationState("op-a", "committed"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetRetirementState("op-r", "void"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetMigrationState("op-m", "refused"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.PendingForHost(h, ""); err != nil || got != 0 {
		t.Fatalf("PendingForHost after every row went terminal = %d, %v, want 0", got, err)
	}
}

func TestPendingLifetimesForApp(t *testing.T) {
	s := openTestStore(t)
	mk := func(op, acct, app string, inc uint64) Allocation {
		a := testAllocation(op, "shop.example.com", inc)
		a.Account, a.App = acct, app
		return a
	}
	for _, a := range []Allocation{mk("op-1", "bab", "shop", 1), mk("op-2", "bab", "shop", 2), mk("op-3", "bab", "blog", 3), mk("op-4", "xyz", "shop", 4)} {
		if err := s.BeginAllocation(a); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetAllocationState("op-1", "committed"); err != nil {
		t.Fatal(err)
	}
	got, err := s.PendingLifetimesForApp("bab", "shop")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].OpID != "op-2" || got[0].State != "pending" {
		t.Fatalf("PendingLifetimesForApp = %+v, want only op-2", got)
	}
	if got, err = s.PendingLifetimesForApp("bab", "nothing"); err != nil || len(got) != 0 {
		t.Fatalf("PendingLifetimesForApp for an unknown app = %+v, %v", got, err)
	}
}

func TestBeginCancellingRetirementIsOneTransaction(t *testing.T) {
	s := openTestStore(t)
	h := "shop.example.com"
	if err := s.BeginAllocation(testAllocation("op-a", h, 2)); err != nil {
		t.Fatal(err)
	}
	r := Retirement{OpID: "op-orphan", Kind: "orphan", Account: "bab", App: "shop", Host: h, Incarnation: 2, RecordETag: `"r"`}
	if err := s.BeginCancellingRetirement(r, "op-a"); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := s.db.QueryRow(`SELECT state FROM host_allocations WHERE op_id = 'op-a'`).Scan(&state); err != nil || state != "void" {
		t.Fatalf("cancelled allocation state = %q, %v, want void", state, err)
	}
	var cancels string
	if err := s.db.QueryRow(`SELECT cancels FROM record_retirements WHERE op_id = 'op-orphan'`).Scan(&cancels); err != nil || cancels != "op-a" {
		t.Fatalf("retirement cancels = %q, %v, want op-a", cancels, err)
	}

	// Nothing to cancel: the retirement must not be left behind.
	if err := s.BeginCancellingRetirement(Retirement{OpID: "op-orphan2", Kind: "orphan", Account: "bab", App: "shop", Host: h, Incarnation: 3}, "op-missing"); err == nil {
		t.Fatal("cancelling a missing allocation reported success")
	}
	// A committed allocation is not cancellable.
	if err := s.BeginAllocation(testAllocation("op-b", h, 3)); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAllocationState("op-b", "committed"); err != nil {
		t.Fatal(err)
	}
	if err := s.BeginCancellingRetirement(Retirement{OpID: "op-orphan3", Kind: "orphan", Account: "bab", App: "shop", Host: h, Incarnation: 3}, "op-b"); err == nil {
		t.Fatal("cancelling a committed allocation reported success")
	}
	if err := s.BeginCancellingRetirement(Retirement{OpID: "op-orphan4", Kind: "normal", Account: "bab", App: "shop", Host: h, Incarnation: 3}, "op-b"); err == nil {
		t.Fatal("a non-orphan retirement was allowed to cancel")
	}
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM record_retirements WHERE op_id IN ('op-orphan2','op-orphan3','op-orphan4')`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d retirements left behind by refused cancellations (%v)", n, err)
	}
	if err := s.db.QueryRow(`SELECT state FROM host_allocations WHERE op_id = 'op-b'`).Scan(&state); err != nil || state != "committed" {
		t.Fatalf("op-b state = %q, %v, want committed", state, err)
	}
}

func TestPendingRetirementsCancellingFirst(t *testing.T) {
	s := openTestStore(t)
	h := "shop.example.com"
	if err := s.BeginRetirement(Retirement{OpID: "op-1", Kind: "normal", Account: "bab", App: "shop", Host: h, Incarnation: 1}); err != nil {
		t.Fatal(err)
	}
	if err := s.BeginAllocation(testAllocation("op-a", h, 2)); err != nil {
		t.Fatal(err)
	}
	if err := s.BeginCancellingRetirement(Retirement{OpID: "op-2", Kind: "orphan", Account: "bab", App: "shop", Host: h, Incarnation: 2}, "op-a"); err != nil {
		t.Fatal(err)
	}
	if err := s.BeginRetirement(Retirement{OpID: "op-3", Kind: "cleanup", Account: "bab", App: "shop", Host: h, Incarnation: 1}); err != nil {
		t.Fatal(err)
	}
	var ops []string
	rs, err := s.PendingRetirementsCancellingFirst()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rs {
		ops = append(ops, r.OpID)
	}
	if !reflect.DeepEqual(ops, []string{"op-2", "op-1", "op-3"}) {
		t.Fatalf("order = %v, want the cancelling retirement first, then insertion order", ops)
	}
}

// ---- the apps lifetime ------------------------------------------------------

var lifetimeIDForm = regexp.MustCompile(`^[0-9a-f]{16}$`)

func appLifetimeOf(t *testing.T, s *Store, acct int64, app string) string {
	t.Helper()
	l, err := s.AppLife(acct, app)
	if err != nil || l == nil {
		t.Fatalf("AppLife(%d, %q) = %v, %v", acct, app, l, err)
	}
	return l.Lifetime
}

func TestEveryAppInsertMintsALifetime(t *testing.T) {
	// 1. No SQL in this package's non-test source inserts into apps except
	// insertAppRow and the apps_new migration copy. The scan parses each file
	// and reads string literals (comments do not count), attributing each to
	// its own top-level declaration, so a package-level const or var is its
	// own unit; literals joined by + are read as the one string they build.
	// It cannot resolve a dynamic table name, SQL assembled across variables,
	// or fmt.Sprintf pieces that do not themselves say INSERT ... INTO apps.
	insert := regexp.MustCompile(`(?is)INSERT(\s+OR\s+(IGNORE|REPLACE))?\s+INTO\s+apps(_new)?\b`)
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			unit := declUnit(decl)
			for _, lit := range sqlStringsIn(decl) {
				if insert.MatchString(lit) {
					found = append(found, name+":"+unit)

				}
			}
		}
	}
	want := map[string]bool{"lifetimes_store.go:insertAppRow": true, "store.go:migrateAppsKey": true}
	for _, f := range found {
		if !want[f] {
			t.Errorf("INSERT INTO apps outside insertAppRow and the migration copy: %s", f)
		}
		delete(want, f)
	}
	for f := range want {
		t.Errorf("expected an apps insert in %s, found none", f)
	}

	// 2. Every constructor mints a non-empty, distinct id.
	s := openTestStore(t)
	acct := testAccountID()
	now := time.Now()
	if ok, err := s.CreateAppIn(acct, "shop", "p@x.dev", now); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := s.CreateAppInRegion(acct, "region-shop", "p@x.dev", "uk", "flag", now); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := s.CreateTemporaryAppIn(acct, "tmp-shop", "p@x.dev", now, now.Add(time.Hour)); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if err := s.Grant("p@x.dev", "granted"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BackfillOpsMemberships(now); err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{
		"CreateAppIn":                  appLifetimeOf(t, s, acct, "shop"),
		"CreateAppInRegion":            appLifetimeOf(t, s, acct, "region-shop"),
		"CreateTemporaryAppIn":         appLifetimeOf(t, s, acct, "tmp-shop"),
		"BackfillOpsMemberships (ops)": appLifetimeOf(t, s, OpsAccountID, "granted"),
	}
	seen := map[string]string{}
	for who, id := range ids {
		if !lifetimeIDForm.MatchString(id) {
			t.Errorf("%s minted lifetime %q, want 16 hex digits", who, id)
		}
		if prev, dup := seen[id]; dup {
			t.Errorf("%s and %s minted the same lifetime %q", who, prev, id)
		}
		seen[id] = who
	}
	// A refused (conflicting) insert leaves the first lifetime alone.
	if ok, err := s.CreateAppIn(acct, "shop", "q@x.dev", now); err != nil || ok {
		t.Fatalf("second create = %v, %v, want a plain conflict", ok, err)
	}
	if got := appLifetimeOf(t, s, acct, "shop"); got != ids["CreateAppIn"] {
		t.Fatalf("a conflicting create changed the lifetime: %q -> %q", ids["CreateAppIn"], got)
	}
}

// declUnit names a top-level declaration: a func by its name, anything
// else by its first declared name.
func declUnit(d ast.Decl) string {
	switch x := d.(type) {
	case *ast.FuncDecl:
		return x.Name.Name
	case *ast.GenDecl:
		for _, sp := range x.Specs {
			switch v := sp.(type) {
			case *ast.ValueSpec:
				return x.Tok.String() + " " + v.Names[0].Name
			case *ast.TypeSpec:
				return "type " + v.Name.Name
			}
		}
	}
	return "decl"
}

// sqlStringsIn returns the string values in a declaration, with a chain of
// + over string literals joined into one.
func sqlStringsIn(n ast.Node) []string {
	var out []string
	var flatten func(e ast.Expr) (string, bool)
	flatten = func(e ast.Expr) (string, bool) {
		switch x := e.(type) {
		case *ast.BasicLit:
			if x.Kind == token.STRING {
				v, err := strconv.Unquote(x.Value)
				return v, err == nil
			}
		case *ast.BinaryExpr:
			if x.Op == token.ADD {
				l, lok := flatten(x.X)
				r, rok := flatten(x.Y)
				return l + r, lok && rok
			}
		case *ast.ParenExpr:
			return flatten(x.X)
		}
		return "", false
	}
	ast.Inspect(n, func(n ast.Node) bool {
		e, ok := n.(ast.Expr)
		if !ok {
			return true
		}
		if v, ok := flatten(e); ok {
			out = append(out, v)
			return false
		}
		return true
	})
	return out
}

func TestAppLifetimeSurvivesRebuildAndBackfillsLegacyRows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "console.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	// The pre-multi-account shape, so the apps_new copy runs.
	if _, err := raw.Exec(`CREATE TABLE apps (app TEXT PRIMARY KEY, created_by TEXT NOT NULL, created_at INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO apps (app, created_by, created_at) VALUES ('one', 'p@x.dev', 1), ('two', 'p@x.dev', 2)`); err != nil {
		t.Fatal(err)
	}
	raw.Close()

	var first map[string]string
	for pass := 1; pass <= 2; pass++ {
		s, err := Open(path)
		if err != nil {
			t.Fatalf("pass %d: %v", pass, err)
		}
		got := map[string]string{
			"one": appLifetimeOf(t, s, OpsAccountID, "one"),
			"two": appLifetimeOf(t, s, OpsAccountID, "two"),
		}
		s.Close()
		for app, id := range got {
			if !lifetimeIDForm.MatchString(id) {
				t.Fatalf("pass %d: %s lifetime %q, want 16 hex digits", pass, app, id)
			}
		}
		if got["one"] == got["two"] {
			t.Fatalf("pass %d: both legacy apps share lifetime %q", pass, got["one"])
		}
		if pass == 1 {
			first = got
		} else if !reflect.DeepEqual(first, got) {
			t.Fatalf("a restart changed lifetimes: %v -> %v", first, got)
		}
	}

	// A row that is still '' after the rebuild (an added-column database
	// whose table is already keyed by account) is minted at open.
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE apps SET lifetime = '' WHERE app = 'one'`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if id := appLifetimeOf(t, s, OpsAccountID, "one"); !lifetimeIDForm.MatchString(id) {
		t.Fatalf("an empty lifetime was not minted at open: %q", id)
	}
	if id := appLifetimeOf(t, s, OpsAccountID, "two"); id != first["two"] {
		t.Fatalf("an existing lifetime was rewritten: %q -> %q", first["two"], id)
	}
}

// On an armed store insertAppRow's INSERT ... SELECT is still an apps insert
// the gate judges: a permit naming the app lets it land with a lifetime, and
// no permit refuses it.
func TestInsertAppRowThroughTheGate(t *testing.T) {
	s := openGatedStore(t)
	if _, err := insertAppRow(s.db, newAppRow{AccountID: 7, App: "shop", CreatedBy: "p@x.dev", CreatedAt: 1}); err == nil {
		t.Fatal("an apps insert without a permit was accepted")
	}
	scope := claimSQLScope{AccountID: 7, App: "shop", Mode: claimModeEffect}
	err := s.withClaimSQL(gateCtx(t), []claimSQLScope{scope}, allowAllClaimSQL, func(v *Store) error {
		ok, err := insertAppRow(v.db, newAppRow{AccountID: 7, App: "shop", CreatedBy: "p@x.dev", CreatedAt: 1})
		if err != nil || !ok {
			t.Fatalf("permitted insert = %v, %v", ok, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := appLifetimeOf(t, s, 7, "shop"); !lifetimeIDForm.MatchString(got) {
		t.Fatalf("lifetime = %q, want 16 hex digits", got)
	}
}

func TestLifetimeStateTransitionsAreGuarded(t *testing.T) {
	s := openTestStore(t)
	h := "shop.example.com"
	begin := map[string]func(op string) error{
		"host_allocations": func(op string) error { return s.BeginAllocation(testAllocation(op, h, 1)) },
		"record_retirements": func(op string) error {
			return s.BeginRetirement(Retirement{OpID: op, Kind: "normal", Account: "bab", App: "shop", Host: h, Incarnation: 1})
		},
		"record_migrations": func(op string) error {
			return s.BeginMigration(Migration{OpID: op, Account: "bab", App: "shop", Host: h})
		},
	}
	set := map[string]func(op, state string) error{
		"host_allocations":   s.SetAllocationState,
		"record_retirements": s.SetRetirementState,
		"record_migrations":  s.SetMigrationState,
	}
	for table := range begin {
		for _, first := range []string{"committed", "superseded", "void", "refused"} {
			op := "op-" + first
			if err := begin[table](op); err != nil {
				t.Fatal(err)
			}
			if err := set[table](op, first); err != nil {
				t.Fatalf("%s: pending -> %s: %v", table, first, err)
			}
			for _, next := range []string{"committed", "superseded", "void", "refused", "pending", "bogus"} {
				err := set[table](op, next)
				if err == nil {
					t.Fatalf("%s: %s -> %s was accepted", table, first, next)
				}
				if !strings.Contains(err.Error(), first) || !strings.Contains(err.Error(), next) {
					t.Fatalf("%s: %s -> %s error %q does not name both states", table, first, next, err)
				}
			}
			var got string
			if err := s.db.QueryRow(`SELECT state FROM `+table+` WHERE op_id = ?`, op).Scan(&got); err != nil || got != first {
				t.Fatalf("%s: state = %q, %v, want it left at %s", table, got, err, first)
			}
		}
		// A pending row cannot be set to pending or to a made-up state.
		if err := begin[table]("op-live"); err != nil {
			t.Fatal(err)
		}
		for _, bad := range []string{"pending", "bogus", ""} {
			if err := set[table]("op-live", bad); err == nil {
				t.Fatalf("%s: pending -> %q was accepted", table, bad)
			}
		}
	}
}

func TestNegativeStoredIncarnationIsRefusedNotWrapped(t *testing.T) {
	s := openTestStore(t)
	h := "shop.example.com"
	if err := s.BeginAllocation(testAllocation("op-a", h, 1)); err != nil {
		t.Fatal(err)
	}
	if err := s.BeginRetirement(Retirement{OpID: "op-r", Kind: "normal", Account: "bab", App: "shop", Host: h, Incarnation: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE host_allocations SET incarnation = -1`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE record_retirements SET incarnation = -1`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PendingAllocations(); !errors.Is(err, provision.ErrLifetimeExhausted) {
		t.Fatalf("PendingAllocations err = %v, want ErrLifetimeExhausted", err)
	}
	if _, err := s.PendingRetirements(); !errors.Is(err, provision.ErrLifetimeExhausted) {
		t.Fatalf("PendingRetirements err = %v, want ErrLifetimeExhausted", err)
	}
	if got, err := s.LastIncarnation(h); !errors.Is(err, provision.ErrLifetimeExhausted) {
		// MAX(-1) is -1: refused, never 18446744073709551615.
		t.Fatalf("LastIncarnation = %d, %v, want ErrLifetimeExhausted", got, err)
	}
}

func TestAppInsertScanDeclarationsAndFragments(t *testing.T) {
	source := `package console
func insertAppRow() { _ = "INSERT INTO apps" }
const hidden = "INSERT " + "OR IGNORE INTO apps"
var another = "INSERT OR REPLACE INTO apps_new" + suffix
func elsewhere() { _ = ("INSERT INTO " + "apps") + suffix }
`
	f, err := parser.ParseFile(token.NewFileSet(), "fixture.go", source, 0)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, decl := range f.Decls {
		for _, sql := range sqlStringsIn(decl) {
			if strings.Contains(sql, "INSERT") {
				got = append(got, declUnit(decl)+":"+sql)
			}
		}
	}
	want := []string{
		"insertAppRow:INSERT INTO apps",
		"const hidden:INSERT OR IGNORE INTO apps",
		"var another:INSERT OR REPLACE INTO apps_new",
		"elsewhere:INSERT INTO apps",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SQL declarations = %q, want %q", got, want)
	}
}

func TestAllocationRestoreColumns(t *testing.T) {
	s := openTestStore(t)
	plain := testAllocation("a2", "h.example", 2)
	restored := testAllocation("a3", "h.example", 3)
	restored.RestoreOrigin, restored.RestoreOf = true, "r-1"
	void := testAllocation("a4", "h.example", 4)
	first := testAllocation("a1", "h.example", 1)
	other := testAllocation("x1", "other.example", 1)
	// Insert out of incarnation order.
	for _, a := range []Allocation{restored, void, plain, first, other} {
		if err := s.BeginAllocation(a); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetAllocationState("a4", lifetimeVoid); err != nil {
		t.Fatal(err)
	}
	got, err := s.HostLineage("h.example")
	if err != nil {
		t.Fatal(err)
	}
	var ops []string
	for _, a := range got {
		ops = append(ops, a.OpID)
	}
	if !reflect.DeepEqual(ops, []string{"a1", "a2", "a3"}) {
		t.Fatalf("lineage = %v, want a1 a2 a3 (void excluded, by incarnation)", ops)
	}
	if got[0].RestoreOrigin || got[0].RestoreOf != "" || got[1].RestoreOrigin {
		t.Fatalf("plain rows read as restore: %+v %+v", got[0], got[1])
	}
	if !got[2].RestoreOrigin || got[2].RestoreOf != "r-1" || got[2].Incarnation != 3 || string(got[2].Body) != `{"app":"shop"}` {
		t.Fatalf("restore row did not round-trip: %+v", got[2])
	}
	pend, err := s.PendingAllocations()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range pend {
		if a.OpID == "a3" && (!a.RestoreOrigin || a.RestoreOf != "r-1") {
			t.Fatalf("pending scan lost restore columns: %+v", a)
		}
	}
}

func TestRetirementEvidence(t *testing.T) {
	s := openTestStore(t)
	if r, err := s.NewestRetirement("h.example"); err != nil || r != nil {
		t.Fatalf("empty host: %v, %v", r, err)
	}
	ret := func(op, kind string, inc uint64, body []byte) Retirement {
		return Retirement{OpID: op, Kind: kind, Account: "bab", App: "shop", Host: "h.example", Incarnation: inc,
			RecordETag: `"r"`, SlotETag: `"s"`, SlotIntent: "i", RecordBody: body}
	}
	if err := s.BeginRetirement(ret("n1", retireNormal, 1, []byte(`{"b":1}`))); err != nil {
		t.Fatal(err)
	}
	if err := s.BeginRetirement(ret("n2", retireNormal, 2, nil)); err != nil {
		t.Fatal(err)
	}
	got, err := s.NewestRetirement("h.example")
	if err != nil || got == nil || got.OpID != "n2" || got.RecordBody != nil || got.Restorable {
		t.Fatalf("newest = %+v, %v", got, err)
	}
	if err := s.BeginRetirement(ret("o0", retireOrphan, 0, nil)); err != nil {
		t.Fatal(err)
	}
	if err := s.BeginRetirement(ret("c0", retireCleanup, 0, nil)); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"o0", "c0", "missing"} {
		if err := s.MarkRetirementRestorable(op); err == nil {
			t.Fatalf("MarkRetirementRestorable(%s) = nil, want error", op)
		}
	}
	// Body round-trips through the older row via a direct read.
	var body []byte
	if err := s.db.QueryRow(`SELECT record_body FROM record_retirements WHERE op_id = 'n1'`).Scan(&body); err != nil || string(body) != `{"b":1}` {
		t.Fatalf("body = %q, %v", body, err)
	}
	// Marking is state-blind and idempotent.
	for i := 0; i < 2; i++ {
		if err := s.MarkRetirementRestorable("n2"); err != nil {
			t.Fatal(err)
		}
	}
	// The flag stayed off the cleanup/orphan rows.
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM record_retirements WHERE restorable = 1 AND kind <> 'normal'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("non-normal restorable rows: %d, %v", n, err)
	}

	// Same incarnation and created_at, opposite restorable: the later insert wins.
	for _, restorableFirst := range []bool{true, false} {
		host := "tie-" + strconv.FormatBool(restorableFirst)
		a, b := ret("t-a-"+host, retireNormal, 5, nil), ret("t-b-"+host, retireNormal, 5, nil)
		a.Host, b.Host = host, host
		if err := s.BeginRetirement(a); err != nil {
			t.Fatal(err)
		}
		if err := s.BeginRetirement(b); err != nil {
			t.Fatal(err)
		}
		first, second := a.OpID, b.OpID
		if err := s.MarkRetirementRestorable(map[bool]string{true: first, false: second}[restorableFirst]); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`UPDATE record_retirements SET created_at = 1000 WHERE host = ?`, host); err != nil {
			t.Fatal(err)
		}
		got, err := s.NewestRetirement(host)
		if err != nil || got == nil {
			t.Fatal(got, err)
		}
		if got.OpID != second || got.Restorable == restorableFirst {
			t.Fatalf("restorableFirst=%v: newest = %s restorable=%v, want the later insert %s", restorableFirst, got.OpID, got.Restorable, second)
		}
	}
}

func TestRestoreColumnsMigrateOldRows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "console.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE host_allocations (op_id TEXT PRIMARY KEY, account TEXT, app TEXT, host TEXT, incarnation INTEGER, state TEXT, body BLOB, predecessor_etag TEXT, stale_etag TEXT, app_lifetime TEXT, prev_owner_key TEXT NOT NULL DEFAULT '', created_at INTEGER)`,
		`CREATE TABLE record_retirements (op_id TEXT PRIMARY KEY, kind TEXT, account TEXT, app TEXT, host TEXT, incarnation INTEGER, record_etag TEXT, slot_etag TEXT, slot_intent TEXT, cancels TEXT, state TEXT, created_at INTEGER)`,
		`INSERT INTO host_allocations VALUES ('a1','bab','shop','h.example',1,'committed',x'7b7d','p','s','l','',1)`,
		`INSERT INTO record_retirements VALUES ('r1','normal','bab','shop','h.example',1,'e','s','i','','committed',1)`,
	} {
		if _, err := raw.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	raw.Close()
	for pass := 1; pass <= 2; pass++ {
		s, err := Open(path)
		if err != nil {
			t.Fatalf("pass %d: %v", pass, err)
		}
		lin, err := s.HostLineage("h.example")
		if err != nil || len(lin) != 1 || lin[0].RestoreOrigin || lin[0].RestoreOf != "" {
			t.Fatalf("pass %d: lineage %+v, %v", pass, lin, err)
		}
		r, err := s.NewestRetirement("h.example")
		if err != nil || r == nil || r.OpID != "r1" || r.RecordBody != nil || r.Restorable {
			t.Fatalf("pass %d: retirement %+v, %v", pass, r, err)
		}
		s.Close()
	}
}
