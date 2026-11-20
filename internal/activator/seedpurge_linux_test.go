//go:build linux

package activator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// PurgeSeedLocal is the import rollback's local removal (preflight M12):
// Plan 4's purge, so it covers the seed fetch leftovers (a copy of the
// customer database) and goes through instancefs. It leaves anything else
// in the directory, is idempotent, and is done for a directory that is
// not there.
func TestPurgeSeedLocalRemovesTheDatabaseAndEverythingThatStandsInForIt(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "instances", "shop")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(dir, "a.shop.example.com.db")
	gone := []string{db, db + "-wal", db + "-shm", db + SeedMarkerSuffix,
		filepath.Join(dir, ".seed-sd_aaaaaaaaaaaaaaaaaaaaaaaaaa.tmp")}
	for _, p := range gone {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{db + "-litestream", filepath.Join(dir, ".activator-a.shop.example.com.db-litestream")} {
		if err := os.MkdirAll(filepath.Join(d, "generations"), 0o700); err != nil {
			t.Fatal(err)
		}
		gone = append(gone, d)
	}
	kept := filepath.Join(dir, "uploads")
	if err := os.WriteFile(kept, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := PurgeSeedLocal(filepath.Dir(db), db, LayoutNested); err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
	}
	for _, p := range gone {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("%s survived", p)
		}
	}
	if _, err := os.Stat(kept); err != nil {
		t.Fatalf("an unrelated file went: %v", err)
	}
	box := t.TempDir()
	if err := PurgeSeedLocal(box, filepath.Join(box, "missing", "a.shop.example.com.db"), LayoutNested); err != nil {
		t.Fatalf("a missing directory: %v", err)
	}
	// A database outside the data directory is purged from its own
	// directory, as before.
	out := filepath.Join(t.TempDir(), "o", "a.shop.example.com.db")
	os.MkdirAll(filepath.Dir(out), 0o700)
	os.WriteFile(out, []byte("data"), 0o600)
	if err := PurgeSeedLocal(box, out, LayoutNested); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(out); !os.IsNotExist(err) {
		t.Fatalf("a database outside the data directory survived: %v", err)
	}
	// A data directory that is not there is an error, not "nothing to purge".
	if err := PurgeSeedLocal(filepath.Join(box, "gone"), filepath.Join(box, "gone", "a.shop.example.com.db"), LayoutNested); err == nil {
		t.Fatal("a missing data directory: no error")
	}
	// A component swapped for a link to an empty directory is refused, and
	// the data it hid is not reported purged.
	real := filepath.Join(box, "instances", "x")
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatal(err)
	}
	hidden := filepath.Join(real, "a.shop.example.com.db")
	if err := os.WriteFile(hidden, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(box, "instances"), filepath.Join(box, "instances.real")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(box, "instances")); err != nil {
		t.Fatal(err)
	}
	if err := PurgeSeedLocal(box, hidden, LayoutNested); !errors.Is(err, instancefs.ErrSymlink) {
		t.Fatalf("a swapped component: %v, want ErrSymlink", err)
	}
	for _, bad := range []string{"a.shop.example.com.db", "/data/instances/x/../a.db", "/data/instances/x/"} {
		if err := PurgeSeedLocal("/data", bad, LayoutNested); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

// A symlink at the database's name is removed as a link; its target stays.
func TestPurgeSeedLocalNeverFollowsASymlink(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "instance")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "elsewhere.db")
	if err := os.WriteFile(target, []byte("someone else's"), 0o600); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(dir, "a.shop.example.com.db")
	if err := os.Symlink(target, db); err != nil {
		t.Fatal(err)
	}
	if err := PurgeSeedLocal(filepath.Dir(db), db, LayoutNested); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(db); !os.IsNotExist(err) {
		t.Fatal("the link survived")
	}
	if b, err := os.ReadFile(target); err != nil || string(b) != "someone else's" {
		t.Fatalf("the link's target was touched: %q %v", b, err)
	}
}

// Fix round 1, I1, the activator half: an aborted import's database left at
// a host's nested path is what a later plain instance at the host wakes
// on. After PurgeSeedLocal the wake finds no file and comes up fresh. Left
// there, its <db>.seed marker names a seed the plain row does not, so the
// wake purges it and comes up fresh all the same (final review F2b).
func TestAPlainWakeAfterPurgeSeedLocalFindsNoDatabase(t *testing.T) {
	for _, purge := range []bool{false, true} {
		b, rt := nestedBackend(t, &fakeControl{}, &fakeUnit{})
		if err := os.MkdirAll(filepath.Dir(rt.DBPath), 0o700); err != nil {
			t.Fatal(err)
		}
		for _, f := range []string{rt.DBPath, rt.DBPath + "-wal", rt.DBPath + SeedMarkerSuffix} {
			if err := os.WriteFile(f, []byte("an aborted import's data"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if purge {
			if err := PurgeSeedLocal(filepath.Dir(rt.DBPath), rt.DBPath, LayoutNested); err != nil {
				t.Fatal(err)
			}
		}
		oldRestore := restoreReplica
		restoreReplica = func(context.Context, string, string, string, string) (bool, error) { return false, nil }
		fresh, err := b.Restore(context.Background(), rt) // a plain row: no seed column
		restoreReplica = oldRestore
		if err != nil || !fresh {
			t.Fatalf("purge %v: fresh %v err %v", purge, fresh, err)
		}
		if _, err := os.Lstat(rt.DBPath); !os.IsNotExist(err) {
			t.Fatalf("the wake found a database at %s", rt.DBPath)
		}
	}
}

// Fix round 2: the marker beside a database is read through instancefs.
// It names a seed, or names none (absent, a symlink, a directory, no
// instance directory), or cannot be read (an error).
func TestReadSeedMarker(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "instance")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(dir, "a.shop.example.com.db")
	marker := db + SeedMarkerSuffix
	check := func(name, want string, wantErr bool) {
		t.Helper()
		got, err := ReadSeedMarker(db)
		if got != want || (err != nil) != wantErr {
			t.Fatalf("%s: %q, %v; want %q, error %v", name, got, err, want, wantErr)
		}
	}
	check("no marker", "", false)
	if err := os.WriteFile(marker, []byte("sd_aaaaaaaaaaaaaaaaaaaaaaaaaa\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	check("a marker", "sd_aaaaaaaaaaaaaaaaaaaaaaaaaa", false)
	os.Remove(marker)
	target := filepath.Join(t.TempDir(), "elsewhere")
	os.WriteFile(target, []byte("sd_bbbbbbbbbbbbbbbbbbbbbbbbbb"), 0o600)
	if err := os.Symlink(target, marker); err != nil {
		t.Fatal(err)
	}
	check("a symlinked marker", "", false)
	os.Remove(marker)
	if err := os.Mkdir(marker, 0o700); err != nil {
		t.Fatal(err)
	}
	check("a directory at the marker", "", false)
	os.Remove(marker)
	if got, err := ReadSeedMarker(filepath.Join(t.TempDir(), "gone", "a.db")); got != "" || err != nil {
		t.Fatalf("no instance directory: %q %v", got, err)
	}
	if os.Getuid() != 0 {
		if err := os.WriteFile(marker, []byte("sd_aaaaaaaaaaaaaaaaaaaaaaaaaa"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(dir, 0o700) })
		check("an unreadable directory", "", true)
	}
	if _, err := ReadSeedMarker("relative.db"); err == nil {
		t.Fatal("a relative path read")
	}
}

// Slice 2 review P2-2: the rollbacks hand PurgeSeedLocalFor a route built
// from a path, with no socket, which classifies as neither flat nor nested.
// The nested directory is known by the path's shape, so an old-style
// ".seed-sd_*.tmp" leftover there still goes, as it did before the temp
// names carried their database. In the flat directory, which every
// instance shares, an old-style name is left: it may be another's.
func TestPurgeSeedLocalForASynthesizedRoute(t *testing.T) {
	b, rt := nestedBackend(t, &fakeControl{}, &fakeUnit{})
	host := rt.Host
	const legacy = ".seed-sd_aaaaaaaaaaaaaaaaaaaaaaaaaa.tmp"
	for _, c := range []struct {
		name string
		db   string
		gone bool
	}{
		{"the nested path", provision.NestedDBPath(b.DataDir, host), true},
		{"the flat path", provision.DefaultDBPath(b.DataDir, host), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := filepath.Dir(c.db)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			own := filepath.Join(dir, ".seed-"+filepath.Base(c.db)+"-sd_bbbbbbbbbbbbbbbbbbbbbbbbbb.tmp")
			for _, p := range []string{c.db, c.db + SeedMarkerSuffix, own, filepath.Join(dir, legacy)} {
				if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			synth := registry.Route{Host: host, Kind: "instance", DBPath: c.db} // as the rollbacks build it
			if l, _ := b.Layout(synth); l == LayoutNested || l == LayoutFlat {
				t.Fatalf("the synthesized route classifies as %v; the test proves nothing", l)
			}
			if err := b.PurgeSeedLocalFor(synth); err != nil {
				t.Fatal(err)
			}
			for _, p := range []string{c.db, c.db + SeedMarkerSuffix, own} {
				if _, err := os.Lstat(p); !os.IsNotExist(err) {
					t.Errorf("%s survived", p)
				}
			}
			if _, err := os.Lstat(filepath.Join(dir, legacy)); os.IsNotExist(err) != c.gone {
				t.Errorf("the old-style temp: gone %v, want %v", os.IsNotExist(err), c.gone)
			}
		})
	}
}
