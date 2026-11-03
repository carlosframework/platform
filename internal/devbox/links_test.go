package devbox

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"
	"time"
)

func sample(name string) Link {
	t := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	return Link{Name: name, OwnerName: "paul", OwnerUID: 1001, Kind: "live", Port: 3000, Created: t, Updated: t.Add(time.Minute)}
}

func TestLinksRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "links.json")
	l, err := OpenLinks(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("new store: %v, %v", fi, err)
	}
	want := sample("shop")
	if err := l.Put(want); err != nil {
		t.Fatal(err)
	}
	folder := Link{Name: "docs", OwnerName: "ann", OwnerUID: 1002, Kind: "folder", Snapshot: "s-1", Created: want.Created, Updated: want.Updated}
	if err := l.Put(folder); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode after put: %v, %v", fi, err)
	}
	l2, err := OpenLinks(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []Link{want, folder} {
		got, ok := l2.Get(w.Name)
		if !ok || !reflect.DeepEqual(got, w) {
			t.Errorf("Get(%q) = %+v, %v; want %+v", w.Name, got, ok, w)
		}
	}
	if _, ok := l2.Get("nope"); ok {
		t.Error("Get of missing name found something")
	}
	// Put replaces.
	want.Port = 4000
	if err := l2.Put(want); err != nil {
		t.Fatal(err)
	}
	if got, _ := l2.Get("shop"); got.Port != 4000 {
		t.Errorf("replace: port %d", got.Port)
	}
	// No temp files left behind.
	ents, _ := os.ReadDir(filepath.Dir(path))
	if len(ents) != 1 {
		t.Errorf("directory has %d entries, want 1", len(ents))
	}
}

func TestLinksPutRejectsInvalidName(t *testing.T) {
	l, err := OpenLinks(filepath.Join(t.TempDir(), "links.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Put(sample("A.b")); err == nil {
		t.Error("Put accepted an invalid name")
	}
}

func TestLinksAllSorted(t *testing.T) {
	l, err := OpenLinks(filepath.Join(t.TempDir(), "links.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"zed", "alpha", "mid"} {
		if err := l.Put(sample(n)); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	for _, k := range l.All() {
		got = append(got, k.Name)
	}
	if !reflect.DeepEqual(got, []string{"alpha", "mid", "zed"}) {
		t.Errorf("All = %v", got)
	}
}

func TestLinksDeleteMissingIsNoError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "links.json")
	l, err := OpenLinks(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Delete("ghost"); err != nil {
		t.Fatal(err)
	}
	if err := l.Put(sample("shop")); err != nil {
		t.Fatal(err)
	}
	if err := l.Delete("shop"); err != nil {
		t.Fatal(err)
	}
	if _, ok := l.Get("shop"); ok {
		t.Error("deleted link still present")
	}
	l2, _ := OpenLinks(path)
	if len(l2.All()) != 0 {
		t.Error("delete not persisted")
	}
}

func TestLinksCorruptFileIsError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "links.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenLinks(path); err == nil {
		t.Fatal("corrupt file opened")
	}
	if b, _ := os.ReadFile(path); string(b) != "{not json" {
		t.Error("corrupt file was modified")
	}
}

// failLinksSync makes every links directory sync after the rename fail
// until the test ends, and counts the calls.
func failLinksSync(t *testing.T) *int {
	t.Helper()
	calls := 0
	syncLinksDir = func(string) error { calls++; return syscall.EIO }
	t.Cleanup(func() { syncLinksDir = syncDir })
	return &calls
}

// A directory sync that fails after the rename landed is ErrUnsynced, and
// the store reads as updated: in memory, and from disk after a reopen.
func TestLinksUnsyncedPutAndDeleteArePublished(t *testing.T) {
	path := filepath.Join(t.TempDir(), "links.json")
	l, err := OpenLinks(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Put(sample("kept")); err != nil {
		t.Fatal(err)
	}
	calls := failLinksSync(t)

	err = l.Put(sample("shop"))
	if !errors.Is(err, ErrUnsynced) || !errors.Is(err, syscall.EIO) {
		t.Fatalf("Put with a failing sync = %v, want ErrUnsynced wrapping EIO", err)
	}
	if *calls != 1 {
		t.Fatalf("sync seam called %d times", *calls)
	}
	if _, ok := l.Get("shop"); !ok {
		t.Fatal("published Put not in memory")
	}
	again, err := OpenLinks(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := again.Get("shop"); !ok || !reflect.DeepEqual(got, sample("shop")) {
		t.Fatalf("reopened: %+v %v", got, ok)
	}

	if err := l.Delete("kept"); !errors.Is(err, ErrUnsynced) {
		t.Fatalf("Delete with a failing sync = %v", err)
	}
	if _, ok := l.Get("kept"); ok {
		t.Fatal("published Delete still in memory")
	}
	again, err = OpenLinks(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := again.Get("kept"); ok {
		t.Fatal("reopened store still has the deleted link")
	}
	if !reflect.DeepEqual(again.All(), l.All()) {
		t.Fatalf("disk %+v, memory %+v", again.All(), l.All())
	}
}

// A write that fails before the rename is not ErrUnsynced and changes
// nothing, on disk or in memory.
func TestLinksFailedWriteChangesNothing(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "links.json")
	l, err := OpenLinks(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Put(sample("kept")); err != nil {
		t.Fatal(err)
	}
	// A non-empty directory where the file should be makes the rename fail.
	l.path = filepath.Join(dir, "blocked")
	if err := os.MkdirAll(filepath.Join(l.path, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	err = l.Put(sample("shop"))
	if err == nil || errors.Is(err, ErrUnsynced) {
		t.Fatalf("Put over a directory = %v, want a plain error", err)
	}
	if _, ok := l.Get("shop"); ok {
		t.Fatal("failed Put in memory")
	}
	if err := l.Delete("kept"); err == nil || errors.Is(err, ErrUnsynced) {
		t.Fatalf("Delete over a directory = %v", err)
	}
	if _, ok := l.Get("kept"); !ok {
		t.Fatal("failed Delete removed the link from memory")
	}
}
