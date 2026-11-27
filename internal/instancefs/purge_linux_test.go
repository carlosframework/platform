//go:build linux

package instancefs

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
)

// purgeRig is a data directory with one instance directory in it, holding
// two entries the purge selects (a file and a tree), a link it selects, and
// one entry it does not.
func purgeRig(t *testing.T) (tmp, root, inst string) {
	t.Helper()
	tmp = t.TempDir()
	root = filepath.Join(tmp, "data")
	inst = filepath.Join(root, "instances", "abc")
	if err := os.MkdirAll(filepath.Join(inst, "a.db-litestream", "generations"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"a.db", "a.db-litestream/generations/x", "uploads"} {
		if err := os.WriteFile(filepath.Join(inst, n), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return tmp, root, inst
}

func seedish(name string) bool { return strings.HasPrefix(name, "a.db") }

func entries(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var n []string
	for _, e := range ents {
		n = append(n, e.Name())
	}
	sort.Strings(n)
	return n
}

// swapAside renames path to path+".real" and leaves replacement there: a
// real empty directory (mkdir true) or a symlink to target.
func swapAside(t *testing.T, path, target string) {
	t.Helper()
	if err := os.Rename(path, path+".real"); err != nil {
		t.Fatal(err)
	}
	if target == "" {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

func hookAt(t *testing.T, stage string, f func()) {
	t.Helper()
	done := false
	t.Cleanup(SetPurgeHookForTest(func(s string) {
		if s == stage && !done {
			done = true
			f()
		}
	}))
}

func TestPurgeProvenRemovesWhatMatchesAndNothingElse(t *testing.T) {
	_, root, inst := purgeRig(t)
	outside := filepath.Join(t.TempDir(), "outside")
	os.WriteFile(outside, []byte("not the instance's"), 0o600)
	if err := os.Symlink(outside, filepath.Join(inst, "a.db-wal")); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ { // idempotent
		if err := PurgeProven(root, "instances/abc", seedish); err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
	}
	if got := entries(t, inst); len(got) != 1 || got[0] != "uploads" {
		t.Fatalf("left %q, want only uploads", got)
	}
	if b, _ := os.ReadFile(outside); string(b) != "not the instance's" {
		t.Fatal("a link's target was touched")
	}
	// "." is the root itself.
	os.WriteFile(filepath.Join(inst, "a.db"), []byte("x"), 0o600)
	if err := PurgeProven(inst, ".", seedish); err != nil {
		t.Fatal(err)
	}
	if got := entries(t, inst); len(got) != 1 {
		t.Fatalf("dot: left %q", got)
	}
	// Absent beneath a root that opened, at any depth: nothing to purge.
	for _, rel := range []string{"instances/none", "none/abc"} {
		if err := PurgeProven(root, rel, seedish); err != nil {
			t.Fatalf("%s: %v; want an absent directory to be proven empty", rel, err)
		}
	}
	// A root that is not there, a location that is a file, a name that
	// escapes: errors, never "nothing there".
	if err := PurgeProven(filepath.Join(root, "gone"), ".", seedish); !errors.Is(err, ErrDirUnopened) {
		t.Fatalf("a missing root: %v", err)
	}
	if err := PurgeProven(root, "instances/abc/uploads", seedish); !errors.Is(err, syscall.ENOTDIR) {
		t.Fatalf("a file: %v", err)
	}
	if err := PurgeProven(root, "../x", seedish); !errors.Is(err, ErrEscapes) {
		t.Fatalf("an escaping name: %v", err)
	}
}

// Round 1: a component that is a symlink is refused wherever it is, so a
// link to an empty place is never read as an empty directory.
func TestPurgeProvenRefusesASymlinkedComponent(t *testing.T) {
	for name, swap := range map[string]func(t *testing.T, tmp, root, inst string){
		"the leaf": func(t *testing.T, tmp, root, inst string) { swapAside(t, inst, filepath.Join(tmp, "empty", "abc")) },
		"a middle component": func(t *testing.T, tmp, root, inst string) {
			swapAside(t, filepath.Join(root, "instances"), filepath.Join(tmp, "empty"))
		},
		"the root": func(t *testing.T, tmp, root, inst string) { swapAside(t, root, tmp) },
	} {
		for _, when := range []string{"before", "after the root opened"} {
			t.Run(name+", "+when, func(t *testing.T) {
				tmp, root, inst := purgeRig(t)
				if err := os.MkdirAll(filepath.Join(tmp, "empty", "abc"), 0o700); err != nil {
					t.Fatal(err)
				}
				if when == "before" {
					swap(t, tmp, root, inst)
				} else {
					prev := betweenDirAndLookup
					betweenDirAndLookup = func() { swap(t, tmp, root, inst) }
					t.Cleanup(func() { betweenDirAndLookup = prev })
				}
				err := PurgeProven(root, "instances/abc", seedish)
				if name == "the root" && when != "before" {
					// The held root is the real one: its data is purged, and
					// the path no longer naming it is still not proof.
					if !errors.Is(err, ErrNotProven) {
						t.Fatalf("err = %v, want ErrNotProven", err)
					}
					return
				}
				if !errors.Is(err, ErrSymlink) {
					t.Fatalf("err = %v, want ErrSymlink", err)
				}
				real := strings.Replace(inst, root, root+".real", 1)
				if name != "the root" {
					real = strings.Replace(inst, "instances", "instances.real", 1)
				}
				if name == "the leaf" {
					real = inst + ".real"
				}
				if got := entries(t, real); len(got) != 3 {
					t.Fatalf("the data behind the link: %q, want it untouched", got)
				}
			})
		}
	}
}

// Round 2, the invariant: the proof covers the storage that held the data.
// The populated directory is renamed aside and an empty real directory put
// in its place, between the listing and the removals, or between the
// removals and the proof. Either way there is no proof.
func TestPurgeProvenHoldsItsDirectories(t *testing.T) {
	for name, which := range map[string]func(root, inst string) string{
		"the instance directory":    func(root, inst string) string { return inst },
		"the directory above it":    func(root, inst string) string { return filepath.Join(root, "instances") },
		"the data directory itself": func(root, inst string) string { return root },
	} {
		for _, stage := range []string{"listed", "removed"} {
			t.Run(name+", after "+stage, func(t *testing.T) {
				_, root, inst := purgeRig(t)
				path := which(root, inst)
				hookAt(t, stage, func() {
					swapAside(t, path, "")
					if path != inst { // the replacement holds an empty directory of the right name
						if err := os.MkdirAll(inst, 0o700); err != nil {
							t.Fatal(err)
						}
					}
				})
				err := PurgeProven(root, "instances/abc", seedish)
				if !errors.Is(err, ErrNotProven) {
					t.Fatalf("err = %v, want ErrNotProven: the path names other storage now", err)
				}
				// The removals ran on the directory that was opened, wherever
				// it was moved to: its data is gone, not merely out of sight.
				real := strings.Replace(inst, path, path+".real", 1)
				if got := entries(t, real); len(got) != 1 || got[0] != "uploads" {
					t.Fatalf("the directory moved aside holds %q; want the removals to have followed it", got)
				}
				if got := entries(t, inst); len(got) != 0 {
					t.Fatalf("the replacement holds %q", got)
				}
			})
		}
	}
	t.Run("an entry comes back before the proof", func(t *testing.T) {
		_, root, inst := purgeRig(t)
		hookAt(t, "removed", func() { os.WriteFile(filepath.Join(inst, "a.db.seed"), []byte("x"), 0o600) })
		if err := PurgeProven(root, "instances/abc", seedish); !errors.Is(err, ErrNotProven) {
			t.Fatalf("err = %v, want ErrNotProven", err)
		}
	})
	t.Run("an absent directory appears", func(t *testing.T) {
		_, root, _ := purgeRig(t)
		hookAt(t, "listed", func() {
			d := filepath.Join(root, "instances", "new")
			os.MkdirAll(d, 0o700)
			os.WriteFile(filepath.Join(d, "a.db"), []byte("x"), 0o600)
		})
		if err := PurgeProven(root, "instances/new", seedish); !errors.Is(err, ErrNotProven) {
			t.Fatalf("err = %v, want ErrNotProven: absent at open must be absent at proof", err)
		}
	})
	t.Run("the directory is removed", func(t *testing.T) {
		_, root, inst := purgeRig(t)
		hookAt(t, "removed", func() { os.Rename(inst, inst+".real") })
		if err := PurgeProven(root, "instances/abc", seedish); !errors.Is(err, ErrNotProven) {
			t.Fatalf("err = %v, want ErrNotProven", err)
		}
	})
}

// PurgeProven removes a selected tree of any depth (F6), and above the
// walk's anchor it duplicates the descriptor it holds rather than opening
// the directory again by path: 1,000 levels make the walk climb past its
// anchors several times.
func TestPurgeProvenRemovesDeepTree(t *testing.T) {
	_, root, inst := purgeRig(t)
	chain(t, inst, 1000, "d")
	if err := PurgeProven(root, "instances/abc", func(n string) bool { return n == "top" || seedish(n) }); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(entries(t, inst), ","); got != "uploads" {
		t.Fatalf("left %s", got)
	}
}
