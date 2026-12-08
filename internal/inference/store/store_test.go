package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"go/ast"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/tools/go/packages"
)

// ---- helpers ----

// fakeClock fires due timers synchronously inside Advance, on the caller's
// goroutine, so a test asserts straight after Advance returns.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeTimer
}

type fakeTimer struct {
	at   time.Time
	f    func()
	dead bool
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) AfterFunc(d time.Duration, f func()) func() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	tm := &fakeTimer{at: c.now.Add(d), f: f}
	c.timers = append(c.timers, tm)
	return func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		live := !tm.dead
		tm.dead = true
		return live
	}
}

// live counts timers neither fired nor stopped.
func (c *fakeClock) live() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, tm := range c.timers {
		if !tm.dead {
			n++
		}
	}
	return n
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	var due, keep []*fakeTimer
	for _, tm := range c.timers {
		switch {
		case tm.dead:
		case !tm.at.After(c.now):
			tm.dead = true
			due = append(due, tm)
		default:
			keep = append(keep, tm)
		}
	}
	c.timers = keep
	c.mu.Unlock()
	for _, tm := range due {
		tm.f()
	}
}

func dbPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "inference.db")
}

func openStore(t *testing.T, path string, opt OpenOptions) *Store {
	t.Helper()
	s, err := Open(context.Background(), path, opt)
	if err != nil {
		t.Fatalf("Open(%s): %v", path, err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func closeStore(t *testing.T, s *Store) {
	t.Helper()
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

// crash drops the store as a killed process would: no Close-time sidecar
// write. Committed data is already durable (synchronous FULL).
func crash(t *testing.T, s *Store) {
	t.Helper()
	s.sideMu.Lock()
	s.closed = true
	if s.stopTimer != nil {
		s.stopTimer()
		s.stopTimer = nil
	}
	s.sideMu.Unlock()
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
}

// testWrite is one committed money write through the gate.
func testWrite(ctx context.Context, s *Store) error {
	return s.write(ctx, "test write", func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO accounts (account, currency, balance) VALUES ('acct', 'eur', 1)
			ON CONFLICT (account) DO UPDATE SET balance = balance + 1`)
		return err
	})
}

func mustWrite(t *testing.T, s *Store) {
	t.Helper()
	if err := testWrite(context.Background(), s); err != nil {
		t.Fatalf("write: %v", err)
	}
}

func isPending(t *testing.T, s *Store) bool {
	t.Helper()
	p, err := s.RestorePending(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func home(t *testing.T, s *Store) homeState {
	t.Helper()
	st, err := readHome(context.Background(), s.db)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func readSidecarFile(t *testing.T, dbpath string) sidecarBody {
	t.Helper()
	raw, err := os.ReadFile(dbpath + ".home")
	if err != nil {
		t.Fatal(err)
	}
	sc, err := parseSidecar(raw)
	if err != nil {
		t.Fatalf("sidecar %q: %v", raw, err)
	}
	return sc
}

func fileBytes(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return b
}

// placeDB copies a closed database file to dst, removing any WAL or shared
// memory left at dst, as a restore that replaces only the .db would.
func placeDB(t *testing.T, src, dst string) {
	t.Helper()
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{dst + "-wal", dst + "-shm"} {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(dst, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// ---- the gate table ----

// gateCase is one mutating method of *Store. Tasks 3-5 add a row for each
// exported mutating method they add. setup runs on a confirmed store and
// leaves it so that call succeeds.
type gateCase struct {
	name  string
	setup func(t *testing.T, s *Store)
	call  func(ctx context.Context, s *Store) error
}

var gateCases = []gateCase{
	// The gate itself: write with no option. Task 2 has no exported gated
	// method; this row keeps the table's tests live until Tasks 3-5 add
	// theirs.
	{name: "write", call: testWrite},
	// Task 3.
	{name: "EnsureAccountCurrency", call: func(ctx context.Context, s *Store) error {
		return s.EnsureAccountCurrency(ctx, "acct", "eur")
	}},
	{name: "ApplyCredit",
		setup: func(t *testing.T, s *Store) { mustEnsure(t, s, "acct", "eur") },
		call: func(ctx context.Context, s *Store) error {
			_, _, err := s.ApplyCredit(ctx, credit(1, "acct", "eur", 1_000_000))
			return err
		}},
	{name: "RecordRevision",
		setup: func(t *testing.T, s *Store) {
			if err := s.RecordRevision(context.Background(), 4); err != nil {
				t.Fatal(err)
			}
		},
		call: func(ctx context.Context, s *Store) error { return s.RecordRevision(ctx, 5) }},
	// Task 4.
	{name: "OpenHold",
		setup: func(t *testing.T, s *Store) { fund(t, s, "acct", 10_000_000) },
		call: func(ctx context.Context, s *Store) error {
			return s.OpenHold(ctx, newHold("req", "acct", 1_000_000))
		}},
	{name: "MarkFirstByte",
		setup: func(t *testing.T, s *Store) {
			fund(t, s, "acct", 10_000_000)
			mustHold(t, s, newHold("req", "acct", 1_000_000))
		},
		call: func(ctx context.Context, s *Store) error { return s.MarkFirstByte(ctx, "req", holdAt.Add(time.Second)) }},
	{name: "Settle",
		setup: func(t *testing.T, s *Store) {
			fund(t, s, "acct", 10_000_000)
			mustHold(t, s, newHold("req", "acct", 1_000_000))
		},
		call: func(ctx context.Context, s *Store) error {
			_, _, err := s.Settle(ctx, usageOutcome("req", Usage{Input: 100, Output: 10}))
			return err
		}},
	// Task 5.
	{name: "CreateGrant", call: func(ctx context.Context, s *Store) error {
		g := newGrant("g", "acct", "app", 1_000_000)
		return s.CreateGrant(ctx, g, firstToken(g), testMaxOpen)
	}},
	{name: "AddToken",
		setup: func(t *testing.T, s *Store) { mustCreateGrant(t, s, newGrant("g", "acct", "app", 1_000_000)) },
		call: func(ctx context.Context, s *Store) error {
			return s.AddToken(ctx, tokenAt("g", 1, grantAt.Add(time.Minute)), "")
		}},
	{name: "RevokeGrant",
		setup: func(t *testing.T, s *Store) { mustCreateGrant(t, s, newGrant("g", "acct", "app", 1_000_000)) },
		call: func(ctx context.Context, s *Store) error {
			_, err := s.RevokeGrant(ctx, "g", grantAt.Add(time.Minute))
			return err
		}},
	{name: "SweepGrants",
		setup: func(t *testing.T, s *Store) {
			g := newGrant("g", "acct", "app", 1_000_000)
			g.Labels.Person = "alice"
			mustCreateGrant(t, s, g)
		},
		call: func(ctx context.Context, s *Store) error {
			_, err := s.SweepGrants(ctx, grantAt.Add(100*24*time.Hour))
			return err
		}},
}

// gateExempt names the only methods that write while restore-pending
// (preflight F18). They still go through write, with skipGate.
var gateExempt = map[string]bool{"SetRestorePending": true, "ConfirmRestore": true}

// notWrites names every exported method that is not a database write.
// Tasks 3-5 add their read methods here.
var notWrites = map[string]bool{"Close": true, "RestorePending": true,
	"Currency": true, "Available": true, "SeenRevision": true,
	"OpenHolds": true, "ExpiredHolds": true, "RequestState": true,
	"Grant": true, "LiveGrants": true, "Usage": true, "HeartbeatFacts": true, "RestoreFacts": true}

func TestEveryWriteChecksRestoreGate(t *testing.T) {
	ctx := context.Background()
	t.Run("table covers every method", func(t *testing.T) {
		inTable := map[string]bool{}
		for _, c := range gateCases {
			inTable[c.name] = true
		}
		typ := reflect.TypeOf((*Store)(nil))
		for i := 0; i < typ.NumMethod(); i++ {
			name := typ.Method(i).Name
			n := 0
			for _, in := range []bool{inTable[name], gateExempt[name], notWrites[name]} {
				if in {
					n++
				}
			}
			if n != 1 {
				t.Errorf("(*Store).%s: in %d of gateCases, gateExempt, notWrites; want exactly one", name, n)
			}
		}
	})
	for _, c := range gateCases {
		t.Run(c.name, func(t *testing.T) {
			path := dbPath(t)
			s := openStore(t, path, OpenOptions{})
			if c.setup != nil {
				c.setup(t, s)
			}
			if err := s.SetRestorePending(ctx); err != nil {
				t.Fatal(err)
			}
			db, wal := fileBytes(t, path), fileBytes(t, path+"-wal")
			if err := c.call(ctx, s); !errors.Is(err, ErrRestorePending) {
				t.Fatalf("%s while pending = %v, want ErrRestorePending", c.name, err)
			}
			if !bytes.Equal(db, fileBytes(t, path)) || !bytes.Equal(wal, fileBytes(t, path+"-wal")) {
				t.Fatalf("%s while pending changed the database bytes", c.name)
			}
		})
	}
}

// TestGateReadInsideTransaction: the flag is read inside write's own
// transaction, so a flag set just before it begins is seen.
func TestGateReadInsideTransaction(t *testing.T) {
	ctx := context.Background()
	path := dbPath(t)
	s := openStore(t, path, OpenOptions{})
	raw, err := sql.Open("sqlite", dsn(path, "_pragma=busy_timeout(5000)"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var once sync.Once
	s.beforeBegin = func() {
		once.Do(func() {
			if _, err := raw.ExecContext(ctx, `UPDATE meta SET value = 1 WHERE key = 'restore_pending'`); err != nil {
				t.Error(err)
			}
		})
	}
	if err := testWrite(ctx, s); !errors.Is(err, ErrRestorePending) {
		t.Fatalf("write after the flag was set = %v, want ErrRestorePending", err)
	}
}

func TestWriteSeqInSameTx(t *testing.T) {
	ctx := context.Background()
	t.Run("failed function leaves write_seq", func(t *testing.T) {
		s := openStore(t, dbPath(t), OpenOptions{})
		before := home(t, s).seq
		boom := errors.New("boom")
		err := s.write(ctx, "fails", func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `INSERT INTO accounts VALUES ('a', 'eur', 5)`); err != nil {
				return err
			}
			return boom
		})
		if !errors.Is(err, boom) {
			t.Fatalf("write = %v, want the function's error", err)
		}
		if got := home(t, s).seq; got != before {
			t.Fatalf("write_seq %d after a failed write, want %d", got, before)
		}
		var n int
		if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM accounts`).Scan(&n); err != nil || n != 0 {
			t.Fatalf("accounts = %d, %v; want the failed write rolled back", n, err)
		}
	})
	t.Run("function sees the bump", func(t *testing.T) {
		s := openStore(t, dbPath(t), OpenOptions{})
		before := home(t, s).seq
		var inside int64
		err := s.write(ctx, "peek", func(tx *sql.Tx) error {
			return tx.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'write_seq'`).Scan(&inside)
		})
		if err != nil {
			t.Fatal(err)
		}
		if inside != before+1 {
			t.Fatalf("write_seq inside the transaction = %d, want %d (bumped in the same transaction)", inside, before+1)
		}
		if got := home(t, s).seq; got != before+1 {
			t.Fatalf("write_seq after = %d, want %d", got, before+1)
		}
	})
	for _, c := range gateCases {
		t.Run("bumps/"+c.name, func(t *testing.T) {
			s := openStore(t, dbPath(t), OpenOptions{})
			if c.setup != nil {
				c.setup(t, s)
			}
			before := home(t, s).seq
			if err := c.call(ctx, s); err != nil {
				t.Fatal(err)
			}
			if got := home(t, s).seq; got != before+1 {
				t.Fatalf("%s: write_seq %d -> %d, want one bump", c.name, before, got)
			}
		})
	}
}

// TestWritesGoThroughOneGate: in the package's production files nothing
// but write and Open begins a transaction or executes on the *sql.DB.
func TestWritesGoThroughOneGate(t *testing.T) {
	cfg := &packages.Config{Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax |
		packages.NeedTypes | packages.NeedTypesInfo}
	pkgs, err := packages.Load(cfg, ".")
	if err != nil {
		t.Fatal(err)
	}
	if len(pkgs) != 1 || len(pkgs[0].Errors) > 0 || len(pkgs[0].Syntax) == 0 {
		t.Fatalf("load: %d packages, errors %v", len(pkgs), pkgs[0].Errors)
	}
	pkg := pkgs[0]
	forbidden := map[string]bool{"Begin": true, "BeginTx": true, "Exec": true, "ExecContext": true,
		"Prepare": true, "PrepareContext": true, "Conn": true}
	found := map[string]int{}
	for _, file := range pkg.Syntax {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			allowed := (fn.Name.Name == "write" && fn.Recv != nil) || (fn.Name.Name == "Open" && fn.Recv == nil)
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok || !forbidden[sel.Sel.Name] {
					return true
				}
				selection := pkg.TypesInfo.Selections[sel]
				if selection == nil || selection.Recv().String() != "*database/sql.DB" {
					return true
				}
				if !allowed {
					t.Errorf("%s calls (*sql.DB).%s: writes go through (*Store).write", fn.Name.Name, sel.Sel.Name)
				}
				found[fn.Name.Name]++
				return true
			})
		}
	}
	if found["write"] == 0 || found["Open"] == 0 {
		t.Fatalf("scanner found %v; want write and Open to begin transactions (is the scan broken?)", found)
	}
}

// ---- opening and restore detection ----

func TestOpenCreatesPrivateFiles(t *testing.T) {
	path := dbPath(t)
	s := openStore(t, path, OpenOptions{})
	mustWrite(t, s)
	for _, p := range []string{path, path + ".home", path + "-wal"} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %v, want 0600", filepath.Base(p), fi.Mode().Perm())
		}
	}
}

func TestFreshDatabaseNotPending(t *testing.T) {
	path := dbPath(t)
	s := openStore(t, path, OpenOptions{})
	if isPending(t, s) {
		t.Fatal("a fresh database is pending")
	}
	st := home(t, s)
	sc := readSidecarFile(t, path)
	if !markerRe.MatchString(st.marker) || sc.Marker != st.marker || sc.Seq != 0 || st.seq != 0 {
		t.Fatalf("home %+v, sidecar %+v; want one 16-hex marker and seq 0", st, sc)
	}
	mustWrite(t, s)
}

func TestReopenSameHomeNotPending(t *testing.T) {
	path := dbPath(t)
	s := openStore(t, path, OpenOptions{})
	mustWrite(t, s)
	closeStore(t, s)
	s = openStore(t, path, OpenOptions{})
	if isPending(t, s) {
		t.Fatal("reopened in place: pending")
	}
	mustWrite(t, s)
}

func TestCopiedDatabaseIsPending(t *testing.T) {
	path := dbPath(t)
	s := openStore(t, path, OpenOptions{})
	mustWrite(t, s)
	closeStore(t, s)
	elsewhere := dbPath(t)
	placeDB(t, path, elsewhere)
	c := openStore(t, elsewhere, OpenOptions{})
	if !isPending(t, c) {
		t.Fatal("a copied database without its sidecar is not pending")
	}
	if err := testWrite(context.Background(), c); !errors.Is(err, ErrRestorePending) {
		t.Fatalf("write on the copy = %v, want ErrRestorePending", err)
	}
	closeStore(t, c)
	if _, err := os.Stat(elsewhere + ".home"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("pending copy grew a sidecar: %v", err)
	}
}

func TestMismatchedSidecarIsPending(t *testing.T) {
	cases := map[string]string{
		"other marker":  `{"marker":"0123456789abcdef","seq":0}`,
		"garbage":       `not json`,
		"empty":         ``,
		"unknown field": `{"marker":"%s","seq":0,"x":1}`,
		"no seq":        `{"marker":"%s"}`,
		"negative seq":  `{"marker":"%s","seq":-1}`,
		"upper marker":  `{"marker":"%S","seq":0}`,
		"trailing":      `{"marker":"%s","seq":0}{}`,
	}
	// A fixed marker with letters in it, so its upper case always differs
	// (a random marker can be all digits). "control" proves the database
	// accepts the well-formed sidecar for it.
	const marker = "abcdef0123456789"
	cases["control"] = `{"marker":"%s","seq":0}`
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			path := dbPath(t)
			closeStore(t, openStore(t, path, OpenOptions{}))
			setHome(t, path, marker)
			b := bytes.ReplaceAll([]byte(body), []byte("%s"), []byte(marker))
			b = bytes.ReplaceAll(b, []byte("%S"), []byte(strings.ToUpper(marker)))
			if err := os.WriteFile(path+".home", b, 0o600); err != nil {
				t.Fatal(err)
			}
			s := openStore(t, path, OpenOptions{})
			if got, want := isPending(t, s), name != "control"; got != want {
				t.Fatalf("sidecar %q: pending %v, want %v", b, got, want)
			}
		})
	}
}

// setHome rewrites a closed database's marker.
func setHome(t *testing.T, path, marker string) {
	t.Helper()
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.ExecContext(context.Background(), `UPDATE meta SET value = ? WHERE key = 'home'`, marker); err != nil {
		t.Fatal(err)
	}
}

// TestSameBoxRollbackIsPending (R13): an older copy of this very database
// put back beside the newer sidecar is pending, though the marker matches.
func TestSameBoxRollbackIsPending(t *testing.T) {
	path := dbPath(t)
	s := openStore(t, path, OpenOptions{})
	mustWrite(t, s)
	closeStore(t, s)
	aside := filepath.Join(t.TempDir(), "aside.db")
	copyFile(t, path, aside)

	s = openStore(t, path, OpenOptions{})
	mustWrite(t, s)
	closeStore(t, s)

	placeDB(t, aside, path)
	s = openStore(t, path, OpenOptions{})
	if home(t, s).marker != readSidecarFile(t, path).Marker {
		t.Fatal("test setup: the marker should match")
	}
	if !isPending(t, s) {
		t.Fatal("a same-box rollback is not pending")
	}
}

// TestSidecarSeqLagsAtMostInterval (R13, preflight F17): Open writes the
// sidecar at fake time -10 s, so the commit at 0 s writes at once, and the
// commit at 1 s waits for the timer at 10 s.
func TestSidecarSeqLagsAtMostInterval(t *testing.T) {
	clk := newFakeClock()
	path := dbPath(t)
	s := openStore(t, path, OpenOptions{clock: clk})
	clk.Advance(10 * time.Second) // now "0 s"

	mustWrite(t, s)
	first := home(t, s).seq
	if got := readSidecarFile(t, path).Seq; got != first {
		t.Fatalf("0 s: sidecar seq %d, want %d at once", got, first)
	}
	clk.Advance(time.Second)
	mustWrite(t, s)
	second := home(t, s).seq
	if got := readSidecarFile(t, path).Seq; got != first {
		t.Fatalf("1 s: sidecar seq %d, want still %d", got, first)
	}
	clk.Advance(9*time.Second - time.Nanosecond)
	if got := readSidecarFile(t, path).Seq; got != first {
		t.Fatalf("just before 10 s: sidecar seq %d, want still %d", got, first)
	}
	clk.Advance(time.Nanosecond)
	if got := readSidecarFile(t, path).Seq; got != second {
		t.Fatalf("10 s: sidecar seq %d, want %d", got, second)
	}
	clk.Advance(time.Second)
	mustWrite(t, s)
	third := home(t, s).seq
	if got := readSidecarFile(t, path).Seq; got != second {
		t.Fatalf("11 s: sidecar seq %d, want still %d", got, second)
	}
	closeStore(t, s)
	if got := readSidecarFile(t, path).Seq; got != third {
		t.Fatalf("after Close: sidecar seq %d, want %d", got, third)
	}
	if n := clk.live(); n != 0 {
		t.Fatalf("%d timers live after Close", n)
	}
}

// TestNewerSeqNotPending: a crash after a commit and before the sidecar
// write leaves write_seq above the sidecar's seq, which is normal.
func TestNewerSeqNotPending(t *testing.T) {
	clk := newFakeClock()
	path := dbPath(t)
	s := openStore(t, path, OpenOptions{clock: clk})
	mustWrite(t, s)
	mustWrite(t, s)
	want := home(t, s).seq
	if got := readSidecarFile(t, path).Seq; got >= want {
		t.Fatalf("test setup: sidecar seq %d should lag %d", got, want)
	}
	crash(t, s)
	s = openStore(t, path, OpenOptions{})
	if isPending(t, s) {
		t.Fatal("database ahead of its sidecar is pending")
	}
	if got := readSidecarFile(t, path).Seq; got != want {
		t.Fatalf("reopen: sidecar seq %d, want caught up to %d", got, want)
	}
}

func TestPendingNeverRewritesSidecar(t *testing.T) {
	ctx := context.Background()
	t.Run("set while running", func(t *testing.T) {
		clk := newFakeClock()
		path := dbPath(t)
		s := openStore(t, path, OpenOptions{clock: clk})
		mustWrite(t, s) // arms the timer: Open wrote the sidecar at this instant
		if err := s.SetRestorePending(ctx); err != nil {
			t.Fatal(err)
		}
		before := fileBytes(t, path+".home")
		clk.Advance(time.Minute)
		if err := testWrite(ctx, s); !errors.Is(err, ErrRestorePending) {
			t.Fatalf("write = %v, want ErrRestorePending", err)
		}
		if err := s.SetRestorePending(ctx); err != nil {
			t.Fatal(err)
		}
		clk.Advance(time.Minute)
		closeStore(t, s)
		if !bytes.Equal(before, fileBytes(t, path+".home")) {
			t.Fatal("the sidecar was rewritten while pending")
		}
	})
	t.Run("mismatched at open", func(t *testing.T) {
		path := dbPath(t)
		closeStore(t, openStore(t, path, OpenOptions{}))
		other := []byte(`{"marker":"0123456789abcdef","seq":7}`)
		if err := os.WriteFile(path+".home", other, 0o600); err != nil {
			t.Fatal(err)
		}
		clk := newFakeClock()
		s := openStore(t, path, OpenOptions{clock: clk})
		clk.Advance(time.Minute)
		closeStore(t, s)
		if got := fileBytes(t, path+".home"); !bytes.Equal(got, other) {
			t.Fatalf("sidecar %q, want untouched %q", got, other)
		}
	})
	t.Run("missing at open", func(t *testing.T) {
		path := dbPath(t)
		closeStore(t, openStore(t, path, OpenOptions{}))
		if err := os.Remove(path + ".home"); err != nil {
			t.Fatal(err)
		}
		clk := newFakeClock()
		s := openStore(t, path, OpenOptions{clock: clk})
		clk.Advance(time.Minute)
		closeStore(t, s)
		if _, err := os.Stat(path + ".home"); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("a pending store wrote a sidecar: %v", err)
		}
	})
}

func TestNewIsPendingOnCreateOnly(t *testing.T) {
	t.Run("created", func(t *testing.T) {
		path := dbPath(t)
		s := openStore(t, path, OpenOptions{NewIsPending: true})
		if !isPending(t, s) {
			t.Fatal("created with NewIsPending: not pending")
		}
		if err := testWrite(context.Background(), s); !errors.Is(err, ErrRestorePending) {
			t.Fatalf("write = %v, want ErrRestorePending", err)
		}
		closeStore(t, s)
		if _, err := os.Stat(path + ".home"); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("pending new database wrote a sidecar: %v", err)
		}
		s = openStore(t, path, OpenOptions{})
		if !isPending(t, s) {
			t.Fatal("reopened: not pending")
		}
	})
	t.Run("existing ignores it", func(t *testing.T) {
		path := dbPath(t)
		closeStore(t, openStore(t, path, OpenOptions{}))
		s := openStore(t, path, OpenOptions{NewIsPending: true})
		if isPending(t, s) {
			t.Fatal("an existing confirmed database became pending")
		}
	})
}

func TestConfirmRestoreClears(t *testing.T) {
	ctx := context.Background()
	// Home A, then a copy of it at B.
	pathA := dbPath(t)
	a := openStore(t, pathA, OpenOptions{})
	mustWrite(t, a)
	oldMarker := home(t, a).marker
	closeStore(t, a)
	pathB := dbPath(t)
	placeDB(t, pathA, pathB)
	b := openStore(t, pathB, OpenOptions{})
	if !isPending(t, b) {
		t.Fatal("copy not pending")
	}
	closeStore(t, b)
	preConfirm := filepath.Join(t.TempDir(), "pre-confirm.db")
	copyFile(t, pathB, preConfirm)

	b = openStore(t, pathB, OpenOptions{})
	if err := b.ConfirmRestore(ctx); err != nil {
		t.Fatal(err)
	}
	if isPending(t, b) {
		t.Fatal("ConfirmRestore left the flag set")
	}
	st, sc := home(t, b), readSidecarFile(t, pathB)
	if st.marker == oldMarker || !markerRe.MatchString(st.marker) {
		t.Fatalf("marker %q not rotated from %q", st.marker, oldMarker)
	}
	if sc.Marker != st.marker || sc.Seq != st.seq {
		t.Fatalf("sidecar %+v, want {%s %d} written at once", sc, st.marker, st.seq)
	}
	mustWrite(t, b)
	closeStore(t, b)
	b = openStore(t, pathB, OpenOptions{})
	if isPending(t, b) {
		t.Fatal("reopen after confirm: pending")
	}
	closeStore(t, b)

	// A second copy of the pre-confirm file is pending again, beside B's
	// sidecar or anywhere else.
	for _, dst := range []string{dbPath(t), pathB} {
		placeDB(t, preConfirm, dst)
		c := openStore(t, dst, OpenOptions{})
		if !isPending(t, c) {
			t.Fatalf("pre-confirm copy at %s: not pending", dst)
		}
		closeStore(t, c)
	}

	// The rotation is what makes B's confirmed database foreign to A: put
	// it back at A, beside A's sidecar, and A's marker no longer matches.
	placeDB(t, pathB, pathA)
	if err := os.Remove(pathB); err != nil {
		t.Fatal(err)
	}
	a = openStore(t, pathA, OpenOptions{})
	if !isPending(t, a) {
		t.Fatal("B's confirmed database at A: not pending (marker not rotated?)")
	}
}

func TestSetRestorePendingIdempotent(t *testing.T) {
	ctx := context.Background()
	path := dbPath(t)
	s := openStore(t, path, OpenOptions{})
	for i := 0; i < 2; i++ {
		if err := s.SetRestorePending(ctx); err != nil {
			t.Fatalf("SetRestorePending #%d: %v", i+1, err)
		}
		if !isPending(t, s) {
			t.Fatalf("after SetRestorePending #%d: not pending", i+1)
		}
	}
	closeStore(t, s)
	s = openStore(t, path, OpenOptions{})
	if !isPending(t, s) {
		t.Fatal("reopen: not pending")
	}
	if err := s.ConfirmRestore(ctx); err != nil {
		t.Fatal(err)
	}
	if isPending(t, s) {
		t.Fatal("after ConfirmRestore: pending")
	}
	mustWrite(t, s)
}

func TestNewerSchemaRefused(t *testing.T) {
	ctx := context.Background()
	path := dbPath(t)
	closeStore(t, openStore(t, path, OpenOptions{}))
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, `PRAGMA user_version = 2`); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	if s, err := Open(ctx, path, OpenOptions{}); !errors.Is(err, ErrNewerSchema) {
		if s != nil {
			s.Close()
		}
		t.Fatalf("Open = %v, want ErrNewerSchema", err)
	}
	if _, err := Check(ctx, path); !errors.Is(err, ErrNewerSchema) {
		t.Fatalf("Check = %v, want ErrNewerSchema", err)
	}
}

func TestSynchronousFull(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, dbPath(t), OpenOptions{})
	want := map[string]string{"synchronous": "2", "journal_mode": "wal", "foreign_keys": "1", "busy_timeout": "5000"}
	for pragma, w := range want {
		var got string
		if err := s.db.QueryRowContext(ctx, "PRAGMA "+pragma).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != w {
			t.Errorf("PRAGMA %s = %s, want %s", pragma, got, w)
		}
	}
	if n := s.db.Stats().MaxOpenConnections; n != 1 {
		t.Errorf("MaxOpenConnections %d, want 1", n)
	}
}

// ---- Check ----

func TestCheckReadOnly(t *testing.T) {
	ctx := context.Background()
	snapshot := func(t *testing.T, path string) map[string][]byte {
		t.Helper()
		m := map[string][]byte{}
		for _, suffix := range []string{"", "-wal", ".home"} {
			m[suffix] = fileBytes(t, path+suffix)
		}
		return m
	}
	same := func(t *testing.T, path string, before map[string][]byte) {
		t.Helper()
		for suffix, b := range snapshot(t, path) {
			if !bytes.Equal(b, before[suffix]) {
				t.Fatalf("Check changed inference.db%s", suffix)
			}
		}
	}
	check := func(t *testing.T, path string, want bool) {
		t.Helper()
		before := snapshot(t, path)
		got, err := Check(ctx, path)
		if err != nil || got != want {
			t.Fatalf("Check = %v, %v; want %v", got, err, want)
		}
		same(t, path, before)
	}

	t.Run("live store", func(t *testing.T) {
		clk := newFakeClock()
		path := dbPath(t)
		s := openStore(t, path, OpenOptions{clock: clk})
		mustWrite(t, s)
		mustWrite(t, s) // the sidecar lags; that is normal
		check(t, path, false)
		if err := s.SetRestorePending(ctx); err != nil {
			t.Fatal(err)
		}
		check(t, path, true) // the flag is only in the WAL: Check reads it
	})
	t.Run("rollback", func(t *testing.T) {
		path := dbPath(t)
		s := openStore(t, path, OpenOptions{})
		mustWrite(t, s)
		closeStore(t, s)
		aside := filepath.Join(t.TempDir(), "aside.db")
		copyFile(t, path, aside)
		s = openStore(t, path, OpenOptions{})
		mustWrite(t, s)
		closeStore(t, s)
		placeDB(t, aside, path)
		check(t, path, true)
		check(t, path, true) // and it set no flag: Open would still decide
	})
	t.Run("marker", func(t *testing.T) {
		path := dbPath(t)
		closeStore(t, openStore(t, path, OpenOptions{}))
		if err := os.WriteFile(path+".home", []byte(`{"marker":"0123456789abcdef","seq":0}`), 0o600); err != nil {
			t.Fatal(err)
		}
		check(t, path, true)
		os.Remove(path + ".home")
		check(t, path, true)
	})
	t.Run("crash copy with a WAL", func(t *testing.T) {
		// The database and its WAL as a crash leaves them. A read-write open
		// would checkpoint the WAL into the file and delete it on close.
		path := dbPath(t)
		s := openStore(t, path, OpenOptions{})
		mustWrite(t, s)
		copyDir := t.TempDir()
		cp := filepath.Join(copyDir, "inference.db")
		for _, suffix := range []string{"", "-wal", ".home"} {
			copyFile(t, path+suffix, cp+suffix)
		}
		if len(fileBytes(t, cp+"-wal")) == 0 {
			t.Fatal("test setup: want a non-empty WAL")
		}
		check(t, cp, false)
	})
	t.Run("missing", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "inference.db")
		if _, err := Check(ctx, path); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("Check of a missing database = %v, want fs.ErrNotExist", err)
		}
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 0 {
			t.Fatalf("Check of a missing database left %v (%v)", entries, err)
		}
	})
}

// ---- fix round 1: publication, shutdown, failed Open, Check ordering ----

// publicationHeld reports whether write holds the publication lock across
// its commit. When it does not, a test lets a racing goroutine finish
// before the publication, the order the race would take.
func publicationHeld(s *Store) bool {
	if s.pubMu.TryLock() {
		s.pubMu.Unlock()
		return false
	}
	return true
}

// TestNoSidecarWriteAfterPendingCommit: once SetRestorePending has
// committed, a due timer must not write the earlier, unflagged state.
func TestNoSidecarWriteAfterPendingCommit(t *testing.T) {
	ctx := context.Background()
	clk := newFakeClock()
	path := dbPath(t)
	s := openStore(t, path, OpenOptions{clock: clk})
	mustWrite(t, s) // arms the timer
	before := fileBytes(t, path+".home")
	timerDone := make(chan struct{})
	var once sync.Once
	s.afterCommit = func() {
		once.Do(func() {
			go func() { clk.Advance(sidecarInterval); close(timerDone) }()
			if !publicationHeld(s) {
				<-timerDone
			}
		})
	}
	if err := s.SetRestorePending(ctx); err != nil {
		t.Fatal(err)
	}
	<-timerDone
	if got := fileBytes(t, path+".home"); !bytes.Equal(got, before) {
		t.Fatalf("sidecar rewritten after the flag committed: %q, was %q", got, before)
	}
}

// TestCloseWaitsForCommittingWriter: Close returns only after a writer that
// had already committed has published, and the sidecar then holds its seq.
func TestCloseWaitsForCommittingWriter(t *testing.T) {
	ctx := context.Background()
	clk := newFakeClock()
	path := dbPath(t)
	s := openStore(t, path, OpenOptions{clock: clk})
	closeDone := make(chan struct{})
	var atClose sidecarBody
	var closeErr error
	var once sync.Once
	s.afterCommit = func() {
		once.Do(func() {
			go func() {
				defer close(closeDone)
				if closeErr = s.Close(); closeErr != nil {
					return
				}
				raw, err := os.ReadFile(path + ".home")
				if err == nil {
					atClose, err = parseSidecar(raw)
				}
				closeErr = err
			}()
			if !publicationHeld(s) {
				<-closeDone
			}
		})
	}
	if err := testWrite(ctx, s); err != nil {
		t.Fatal(err)
	}
	<-closeDone
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	if atClose.Seq != 1 {
		t.Fatalf("sidecar seq %d when Close returned, want 1 (the committed write)", atClose.Seq)
	}
	if err := testWrite(ctx, s); err == nil {
		t.Fatal("write after Close succeeded")
	}
}

// TestFailedOpenLeavesNoTimer: an Open whose first sidecar write fails
// leaves nothing behind that could write the sidecar later.
func TestFailedOpenLeavesNoTimer(t *testing.T) {
	ctx := context.Background()
	clk := newFakeClock()
	path := dbPath(t)
	if err := os.Mkdir(path+".home", 0o700); err != nil { // the sidecar cannot be written
		t.Fatal(err)
	}
	if s, err := Open(ctx, path, OpenOptions{clock: clk}); err == nil {
		s.Close()
		t.Fatal("Open succeeded without a sidecar")
	}
	if n := clk.live(); n != 0 {
		t.Errorf("the failed Open left %d live timers", n)
	}
	if err := os.Remove(path + ".home"); err != nil {
		t.Fatal(err)
	}
	s := openStore(t, path, OpenOptions{}) // the next owner: no sidecar, so pending
	if !isPending(t, s) {
		t.Fatal("reopen without a sidecar: not pending")
	}
	clk.Advance(time.Minute)
	if _, err := os.Stat(path + ".home"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the failed Open's timer wrote the sidecar under the next owner: %v", err)
	}
}

// TestCheckDuringLiveWrites: a commit, or a ConfirmRestore, that rewrites
// the sidecar between Check's two reads is not a restore.
func TestCheckDuringLiveWrites(t *testing.T) {
	ctx := context.Background()
	acts := map[string]func(t *testing.T, s *Store){
		"commit": mustWrite,
		"confirm": func(t *testing.T, s *Store) {
			if err := s.ConfirmRestore(ctx); err != nil {
				t.Error(err)
			}
		},
	}
	for name, act := range acts {
		t.Run(name, func(t *testing.T) {
			clk := newFakeClock()
			path := dbPath(t)
			s := openStore(t, path, OpenOptions{clock: clk})
			ran := false
			checkBetweenReads = func() {
				if ran {
					return
				}
				ran = true
				clk.Advance(sidecarInterval) // so the commit writes the sidecar at once
				before := fileBytes(t, path+".home")
				act(t, s)
				if bytes.Equal(before, fileBytes(t, path+".home")) {
					t.Error("test setup: the sidecar should have been rewritten")
				}
			}
			t.Cleanup(func() { checkBetweenReads = nil })
			pending, err := Check(ctx, path)
			if !ran {
				t.Fatal("test setup: the hook did not run")
			}
			if err != nil || pending {
				t.Fatalf("Check = %v, %v during a live %s; want false", pending, err, name)
			}
		})
	}
}
