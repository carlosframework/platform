package inferencebox

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// flushFixture is a database at path and a fake litestream restore that
// writes, on try i, copies[min(i, len-1)].
type flushFixture struct {
	t      *testing.T
	dir    string
	path   string
	copies []string
	runs   int
	logs   *logRecorder
}

// run is the fake Run: it checks the argv and the flush config, then
// writes this try's copy to the -o path (which must not exist yet).
func (f *flushFixture) run(rt string) func(ctx context.Context, argv []string) ([]byte, error) {
	return func(ctx context.Context, argv []string) ([]byte, error) {
		t := f.t
		cfg := filepath.Join(rt, "flush.yml")
		if len(argv) != 7 || argv[0] != LitestreamBin || argv[1] != "restore" || argv[2] != "-config" ||
			argv[3] != cfg || argv[4] != "-o" || argv[6] != f.path {
			t.Fatalf("Run argv %q", argv)
		}
		out := argv[5]
		if filepath.Dir(out) != f.dir || !strings.HasPrefix(filepath.Base(out), ".flush-") || !strings.HasSuffix(out, ".db") {
			t.Fatalf("restore output %q is not a .flush-*.db beside the database", out)
		}
		if _, err := os.Lstat(out); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("restore output %q exists before the restore", out)
		}
		body, err := os.ReadFile(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if string(body) != replicaConfigFor(f.path, Env{Bucket: "dep-bucket", Region: "eu-west-1"}) {
			t.Fatalf("flush config %q", body)
		}
		if fi, err := os.Stat(cfg); err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("flush config mode %v, %v", fi.Mode(), err)
		}
		src := f.copies[min(f.runs, len(f.copies)-1)]
		f.runs++
		copyFile(t, src, out)
		return nil, nil
	}
}

func (f *flushFixture) deps(tries int) FlushDeps {
	f.logs = &logRecorder{}
	rt := f.t.TempDir()
	tick := make(chan time.Time, tries)
	for range tries {
		tick <- time.Now()
	}
	return FlushDeps{
		Getenv:     replicateEnv(f.t),
		Euid:       1000,
		Confirmed:  func() (bool, error) { return Confirmed(context.Background(), f.path) },
		WriteSeq:   ReadWriteSeq,
		Run:        f.run(rt),
		Tick:       tick,
		Tries:      tries,
		RuntimeDir: rt,
		Logf:       f.logs.logf,
		dbPath:     f.path,
	}
}

// noFlushNames fails if any .flush-* name is left beside the database.
func (f *flushFixture) noFlushNames() {
	f.t.Helper()
	ents, err := os.ReadDir(f.dir)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".flush-") {
			f.t.Errorf("left %s", e.Name())
		}
	}
}

// seqFixture is a confirmed database closed at write_seq n, with copies of
// it at n-2 and n-1 taken on the way (VACUUM INTO, as a backup would).
func seqFixture(t *testing.T) (*flushFixture, string, int64) {
	t.Helper()
	dir := t.TempDir()
	f := &flushFixture{t: t, dir: dir, path: filepath.Join(dir, "inference.db")}
	st := confirmedStore(t, f.path)
	next := 0
	commitTo(t, st, f.path, 8, &next)
	snaps := t.TempDir()
	for _, seq := range []int64{8, 9} {
		commitTo(t, st, f.path, seq, &next)
		vacuumInto(t, f.path, filepath.Join(snaps, fmt.Sprintf("seq-%d.db", seq)))
	}
	commitTo(t, st, f.path, 10, &next)
	closeStore(t, st)
	copyFile(t, f.path, filepath.Join(snaps, "seq-10.db"))
	_, seq, err := ReadWriteSeq(context.Background(), f.path)
	if err != nil || seq != 10 {
		t.Fatalf("fixture at %d, %v", seq, err)
	}
	return f, snaps, seq
}

func TestFlushWaitsForTheFinalSeq(t *testing.T) {
	f, snaps, n := seqFixture(t)
	f.copies = []string{filepath.Join(snaps, "seq-8.db"), filepath.Join(snaps, "seq-9.db"), filepath.Join(snaps, "seq-10.db")}
	d := f.deps(12)
	if err := Flush(context.Background(), d); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if f.runs != 3 {
		t.Fatalf("restores %d, want 3", f.runs)
	}
	if got := f.logs.take(); !slices.Equal(got, []string{fmt.Sprintf("final WAL shipped: write_seq %d", n)}) {
		t.Fatalf("logs %q", got)
	}
	f.noFlushNames()
	if _, err := os.Stat(filepath.Join(d.RuntimeDir, "flush.yml")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("flush.yml left: %v", err)
	}
}

func TestFlushReplicaBehind(t *testing.T) {
	f, snaps, n := seqFixture(t)
	f.copies = []string{filepath.Join(snaps, "seq-9.db")}
	marker, _, err := ReadWriteSeq(context.Background(), f.path)
	if err != nil {
		t.Fatal(err)
	}
	err = Flush(context.Background(), f.deps(3))
	want := fmt.Sprintf("replica behind: local %d (marker %s), replica %d (marker %s); delete nothing; fix bucket access, start both units, then stop them again",
		n, marker, n-1, marker)
	if err == nil || err.Error() != want {
		t.Fatalf("Flush = %v\nwant %s", err, want)
	}
	if f.runs != 3 {
		t.Fatalf("restores %d, want 3", f.runs)
	}
	if got := f.logs.take(); len(got) != 0 {
		t.Fatalf("logs %q, want none", got)
	}
	f.noFlushNames()
}

// TestFlushRunFails: every restore fails; the last error is returned and
// nothing is left behind.
func TestFlushRunFails(t *testing.T) {
	f, _, _ := seqFixture(t)
	d := f.deps(3)
	d.Run = func(ctx context.Context, argv []string) ([]byte, error) {
		f.runs++
		out := argv[5]
		if err := os.WriteFile(out+".tmp", []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}
		return []byte("no matching backups\n"), fmt.Errorf("exit status %d", f.runs)
	}
	err := Flush(context.Background(), d)
	if err == nil || err.Error() != "inference box: litestream restore: exit status 3: no matching backups" {
		t.Fatalf("Flush = %v", err)
	}
	if f.runs != 3 {
		t.Fatalf("restores %d", f.runs)
	}
	if got := f.logs.take(); len(got) != 0 {
		t.Fatalf("logs %q", got)
	}
	f.noFlushNames()
}

func TestFlushNothingToShip(t *testing.T) {
	for name, setup := range map[string]func(t *testing.T, path string){
		"absent": func(t *testing.T, path string) {},
		"pending": func(t *testing.T, path string) {
			closeStore(t, openStore(t, path))
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			f := &flushFixture{t: t, dir: dir, path: filepath.Join(dir, "inference.db")}
			setup(t, f.path)
			d := f.deps(3)
			d.WriteSeq = func(context.Context, string) (string, int64, error) {
				t.Fatal("WriteSeq called for an unconfirmed database")
				return "", 0, nil
			}
			if err := Flush(context.Background(), d); err != nil {
				t.Fatalf("Flush = %v", err)
			}
			if f.runs != 0 {
				t.Fatalf("restores %d", f.runs)
			}
			if got := f.logs.take(); !slices.Equal(got, []string{"nothing to ship: the database is not confirmed, so it was never replicated"}) {
				t.Fatalf("logs %q", got)
			}
		})
	}
}

// TestFlushConfirmError (preflight F12): Flush returns the error, so the
// unit's Result is not success.
func TestFlushConfirmError(t *testing.T) {
	dir := t.TempDir()
	f := &flushFixture{t: t, dir: dir, path: filepath.Join(dir, "inference.db")}
	d := f.deps(3)
	boom := errors.New("disk on fire")
	d.Confirmed = func() (bool, error) { return true, boom }
	err := Flush(context.Background(), d)
	if !errors.Is(err, boom) || err.Error() != "cannot read whether the database is confirmed: disk on fire" {
		t.Fatalf("Flush = %v", err)
	}
	if f.runs != 0 {
		t.Fatalf("restores %d", f.runs)
	}
}

func TestFlushRefusesRoot(t *testing.T) {
	dir := t.TempDir()
	f := &flushFixture{t: t, dir: dir, path: filepath.Join(dir, "inference.db")}
	d := f.deps(3)
	d.Euid = 0
	d.Confirmed = func() (bool, error) { t.Fatal("Confirmed called as root"); return true, nil }
	if err := Flush(context.Background(), d); !errors.Is(err, errEnvRoot) {
		t.Fatalf("Flush as root = %v", err)
	}
}

// TestFlushRefusesAnotherHistory (R3 P1-1, on plan 1's real store): the
// bucket holds a replica of an older history at write_seq 100, and the
// database on the box is a seq-40 copy confirmed over and committed on to
// 60, with a new marker. The replica's write_seq is higher, but it is not
// this database: Flush must say behind, naming both markers, and never
// "shipped". A copy of the database itself ships.
func TestFlushRefusesAnotherHistory(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	keep := t.TempDir()
	f := &flushFixture{t: t, dir: dir, path: filepath.Join(dir, "inference.db")}
	next := 0

	st := confirmedStore(t, f.path)
	commitTo(t, st, f.path, 40, &next)
	closeStore(t, st)
	seq40 := filepath.Join(keep, "seq-40.db")
	copyFile(t, f.path, seq40)
	st = openStore(t, f.path)
	commitTo(t, st, f.path, 100, &next)
	closeStore(t, st)
	replica := filepath.Join(keep, "replica-100.db")
	copyFile(t, f.path, replica)
	oldMarker, _, err := ReadWriteSeq(ctx, replica)
	if err != nil {
		t.Fatal(err)
	}

	// The seq-40 copy put back with its sidecar removed, confirmed (the
	// marker rotates), committed through 60.
	putBack(t, seq40, f.path)
	if err := os.Remove(f.path + ".home"); err != nil {
		t.Fatal(err)
	}
	st = openStore(t, f.path)
	if pending, err := st.RestorePending(ctx); err != nil || !pending {
		t.Fatalf("the put-back copy is not pending: %v, %v", pending, err)
	}
	if err := st.ConfirmRestore(ctx); err != nil {
		t.Fatal(err)
	}
	commitTo(t, st, f.path, 60, &next)
	closeStore(t, st)
	newMarker, local, err := ReadWriteSeq(ctx, f.path)
	if err != nil || local != 60 || newMarker == oldMarker {
		t.Fatalf("database at %d marker %q (old %q), %v", local, newMarker, oldMarker, err)
	}

	f.copies = []string{replica}
	err = Flush(ctx, f.deps(3))
	want := fmt.Sprintf("replica behind: local 60 (marker %s), replica 100 (marker %s); delete nothing; fix bucket access, start both units, then stop them again",
		newMarker, oldMarker)
	if err == nil || err.Error() != want {
		t.Fatalf("Flush over another history = %v\nwant %s", err, want)
	}
	if got := f.logs.take(); len(got) != 0 {
		t.Fatalf("logs %q, want no shipped line", got)
	}
	if f.runs != 3 {
		t.Fatalf("restores %d, want 3", f.runs)
	}
	f.noFlushNames()

	// A replica of this database (new marker, seq 60) ships.
	current := filepath.Join(keep, "current.db")
	copyFile(t, f.path, current)
	f.copies, f.runs = []string{current}, 0
	if err := Flush(ctx, f.deps(3)); err != nil {
		t.Fatalf("Flush with this database's replica: %v", err)
	}
	if got := f.logs.take(); !slices.Equal(got, []string{"final WAL shipped: write_seq 60"}) {
		t.Fatalf("logs %q", got)
	}
	if f.runs != 1 {
		t.Fatalf("restores %d, want 1", f.runs)
	}
	f.noFlushNames()
}

// damageTable overwrites the root page of table in the closed database at
// path with garbage. Pages outside it, meta's among them, are untouched,
// so ReadWriteSeq still reads the marker and write_seq (the #1443 class:
// a replica that reads but does not restore).
func damageTable(t *testing.T, path, table string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	var pageSize, root int64
	err = db.QueryRow(`SELECT (SELECT page_size FROM pragma_page_size), rootpage FROM sqlite_master WHERE type = 'table' AND name = ?`, table).
		Scan(&pageSize, &root)
	db.Close()
	if err != nil || root < 2 {
		t.Fatalf("root page of %s: %d, %v", table, root, err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteAt(bytes.Repeat([]byte{0xff}, int(pageSize)), (root-1)*pageSize); err != nil {
		t.Fatal(err)
	}
}

// TestFlushRefusesACopyThatFailsItsCheck (Fable final P2-1): a replica
// whose copy carries this database's marker and final write_seq but fails
// the integrity check Ensure would run on it is not shipped. Flush returns
// the check's error, so the unit's Result is not success and the restore
// procedure deletes nothing, and it never logs "final WAL shipped".
func TestFlushRefusesACopyThatFailsItsCheck(t *testing.T) {
	f, snaps, _ := seqFixture(t)
	damaged := filepath.Join(snaps, "seq-10-damaged.db")
	copyFile(t, filepath.Join(snaps, "seq-10.db"), damaged)
	damageTable(t, damaged, "credits_applied")
	marker, _, err := ReadWriteSeq(context.Background(), f.path)
	if err != nil {
		t.Fatal(err)
	}
	if m, s, err := ReadWriteSeq(context.Background(), damaged); err != nil || m != marker || s != 10 {
		t.Fatalf("the damaged copy must still read as marker %q seq 10: %q %d, %v", marker, m, s, err)
	}
	f.copies = []string{damaged}
	err = Flush(context.Background(), f.deps(3))
	if err == nil || !strings.HasPrefix(err.Error(), "the replica's copy failed its check, so a restore from it would be refused: ") {
		t.Fatalf("Flush over a copy that fails its check = %v", err)
	}
	if got := f.logs.take(); len(got) != 0 {
		t.Fatalf("logs %q, want no shipped line", got)
	}
	if f.runs != 3 {
		t.Fatalf("restores %d, want 3", f.runs)
	}
	f.noFlushNames()
}
