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
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/inference/store"
	_ "modernc.org/sqlite"
)

// creditA and creditB are two valid store credits (32 lower-case hex ids).
var (
	creditA = store.CreditEntry{ID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Account: "shop", Currency: "eur",
		Amount: 5_000_000, At: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)}
	creditB = store.CreditEntry{ID: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", Account: "shop", Currency: "eur",
		Amount: 7_000_000, At: time.Date(2026, 11, 30, 13, 0, 0, 0, time.UTC)}
)

func openStore(t *testing.T, path string) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), path, store.OpenOptions{NewIsPending: true})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	return st
}

func applyCredit(t *testing.T, st *store.Store, e store.CreditEntry) {
	t.Helper()
	applied, refused, err := st.ApplyCredit(context.Background(), e)
	if err != nil || !applied || refused != "" {
		t.Fatalf("ApplyCredit %s: applied %v, refused %q, err %v", e.ID, applied, refused, err)
	}
}

func closeStore(t *testing.T, st *store.Store) {
	t.Helper()
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func mustConfirmed(t *testing.T, path string, want bool) {
	t.Helper()
	got, err := Confirmed(context.Background(), path)
	if err != nil {
		t.Fatalf("Confirmed: %v", err)
	}
	if got != want {
		t.Fatalf("Confirmed = %v, want %v", got, want)
	}
}

// sidecarState is the sidecar as Confirmed must leave it: bytes, mtime and
// the file itself (a rewrite by rename is a new file).
type sidecarState struct {
	body []byte
	info os.FileInfo
}

func readSidecarState(t *testing.T, path string) *sidecarState {
	t.Helper()
	info, err := os.Lstat(path + ".home")
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path + ".home")
	if err != nil {
		t.Fatal(err)
	}
	return &sidecarState{body: body, info: info}
}

// confirmedLeavesSidecar is mustConfirmed, also checking that the call
// left the sidecar's bytes, mtime and inode alone (or left it absent).
func confirmedLeavesSidecar(t *testing.T, path string, want bool) {
	t.Helper()
	before := readSidecarState(t, path)
	mustConfirmed(t, path, want)
	after := readSidecarState(t, path)
	switch {
	case before == nil && after == nil:
	case before == nil || after == nil:
		t.Fatalf("Confirmed created or removed the sidecar (before %v, after %v)", before != nil, after != nil)
	case !bytes.Equal(before.body, after.body):
		t.Fatalf("Confirmed changed the sidecar: %q to %q", before.body, after.body)
	case !before.info.ModTime().Equal(after.info.ModTime()):
		t.Fatalf("Confirmed changed the sidecar's mtime: %v to %v", before.info.ModTime(), after.info.ModTime())
	case !os.SameFile(before.info, after.info):
		t.Fatal("Confirmed replaced the sidecar")
	}
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	b, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// putBack renames a saved database copy over path and drops -wal and -shm.
func putBack(t *testing.T, copyPath, path string) {
	t.Helper()
	if err := os.Rename(copyPath, path); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Remove(path + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
	}
}

func TestConfirmed(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "inference.db")

	// No database: false, and nothing is created.
	confirmedLeavesSidecar(t, path, false)
	if ents, err := os.ReadDir(dir); err != nil || len(ents) != 0 {
		t.Fatalf("Confirmed on an absent database left %v (err %v)", ents, err)
	}

	// A new database opened NewIsPending: false while open, and after Close.
	st := openStore(t, path)
	confirmedLeavesSidecar(t, path, false)
	closeStore(t, st)
	confirmedLeavesSidecar(t, path, false)
	preConfirm := filepath.Join(dir, "pre-confirm.db")
	copyFile(t, path, preConfirm)

	// Plan 1's ConfirmRestore: true at once, the store still open.
	st = openStore(t, path)
	confirmedLeavesSidecar(t, path, false)
	if err := st.ConfirmRestore(ctx); err != nil {
		t.Fatalf("ConfirmRestore: %v", err)
	}
	confirmedLeavesSidecar(t, path, true)
	closeStore(t, st)
	confirmedLeavesSidecar(t, path, true)

	// Writes through SQLite (open, write, close) keep it true, while the
	// store is open too.
	st = openStore(t, path)
	confirmedLeavesSidecar(t, path, true)
	applyCredit(t, st, creditA)
	confirmedLeavesSidecar(t, path, true)
	closeStore(t, st)
	confirmedLeavesSidecar(t, path, true)

	// The pre-confirm copy renamed over it: false.
	putBack(t, preConfirm, path)
	confirmedLeavesSidecar(t, path, false)
}

// TestConfirmedErrors: a file that is not a gateway database is an error,
// never confirmed.
func TestConfirmedErrors(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "inference.db")
	if err := os.WriteFile(path, []byte("not a database, not at all, not even close........"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, err := Confirmed(context.Background(), path); err == nil || ok {
		t.Fatalf("Confirmed on a non-database = %v, %v; want false and an error", ok, err)
	}
}

// vacuumInto snapshots the live database at path into to through a second
// connection, as a hand backup would.
func vacuumInto(t *testing.T, path, to string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`VACUUM INTO ?`, to); err != nil {
		t.Fatalf("VACUUM INTO: %v", err)
	}
}

// TestPostConfirmSnapshotIsPending: a snapshot taken after the confirm and
// put back after later writes, keeping the sidecar, is caught by write_seq
// (R13, plan Review Focus 1).
func TestPostConfirmSnapshotIsPending(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "inference.db")
	snap := filepath.Join(dir, "snapshot.db")

	st := openStore(t, path)
	if err := st.ConfirmRestore(ctx); err != nil {
		t.Fatal(err)
	}
	applyCredit(t, st, creditA)
	vacuumInto(t, path, snap)
	applyCredit(t, st, creditB)
	closeStore(t, st)
	mustConfirmed(t, path, true)

	putBack(t, snap, path) // .home kept
	confirmedLeavesSidecar(t, path, false)

	st = openStore(t, path)
	defer closeStore(t, st)
	pending, err := st.RestorePending(ctx)
	if err != nil || !pending {
		t.Fatalf("store.Open of the snapshot: pending %v, err %v; want pending", pending, err)
	}
	facts, err := st.RestoreFacts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ids := facts.CreditsApplied["shop"]
	if !slices.Contains(ids, creditA.ID) || slices.Contains(ids, creditB.ID) {
		t.Fatalf("RestoreFacts credits %v; want A and not B", ids)
	}
}

// TestSnapshotInsideTheWindowIsNotDetected pins the stated residual: a copy
// whose write_seq equals a sidecar that lagged (put back together, as a
// SIGKILL inside the 10 s window would leave them) reads as confirmed.
func TestSnapshotInsideTheWindowIsNotDetected(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "inference.db")
	snap := filepath.Join(dir, "snapshot.db")
	home := filepath.Join(dir, "snapshot.home")

	st := openStore(t, path)
	if err := st.ConfirmRestore(ctx); err != nil {
		t.Fatal(err)
	}
	applyCredit(t, st, creditA)
	closeStore(t, st)
	copyFile(t, path+".home", home)
	copyFile(t, path, snap)

	st = openStore(t, path)
	applyCredit(t, st, creditB)
	closeStore(t, st)

	putBack(t, snap, path)
	if err := os.Rename(home, path+".home"); err != nil {
		t.Fatal(err)
	}
	confirmedLeavesSidecar(t, path, true)
}
