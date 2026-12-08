package inferencebox

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/carlosframework/platform/internal/inference/store"
	"github.com/carlosframework/platform/internal/ops"
)

// ensureFixture is a state dir, a temp dir and recording fakes.
type ensureFixture struct {
	t        *testing.T
	dir      string
	path     string
	tmp      string
	env      Env
	lists    []string
	runs     [][]string
	removes  []string
	listKeys []string
	listErr  error
	// write is what the fake Run puts at the -o path; nil writes nothing.
	write func(out string)
	// runErr fails the fake Run after write.
	runErr error
}

func newEnsureFixture(t *testing.T) *ensureFixture {
	dir := t.TempDir()
	return &ensureFixture{t: t, dir: dir, path: filepath.Join(dir, "inference.db"), tmp: t.TempDir(),
		env: Env{Bucket: "dep-bucket", Region: "eu-west-1"}}
}

func (f *ensureFixture) deps() EnsureDeps {
	return EnsureDeps{
		List: func(ctx context.Context, prefix string) ([]string, error) {
			f.lists = append(f.lists, prefix)
			return f.listKeys, f.listErr
		},
		Run: func(ctx context.Context, argv []string) ([]byte, error) {
			t := f.t
			f.runs = append(f.runs, argv)
			if len(argv) != 7 || argv[0] != LitestreamBin || argv[1] != "restore" || argv[2] != "-config" ||
				argv[4] != "-o" || argv[6] != f.path {
				t.Fatalf("Run argv %q", argv)
			}
			cfg, out := argv[3], argv[5]
			if filepath.Dir(cfg) != f.tmp {
				t.Fatalf("config %q is not in TempDir %q", cfg, f.tmp)
			}
			body, err := os.ReadFile(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if string(body) != replicaConfigFor(f.path, f.env) {
				t.Fatalf("restore config %q", body)
			}
			if fi, err := os.Stat(cfg); err != nil || fi.Mode().Perm() != 0o600 {
				t.Fatalf("restore config mode %v, %v", fi.Mode(), err)
			}
			if filepath.Dir(out) != f.dir || !strings.HasPrefix(filepath.Base(out), ".restore-") || !strings.HasSuffix(out, ".db") {
				t.Fatalf("restore output %q is not a .restore-*.db beside the database", out)
			}
			if _, err := os.Lstat(out); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("restore output %q exists before the restore", out)
			}
			if f.write != nil {
				f.write(out)
			}
			return []byte("litestream said no\n"), f.runErr
		},
		Check: ops.CheckRestoredDB,
		Remove: func(p string) error {
			f.removes = append(f.removes, p)
			return os.Remove(p)
		},
		TempDir: f.tmp,
		dbPath:  f.path,
	}
}

// names lists what is in the state dir and the temp dir.
func (f *ensureFixture) names() (state, tmp []string) {
	for _, d := range []struct {
		dir string
		out *[]string
	}{{f.dir, &state}, {f.tmp, &tmp}} {
		ents, err := os.ReadDir(d.dir)
		if err != nil {
			f.t.Fatal(err)
		}
		for _, e := range ents {
			*d.out = append(*d.out, e.Name())
		}
	}
	return state, tmp
}

// sqliteFile writes a small sane SQLite database at path, mode 0644.
func sqliteFile(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE t (id INTEGER PRIMARY KEY); INSERT INTO t VALUES (1)`); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestEnsurePresentIsNoop(t *testing.T) {
	f := newEnsureFixture(t)
	st := confirmedStore(t, f.path)
	closeStore(t, st)
	before := readSidecarState(t, f.path)
	d := f.deps()
	d.Remove = func(p string) error { t.Fatalf("Remove(%q) with the database present", p); return nil }
	reason, err := EnsureDatabase(context.Background(), d, f.env)
	if reason != "" || err != nil {
		t.Fatalf("Ensure = %q, %v; want \"\", nil", reason, err)
	}
	if len(f.lists) != 0 || len(f.runs) != 0 {
		t.Fatalf("lists %q, runs %d", f.lists, len(f.runs))
	}
	after := readSidecarState(t, f.path)
	if after == nil || !bytes.Equal(before.body, after.body) || !os.SameFile(before.info, after.info) {
		t.Fatal(".home changed")
	}
}

func TestEnsureNeverCreatesOnListError(t *testing.T) {
	f := newEnsureFixture(t)
	f.listErr = errors.New("AccessDenied: s3:ListBucket")
	reason, err := EnsureDatabase(context.Background(), f.deps(), f.env)
	if reason != "" || !errors.Is(err, f.listErr) ||
		err.Error() != "cannot list the replica, so no database was created: AccessDenied: s3:ListBucket; fix replica access, then retry" {
		t.Fatalf("Ensure = %q, %v", reason, err)
	}
	if len(f.runs) != 0 {
		t.Fatal("restored after a LIST error")
	}
	if state, _ := f.names(); len(state) != 0 {
		t.Fatalf("state dir holds %q", state)
	}
}

func TestEnsureEmptyReplicaIsNew(t *testing.T) {
	f := newEnsureFixture(t)
	// A leftover sidecar, -wal and -shm from a database removed by hand.
	for _, s := range []string{".home", "-wal", "-shm"} {
		if err := os.WriteFile(f.path+s, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reason, err := EnsureDatabase(context.Background(), f.deps(), f.env)
	if reason != "new database" || err != nil {
		t.Fatalf("Ensure = %q, %v", reason, err)
	}
	if !slices.Equal(f.lists, []string{objectPrefixFor(f.path)}) {
		t.Fatalf("lists %q", f.lists)
	}
	want := []string{f.path + ".home", f.path + "-wal", f.path + "-shm"}
	if !slices.Equal(f.removes, want) {
		t.Fatalf("removes %q, want %q", f.removes, want)
	}
	if state, _ := f.names(); len(state) != 0 || len(f.runs) != 0 {
		t.Fatalf("state dir holds %q; runs %d", state, len(f.runs))
	}
	// store.Open creates it, pending (R2).
	st := openStore(t, f.path)
	defer closeStore(t, st)
	if pending, err := st.RestorePending(context.Background()); err != nil || !pending {
		t.Fatalf("new database pending = %v, %v", pending, err)
	}
}

func TestEnsureRestoresAndChecks(t *testing.T) {
	f := newEnsureFixture(t)
	f.listKeys = []string{objectPrefixFor(f.path) + "ltx/0/x.ltx"}
	f.write = func(out string) { sqliteFile(t, out) }
	reason, err := EnsureDatabase(context.Background(), f.deps(), f.env)
	if reason != "restored from the replica" || err != nil {
		t.Fatalf("Ensure = %q, %v", reason, err)
	}
	fi, err := os.Stat(f.path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("database %v, %v; want mode 0600", fi, err)
	}
	if err := ops.CheckRestoredDB(f.path); err != nil {
		t.Fatalf("the installed file: %v", err)
	}
	state, tmp := f.names()
	if !slices.Equal(state, []string{"inference.db"}) || len(tmp) != 0 {
		t.Fatalf("state dir %q, temp dir %q; want only inference.db", state, tmp)
	}
	if len(f.runs) != 1 {
		t.Fatalf("runs %d", len(f.runs))
	}
}

func TestEnsureCheckFails(t *testing.T) {
	f := newEnsureFixture(t)
	f.listKeys = []string{"k"}
	f.write = func(out string) {
		if err := os.WriteFile(out, []byte("not a database, not at all........"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reason, err := EnsureDatabase(context.Background(), f.deps(), f.env)
	if reason != "" || err == nil ||
		!strings.HasPrefix(err.Error(), "the restored database failed its check and was not used: ") ||
		!strings.HasSuffix(err.Error(), "; fix the cause, then restore again") {
		t.Fatalf("Ensure = %q, %v", reason, err)
	}
	if state, tmp := f.names(); len(state) != 0 || len(tmp) != 0 {
		t.Fatalf("left state %q, temp %q", state, tmp)
	}
}

// TestEnsureRestoreFails: litestream fails after writing part of its
// output; every temp name goes, and the refusal names litestream's words.
func TestEnsureRestoreFails(t *testing.T) {
	f := newEnsureFixture(t)
	f.listKeys = []string{"k"}
	f.runErr = errors.New("exit status 1")
	f.write = func(out string) {
		for _, p := range []string{out, out + "-wal", out + "-shm", out + ".tmp"} {
			if err := os.WriteFile(p, []byte("partial"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	reason, err := EnsureDatabase(context.Background(), f.deps(), f.env)
	if reason != "" || !errors.Is(err, f.runErr) ||
		err.Error() != "restoring from the replica failed: exit status 1: litestream said no; fix the error, then retry" {
		t.Fatalf("Ensure = %q, %v", reason, err)
	}
	if state, tmp := f.names(); len(state) != 0 || len(tmp) != 0 {
		t.Fatalf("left state %q, temp %q", state, tmp)
	}
}

// TestEnsureDeletesTheSidecarBeforeRestoring (R13, plan 1's real store):
// the replica is a snapshot of the confirmed file itself, so with the
// sidecar kept its marker and write_seq would match and it would serve
// unconfirmed. Ensure must remove .home before litestream runs, so the
// restored file is pending.
func TestEnsureDeletesTheSidecarBeforeRestoring(t *testing.T) {
	ctx := context.Background()
	f := newEnsureFixture(t)
	st := confirmedStore(t, f.path)
	applyCredit(t, st, creditA)
	closeStore(t, st)
	keep := t.TempDir()
	replica := filepath.Join(keep, "replica.db")
	copyFile(t, f.path, replica)
	copyFile(t, f.path+".home", filepath.Join(keep, "replica.db.home"))
	// The counterfactual: the replica beside the kept sidecar reads confirmed.
	if pending, err := store.Check(ctx, replica); err != nil || pending {
		t.Fatalf("replica with the kept sidecar: pending %v, %v; the test needs it confirmed", pending, err)
	}
	if err := os.Remove(f.path); err != nil {
		t.Fatal(err)
	}

	f.listKeys = []string{"k"}
	f.write = func(out string) {
		if _, err := os.Lstat(f.path + ".home"); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("litestream ran with %s.home present (%v)", f.path, err)
		}
		copyFile(t, replica, out)
	}
	reason, err := EnsureDatabase(ctx, f.deps(), f.env)
	if reason != "restored from the replica" || err != nil {
		t.Fatalf("Ensure = %q, %v", reason, err)
	}
	if _, err := os.Lstat(f.path + ".home"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf(".home after Ensure: %v", err)
	}
	st = openStore(t, f.path)
	defer closeStore(t, st)
	if pending, err := st.RestorePending(ctx); err != nil || !pending {
		t.Fatalf("restored database pending = %v, %v; want pending", pending, err)
	}
}

func TestEnsureSidecarRemoveErrorStops(t *testing.T) {
	f := newEnsureFixture(t)
	d := f.deps()
	d.Remove = func(p string) error {
		f.removes = append(f.removes, p)
		return &fs.PathError{Op: "remove", Path: p, Err: syscall.EACCES}
	}
	reason, err := EnsureDatabase(context.Background(), d, f.env)
	if reason != "" || !errors.Is(err, syscall.EACCES) ||
		!strings.HasPrefix(err.Error(), "cannot remove "+f.path+".home before restoring: remove "+f.path+".home: ") {
		t.Fatalf("Ensure = %q, %v", reason, err)
	}
	if len(f.lists) != 0 || len(f.runs) != 0 || len(f.removes) != 1 {
		t.Fatalf("lists %d, runs %d, removes %q", len(f.lists), len(f.runs), f.removes)
	}
}
