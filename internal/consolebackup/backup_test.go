package consolebackup

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/dbdoor/dbdoortest"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/locktest"
	"github.com/carlosframework/platform/internal/release"
)

// host is one console host: a disk with a database, on a shared bucket.
type host struct {
	t   *testing.T
	cfg Config
	db  *sql.DB
	run *Runner
}

func newHost(t *testing.T, fx *locktest.LockFixture) *host {
	t.Helper()
	t.Setenv("AWS_REGION", "eu-west-1")
	st, err := release.NewS3Store(t.Context(), fx.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	return &host{t: t, cfg: Config{DB: filepath.Join(t.TempDir(), "console.db"), Bucket: fx.Bucket, Store: st,
		Logf: t.Logf, retry: 50 * time.Millisecond, prove: 100 * time.Millisecond, tick: time.Hour}}
}

func testDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	for _, q := range []string{"PRAGMA busy_timeout=5000", "PRAGMA journal_mode=WAL", "CREATE TABLE IF NOT EXISTS notes (body TEXT)", "CREATE TABLE IF NOT EXISTS accounts (id INTEGER PRIMARY KEY, sqid TEXT, name TEXT, created_at INTEGER)", "CREATE TABLE IF NOT EXISTS memberships (account_id INTEGER, address TEXT, role TEXT, added_at INTEGER)"} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func (h *host) open() *host {
	h.t.Helper()
	h.db = testDB(h.t, h.cfg.DB)
	h.t.Cleanup(func() { h.db.Close() })
	return h
}

func (h *host) serve() *host {
	h.t.Helper()
	h.run = New(h.cfg)
	h.run.Start()
	h.t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		h.run.Stop(ctx)
	})
	return h
}

func (h *host) write(body string) {
	h.t.Helper()
	if _, err := h.db.Exec("INSERT INTO notes VALUES (?)", body); err != nil {
		h.t.Fatal(err)
	}
}

func (h *host) stop() {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := h.run.Stop(ctx); err != nil {
		h.t.Fatal(err)
	}
	h.db.Close()
}

// waitState waits for the runner to reach state.
func (h *host) waitState(state State) Status {
	h.t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); <-time.After(10 * time.Millisecond) {
		if st := h.run.Status(); st.State == state {
			return st
		}
	}
	h.t.Fatalf("state = %+v, want %s", h.run.Status(), state)
	return Status{}
}

// waitCopied waits for a sync that began after this call.
func (h *host) waitCopied() {
	h.t.Helper()
	from := time.Now()
	for end := from.Add(20 * time.Second); time.Now().Before(end); <-time.After(10 * time.Millisecond) {
		if st := h.run.Status(); st.State == Copying && st.LastGood.After(from) {
			return
		}
	}
	h.t.Fatalf("no sync: %+v", h.run.Status())
}

func (h *host) restore(opt RestoreOptions) (string, error) {
	h.t.Helper()
	var out bytes.Buffer
	opt.Out = &out
	if opt.lockWait == 0 {
		opt.lockWait = time.Millisecond
	}
	opt.lockPoll = 20 * time.Millisecond
	err := Restore(h.t.Context(), h.cfg, opt)
	return out.String(), err
}

func notes(t *testing.T, path string) string {
	t.Helper()
	db := testDB(t, path)
	defer db.Close()
	rows, err := db.Query("SELECT body FROM notes ORDER BY rowid")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var all []string
	for rows.Next() {
		var b string
		if err := rows.Scan(&b); err != nil {
			t.Fatal(err)
		}
		all = append(all, b)
	}
	return strings.Join(all, ",")
}

func (h *host) wantNotes(want string) {
	h.t.Helper()
	if got := notes(h.t, h.cfg.DB); got != want {
		h.t.Fatalf("database holds %q, want %q", got, want)
	}
}

func mustRestore(t *testing.T, h *host, opt RestoreOptions) string {
	t.Helper()
	out, err := h.restore(opt)
	if err != nil {
		t.Fatalf("restore: %v\n%s", err, out)
	}
	return out
}

// A host dies, its replacement restores, and the old one comes back: the
// old one must not copy over its successor, then or after a restart.
func TestReplacedHostCannotCopyOverItsSuccessor(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	first := newHost(t, fx).open().serve()
	first.write("one")
	first.waitCopied()
	first.stop()

	second := newHost(t, fx)
	mustRestore(t, second, RestoreOptions{IfMissing: true})
	second.wantNotes("one")
	second.open().serve()
	second.write("two")
	second.waitCopied()
	second.stop()

	first.open().serve()
	first.write("from the past")
	if st := first.waitState(Refused); !strings.Contains(st.Problem, "console restore") {
		t.Errorf("problem = %q, want it to say what to do", st.Problem)
	}
	first.stop()

	third := newHost(t, fx)
	mustRestore(t, third, RestoreOptions{})
	third.wantNotes("one,two")
}

// The disaster this package exists to prevent: a fresh, empty console on a
// bucket that holds the deployment's copy.
func TestEmptyConsoleNeverReplacesTheCopy(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	first := newHost(t, fx).open().serve()
	first.write("everything")
	first.waitCopied()
	first.stop()

	empty := newHost(t, fx).open().serve()
	empty.waitState(Refused)
	<-time.After(200 * time.Millisecond) // several more tries
	empty.stop()

	next := newHost(t, fx)
	mustRestore(t, next, RestoreOptions{})
	next.wantNotes("everything")
}

// The same, with the lost database's own files still around it: deleted by
// hand, or a restore cut off before its last step.
func TestDeletedDatabaseIsNotReplacedByAnEmptyOne(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	h := newHost(t, fx).open().serve()
	h.write("everything")
	h.waitCopied()
	h.stop()
	if err := os.Remove(h.cfg.DB); err != nil {
		t.Fatal(err)
	}
	h.open().serve()
	h.waitState(Refused)
	h.stop()
	mustRestore(t, h, RestoreOptions{})
	h.wantNotes("everything")
}

// A host that dies without a stop: the copy has all but the last moments,
// and a replacement takes it once the dead host's lock runs out.
func TestHostDiesWithoutAStop(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	h := newHost(t, fx)
	h.cfg.prove = time.Hour // nothing but the poll copies
	h.open().serve()
	h.waitState(Copying)
	h.write("one")
	h.write("two")
	<-time.After(4 * time.Second)
	// Read as a dead host's copy is: no last sync, no release.
	next := newHost(t, fx)
	file := filepath.Join(t.TempDir(), "copy.db")
	ok, _, err := lease.RestoreAt(t.Context(), file, fx.Bucket, h.prefix(), "", time.Time{})
	if err != nil || !ok {
		t.Fatalf("restore = %v, %v", ok, err)
	}
	if got := notes(t, file); got != "one,two" {
		t.Errorf("the copy holds %q", got)
	}
	prefix := h.prefix()
	freed := time.AfterFunc(300*time.Millisecond, func() {
		fx.PutLock(prefix, []byte(`{"generation":1,"expires_at":"2020-01-01T00:00:00Z","owner":"dead:1"}`))
	})
	defer freed.Stop()
	if out := mustRestore(t, next, RestoreOptions{lockWait: 20 * time.Second}); !strings.Contains(out, "Another console holds the copy") {
		t.Errorf("the wait was silent:\n%s", out)
	}
	next.wantNotes("one,two")
}

// Without its owner a copy is still a copy, to a new console and to an
// earlier state of the very database it is of. An adoption keeps it.
func TestCopyWithNoOwnerIsNotReplaced(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	first := newHost(t, fx).open().serve()
	first.write("some")
	first.waitCopied()
	earlier := newHost(t, fx)
	first.clone(earlier.cfg.DB)
	first.write("everything")
	first.waitCopied()
	first.stop()
	lost := ownerOf(t, first).ID
	if err := first.cfg.Store.Delete(t.Context(), ownerKey); err != nil {
		t.Fatal(err)
	}
	newHost(t, fx).open().serve().waitState(Refused)
	earlier.open().serve().waitState(Refused)
	earlier.stop()
	// And a new server does not take it for a bucket with nothing to restore.
	if out, err := newHost(t, fx).restore(RestoreOptions{IfMissing: true}); err == nil || !strings.Contains(err.Error(), ownerKey) {
		t.Errorf("restore = %v\n%s", err, out)
	}
	earlier.cfg.step = func(at string) {
		if at == "marked" { // an adoption that ends here leaves it no freer
			newHost(t, fx).open().serve().waitState(Refused)
			if out, err := newHost(t, fx).restore(RestoreOptions{IfMissing: true}); err == nil {
				t.Errorf("restore during an adoption: %s", out)
			}
		}
	}
	mustRestore(t, earlier, RestoreOptions{Adopt: true})
	earlier.cfg.step = nil
	earlier.wantNamed()
	if ids := ownerOf(t, earlier).current(time.Now()); !slices.Contains(ids, lost) {
		t.Errorf("an adoption lost %s, a restore looks in %v", lost, ids)
	}
	earlier.open().serve()
	earlier.waitCopied()
	earlier.wantCopy("some")
}

// An older owner.json put back in place of a lost one does not know the newest
// copies. What takes over next names them, and they go in time.
func TestOlderOwnerPutBack(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	h := newHost(t, fx).open().serve()
	h.write("one")
	h.waitCopied()
	h.stop()
	older, _, err := h.cfg.Store.Get(t.Context(), ownerKey)
	if err != nil {
		t.Fatal(err)
	}
	h.open().serve()
	h.write("two")
	h.waitCopied()
	h.stop()
	newer := ownerOf(t, h).ID
	_, etag, _, err := readOwner(t.Context(), h.cfg.Store)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.cfg.Store.Put(t.Context(), ownerKey, older, etag); err != nil {
		t.Fatal(err)
	}
	h.open().serve()
	h.waitState(Refused)
	h.stop()
	mustRestore(t, h, RestoreOptions{Adopt: true})
	h.wantCopy("one,two")
	h.wantNamed()
	if o := ownerOf(t, h); o.Past[0].ID != newer || o.Past[0].Cut {
		t.Errorf("%s is not the oldest of %+v", newer, o.Past)
	}
	h.waitAlone()
}

// What was written while no console ran is in the copy after the next start.
func TestWritesWhileStoppedAreCopied(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	h := newHost(t, fx).open().serve()
	h.write("one")
	h.waitCopied()
	h.stop()
	h.open()
	h.write("granted offline")
	h.serve()
	h.write("three")
	h.waitCopied()
	h.stop()
	next := newHost(t, fx)
	mustRestore(t, next, RestoreOptions{})
	next.wantNotes("one,granted offline,three")
}

// A stop straight after a write copies it and frees the lock, so a restarted
// console does not wait for the lock to run out.
func TestStopCopiesTheLastWriteAndFreesTheLock(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	h := newHost(t, fx)
	h.cfg.prove = time.Hour
	h.open().serve()
	h.waitState(Copying)
	h.write("last words")
	h.stop()
	if body := fx.LockBody(h.prefix()); body != nil {
		t.Errorf("the lock is still held: %s", body)
	}
	next := newHost(t, fx)
	mustRestore(t, next, RestoreOptions{})
	next.wantNotes("last words")
}

// Going back in time, then on: the newest copy is the new history, and the
// time before the first restore can still be reached.
func TestRestoreToATimeAndOn(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	h := newHost(t, fx).open().serve()
	h.write("good")
	h.waitCopied()
	// The bucket's times are whole seconds.
	<-time.After(1100 * time.Millisecond)
	before := time.Now()
	<-time.After(1100 * time.Millisecond)
	h.write("mistake")
	h.waitCopied()
	h.stop()
	<-time.After(1100 * time.Millisecond)
	withMistake := time.Now()
	<-time.After(1100 * time.Millisecond)

	out := mustRestore(t, h, RestoreOptions{At: before})
	h.wantNotes("good")
	aside, _ := filepath.Glob(h.cfg.DB + ".before-restore-*Z")
	if len(aside) != 1 || !strings.Contains(out, aside[0]) {
		t.Fatalf("kept %v, and said:\n%s", aside, out)
	}
	if got := notes(t, aside[0]); got != "good,mistake" {
		t.Errorf("the database moved aside holds %q", got)
	}

	h.open().serve()
	h.write("after")
	h.waitCopied()
	h.write("and more")
	h.waitCopied()
	h.stop()

	next := newHost(t, fx)
	mustRestore(t, next, RestoreOptions{})
	next.wantNotes("good,after,and more")
	back := newHost(t, fx)
	mustRestore(t, back, RestoreOptions{At: withMistake})
	back.wantNotes("good,mistake")
	if _, err := newHost(t, fx).restore(RestoreOptions{At: before.Add(-time.Hour)}); !errors.Is(err, ErrNoCopy) {
		t.Errorf("a time before the first copy: %v, want ErrNoCopy", err)
	}
}

// A database moved by hand has no marker. Adopting it makes it the copy,
// however far behind the bucket's history it is.
func TestAdopt(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	first := newHost(t, fx).open().serve()
	for i := range 5 {
		first.write(fmt.Sprint("old", i))
		first.waitCopied()
	}
	first.stop()

	moved := newHost(t, fx)
	if _, err := moved.restore(RestoreOptions{Adopt: true}); err == nil {
		t.Fatal("adopted a database that is not there")
	}
	moved.open()
	moved.write("mine")
	moved.db.Close()
	mustRestore(t, moved, RestoreOptions{Adopt: true})
	moved.open().serve()
	moved.write("and on")
	moved.waitCopied()
	moved.stop()

	next := newHost(t, fx)
	mustRestore(t, next, RestoreOptions{})
	next.wantNotes("mine,and on")
}

func TestRestoreIfMissing(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	h := newHost(t, fx)
	// A new deployment: nothing to restore, and nothing made.
	mustRestore(t, h, RestoreOptions{IfMissing: true})
	if _, err := os.Stat(h.cfg.DB); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stat = %v, want no database", err)
	}
	if _, err := h.restore(RestoreOptions{}); !errors.Is(err, ErrNoCopy) {
		t.Fatalf("a plain restore with no copy = %v, want ErrNoCopy", err)
	}
	h.open().serve()
	h.write("one")
	h.waitCopied()
	h.stop()
	h.open()
	h.write("not copied yet")
	h.db.Close()
	// The script running again on a host that has its database.
	mustRestore(t, h, RestoreOptions{IfMissing: true})
	h.wantNotes("one,not copied yet")
}

// A bucket that cannot be reached is not an empty one.
func TestRestoreIfMissingFailsWhenTheBucketCannotAnswer(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	h := newHost(t, fx)
	fx.FailNext("GET", http.StatusForbidden)
	if out, err := h.restore(RestoreOptions{IfMissing: true}); err == nil {
		t.Fatalf("restore said:\n%s", out)
	}
}

func TestCheckChangesNothing(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	h := newHost(t, fx).open().serve()
	h.write("one")
	h.waitCopied()
	owner, _ := fx.Object(ownerKey)
	// While the console serves: checking needs no stop and no lock.
	mustRestore(t, h, RestoreOptions{Check: true})
	if now, _ := fx.Object(ownerKey); !bytes.Equal(owner, now) {
		t.Error("the check changed the owner")
	}
	left, _ := filepath.Glob(filepath.Join(filepath.Dir(h.cfg.DB), ".console-restore-*"))
	if len(left) != 0 {
		t.Errorf("left %v behind", left)
	}
}

// A copy that cannot be restored leaves the database, and the owner, alone.
func TestDamagedCopyChangesNothing(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	h := newHost(t, fx).open().serve()
	h.write("one")
	h.waitCopied()
	h.stop()
	keys, err := h.cfg.Store.List(t.Context(), Prefix+"/")
	if err != nil {
		t.Fatal(err)
	}
	broke := 0
	for _, k := range keys {
		if strings.HasSuffix(k, ".ltx") {
			body, _ := fx.Object(k)
			bad := bytes.Clone(body)
			for i := len(bad) / 3; i < len(bad)/2; i++ {
				bad[i] ^= 0xff
			}
			fx.PutObject(k, bad)
			broke++
		}
	}
	if broke == 0 {
		t.Fatal("no files to damage")
	}
	owner, _ := fx.Object(ownerKey)
	if out, err := h.restore(RestoreOptions{}); err == nil {
		t.Fatalf("restored a damaged copy:\n%s", out)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(h.cfg.DB), ".console-restore-*")); len(left) != 0 {
		t.Errorf("left %v behind", left)
	}
	h.wantNotes("one")
	if now, _ := fx.Object(ownerKey); !bytes.Equal(owner, now) {
		t.Error("a failed restore changed the owner")
	}
	if body := fx.LockBody(h.prefix()); body != nil {
		t.Errorf("a failed restore kept the lock: %s", body)
	}
}

// A database already damaged when it was copied: the files are whole, so
// only SQLite's own check can tell.
func TestCopyOfADamagedDatabaseIsRefused(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	h := newHost(t, fx).open()
	for range 200 {
		h.write(strings.Repeat("x", 500))
	}
	h.db.Close()
	raw, err := os.ReadFile(h.cfg.DB)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 4096 { // one page in the middle of the notes
		raw[10*4096+i] = 0xff
	}
	if err := os.WriteFile(h.cfg.DB, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	h.serve()
	h.waitCopied()
	h.stop()
	next := newHost(t, fx).open()
	next.write("mine")
	next.db.Close()
	if out, err := next.restore(RestoreOptions{}); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Fatalf("restore = %v\n%s", err, out)
	}
	next.wantNotes("mine")
}

// Neither a restore nor a start takes the copy from a console that is still
// running, as far as its lock says. The start waits, and says for what.
func TestLocks(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	h := newHost(t, fx).open().serve()
	h.waitCopied()
	if _, err := newHost(t, fx).restore(RestoreOptions{}); err == nil || !strings.Contains(err.Error(), "still copying") {
		t.Fatalf("restore under a live console = %v", err)
	}
	h.stop()
	old := h.prefix()
	held, err := lease.Acquire(t.Context(), fx.Bucket, old, "")
	if err != nil {
		t.Fatal(err)
	}
	h.open().serve()
	h.waitWaiting()
	h.waitState(Starting)
	if err := held.Release(t.Context()); err != nil {
		t.Fatal(err)
	}
	h.waitCopied()
	keys, err := h.cfg.Store.List(t.Context(), old+"/")
	if err != nil {
		t.Fatal(err)
	}
	if h.prefix() == old || slices.ContainsFunc(keys, func(k string) bool { return strings.HasSuffix(k, "/lock.json") }) {
		t.Errorf("it still holds the lock of the copy it took over from: %v", keys)
	}
}

// Storage failing for a while: the state says so, the last good time stands
// still, and copying carries on by itself.
func TestCarriesOnAfterStorageFails(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	h := newHost(t, fx).open().serve()
	h.write("one")
	h.waitCopied()
	heal := fx.FailReplicaPuts(h.prefix())
	h.write("two")
	h.waitState(Failing)
	good := h.run.Status().LastGood
	h.write("three")
	<-time.After(300 * time.Millisecond)
	if now := h.run.Status(); now.State != Failing || !now.LastGood.Equal(good) || now.Problem == "" {
		t.Errorf("status while failing = %+v, last good was %v", now, good)
	}
	heal()
	h.waitCopied()
	h.stop()
	next := newHost(t, fx)
	mustRestore(t, next, RestoreOptions{})
	next.wantNotes("one,two,three")
}

func TestCarriesOnWhenTheFirstReadFails(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	fx.FailNext("GET", http.StatusForbidden)
	h := newHost(t, fx).open().serve()
	h.waitCopied()
}

// Two copiers on one file corrupt each other's records.
func TestRefusesBesideAnotherLitestream(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	h := newHost(t, fx).open()
	dir := filepath.Join(filepath.Dir(h.cfg.DB), ".console.db-litestream", "ltx")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	h.serve()
	h.waitState(Refused)
	if n := len(fx.Requests()); n != 0 {
		t.Errorf("%d requests, want none", n)
	}
	old := time.Now().Add(-2 * daemonFresh)
	for _, d := range []string{dir, filepath.Dir(dir)} {
		if err := os.Chtimes(d, old, old); err != nil {
			t.Fatal(err)
		}
	}
	h.waitCopied()
}

// ownerOf is the bucket's owner.
func ownerOf(t *testing.T, h *host) owner {
	t.Helper()
	o, _, found, err := readOwner(t.Context(), h.cfg.Store)
	if err != nil || !found {
		t.Fatalf("owner: %v, %v", found, err)
	}
	return o
}

// prefix is where the current copy is.
func (h *host) prefix() string { return idPrefix(ownerOf(h.t, h).ID) }

// wantCopy is what a restore would bring back, asked without the lock.
func (h *host) wantCopy(want string) {
	h.t.Helper()
	dir, file, _, err := fetch(h.t.Context(), h.cfg, ownerOf(h.t, h), time.Time{})
	if err != nil {
		h.t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	if got := notes(h.t, file); got != want {
		h.t.Errorf("the copy holds %q, want %q", got, want)
	}
}

// wantNamed checks that owner.json names every copy in the bucket: one that it
// does not is never deleted.
func (h *host) wantNamed() {
	h.t.Helper()
	o := ownerOf(h.t, h)
	names := []string{o.ID, o.Next}
	for _, p := range o.Past {
		names = append(names, p.ID)
	}
	ids, err := strays(h.t.Context(), h.cfg)
	if err != nil {
		h.t.Fatal(err)
	}
	for _, id := range ids {
		if !slices.Contains(names, id) {
			h.t.Errorf("nothing names the copy %s: %+v", id, o)
		}
	}
}

// waitAlone starts a console that keeps no past copies, and waits until the
// bucket holds the current one alone.
func (h *host) waitAlone() {
	h.t.Helper()
	h.cfg.keep, h.cfg.tick = time.Nanosecond, 50*time.Millisecond
	h.open().serve()
	h.waitCopied()
	var ids []string
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); <-time.After(50 * time.Millisecond) {
		var err error
		if ids, err = strays(h.t.Context(), h.cfg); err != nil {
			h.t.Fatal(err)
		}
		if o := ownerOf(h.t, h); len(o.Past) == 0 && slices.Equal(ids, []string{o.ID}) {
			return
		}
	}
	h.t.Errorf("left %v beside %+v", ids, ownerOf(h.t, h))
}

// cut starts h's console, kills it at step, and waits for its end.
func (h *host) cut(step string) {
	killed, kill := context.WithCancel(h.t.Context()) // no time for a last sync
	kill()
	h.cfg.step = func(at string) {
		if at == step {
			h.run.mu.Lock()
			h.run.stopCtx = killed
			h.run.mu.Unlock()
			h.run.cancel()
		}
	}
	h.serve()
	<-h.run.done
	h.cfg.step = nil
}

// copyFiles puts the database at from, and its log, at to.
func copyFiles(t *testing.T, from, to string) {
	t.Helper()
	for _, suffix := range []string{"", "-wal"} {
		body, err := os.ReadFile(from + suffix)
		if errors.Is(err, os.ErrNotExist) {
			os.Remove(to + suffix)
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(to+suffix, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	os.Remove(to + "-shm")
}

// clone puts h's disk, as it is now, at the database to.
func (h *host) clone(to string) {
	h.t.Helper()
	copyFiles(h.t, h.cfg.DB, to)
	if err := dropRecords(to); err != nil {
		h.t.Fatal(err)
	}
	if err := os.CopyFS(recordsDir(to), os.DirFS(recordsDir(h.cfg.DB))); err != nil {
		h.t.Fatal(err)
	}
}

// An older database does not take over from its own copy: the server's disk
// put back from a snapshot taken moments before, or an older file of the same
// database put back beside newer records.
func TestOlderDatabaseNeverReplacesItsCopy(t *testing.T) {
	for _, disk := range []bool{true, false} {
		t.Run(fmt.Sprintf("disk=%v", disk), func(t *testing.T) {
			fx := locktest.NewLockFixture(t)
			h := newHost(t, fx).open()
			if !disk {
				h.cfg.tick = 50 * time.Millisecond
			}
			h.serve()
			h.write("old")
			h.waitCopied()
			snapshot := filepath.Join(t.TempDir(), "console.db")
			h.clone(snapshot)
			h.write("new")
			h.waitCopied()
			if !disk {
				at := ownerOf(t, h)
				for h.waitCopied(); ownerOf(t, h).Seq < at.Seq+2; h.waitCopied() {
				}
			}
			h.stop()
			h.cfg.tick = time.Hour

			if disk {
				old := *h
				old.cfg.DB = snapshot
				old.clone(h.cfg.DB)
			} else {
				copyFiles(t, snapshot, h.cfg.DB)
			}
			before := ownerOf(t, h)
			h.open().serve()
			if st := h.waitState(Refused); !strings.Contains(st.Problem, "older than its copy") {
				t.Errorf("problem = %q", st.Problem)
			}
			h.stop()
			if now := ownerOf(t, h); !reflect.DeepEqual(now, before) {
				t.Errorf("owner = %+v, want %+v", now, before)
			}
			mustRestore(t, h, RestoreOptions{})
			h.wantNotes("old,new")
			h.open().serve()
			h.waitCopied()
		})
	}
}

// waitWaiting waits until a start is put off for a lock.
func (h *host) waitWaiting() {
	h.t.Helper()
	for end := time.Now().Add(20 * time.Second); !strings.Contains(h.run.Status().Problem, "holds the copy until"); <-time.After(10 * time.Millisecond) {
		if time.Now().After(end) {
			h.t.Fatalf("it does not say what it waits for: %+v", h.run.Status())
		}
	}
}

// Two servers with the same disk, one a clone of the other and both sure the
// copy is theirs. The clone gets nothing while the other runs, and nothing
// after once that one has gone on. If it has not, the clone may have it.
func TestCloneTakesOver(t *testing.T) {
	for _, on := range []bool{true, false} {
		t.Run(fmt.Sprintf("goes on=%v", on), func(t *testing.T) {
			fx := locktest.NewLockFixture(t)
			first := newHost(t, fx).open().serve()
			first.write("one")
			first.waitCopied()
			first.waitCopied() // and the count that followed the first
			second := newHost(t, fx)
			first.clone(second.cfg.DB)
			second.open().serve()
			second.write("the clone's")
			second.waitWaiting()
			if on {
				first.write("two")
				first.waitCopied()
			}
			first.stop()
			if on {
				second.waitState(Refused)
				first.wantCopy("one,two")
				return
			}
			second.waitCopied()
			second.wantCopy("one,the clone's")
			first.open().serve()
			first.waitState(Refused)
		})
	}
}

// The other goes on and stops just after the clone looked: what counts is
// where the copy ends once nobody can add to it.
func TestCopyGoesOnBeforeItIsLocked(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	first := newHost(t, fx).open().serve()
	first.write("one")
	first.waitCopied()
	first.waitCopied()
	second := newHost(t, fx)
	first.clone(second.cfg.DB)
	second.cfg.step = func(at string) {
		if at == "agreed" {
			second.cfg.step = nil
			first.write("two")
			first.stop()
		}
	}
	second.open().serve()
	second.waitState(Refused)
	first.wantCopy("one,two")
}

// A start cut off before its copy is the current one, a few times over: the
// last copy stands, the next start carries on, and what was left is deleted
// with the past copies.
func TestStartCutOff(t *testing.T) {
	for _, first := range []bool{true, false} {
		for _, step := range []string{"named", "marked", "copied"} {
			t.Run(fmt.Sprintf("first=%v/%s", first, step), func(t *testing.T) {
				fx := locktest.NewLockFixture(t)
				h := newHost(t, fx).open()
				h.write("one")
				if !first {
					h.serve()
					h.waitCopied()
					h.stop()
					h.open()
				}
				for i, step := range []string{step, step, step, "taken"} {
					h.write(fmt.Sprint("cut", i))
					h.cut(step)
					h.wantNamed()
					if !first && step != "taken" {
						h.wantCopy("one")
					}
				}
				for range 2 {
					h.serve()
					h.waitCopied()
					h.wantCopy("one,cut0,cut1,cut2,cut3")
					h.stop()
					h.open()
				}
				h.db.Close()
				h.waitAlone()
			})
		}
	}
}

// A clone whose start is cut off is no surer of the copy the next time: the
// other server has gone on, and a clone that took over would bury that.
func TestCutOffCloneOfAConsoleThatGoesOn(t *testing.T) {
	for _, step := range []string{"named", "marked", "copied"} {
		t.Run(step, func(t *testing.T) {
			fx := locktest.NewLockFixture(t)
			first := newHost(t, fx).open().serve()
			first.write("one")
			first.waitCopied()
			first.waitCopied() // and the count that followed the first
			second := newHost(t, fx)
			first.clone(second.cfg.DB)
			// The first is suspended, for longer than its lock lasts.
			fx.PutLock(first.prefix(), []byte(`{"generation":1,"expires_at":"2020-01-01T00:00:00Z","owner":"dead:1"}`))
			second.open().cut(step)
			first.write("two")
			first.waitCopied()
			second.serve()
			if st := second.waitState(Refused); !strings.Contains(st.Problem, "older than its copy") {
				t.Errorf("problem = %q", st.Problem)
			}
			first.wantCopy("one,two")
			first.write("three")
			first.waitCopied()
			first.wantCopy("one,two,three")
			first.wantNamed()
		})
	}
}

// Two that start at once from the same copy: the second waits for the first,
// and then the copy is not its own.
func TestTwoStartsAtOnce(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	first := newHost(t, fx).open().serve()
	first.write("one")
	first.waitCopied()
	first.stop()
	second := newHost(t, fx)
	first.clone(second.cfg.DB)
	first.cfg.step = func(at string) {
		if at == "copied" {
			first.cfg.step = nil
			second.open().serve()
			second.waitWaiting()
		}
	}
	first.open().serve()
	first.waitCopied()
	second.waitState(Refused)
	first.wantCopy("one")
	first.wantNamed()
}

// Two new consoles on an empty bucket have no lock to meet at. The one that is
// done first has the copy.
func TestTwoFirstStartsAtOnce(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	first, second := newHost(t, fx), newHost(t, fx)
	first.cfg.step = func(at string) {
		if at == "copied" {
			first.cfg.step = nil
			second.open().serve()
			second.write("two")
			second.waitCopied()
		}
	}
	first.open().serve()
	first.waitState(Refused)
	second.wantCopy("two")
	second.wantNamed()
}

// The last change of a copy can be asked for, however soon another took over.
func TestLastChangeBeforeATakeoverCanBeRestored(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	h := newHost(t, fx).open().serve()
	h.write("one")
	h.waitCopied()
	h.write("last")
	h.stop()
	stopped := time.Now()
	for _, body := range []string{"moved here", "moved here too"} {
		moved := newHost(t, fx).open()
		moved.write(body)
		moved.db.Close()
		mustRestore(t, moved, RestoreOptions{Adopt: true})
	}
	o := ownerOf(t, h)
	for at, want := range map[time.Time]string{
		stopped.Truncate(time.Second).Add(time.Second): "one,last",
		o.Past[1].Until.Add(-time.Second):              "moved here",
		o.Since:                                        "moved here too",
	} {
		back := newHost(t, fx)
		dir, file, _, err := fetch(t.Context(), back.cfg, o, at)
		if err != nil {
			t.Fatal(err)
		}
		if got := notes(t, file); got != want {
			t.Errorf("at %s: %q, want %q\n%+v", at, got, want, o)
		}
		os.RemoveAll(dir)
	}
}

// Every copy that was the current one has a time that finds it.
func TestEveryPastCopyHasATime(t *testing.T) {
	start := time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC)
	for name, after := range map[string][]time.Duration{
		"a day apart":          {0, 24 * time.Hour, 48 * time.Hour},
		"at once":              {0, 0, 0, 0},
		"a second apart":       {0, time.Second, 2 * time.Second},
		"a clock put back":     {0, 365 * 24 * time.Hour, time.Minute, 2 * time.Minute},
		"a clock a bit behind": {0, time.Minute, 50 * time.Second, 2 * time.Minute},
	} {
		var o owner
		var now time.Time
		for i, d := range after {
			now = start.Add(d)
			o = o.end(now)
			o.Next = newID()
			if i == 1 { // one that was cut off is found by none
				o = o.end(now)
				o.Next = newID()
			}
			o = o.publish(now, 1)
		}
		if got := o.current(o.Since); got[0] != o.ID {
			t.Errorf("%s: the current one is not found: %+v", name, o)
		}
		for _, p := range append(o.Past, past{ID: o.ID, Until: o.Since}) { // or it is never deleted
			if limit := now.Add(10 * time.Second); p.Since.After(limit) || p.Until.After(limit) {
				t.Errorf("%s: %+v is still to come at %s", name, p, now)
			}
		}
		for _, p := range o.Past {
			if got := o.current(p.Until.Add(-time.Second)); p.Cut == slices.Contains(got, p.ID) || !p.Cut && got[0] != p.ID {
				t.Errorf("%s: at the end of %+v a restore looks in %v", name, p, got)
			}
		}
	}
}

// A console killed between the two halves of a tick, the database's and the
// bucket's, is ahead of its copy and carries on.
func TestDatabaseAheadOfItsOwnerCarriesOn(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	h := newHost(t, fx).open().serve()
	h.waitCopied()
	h.stop()
	o := ownerOf(t, h)
	if err := writeMark(t.Context(), h.cfg.DB, mark{ID: o.ID, Seq: o.Seq + 1, At: o.At}); err != nil {
		t.Fatal(err)
	}
	h.open().serve()
	h.waitCopied()
}

// A console that lost the copy to another, and does not know it, finds out
// at its next tick and sends nothing after.
func TestTickFindsAnotherOwner(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	h := newHost(t, fx)
	h.cfg.tick = 50 * time.Millisecond
	h.open().serve()
	h.waitCopied()
	other := owner{Next: newID()}.publish(time.Now(), 1)
	for {
		_, etag, _, err := readOwner(t.Context(), h.cfg.Store)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = putOwner(t.Context(), h.cfg.Store, other, etag); err == nil {
			break
		}
	}
	h.waitState(Refused)
	if now := ownerOf(t, h); now.ID != other.ID {
		t.Errorf("owner = %+v, want %+v", now, other)
	}
}

// What the replicator recorded about the database that was there says
// nothing about the restored one.
func TestRestoreDropsTheOldRecords(t *testing.T) {
	for _, adopt := range []bool{false, true} {
		t.Run(fmt.Sprintf("adopt=%v", adopt), func(t *testing.T) {
			fx := locktest.NewLockFixture(t)
			h := newHost(t, fx).open().serve()
			h.write("one")
			h.waitCopied()
			h.stop()
			if _, err := os.Stat(recordsDir(h.cfg.DB)); err != nil {
				t.Fatalf("no records to drop: %v", err)
			}
			mustRestore(t, h, RestoreOptions{Adopt: adopt})
			if adopt { // its own by now, from the start
				if keys, err := h.cfg.Store.List(t.Context(), h.prefix()+"/"); err != nil || newest(keys) != 1 {
					t.Errorf("the adopted copy ends at %d, want 1: %v", newest(keys), err)
				}
				return
			}
			if _, err := os.Stat(recordsDir(h.cfg.DB)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the old records are still there: %v", err)
			}
		})
	}
}

// The database that is replaced keeps the changes still in its log, and a
// log whose database is gone is kept too, never joined to the restored one.
func TestRestoreKeepsTheLogWithItsDatabase(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	h := newHost(t, fx).open().serve()
	h.write("copied")
	h.waitCopied()
	h.stop()
	h.open()
	h.write("only in the log")
	live := filepath.Join(t.TempDir(), "live.db") // as a kill leaves it: the log not folded in
	copyFiles(t, h.cfg.DB, live)
	h.db.Close()
	copyFiles(t, live, h.cfg.DB)
	if fi, err := os.Stat(h.cfg.DB + "-wal"); err != nil || fi.Size() == 0 {
		t.Fatalf("no log: %v", err)
	}
	mustRestore(t, h, RestoreOptions{})
	h.wantNotes("copied")
	aside, _ := filepath.Glob(h.cfg.DB + ".before-restore-*Z")
	if len(aside) != 1 {
		t.Fatalf("kept %v", aside)
	}
	if got := notes(t, aside[0]); got != "copied,only in the log" {
		t.Errorf("the database moved aside holds %q", got)
	}

	next := newHost(t, fx)
	copyFiles(t, live, next.cfg.DB)
	os.Remove(next.cfg.DB)
	mustRestore(t, next, RestoreOptions{IfMissing: true})
	next.wantNotes("copied")
	if logs, _ := filepath.Glob(next.cfg.DB + ".before-restore-*Z-wal"); len(logs) != 1 {
		t.Errorf("the log with no database: kept %v", logs)
	}
}

// Another command makes a database while the restore waits for the lock.
func TestDatabaseMadeDuringTheWait(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	h := newHost(t, fx).open().serve()
	h.write("one")
	h.waitCopied()
	h.stop()
	before := ownerOf(t, h)
	other, err := lease.Acquire(t.Context(), fx.Bucket, h.prefix(), "")
	if err != nil {
		t.Fatal(err)
	}
	next := newHost(t, fx)
	freed := time.AfterFunc(200*time.Millisecond, func() {
		next.open().write("mine")
		other.Release(context.Background())
	})
	defer freed.Stop()
	if out := mustRestore(t, next, RestoreOptions{IfMissing: true, lockWait: 20 * time.Second}); !strings.Contains(out, "already here") {
		t.Errorf("said:\n%s", out)
	}
	next.wantNotes("mine")
	if now := ownerOf(t, h); !reflect.DeepEqual(now, before) {
		t.Errorf("owner = %+v, want %+v", now, before)
	}
}

// A restore ends when anything else writes owner.json before it is done, a
// console that came back and still counts say, and has changed nothing.
func TestRestoreEndsWhenAnotherWrites(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	h := newHost(t, fx).open().serve()
	h.write("one")
	h.waitCopied()
	h.stop()
	next := newHost(t, fx).open()
	next.write("mine")
	next.db.Close()
	var theirs owner
	next.cfg.step = func(at string) {
		if at != "marked" {
			return
		}
		o, etag, _, err := readOwner(t.Context(), h.cfg.Store)
		if err != nil {
			t.Fatal(err)
		}
		theirs = o.end(time.Now())
		if _, err := putOwner(t.Context(), h.cfg.Store, theirs, etag); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := next.restore(RestoreOptions{}); !errors.Is(err, release.ErrCASConflict) {
		t.Fatalf("restore = %v, want a conflict\n%s", err, out)
	}
	next.wantNotes("mine")
	if now := ownerOf(t, h); now.ID != theirs.ID || now.Seq != theirs.Seq || now.Next != "" {
		t.Errorf("owner = %+v, want %+v", now, theirs)
	}
	h.wantNamed()
	h.open().serve()
	h.waitCopied()
}

// install never writes over a database that appeared since it looked.
func TestInstallNeverReplacesANewDatabase(t *testing.T) {
	h := newHost(t, locktest.NewLockFixture(t))
	file := filepath.Join(filepath.Dir(h.cfg.DB), "fetched.db")
	testDB(t, file).Close()
	h.cfg.defaults()
	h.cfg.step = func(at string) {
		if at == "cleared" {
			h.open().write("mine")
		}
	}
	if _, err := install(h.cfg, file); !errors.Is(err, os.ErrExist) {
		t.Fatalf("install = %v, want ErrExist", err)
	}
	h.wantNotes("mine")
}

// An empty or damaged file must not become the copy.
func TestAdoptChecksTheDatabase(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	h := newHost(t, fx).open().serve()
	h.write("one")
	h.waitCopied()
	h.stop()
	before := ownerOf(t, h)
	next := newHost(t, fx)
	if err := os.WriteFile(next.cfg.DB, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := next.restore(RestoreOptions{Adopt: true}); err == nil {
		t.Fatalf("adopted an empty file:\n%s", out)
	}
	other := testDB(t, next.cfg.DB)
	if _, err := other.Exec("DROP TABLE accounts"); err != nil {
		t.Fatal(err)
	}
	other.Close()
	if out, err := next.restore(RestoreOptions{Adopt: true}); err == nil || !strings.Contains(err.Error(), "not a console database") {
		t.Fatalf("adopted another program's database: %v\n%s", err, out)
	}
	if now := ownerOf(t, h); !reflect.DeepEqual(now, before) {
		t.Errorf("owner = %+v, want %+v", now, before)
	}
}

// Stop says when the last changes did not make it, and not when there was
// nothing of this database's to copy.
func TestStopReportsAnUnfinishedCopy(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	h := newHost(t, fx).open().serve()
	h.write("one")
	h.waitCopied()
	heal := fx.FailReplicaPuts(h.prefix())
	defer heal()
	h.write("two")
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := h.run.Stop(ctx); err == nil {
		t.Error("Stop reported nothing while the bucket refused the last change")
	}
}

// A copy that never got going is reported too, and a refusal is not: nothing
// of a refused database was due to be copied.
func TestStopReportsACopyThatNeverBegan(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	h := newHost(t, fx)
	h.cfg.retry = time.Hour
	fx.FailNextMatching("PUT", http.StatusForbidden, func(key string, _ []byte) bool { return key == ownerKey })
	h.open().serve()
	h.waitState(Failing)
	if err := h.run.Stop(t.Context()); err == nil {
		t.Error("Stop reported nothing, and nothing was ever copied")
	}

	fx = locktest.NewLockFixture(t)
	h = newHost(t, fx).open().serve()
	h.write("one")
	h.waitCopied()
	h.stop()
	other := newHost(t, fx).open().serve()
	other.waitState(Refused)
	if err := other.run.Stop(t.Context()); err != nil {
		t.Errorf("Stop of a refused console = %v", err)
	}
}

// A console that never started copying says so too: a signal can come first.
func TestStopBeforeStart(t *testing.T) {
	if err := New(Config{}).Stop(t.Context()); err == nil {
		t.Error("Stop reported nothing, and nothing was copied")
	}
	var off *Runner
	if err := off.Stop(t.Context()); err != nil {
		t.Errorf("Stop with the copy off = %v", err)
	}
}

// A host whose lock ran out while it was suspended comes back still copying,
// after its replacement has taken over. It reaches its own copy only.
func TestReturningHostReachesOnlyItsOwnCopy(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	first := newHost(t, fx).open().serve()
	first.write("one")
	first.waitCopied()
	fx.PutLock(first.prefix(), []byte(`{"generation":1,"expires_at":"2020-01-01T00:00:00Z","owner":"dead:1"}`))

	second := newHost(t, fx)
	mustRestore(t, second, RestoreOptions{})
	second.open().serve()
	second.write("two")
	second.waitCopied()
	first.write("from the past")
	first.waitCopied() // it does not know yet
	second.wantCopy("one,two")
	second.write("three")
	second.waitCopied()
	second.wantCopy("one,two,three")
}

// A restore or an adoption killed between any two of its steps: the copy is
// whole, no database is lost, and running it again finishes the job.
func TestRestoreCutOff(t *testing.T) {
	for _, tc := range []struct {
		adopt bool
		step  string
	}{{false, "named"}, {true, "named"}, {false, "marked"}, {false, "published"}, {false, "kept"}, {false, "cleared"}, {true, "dropped"}, {true, "marked"}, {true, "published"}} {
		t.Run(fmt.Sprintf("adopt=%v/%s", tc.adopt, tc.step), func(t *testing.T) {
			fx := locktest.NewLockFixture(t)
			h := newHost(t, fx).open().serve()
			h.write("copied")
			h.waitCopied()
			lock := h.prefix()
			// Changes in the replicator's records that were never sent.
			heal := fx.FailReplicaPuts(lock)
			h.write("unsent")
			h.waitState(Failing)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			h.run.Stop(ctx)
			<-h.run.done
			h.db.Close()
			heal()
			expire := func() {
				fx.PutLock(lock, []byte(`{"generation":1,"expires_at":"2020-01-01T00:00:00Z","owner":"dead:1"}`))
			}
			expire()
			want := "copied"
			if tc.adopt {
				want = "moved here"
				moved := filepath.Join(t.TempDir(), "moved.db")
				db := testDB(t, moved)
				if _, err := db.Exec("INSERT INTO notes VALUES ('moved here')"); err != nil {
					t.Fatal(err)
				}
				db.Close()
				copyFiles(t, moved, h.cfg.DB)
			}

			h.cfg.step = func(at string) {
				if at == tc.step {
					panic("killed")
				}
			}
			func() {
				defer func() {
					if recover() == nil {
						t.Fatalf("no step %q", tc.step)
					}
				}()
				h.restore(RestoreOptions{Adopt: tc.adopt})
			}()
			h.cfg.step = nil
			expire()
			h.wantNamed()

			// Whatever a console started now would do, the newest copy is one
			// of the two whole databases, never one with the other's changes.
			if exists, _ := fileExists(h.cfg.DB); exists {
				h.open().serve()
				if tc.adopt && tc.step == "published" {
					h.waitCopied()
					h.wantCopy("moved here")
				} else if !tc.adopt && (tc.step == "named" || tc.step == "marked") {
					// Nothing has changed yet: the old database goes on.
					want = "copied,unsent"
					h.waitCopied()
					h.wantCopy(want)
				} else {
					h.waitState(Refused)
					h.wantCopy("copied")
				}
				h.stop()
			}
			expire()
			mustRestore(t, h, RestoreOptions{Adopt: tc.adopt})
			h.wantNotes(want)
			h.waitAlone()
			h.wantCopy(want)
			if tc.adopt {
				return
			}
			asides, _ := filepath.Glob(h.cfg.DB + ".before-restore-*Z")
			kept := false
			for _, a := range asides {
				kept = kept || notes(t, a) == "copied,unsent"
			}
			if !kept {
				t.Errorf("the database that was there is not among %v", asides)
			}
		})
	}
}

// A database with another page size cannot follow the one before it in one
// copy. It has its own.
func TestAdoptAnotherPageSize(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	first := newHost(t, fx).open().serve()
	first.write("small pages")
	first.waitCopied()
	first.stop()
	moved := newHost(t, fx)
	db, err := sql.Open("sqlite", moved.cfg.DB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA page_size=8192; CREATE TABLE notes (body TEXT)"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	moved.open()
	moved.write("large pages")
	moved.db.Close()
	mustRestore(t, moved, RestoreOptions{Adopt: true})
	moved.open().serve()
	moved.waitCopied()
	moved.write("and on")
	moved.waitCopied()
	moved.wantCopy("large pages,and on")
}

// The copies before the current one are deleted once they are older than a
// copy goes back, and not before.
func TestPastCopiesAreDeletedInTime(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	h := newHost(t, fx).open().serve()
	h.write("one")
	h.waitCopied()
	h.stop()
	old := h.prefix()
	mustRestore(t, h, RestoreOptions{})
	h.cfg.tick = 50 * time.Millisecond
	h.open().serve()
	h.write("two")
	seq := ownerOf(t, h).Seq
	for h.waitCopied(); ownerOf(t, h).Seq < seq+3; h.waitCopied() {
	}
	h.stop()
	keys, err := h.cfg.Store.List(t.Context(), old+"/")
	if err != nil || len(keys) == 0 {
		t.Fatalf("a past copy went early: %v, %v, %+v", keys, err, ownerOf(t, h))
	}

	h.cfg.keep = time.Nanosecond
	h.open().serve()
	for end := time.Now().Add(20 * time.Second); len(ownerOf(t, h).Past) > 0; <-time.After(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("still there: %+v", ownerOf(t, h))
		}
	}
	if keys, err := h.cfg.Store.List(t.Context(), old+"/"); err != nil || len(keys) != 0 {
		t.Errorf("left %v, %v", keys, err)
	}
	h.waitCopied()
	h.wantCopy("one,two")

	// A start that was suspended, past the deletion of what it had left,
	// writes once more. A console that runs on finds that too.
	late := idPrefix(newID()) + "/"
	if _, err := h.cfg.Store.Put(t.Context(), late+"0000/late.ltx", []byte("late"), ""); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(20 * time.Second); ; <-time.After(20 * time.Millisecond) {
		if keys, err := h.cfg.Store.List(t.Context(), late); err != nil {
			t.Fatal(err)
		} else if len(keys) == 0 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("a late copy is still there")
		}
	}
}

// What a start that was cut off left goes soon, a copy that was the current
// one is kept for as long as copies go back.
func TestCutOffCopiesGoFirst(t *testing.T) {
	h := newHost(t, locktest.NewLockFixture(t))
	h.cfg.defaults()
	for ago, want := range map[time.Duration]string{time.Minute: "cut past", 2 * time.Hour: "past", 6 * 24 * time.Hour: "past", 8 * 24 * time.Hour: ""} {
		at := time.Now().Add(-ago)
		var left []string
		for _, p := range prune(t.Context(), h.cfg, []past{{ID: "cut", Until: at, Cut: true}, {ID: "past", Until: at}}) {
			left = append(left, p.ID)
		}
		if got := strings.Join(left, " "); got != want {
			t.Errorf("ended %s ago: left %q, want %q", ago, got, want)
		}
	}
}

// An id becomes part of a place that is deleted in the end.
func TestDecodeOwnerRefusesBadIDs(t *testing.T) {
	const a, b = "0123456789abcdef0123456789abcdef", "ffffffffffffffffffffffffffffffff"
	for raw, ok := range map[string]bool{
		`{"id":"` + a + `"}`:                             true,
		`{"id":"` + a + `","past":[{"id":"` + b + `"}]}`: false,
		`{"id":"` + a + `","past":[{"id":"` + b + `","until":"2026-12-24T00:00:00Z"}]}`:    true,
		`{"id":"` + a + `","past":[{"id":"` + a + `","until":"2026-12-24T00:00:00Z"}]}`:    false,
		`{"id":"` + a + `","past":[{"id":"","until":"2026-12-24T00:00:00Z"}]}`:             false,
		`{"id":"` + a + `","past":[{"id":"../` + b + `","until":"2026-12-24T00:00:00Z"}]}`: false,
		`{"id":"","next":"` + a + `"}`:             true,
		`{"id":"` + a + `","next":"` + b + `"}`:    true,
		`{"id":"` + a + `","next":"` + a + `"}`:    false,
		`{"id":"` + a + `","next":"../` + b + `"}`: false,
		`{"id":""}`:                           false,
		`{}`:                                  false,
		`{"id":"` + strings.ToUpper(b) + `"}`: false,
	} {
		if _, err := decodeOwner([]byte(raw)); (err == nil) != ok {
			t.Errorf("%s: %v", raw, err)
		}
	}
}

// A database that takes an empty bucket brings no records along: they are of
// another deployment, or of a copy that is gone.
func TestFirstCopyStartsWithNoRecords(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	h := newHost(t, fx).open().serve()
	for i := range 3 {
		h.write(fmt.Sprint(i))
		h.waitCopied()
	}
	h.stop()
	keys, err := h.cfg.Store.List(t.Context(), Prefix+"/")
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range keys {
		if err := h.cfg.Store.Delete(t.Context(), k); err != nil {
			t.Fatal(err)
		}
	}
	h.open().serve()
	h.waitCopied()
	h.stop()
	// Its image is 1, a tick 2 and a daily snapshot's row 3. With the old
	// records it goes on from them, and ends at 5: that is the fault.
	if keys, err = h.cfg.Store.List(t.Context(), h.prefix()+"/"); err != nil || newest(keys) > 3 {
		t.Errorf("the first copy ends at %d, want its image, one tick and at most a daily snapshot's row: %v, %v", newest(keys), keys, err)
	}
	h.wantCopy("0,1,2")
}

// A rollback journal beside the database, as a command killed while it wrote
// leaves one, belongs to that database. SQLite would play it into the next.
func TestRestoreMovesTheJournalToo(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	h := newHost(t, fx).open().serve()
	h.write("one")
	h.waitCopied()
	h.stop()
	if err := os.WriteFile(h.cfg.DB+"-journal", []byte("a journal"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustRestore(t, h, RestoreOptions{})
	if _, err := os.Stat(h.cfg.DB + "-journal"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the journal is still beside the restored database: %v", err)
	}
	if kept, _ := filepath.Glob(h.cfg.DB + ".before-restore-*Z-journal"); len(kept) != 1 {
		t.Errorf("kept %v", kept)
	}
	h.wantNotes("one")
}

// mergedFiles are the two merged files of a database whose uploads are gone.
func mergedFiles(t *testing.T) []string {
	t.Helper()
	h := dbdoortest.NewHistory(t)
	h.Upload(2, 1)
	h.Merge(1, dbdoortest.Minute(60, 30))
	h.Upload(2, 61)
	h.Merge(1, dbdoortest.Minute(120, 30))
	merged, err := filepath.Glob(filepath.Join(h.Dir, "ltx", "1", "*.ltx"))
	if err != nil || len(merged) != 2 {
		t.Fatalf("%v, %v; want two merged files", merged, err)
	}
	return merged
}

// putMerged stores one of them in id's copy, as it arrived at half past an hour.
func putMerged(t *testing.T, fx *locktest.LockFixture, id, file string, hour int) {
	t.Helper()
	body, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	fx.PutObjectAt(idPrefix(id)+"/0001/"+filepath.Base(file), body, dbdoortest.Minute(60*hour, 30))
}

func putOwnerAt(t *testing.T, fx *locktest.LockFixture, o owner) {
	t.Helper()
	raw, err := json.Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	fx.PutObject(ownerKey, raw)
}

func remarks(out string, at time.Time) int {
	return strings.Count(out, "Some changes made before "+at.UTC().Format(time.RFC3339)+" may be missing")
}

// A restore to a time that the copy can't date every change to says so, when it
// only checks and when it puts the database in place (lease.Moment).
func TestARestoreThatMayStopShortSaysSo(t *testing.T) {
	merged := mergedFiles(t)
	for _, check := range []bool{true, false} {
		for at, want := range map[time.Time]int{dbdoortest.Minute(90, 0): 1, dbdoortest.Minute(121, 0): 0, {}: 0} {
			fx := locktest.NewLockFixture(t)
			o := owner{ID: newID(), Since: dbdoortest.Minute(0, 0)}
			putOwnerAt(t, fx, o)
			putMerged(t, fx, o.ID, merged[0], 1)
			putMerged(t, fx, o.ID, merged[1], 2)
			if out := mustRestore(t, newHost(t, fx), RestoreOptions{At: at, Check: check}); remarks(out, at) != want {
				t.Errorf("check %v, at %v: want the remark %d times:\n%s", check, at, want, out)
			}
		}
	}
}

// So does one that has to use the copy before the one that was current then,
// because that one no longer reaches back to the time.
func TestARestoreFromTheCopyBeforeSaysSo(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	o := owner{ID: newID(), Since: dbdoortest.Minute(100, 0), Past: []past{{ID: newID(), Since: dbdoortest.Minute(0, 0), Until: dbdoortest.Minute(100, 0)}}}
	putOwnerAt(t, fx, o)
	merged := mergedFiles(t)
	putMerged(t, fx, o.Past[0].ID, merged[0], 1)
	putMerged(t, fx, o.ID, merged[1], 2)
	for at, want := range map[time.Time]int{dbdoortest.Minute(110, 0): 1, dbdoortest.Minute(90, 0): 0} {
		if out := mustRestore(t, newHost(t, fx), RestoreOptions{At: at, Check: true}); remarks(out, at) != want {
			t.Errorf("at %v: want the remark %d times:\n%s", at, want, out)
		}
	}
}
