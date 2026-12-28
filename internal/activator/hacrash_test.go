package activator

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/crashcopy"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicagen"
)

// crashSvc is a generations host awake on this box, its crash records in a
// directory of the test's.
func crashSvc(t *testing.T) (*haSvc, *actEntry, *servingUnit, string) {
	t.Helper()
	fixedBox(t, "single")
	s := haService(t, "shop.example.com")
	dir := filepath.Join(t.TempDir(), "crash")
	s.b.CrashDir = dir
	u := trackServing(t, s)
	e, err := s.wakeForTest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return s, e, u, dir
}

// crash kills the agent with rows more rows accepted and never uploaded,
// and answers the agent that replaces it.
func (s *haSvc) crash(t *testing.T, u *servingUnit, from, rows int) *haSvc {
	t.Helper()
	dir := s.b.CrashDir
	s.abandon()
	s.insertRows(t, from, rows)
	next := restartWithSweep(t, s, u, true)
	next.b.CrashDir = dir
	return next
}

func rowsIn(t *testing.T, path string) (n int) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.QueryRow("select count(*) from t").Scan(&n); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return n
}

func (s *haSvc) syncNow(t *testing.T, e *actEntry) {
	t.Helper()
	if err := e.rep.(interface{ SyncAndWait(context.Context) error }).SyncAndWait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

const crashHost = "shop.example.com"

func crashStateOf(t *testing.T, dir string) crashcopy.State {
	t.Helper()
	st, err := crashcopy.Load(dir, crashHost)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// crashCopies is the host's copies, which must be there, hold these numbers
// of rows and be what the box's alert counts.
func crashCopies(t *testing.T, dir string, rows ...int) []crashcopy.Copy {
	t.Helper()
	st := crashStateOf(t, dir)
	if len(st.Copies) != len(rows) {
		t.Fatalf("copies %+v, want %d", st.Copies, len(rows))
	}
	for i, c := range st.Copies {
		if n := rowsIn(t, c.Copy); n != rows[i] {
			t.Fatalf("copy %d holds %d rows, want %d", i, n, rows[i])
		}
	}
	if kept, err := crashcopy.Kept(dir); err != nil || kept[crashHost] != len(rows) {
		t.Fatalf("the alert counts %v, %v; want %d", kept, err, len(rows))
	}
	return st.Copies
}

// An agent that dies under a writing app: the next start is from the store,
// and a copy holds the writes it is missing. Nothing after it touches the
// copy: not the ordinary sleeps and wakes, not the next crashes. The fourth
// crash's data is only set aside, until an operator has removed a copy.
func TestACrashKeepsACopy(t *testing.T) {
	ctx := context.Background()
	s, e, u, dir := crashSvc(t)
	s.insertRows(t, 0, 5)
	s.stopForTest(e)
	e, err := s.wakeForTest(ctx)
	if err != nil {
		t.Fatal(err)
	}
	crashCopies(t, dir)
	s.insertRows(t, 5, 3)
	s.syncNow(t, e)

	next := s.crash(t, u, 8, 4)
	if e, err = next.wakeForTest(ctx); err != nil {
		t.Fatal(err)
	}
	requireRows(t, next, 8)
	h, _ := next.head(t)
	c := crashCopies(t, dir, 12)[0]
	if c.Crashed != h.Predecessor || c.Started != h.Generation || c.TXID != h.StartTXID || c.At.IsZero() {
		t.Fatalf("copy %+v for head %+v", c, h)
	}

	for i := range 2 {
		next.insertRows(t, 8+i, 1)
		next.stopForTest(e)
		next.touchDB(t)
		if e, err = next.wakeForTest(ctx); err != nil {
			t.Fatal(err)
		}
		requireRows(t, next, 9+i)
		if again := crashCopies(t, dir, 12)[0]; again != c {
			t.Fatalf("after an ordinary start: %+v, was %+v", again, c)
		}
	}

	next.syncNow(t, e)
	want := []int{12}
	for i := range 3 {
		next = next.crash(t, u, 10, 6+i)
		if _, err = next.wakeForTest(ctx); err != nil {
			t.Fatal(err)
		}
		requireRows(t, next, 10)
		if len(want) < maxCrashCopies {
			want = append(want, 16+i)
		}
		if got := crashCopies(t, dir, want...); got[0] != c {
			t.Fatalf("crash %d changed the first copy: %+v, was %+v", i+2, got[0], c)
		}
	}
	if n := rowsIn(t, next.b.pathsFor(next.rt).dbPath+staleSuffix); n != 18 {
		t.Fatalf("the fourth crash's data was set aside with %d rows, want 18", n)
	}

	if err := os.Remove(c.Copy); err != nil {
		t.Fatal(err)
	}
	if kept, err := crashcopy.Kept(dir); err != nil || kept[crashHost] != 2 {
		t.Fatalf("the alert counts %v, %v after one was removed", kept, err)
	}
	next = next.crash(t, u, 10, 9)
	if _, err = next.wakeForTest(ctx); err != nil {
		t.Fatal(err)
	}
	crashCopies(t, dir, 16, 17, 19)
}

// touchDB changes the sleeping host's database file, so that the next wake
// cannot keep it, without a crash.
func (s *haSvc) touchDB(t *testing.T) {
	t.Helper()
	path := s.b.pathsFor(s.rt).dbPath
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
}

// storeFault is a files store with one call of the test's in front.
type storeFault struct {
	release.Store
	get func(key string) error
	// put runs in place of a Put; do makes it.
	put func(key string, do func() error) error
}

func (f storeFault) Get(ctx context.Context, key string) ([]byte, string, error) {
	if f.get != nil {
		if err := f.get(key); err != nil {
			return nil, "", err
		}
	}
	return f.Store.Get(ctx, key)
}

func (f storeFault) Put(ctx context.Context, key string, body []byte, ifMatch string) (etag string, err error) {
	if f.put == nil {
		return f.Store.Put(ctx, key, body, ifMatch)
	}
	err = f.put(key, func() (err error) {
		etag, err = f.Store.Put(ctx, key, body, ifMatch)
		return err
	})
	return etag, err
}

var errStoreOut = errors.New("the store is out")

// failWake makes one wake through store f fail, and by f.
func (s *haSvc) failWake(t *testing.T, f storeFault) {
	t.Helper()
	f.Store = s.b.FilesStore
	s.b.FilesStore = f
	defer func() { s.b.FilesStore = f.Store }()
	if _, err := s.wakeForTest(context.Background()); !errors.Is(err, errStoreOut) {
		t.Fatalf("the wake without its store: %v", err)
	}
}

// The points of a wake at which its store can fail.
func wakeFaults() map[string]storeFault {
	isHead := func(key string) bool { return strings.HasSuffix(key, "/head.json") }
	out := func(is func(string) bool) func(string) error {
		return func(key string) error {
			if is(key) {
				return errStoreOut
			}
			return nil
		}
	}
	return map[string]storeFault{
		"before the set-aside": {get: out(isHead)},
		"after the restore":    {get: out(func(key string) bool { return strings.HasSuffix(key, hostfiles.ManifestKey("")) })},
		"at the switch, which did not land": {put: func(key string, do func() error) error {
			if isHead(key) {
				return errStoreOut
			}
			return do()
		}},
		"at the switch, which landed": {put: func(key string, do func() error) error {
			if err := do(); err != nil || !isHead(key) {
				return err
			}
			return errStoreOut
		}},
	}
}

// failOnceRunning makes one wake fail after its app has written and its
// replication has started, which writes to the database itself.
func (s *haSvc) failOnceRunning(t *testing.T) {
	t.Helper()
	start, store := s.ctl.onStart, s.b.FilesStore
	defer func() { s.ctl.onStart, s.b.FilesStore = start, store }()
	ran := false
	s.ctl.onStart = func() {
		start()
		s.insertRows(t, 900, 1)
		ran, s.b.FilesStore = true, nil
	}
	if _, err := s.wakeForTest(context.Background()); err == nil || !strings.Contains(err.Error(), "no files store") || !ran {
		t.Fatalf("the wake: %v, its app ran: %v", err, ran)
	}
	s.unit.stopped()
}

// Wakes that fail, wherever they fail and in whatever order, leave the crash
// before them its one copy, and are no crashes themselves.
func TestFailedWakesAfterACrashKeepItsCopy(t *testing.T) {
	faults := wakeFaults()
	all := slices.Sorted(maps.Keys(faults))
	cases := [][]string{append(append([]string{}, all...), all...)}
	slices.Reverse(cases[0])
	cases = append(cases, all, []string{"at the switch, which landed", "after the restore", "after the restore"})
	for _, name := range all {
		cases = append(cases, []string{name, name})
	}
	for _, names := range cases {
		t.Run(strings.Join(names, "; "), func(t *testing.T) {
			s, e, u, dir := crashSvc(t)
			s.insertRows(t, 0, 5)
			// The crash comes before the run's first renewal: its lock still
			// carries the bound of the clean stop before it.
			s.stopForTest(e)
			if _, err := s.wakeForTest(context.Background()); err != nil {
				t.Fatal(err)
			}
			next := s.crash(t, u, 5, 4)
			landed := "" // the first start that switched head.json
			for _, name := range names {
				next.failWake(t, faults[name])
				if landed == "" && strings.HasSuffix(name, "which landed") {
					h, _ := next.head(t)
					landed = h.Generation
				}
			}
			if _, err := next.wakeForTest(context.Background()); err != nil {
				t.Fatal(err)
			}
			requireRows(t, next, 5)
			c := crashCopies(t, dir, 9)[0]
			h, _ := next.head(t)
			if landed == "" {
				landed = h.Generation
			}
			if c.TXID != h.StartTXID || c.Started != landed {
				t.Fatalf("copy %+v for head %+v, want it started from in %s", c, h, landed)
			}
		})
	}
}

// A wake that ran the app and its replication and then failed has served
// nothing: it is no crash, though the database was written.
func TestAWakeThatFailedOnceRunningIsNoCrash(t *testing.T) {
	ctx := context.Background()
	s, e, u, dir := crashSvc(t)
	s.insertRows(t, 0, 5)
	s.stopForTest(e)
	s.failOnceRunning(t)
	e, err := s.wakeForTest(ctx)
	if err != nil {
		t.Fatal(err)
	}
	crashCopies(t, dir)
	s.syncNow(t, e)
	next := s.crash(t, u, 5, 4)
	for range 2 {
		next.failOnceRunning(t)
	}
	if _, err := next.wakeForTest(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(crashStateOf(t, dir).Copies); n != 1 {
		t.Fatalf("%d copies, want the crash's", n)
	}
}

// restoreOnly is a start that switches head.json, and whose agent dies
// before anything runs.
func (s *haSvc) restoreOnly(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	l, err := s.b.Acquire(ctx, s.rt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.b.Restore(ctx, s.rt); err != nil {
		t.Fatal(err)
	}
	if err := l.Release(ctx); err != nil {
		t.Fatal(err)
	}
}

// A start that never ran wrote nothing: it is no crash. One that was written
// to is.
func TestAStartThatNeverRanIsNoCrash(t *testing.T) {
	t.Run("after a clean stop", func(t *testing.T) {
		s, e, _, dir := crashSvc(t)
		s.insertRows(t, 0, 5)
		s.stopForTest(e)
		s.touchDB(t)
		for range 3 {
			s.restoreOnly(t)
		}
		crashCopies(t, dir)
	})
	t.Run("after a crash", func(t *testing.T) {
		s, e, u, dir := crashSvc(t)
		s.insertRows(t, 0, 5)
		s.syncNow(t, e)
		next := s.crash(t, u, 5, 4)
		for range 3 {
			next.restoreOnly(t)
			crashCopies(t, dir, 9)
		}
		next.insertRows(t, 5, 2)
		next.restoreOnly(t)
		crashCopies(t, dir, 9, 7)
	})
}

// A stop that uploaded everything and could not write its local record is
// not clean, and not a crash either.
func TestAFinalizedStopIsNoCrash(t *testing.T) {
	s, e, _, dir := crashSvc(t)
	s.insertRows(t, 0, 5)
	at := recordPath(s.b.pathsFor(s.rt), s.rt.Host)
	if err := os.MkdirAll(filepath.Join(at, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	s.stopForTest(e)
	if m := s.lockView(t).Lock.Release; m == nil || m.Clean || !m.Finalized {
		t.Fatalf("the fixture's stop left %+v", m)
	}
	if err := os.RemoveAll(at); err != nil {
		t.Fatal(err)
	}
	// A take that fails replaces the marker with its own.
	s.failWake(t, wakeFaults()["before the set-aside"])
	if _, err := s.wakeForTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	requireRows(t, s, 5)
	crashCopies(t, dir)
}

// Notes that cannot be read are left as they are: the copies they name stay,
// the starts go on, and the alert fires.
func TestUnreadableNotesAreLeftAlone(t *testing.T) {
	ctx := context.Background()
	s, e, u, dir := crashSvc(t)
	s.insertRows(t, 0, 5)
	s.syncNow(t, e)
	next := s.crash(t, u, 5, 4)
	if _, err := next.wakeForTest(ctx); err != nil {
		t.Fatal(err)
	}
	c := crashCopies(t, dir, 9)[0]
	if err := os.WriteFile(crashcopy.Path(dir, crashHost), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		next = next.crash(t, u, 5, 3)
		if _, err := next.wakeForTest(ctx); err != nil {
			t.Fatal(err)
		}
		requireRows(t, next, 5)
	}
	if n := rowsIn(t, c.Copy); n != 9 {
		t.Fatalf("the copy holds %d rows, want 9", n)
	}
	if body, err := os.ReadFile(crashcopy.Path(dir, crashHost)); err != nil || string(body) != "{" {
		t.Fatalf("the notes were changed: %q, %v", body, err)
	}
	if kept, err := crashcopy.Kept(dir); err == nil || kept[crashHost] != 1 {
		t.Fatalf("the alert counts %v, %v", kept, err)
	}
}

// Notes that cannot be written fail no start. The data of a crash that could
// not be noted is set aside as any other's, and nothing is moved to a name
// that nobody would find.
func TestNotesThatCannotBeWrittenStopNoStart(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	ctx := context.Background()
	s, e, u, dir := crashSvc(t)
	s.insertRows(t, 0, 5)
	s.syncNow(t, e)
	next := s.crash(t, u, 5, 4)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	e, err := next.wakeForTest(ctx)
	if err != nil {
		t.Fatal(err)
	}
	requireRows(t, next, 5)
	db := next.b.pathsFor(next.rt).dbPath
	if n := rowsIn(t, db+staleSuffix); n != 9 {
		t.Fatalf("set aside with %d rows, want 9", n)
	}
	if left, err := filepath.Glob(db + ".crash-*"); err != nil || len(left) != 0 {
		t.Fatalf("an unnoted copy: %v, %v", left, err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// The run that could not be noted is not judged by an older one's note.
	next.stopForTest(e)
	next.touchDB(t)
	if _, err := next.wakeForTest(ctx); err != nil {
		t.Fatal(err)
	}
	crashCopies(t, dir)
}

// Whatever permissions the app gave its own files, a crash's copy is made
// and the starts after it go on.
func TestTheAppsPermissionsDoNotStopAStartAfterACrash(t *testing.T) {
	s, e, u, dir := crashSvc(t)
	s.insertRows(t, 0, 5)
	s.syncNow(t, e)
	files := hostFilesDir(s.b.pathsFor(s.rt), s.rt.Host)
	if err := errors.Join(os.MkdirAll(files, 0o700), os.WriteFile(filepath.Join(files, "f"), nil, 0o600), os.Chmod(files, 0o500)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		filepath.WalkDir(s.b.pathsFor(s.rt).dataDir, func(p string, d fs.DirEntry, _ error) error {
			if d != nil && d.IsDir() {
				os.Chmod(p, 0o700)
			}
			return nil
		})
	})
	next := s.crash(t, u, 5, 4)
	if _, err := next.wakeForTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c := crashCopies(t, dir, 9)[0]; !exists(filepath.Join(c.Files, "f")) {
		t.Fatalf("the files are not in %s", c.Files)
	}
}

// crashInWAL is a crash whose last four rows are all in the WAL, with a file
// beside them, after an earlier crash that left nine rows.
func crashInWAL(t *testing.T) (*haSvc, *servingUnit, string) {
	t.Helper()
	s, e, u, dir := crashSvc(t)
	s.insertRows(t, 0, 5)
	s.syncNow(t, e)
	s = s.crash(t, u, 5, 4)
	e, err := s.wakeForTest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	s.insertRows(t, 5, 2)
	s.syncNow(t, e)
	s.abandon()
	p := s.b.pathsFor(s.rt)
	if err := os.MkdirAll(hostFilesDir(p, s.rt.Host), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hostFilesDir(p, s.rt.Host), "late"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	walRows(t, p.dbPath, 7, 4)
	main, alone := p.dbPath, filepath.Join(t.TempDir(), "main.db")
	if body, err := os.ReadFile(main); err != nil || os.WriteFile(alone, body, 0o600) != nil {
		t.Fatal(err)
	}
	if n := rowsIn(t, alone); n != 7 {
		t.Fatalf("the fixture's database file has %d rows without its WAL, want 7", n)
	}
	next := restartWithSweep(t, s, u, true)
	next.b.CrashDir = dir
	return next, u, dir
}

// A move cut before or after any of its renames: the next start finishes it,
// and the crash before it keeps its own copy.
func TestAMoveCutShortIsFinished(t *testing.T) {
	for _, landed := range []bool{false, true} {
		for cut := range 3 {
			next, _, dir := crashInWAL(t)
			real, moves := crashMove, 0
			setKnob(t, &crashMove, func(d, from, to string) error {
				moves++
				if moves-1 != cut {
					return real(d, from, to)
				}
				if landed {
					if err := real(d, from, to); err != nil {
						t.Error(err)
					}
				}
				return errStoreOut
			})
			if _, err := next.wakeForTest(context.Background()); !errors.Is(err, errStoreOut) {
				t.Fatalf("the wake went on: %v", err)
			}
			// What the alert counts can be recovered from: the database is
			// there last.
			want := 1
			if landed && cut == 2 {
				want = 2
			}
			if kept, err := crashcopy.Kept(dir); err != nil || kept[crashHost] != want {
				t.Fatalf("cut %d, landed %v: the alert counts %v, %v; want %d", cut, landed, kept, err, want)
			}
			crashMove = real
			if _, err := next.wakeForTest(context.Background()); err != nil {
				t.Fatal(err)
			}
			requireRows(t, next, 7)
			c := crashCopies(t, dir, 9, 11)[1]
			if !exists(filepath.Join(c.Files, "late")) {
				t.Fatalf("cut %d: the crash's files are not in %s", cut, c.Files)
			}
		}
	}
}

// cutAfterWAL makes a wake that moves the crash's WAL and then no more.
func (s *haSvc) cutAfterWAL(t *testing.T) (real func(dir, from, to string) error) {
	t.Helper()
	real = crashMove
	moves := 0
	setKnob(t, &crashMove, func(d, from, to string) error {
		if moves++; moves > 1 {
			return errStoreOut
		}
		return real(d, from, to)
	})
	if _, err := s.wakeForTest(context.Background()); !errors.Is(err, errStoreOut) {
		t.Fatalf("the wake went on: %v", err)
	}
	return real
}

// A move cut short is never finished with another database than the crash's.
func TestAMoveCutShortTakesNoOtherDatabase(t *testing.T) {
	next, _, dir := crashInWAL(t)
	crashMove = next.cutAfterWAL(t)
	db := next.b.pathsFor(next.rt).dbPath
	if err := errors.Join(os.Rename(db, db+".old"), ensureDB(db)); err != nil {
		t.Fatal(err)
	}
	if _, err := next.wakeForTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	requireRows(t, next, 7)
	crashCopies(t, dir, 9)
}

// A move cut short is finished although nobody can tell whether the copy is
// there: the database is still the crash's, and its WAL is gone from it.
func TestAMoveCutShortIsFinishedUnseen(t *testing.T) {
	next, _, dir := crashInWAL(t)
	crashMove = next.cutAfterWAL(t)
	st := crashStateOf(t, dir)
	last := &st.Copies[len(st.Copies)-1]
	at := last.Copy
	file := filepath.Join(t.TempDir(), "file")
	last.Copy = filepath.Join(file, filepath.Base(at)) // beneath a file: no answer
	if err := errors.Join(os.WriteFile(file, nil, 0o600), crashcopy.Save(dir, st)); err != nil {
		t.Fatal(err)
	}
	if there, err := last.There(); there || err == nil {
		t.Fatalf("case not reached: %v, %v", there, err)
	}
	if _, err := next.wakeForTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	requireRows(t, next, 7)
	if n := rowsIn(t, at); n != 11 {
		t.Fatalf("the copy holds %d rows, want 11", n)
	}
}

// With a copy missing and the local database not to be looked at, the start
// does not go on to set the data aside: it may be half of that copy.
func TestAMoveCutShortWaitsForItsDatabase(t *testing.T) {
	const host = "shop.example.com"
	for _, there := range []bool{false, true} {
		dir, file := t.TempDir(), filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		c := crashcopy.Copy{Copy: filepath.Join(dir, "gone"), DB: crashcopy.File{Inode: 1}}
		if there {
			c.Copy = file
		}
		if err := crashcopy.Save(dir, crashcopy.State{Host: host, Copies: []crashcopy.Copy{c}}); err != nil {
			t.Fatal(err)
		}
		b := &ExecBackend{CrashDir: dir}
		p := instancePaths{dbPath: filepath.Join(file, host+".db"), dataDir: dir} // beneath a file: no answer
		err := b.keepCrashCopy(p, host, hafresh.View{}, &lease.Take{}, "life")
		if (err == nil) != there {
			t.Errorf("copy there %v: %v", there, err)
		}
	}
}

// The copy's names fit in a directory entry however long the host's is, and
// the database, its WAL and the files each get their own.
func TestACrashCopysNamesFit(t *testing.T) {
	const labels = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa."
	for _, n := range []int{16, 180, 196, 197, 199, 200, 201, 231, 245} {
		host := strings.Repeat(labels, 4)[:n-1] + "z"
		dir := t.TempDir()
		p := instancePaths{dbPath: filepath.Join(dir, host+".db"), dataDir: dir}
		if err := errors.Join(os.WriteFile(p.dbPath, []byte("db"), 0o600), os.WriteFile(p.dbPath+"-wal", []byte("wal"), 0o600),
			os.Mkdir(filepath.Join(dir, host), 0o700)); err != nil {
			t.Fatal(err)
		}
		b := &ExecBackend{}
		c, err := b.newCrashCopy(p, host, replicagen.Name(1<<62), crashcopy.File{})
		if err != nil {
			t.Fatal(err)
		}
		if err := moveCrashCopy(p, host, c); err != nil {
			t.Errorf("a host of %d bytes: %v", n, err)
			continue
		}
		db, err1 := os.ReadFile(c.Copy)
		wal, err2 := os.ReadFile(c.Copy + "-wal")
		files, err3 := os.Stat(c.Files)
		if err := errors.Join(err1, err2, err3); err != nil || string(db) != "db" || string(wal) != "wal" || !files.IsDir() {
			t.Errorf("a host of %d bytes: %q, %q, %v", n, db, wal, err)
		}
		for _, at := range []string{c.Copy, c.Files} {
			if name := filepath.Base(at); !strings.HasPrefix(name, host[:min(n, 100)]) || !strings.Contains(name, ".crash-") {
				t.Errorf("a host of %d bytes: %s", n, name)
			}
		}
	}
}

// walRows leaves n rows in the database's WAL and none of them in its main
// file, as a killed app does: the files are copied under an open handle.
func walRows(t *testing.T, path string, from, n int) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("pragma wal_autocheckpoint = 0"); err != nil {
		t.Fatal(err)
	}
	for i := range n {
		if _, err := db.Exec("insert into t values (?)", from+i); err != nil {
			t.Fatal(err)
		}
	}
	wal, err := os.ReadFile(path + "-wal")
	if err != nil || len(wal) == 0 {
		t.Fatalf("no WAL: %v", err)
	}
	main, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	if err := errors.Join(os.WriteFile(path, main, 0o600), os.WriteFile(path+"-wal", wal, 0o600)); err != nil {
		t.Fatal(err)
	}
	os.Remove(path + "-shm")
}

// Which local database a crash left, from the box's note of the last run and
// from what the store says.
func TestCrashed(t *testing.T) {
	const gen = "g-00000000000000000005"
	db, written := crashcopy.File{Inode: 7, Size: 1, MtimeNs: 3}, crashcopy.File{Inode: 7, Size: 2, MtimeNs: 5}
	type facts struct {
		run           *crashcopy.LastRun
		gen, lifetime string
		release       *hafresh.Marker
		db            crashcopy.File
		wal           bool
	}
	for _, c := range []struct {
		name string
		edit func(*facts)
		want bool
	}{
		{"a run that wrote", func(*facts) {}, true},
		{"only to its WAL", func(f *facts) { f.db, f.wal = db, true }, true},
		{"a first run, which found no database", func(f *facts) { f.run.DB = crashcopy.File{} }, true},
		{"a failed take since, with the clean stop's bound", func(f *facts) { f.release = &hafresh.Marker{MinTXID: 40} }, true},
		{"never ran", func(f *facts) { f.db = db }, false},
		{"over", func(f *facts) { f.run.Over = true }, false},
		{"stopped, which could not be noted", func(f *facts) { f.release = &hafresh.Marker{Finalized: true} }, false},
		{"stopped clean, which could not be noted", func(f *facts) { f.release = &hafresh.Marker{Clean: true} }, false},
		{"no local database", func(f *facts) { f.db = crashcopy.File{} }, false},
		{"an earlier instance of the name", func(f *facts) { f.run.Lifetime = "old" }, false},
		{"no lifetime", func(f *facts) { f.run.Lifetime, f.lifetime = "", "" }, false},
		{"a run elsewhere since", func(f *facts) { f.gen = "g-00000000000000000006" }, false},
		{"no head.json", func(f *facts) { f.gen, f.run.Gen = replicagen.Root, replicagen.Root }, false},
		{"no run noted", func(f *facts) { f.run = nil }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := facts{run: &crashcopy.LastRun{Lifetime: "life", Gen: gen, DB: db}, gen: gen, lifetime: "life", db: written}
			c.edit(&f)
			if got := crashed(f.run, f.gen, f.lifetime, hafresh.View{Lock: hafresh.Lock{Release: f.release}}, f.db, f.wal); got != c.want {
				t.Fatalf("crashed = %v, want %v", got, c.want)
			}
		})
	}
}
