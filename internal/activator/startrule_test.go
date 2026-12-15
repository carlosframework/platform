//go:build linux

package activator

import (
	"context"
	"database/sql"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/seeds"
)

// The start rule (managed fleets 1b, rule 6, amadan #470): on a fleet box
// an instance starts only from a local copy kept under its current
// assignment, a replica restored from the fleet bucket, or empty when its
// record has never moved and no set-aside copy of it exists on this box.
// A stale local copy is set aside, never deleted.

const (
	ruleHost = "shop.example.com"
	assignA  = "2026-10-30T10:00:00.000000001Z"
	assignB  = "2026-10-30T11:00:00.000000002Z"
)

// fleetRoute is a flat fleet-placed row on b, labelled with assigned ("" =
// unlabelled, today's behaviour).
func fleetRoute(b *ExecBackend, assigned string, moved bool) registry.Route {
	return registry.Route{Host: ruleHost, Kind: "instance", Hibernate: true,
		Socket: "/tmp/nope.sock", DBPath: filepath.Join(b.DataDir, ruleHost+".db"),
		Assigned: assigned, Moved: moved}
}

// localCopy lays down a database and the litestream sidecar state beside
// it (the file set reconcileSeedMarker would remove), each with content of
// its own, and an assignment marker naming marker ("" = none). It returns
// what each name relative to the database's directory holds.
func localCopy(t *testing.T, dbPath, marker string) map[string]string {
	t.Helper()
	dir, base := filepath.Dir(dbPath), filepath.Base(dbPath)
	want := map[string]string{
		base:                     "the database",
		base + "-wal":            "the unreplicated tail",
		base + "-shm":            "the shared memory index",
		base + "-litestream/gen": "a box-wide replicator's metadata",
		".activator-" + base + "-litestream/generations/0/wal": "the lease's shadow WAL",
	}
	for name, body := range want {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if marker != "" {
		writeAssignedMarker(t, dbPath, marker)
		want[base+AssignedMarkerSuffix] = marker + "\n"
	}
	return want
}

func writeAssignedMarker(t *testing.T, dbPath, marker string) {
	t.Helper()
	if err := os.WriteFile(dbPath+AssignedMarkerSuffix, []byte(marker+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func markerAt(t *testing.T, dbPath string) (string, bool) {
	t.Helper()
	b, err := os.ReadFile(dbPath + AssignedMarkerSuffix)
	if errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b)), true
}

// supersededEntries lists the host's set-aside entries, complete and
// partial, by name.
func supersededEntries(t *testing.T, b *ExecBackend, host string) []string {
	t.Helper()
	ents, err := os.ReadDir(filepath.Join(b.DataDir, supersededDirName, host))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names
}

// assertSetAside checks that exactly one complete set-aside entry holds
// every file of want, byte for byte, and returns its path.
func assertSetAside(t *testing.T, b *ExecBackend, host string, want map[string]string) string {
	t.Helper()
	names := supersededEntries(t, b, host)
	if len(names) != 1 || strings.HasSuffix(names[0], partialSuffix) {
		t.Fatalf("set-aside entries %q; want exactly one complete entry", names)
	}
	entry := filepath.Join(b.DataDir, supersededDirName, host, names[0])
	for name, body := range want {
		got, err := os.ReadFile(filepath.Join(entry, name))
		if err != nil {
			t.Errorf("set-aside copy is missing %s: %v", name, err)
			continue
		}
		if string(got) != body {
			t.Errorf("set-aside %s = %q, want %q", name, got, body)
		}
	}
	return entry
}

// assertGoneFromLive checks that none of want's names is left at the live
// path (the copy moved, it was not copied).
func assertGoneFromLive(t *testing.T, dbPath string, want map[string]string) {
	t.Helper()
	dir := filepath.Dir(dbPath)
	for name := range want {
		if strings.HasSuffix(name, AssignedMarkerSuffix) {
			continue // the marker is rewritten after a start
		}
		top := strings.SplitN(name, "/", 2)[0]
		if _, err := os.Lstat(filepath.Join(dir, top)); err == nil && top != filepath.Base(dbPath) {
			t.Errorf("%s still at the live path after the set-aside", top)
		}
	}
}

// replicaCalls swaps the bucket restore: has reports whether a replica
// exists (a usable database is written when it does); the count is the
// number of restores asked.
func replicaCalls(t *testing.T, has bool) *int {
	t.Helper()
	n := 0
	swapRestoreReplica(t, func(_ context.Context, dbPath, _, _, _ string) (bool, error) {
		n++
		if has {
			writeUsableDB(t, dbPath)
		}
		return has, nil
	})
	return &n
}

// ruleBackend runs a real ExecBackend's Restore under the fake's start,
// lease and replication, so a test drives doWake's own order: the rule
// and the marker in the restore, then the start.
type ruleBackend struct {
	*fakeBackend
	eb *ExecBackend
	t  *testing.T
	// startWrites makes the start create the app's database before it
	// answers, as an app that opens CARLOS_DB and then fails its health
	// probe does.
	startWrites bool
	mu          sync.Mutex
}

func (r *ruleBackend) Restore(ctx context.Context, rt registry.Route) (bool, error) {
	_, _ = r.fakeBackend.Restore(ctx, rt) // counts it, in the order log
	return r.eb.Restore(ctx, rt)
}

func (r *ruleBackend) Start(ctx context.Context, rt registry.Route) (Proc, string, error) {
	r.mu.Lock()
	writes := r.startWrites
	r.mu.Unlock()
	if writes {
		if _, err := os.Stat(rt.DBPath); errors.Is(err, os.ErrNotExist) {
			writeUsableDB(r.t, rt.DBPath)
		}
	}
	return r.fakeBackend.Start(ctx, rt)
}

// wakeOn wakes rt once through a Service over eb, and returns the wake's
// error and the fake half (its start count).
func wakeOn(t *testing.T, eb *ExecBackend, rt registry.Route, tweak func(*ruleBackend)) (*ruleBackend, error) {
	t.Helper()
	rb := &ruleBackend{fakeBackend: &fakeBackend{}, eb: eb, t: t}
	if tweak != nil {
		tweak(rb)
	}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	a := newTrackedService(t, Config{Bucket: "test-bucket", Idle: time.Hour}, rb, reg)
	release, err := a.beginRequest(context.Background(), rt)
	if err == nil {
		release()
	}
	return rb, err
}

func TestAssignmentChangeSetsTheCopyAside(t *testing.T) {
	b := testExecBackend(t)
	rt := fleetRoute(b, assignB, true)
	want := localCopy(t, rt.DBPath, assignA)
	// A seed marker beside the stale copy goes with it, not to the purge.
	base := filepath.Base(rt.DBPath)
	if err := os.WriteFile(rt.DBPath+SeedMarkerSuffix, []byte("sd_other\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	want[base+SeedMarkerSuffix] = "sd_other\n"
	restores := replicaCalls(t, true)

	rb, err := wakeOn(t, b, rt, nil)
	if err != nil {
		t.Fatalf("wake: %v", err)
	}
	if *restores != 1 {
		t.Fatalf("restores = %d; the stale copy must be replaced by the replica", *restores)
	}
	if rb.starts != 1 {
		t.Fatalf("starts = %d", rb.starts)
	}
	assertSetAside(t, b, rt.Host, want)
	assertGoneFromLive(t, rt.DBPath, want)
	if got, ok := markerAt(t, rt.DBPath); !ok || got != assignB {
		t.Fatalf("marker = %q (present %v); want the new assignment %q", got, ok, assignB)
	}
	// The live database is the restored replica, not the old file.
	if body, _ := os.ReadFile(rt.DBPath); string(body) == want[filepath.Base(rt.DBPath)] {
		t.Fatal("the stale database is still at the live path")
	}
}

func TestSameAssignmentKeepsTheWarmCopy(t *testing.T) {
	b := testExecBackend(t)
	rt := fleetRoute(b, assignA, true)
	want := localCopy(t, rt.DBPath, assignA)
	restores := replicaCalls(t, true)

	rb, err := wakeOn(t, b, rt, nil)
	if err != nil {
		t.Fatalf("wake: %v", err)
	}
	if *restores != 0 {
		t.Fatalf("restores = %d; an unchanged assignment keeps its warm copy", *restores)
	}
	if rb.starts != 1 {
		t.Fatalf("starts = %d", rb.starts)
	}
	if names := supersededEntries(t, b, rt.Host); len(names) != 0 {
		t.Fatalf("set aside %q under an unchanged assignment", names)
	}
	dir := filepath.Dir(rt.DBPath)
	for name, body := range want {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(got) != body {
			t.Errorf("%s = %q, %v; want it kept as %q", name, got, err, body)
		}
	}
}

func TestUnassignedRouteIgnoresTheRule(t *testing.T) {
	t.Run("warm cache", func(t *testing.T) {
		b := testExecBackend(t)
		rt := fleetRoute(b, "", true)
		// A stray marker beside an unlabelled row is neither read nor
		// rewritten.
		want := localCopy(t, rt.DBPath, "stray")
		restores := replicaCalls(t, true)
		rb, err := wakeOn(t, b, rt, nil)
		if err != nil {
			t.Fatalf("wake: %v", err)
		}
		if *restores != 0 || rb.starts != 1 {
			t.Fatalf("restores %d starts %d; want the warm cache, as on main", *restores, rb.starts)
		}
		if names := supersededEntries(t, b, rt.Host); len(names) != 0 {
			t.Fatalf("an unlabelled row set aside %q", names)
		}
		if got, _ := markerAt(t, rt.DBPath); got != "stray" {
			t.Fatalf("marker = %q; an unlabelled row never writes one", got)
		}
		if body, _ := os.ReadFile(rt.DBPath); string(body) != want[filepath.Base(rt.DBPath)] {
			t.Fatal("the warm copy changed")
		}
	})
	t.Run("fresh boot despite a set-aside copy", func(t *testing.T) {
		b := testExecBackend(t)
		rt := fleetRoute(b, "", true)
		if err := os.MkdirAll(filepath.Join(b.DataDir, supersededDirName, rt.Host, "1"), 0o700); err != nil {
			t.Fatal(err)
		}
		restores := replicaCalls(t, false)
		fresh, err := b.Restore(context.Background(), rt)
		if err != nil || !fresh || *restores != 1 {
			t.Fatalf("fresh %v err %v restores %d; want today's fresh boot", fresh, err, *restores)
		}
		_, err = wakeOn(t, b, rt, nil)
		if err != nil {
			t.Fatalf("wake: %v", err)
		}
		if _, ok := markerAt(t, rt.DBPath); ok {
			t.Fatal("an unlabelled row wrote an assignment marker")
		}
	})
}

func TestMissingMarkerSetsAside(t *testing.T) {
	b := testExecBackend(t)
	rt := fleetRoute(b, assignA, false)
	want := localCopy(t, rt.DBPath, "")
	restores := replicaCalls(t, true)

	fresh, err := b.Restore(context.Background(), rt)
	if err != nil || fresh {
		t.Fatalf("fresh %v err %v; want a restore", fresh, err)
	}
	if *restores != 1 {
		t.Fatalf("restores = %d; a copy with no marker is set aside and restored", *restores)
	}
	assertSetAside(t, b, rt.Host, want)
	// The restored copy is established under the assignment at once.
	if got, ok := markerAt(t, rt.DBPath); !ok || got != assignA {
		t.Fatalf("marker = %q (present %v); want %q after the restore", got, ok, assignA)
	}
}

func TestNothingToRestoreRefusesEveryTime(t *testing.T) {
	b := testExecBackend(t)
	rt := fleetRoute(b, assignB, false)
	want := localCopy(t, rt.DBPath, assignA)
	restores := replicaCalls(t, false)

	var entry string
	for i, eb := range []*ExecBackend{
		b, // the first wake sets the copy aside
		b, // a second wake finds it set aside
		{ServedPools: eligibleSharedPools, Cfg: b.Cfg, OptDir: b.OptDir, DataDir: b.DataDir}, // an agent restart
	} {
		rb, err := wakeOn(t, eb, rt, nil)
		if !errors.Is(err, ErrNothingToRestore) {
			t.Fatalf("wake %d: err %v; want ErrNothingToRestore", i+1, err)
		}
		if rb.starts != 0 || rb.seeds != 0 {
			t.Fatalf("wake %d: starts %d seeds %d; nothing may boot", i+1, rb.starts, rb.seeds)
		}
		entry = assertSetAside(t, b, rt.Host, want)
		if !strings.Contains(err.Error(), entry) {
			t.Fatalf("wake %d: %q does not say where the copy is (%s)", i+1, err, entry)
		}
		if _, err := os.Lstat(rt.DBPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("wake %d: a database appeared at the live path: %v", i+1, err)
		}
		if _, ok := markerAt(t, rt.DBPath); ok {
			t.Fatalf("wake %d: a refused wake wrote the marker", i+1)
		}
	}
	if *restores != 3 {
		t.Fatalf("restores = %d; every wake asks the bucket first", *restores)
	}
	// Direct, too: Restore never reports fresh.
	if fresh, err := b.Restore(context.Background(), rt); fresh || !errors.Is(err, ErrNothingToRestore) {
		t.Fatalf("Restore = fresh %v, %v", fresh, err)
	}
}

func TestInterruptedSetAsideRefuses(t *testing.T) {
	t.Run("partial directory left by a crash", func(t *testing.T) {
		b := testExecBackend(t)
		rt := fleetRoute(b, assignA, false)
		partial := filepath.Join(b.DataDir, supersededDirName, rt.Host, "1761818400000000000"+partialSuffix)
		if err := os.MkdirAll(partial, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(partial, ruleHost+".db"), []byte("half moved"), 0o600); err != nil {
			t.Fatal(err)
		}
		replicaCalls(t, false)
		fresh, err := b.Restore(context.Background(), rt)
		if fresh || !errors.Is(err, ErrNothingToRestore) || !strings.Contains(err.Error(), partial) {
			t.Fatalf("fresh %v err %v; want a refusal naming %s", fresh, err, partial)
		}
	})
	t.Run("crash in the middle of the move", func(t *testing.T) {
		b := testExecBackend(t)
		rt := fleetRoute(b, assignB, false)
		want := localCopy(t, rt.DBPath, assignA)
		replicaCalls(t, false)
		// Fault injection: the third rename fails, as a crash would stop
		// the move there.
		prev := setAsideRename
		n := 0
		setAsideRename = func(sd, sn, dd, dn string) error {
			n++
			if n == 3 {
				return errors.New("injected: the box lost power")
			}
			return prev(sd, sn, dd, dn)
		}
		fresh, err := b.Restore(context.Background(), rt)
		setAsideRename = prev
		if err == nil || fresh {
			t.Fatalf("fresh %v err %v; an interrupted set-aside fails the wake", fresh, err)
		}
		names := supersededEntries(t, b, rt.Host)
		if len(names) != 1 || !strings.HasSuffix(names[0], partialSuffix) {
			t.Fatalf("entries %q; want the .partial directory the crash left", names)
		}
		// The next wake (no fault) moves the rest aside and still refuses.
		fresh, err = b.Restore(context.Background(), rt)
		if fresh || !errors.Is(err, ErrNothingToRestore) {
			t.Fatalf("fresh %v err %v; want ErrNothingToRestore", fresh, err)
		}
		// Nothing was lost: every file is in one of the entries.
		found := map[string]string{}
		for _, e := range supersededEntries(t, b, rt.Host) {
			root := filepath.Join(b.DataDir, supersededDirName, rt.Host, e)
			_ = filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
				if err == nil && !fi.IsDir() {
					rel, _ := filepath.Rel(root, p)
					body, _ := os.ReadFile(p)
					found[rel] = string(body)
				}
				return nil
			})
		}
		for name, body := range want {
			if found[name] != body {
				t.Errorf("%s = %q across the set-aside entries, want %q", name, found[name], body)
			}
		}
	})
}

// recordDurability swaps the set-aside's rename and the directory sync
// for ones that log each call in order ("rename <src> -> <dst>", "sync
// <dir>") and then pass through, unless fail answers an error for that
// sync.
func recordDurability(t *testing.T, fail func(dir string) error) *[]string {
	t.Helper()
	var ops []string
	prevRename, prevSync := setAsideRename, durableSync
	setKnob(t, &setAsideRename, func(sd, sn, dd, dn string) error {
		ops = append(ops, "rename "+filepath.Join(sd, sn)+" -> "+filepath.Join(dd, dn))
		return prevRename(sd, sn, dd, dn)
	})
	setKnob(t, &durableSync, func(dir string) error {
		ops = append(ops, "sync "+dir)
		if fail != nil {
			if err := fail(dir); err != nil {
				return err
			}
		}
		return prevSync(dir)
	})
	return &ops
}

func opIndex(ops []string, op string) int {
	for i, o := range ops {
		if o == op {
			return i
		}
	}
	return -1
}

// The set-aside is durable in order: each directory it creates is
// recorded in its parent before any file moves, each moved file's source
// and destination directories are synced before the next move, and the
// host directory is synced after the entry is marked complete. A power
// cut at any point leaves every file reachable at one of its two names.
func TestInterruptedSetAsideIsDurableInOrder(t *testing.T) {
	t.Run("order", func(t *testing.T) {
		b := testExecBackend(t)
		rt := fleetRoute(b, assignB, false)
		localCopy(t, rt.DBPath, assignA)
		replicaCalls(t, true)
		ops := recordDurability(t, nil)
		if _, err := b.Restore(context.Background(), rt); err != nil {
			t.Fatalf("Restore: %v", err)
		}
		root := filepath.Join(b.DataDir, supersededDirName)
		hostDir := filepath.Join(root, rt.Host)
		firstMove := -1
		for i, o := range *ops {
			if strings.HasPrefix(o, "rename ") {
				firstMove = i
				break
			}
		}
		if firstMove < 0 {
			t.Fatalf("nothing moved: %q", *ops)
		}
		for _, parent := range []string{b.DataDir, root, hostDir} {
			if i := opIndex(*ops, "sync "+parent); i < 0 || i > firstMove {
				t.Errorf("parent %s synced at %d, first move at %d: a new directory must be durable before data moves into it (%q)", parent, i, firstMove, *ops)
			}
		}
		// Every file move is followed by syncs of both directories before
		// the next rename.
		src := filepath.Dir(rt.DBPath)
		var moves []int
		for i, o := range *ops {
			if strings.HasPrefix(o, "rename ") {
				moves = append(moves, i)
			}
		}
		final := moves[len(moves)-1]
		for k, i := range moves[:len(moves)-1] {
			next := moves[k+1]
			dst := filepath.Dir(strings.SplitN((*ops)[i], " -> ", 2)[1])
			for _, d := range []string{src, dst} {
				j := opIndex((*ops)[i:next], "sync "+d)
				if j < 0 {
					t.Errorf("%q not followed by a sync of %s before the next rename", (*ops)[i], d)
				}
			}
		}
		if !strings.HasSuffix((*ops)[final], partialSuffix+" -> "+filepath.Join(hostDir, strings.TrimSuffix(filepath.Base(strings.SplitN((*ops)[final], " -> ", 2)[0]), partialSuffix))) {
			t.Fatalf("the last rename is not the .partial being marked complete: %q", (*ops)[final])
		}
		if opIndex((*ops)[final:], "sync "+hostDir) < 0 {
			t.Fatalf("the host directory is not synced after the entry is marked complete: %q", (*ops)[final:])
		}
	})
	t.Run("a parent that will not sync moves nothing", func(t *testing.T) {
		b := testExecBackend(t)
		rt := fleetRoute(b, assignB, false)
		want := localCopy(t, rt.DBPath, assignA)
		replicaCalls(t, true)
		root := filepath.Join(b.DataDir, supersededDirName)
		ops := recordDurability(t, func(dir string) error {
			if dir == root {
				return errors.New("injected: fsync failed")
			}
			return nil
		})
		if fresh, err := b.Restore(context.Background(), rt); err == nil || fresh {
			t.Fatalf("fresh %v err %v; a set-aside that cannot be made durable fails the wake", fresh, err)
		}
		for _, o := range *ops {
			if strings.HasPrefix(o, "rename ") {
				t.Fatalf("a file moved under an unsynced parent: %q", *ops)
			}
		}
		dir := filepath.Dir(rt.DBPath)
		for name, body := range want {
			if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != body {
				t.Errorf("%s = %q, %v; want it left in place", name, got, err)
			}
		}
	})
}

// The marker's rename is made durable before the copy counts as
// established: its directory is synced after the marker is in place, and a
// sync that fails fails the wake.
func TestMarkerIsDurableBeforeEstablishment(t *testing.T) {
	b := testExecBackend(t)
	rt := fleetRoute(b, assignA, false)
	replicaCalls(t, false)
	dir := filepath.Dir(rt.DBPath)
	synced := false
	recordDurability(t, func(d string) error {
		if d == dir {
			if _, err := os.Stat(rt.DBPath + AssignedMarkerSuffix); err == nil {
				synced = true
			}
		}
		return nil
	})
	if fresh, err := b.Restore(context.Background(), rt); err != nil || !fresh {
		t.Fatalf("fresh %v err %v", fresh, err)
	}
	if !synced {
		t.Fatal("the marker's directory was not synced after the marker was in place")
	}

	b2 := testExecBackend(t)
	rt2 := fleetRoute(b2, assignA, false)
	dir2 := filepath.Dir(rt2.DBPath)
	recordDurability(t, func(d string) error {
		if d == dir2 {
			return errors.New("injected: fsync failed")
		}
		return nil
	})
	if fresh, err := b2.Restore(context.Background(), rt2); err == nil || fresh {
		t.Fatalf("fresh %v err %v; an unsynced marker must fail the wake", fresh, err)
	}
}

func TestMovedInstanceOnACleanBoxRefusesWithoutReplica(t *testing.T) {
	b := testExecBackend(t)
	rt := fleetRoute(b, assignB, true)
	replicaCalls(t, false)
	rb, err := wakeOn(t, b, rt, nil)
	if !errors.Is(err, ErrNothingToRestore) || !strings.Contains(err.Error(), "it was tied to this box and there is no saved copy to restore") {
		t.Fatalf("err %v; want ErrNothingToRestore in the C43 words", err)
	}
	if rb.starts != 0 {
		t.Fatalf("starts = %d", rb.starts)
	}
	if names := supersededEntries(t, b, rt.Host); len(names) != 0 {
		t.Fatalf("nothing was there to set aside, but entries %q appeared", names)
	}
	// A restored replica is allowed on the same clean box.
	replicaCalls(t, true)
	if rb, err := wakeOn(t, b, rt, nil); err != nil || rb.starts != 1 {
		t.Fatalf("with a replica: err %v starts %d", err, rb.starts)
	}
}

// R2 (fleet record labels): the first label of an instance names the box
// that was serving it, unlabelled. Its copy there carries no assignment
// marker, so its next wake sets it aside; with no replica in the bucket to
// restore, the start is refused rather than booted empty, and the refusal
// names the set-aside copy for the operator.
func TestFirstLabelOnServingBoxWithoutReplicaRefuses(t *testing.T) {
	b := testExecBackend(t)
	rt := fleetRoute(b, assignA, true)
	want := localCopy(t, rt.DBPath, "") // served unlabelled: no marker
	replicaCalls(t, false)
	rb, err := wakeOn(t, b, rt, nil)
	if !errors.Is(err, ErrNothingToRestore) {
		t.Fatalf("err %v; want ErrNothingToRestore", err)
	}
	if rb.starts != 0 {
		t.Fatalf("starts = %d; an unmarked copy with no replica must not boot", rb.starts)
	}
	entry := assertSetAside(t, b, rt.Host, want)
	assertGoneFromLive(t, rt.DBPath, want)
	c43 := "refusing to start shop.example.com empty: it was tied to this box and there is no saved copy to restore. set-aside copies: " + entry
	if !strings.Contains(err.Error(), c43) {
		t.Fatalf("the refusal %q is not the C43 text naming the set-aside copy: %q", err, c43)
	}
}

// R2: a labelled, moved instance with no local copy, no set-aside copy and
// no replica refuses to start empty, in the C43 words.
func TestLabelledInstanceWithNoDatabaseAnywhereRefuses(t *testing.T) {
	b := testExecBackend(t)
	rt := fleetRoute(b, assignB, true)
	replicaCalls(t, false)
	rb, err := wakeOn(t, b, rt, nil)
	if !errors.Is(err, ErrNothingToRestore) {
		t.Fatalf("err %v; want ErrNothingToRestore", err)
	}
	const c43 = "refusing to start shop.example.com empty: it was tied to this box and there is no saved copy to restore. set-aside copies: none"
	if !strings.Contains(err.Error(), c43) {
		t.Fatalf("err %q; want the C43 text %q", err, c43)
	}
	if rb.starts != 0 {
		t.Fatalf("starts = %d", rb.starts)
	}
	if names := supersededEntries(t, b, rt.Host); len(names) != 0 {
		t.Fatalf("nothing was there to set aside, but entries %q appeared", names)
	}
}

func TestNewInstanceBootsFresh(t *testing.T) {
	b := testExecBackend(t)
	rt := fleetRoute(b, assignA, false)
	replicaCalls(t, false)
	fresh, err := b.Restore(context.Background(), rt)
	if err != nil || !fresh {
		t.Fatalf("fresh %v err %v; a never-moved record with nothing set aside boots fresh", fresh, err)
	}
	// Permitted empty, so established before any spawn.
	if got, ok := markerAt(t, rt.DBPath); !ok || got != assignA {
		t.Fatalf("marker = %q (present %v); want %q once the empty start is permitted", got, ok, assignA)
	}
	rb, err := wakeOn(t, b, rt, nil)
	if err != nil || rb.starts != 1 {
		t.Fatalf("wake: err %v starts %d", err, rb.starts)
	}
	if got, ok := markerAt(t, rt.DBPath); !ok || got != assignA {
		t.Fatalf("marker = %q (present %v); want %q after the wake", got, ok, assignA)
	}
	// The marker went through a temp file and a rename: nothing else is
	// left beside it.
	ents, _ := os.ReadDir(filepath.Dir(rt.DBPath))
	for _, e := range ents {
		if strings.Contains(e.Name(), ".tmp") {
			t.Errorf("%s left behind by the marker write", e.Name())
		}
	}
}

// A never-moved instance's permitted empty start establishes its copy
// before the spawn: when the spawn then fails (a broken first build that
// created its database and missed its health probe), the next wake keeps
// that copy instead of setting it aside and refusing for ever. The same
// holds for a restored copy whose start fails.
func TestFailedFirstStartKeepsItsCopy(t *testing.T) {
	for _, tc := range []struct {
		name    string
		replica bool
	}{{"empty start", false}, {"restored copy", true}} {
		t.Run(tc.name, func(t *testing.T) {
			b := testExecBackend(t)
			rt := fleetRoute(b, assignA, false)
			restores := replicaCalls(t, tc.replica)
			_, err := wakeOn(t, b, rt, func(r *ruleBackend) {
				r.startWrites = true
				r.startErr = errors.New("injected: health probe timed out")
			})
			if err == nil {
				t.Fatal("the wake succeeded with a failing start")
			}
			if got, ok := markerAt(t, rt.DBPath); !ok || got != assignA {
				t.Fatalf("marker = %q (present %v); want %q, written before the spawn", got, ok, assignA)
			}
			before, err := os.ReadFile(rt.DBPath)
			if err != nil {
				t.Fatalf("the first start's database: %v", err)
			}
			asked := *restores

			rb, err := wakeOn(t, b, rt, nil)
			if err != nil || rb.starts != 1 {
				t.Fatalf("second wake: err %v starts %d; want the kept copy started", err, rb.starts)
			}
			if *restores != asked {
				t.Fatalf("restores %d -> %d; the kept copy needs no restore", asked, *restores)
			}
			if names := supersededEntries(t, b, rt.Host); len(names) != 0 {
				t.Fatalf("set aside %q: the copy was established under this assignment", names)
			}
			if after, _ := os.ReadFile(rt.DBPath); string(after) != string(before) {
				t.Fatal("the kept copy changed")
			}
		})
	}
	// A labelled seed placement is established at once too: a wake that
	// dies after it resumes from the placed copy, as an unlabelled one does.
	t.Run("seed placement", func(t *testing.T) {
		noOwnReplica(t)
		b, rt := nestedBackend(t, &fakeControl{}, &fakeUnit{})
		rt.Assigned = assignA
		rt, objs, _ := seededRoute(t, b, rt, seeds.StateReady)
		replicaCalls(t, false)
		if fresh, err := b.Restore(context.Background(), rt); err != nil || fresh {
			t.Fatalf("placement: fresh %v err %v", fresh, err)
		}
		if got, ok := markerAt(t, rt.DBPath); !ok || got != assignA {
			t.Fatalf("marker = %q (present %v); want %q after the placement", got, ok, assignA)
		}
		if fresh, err := b.Restore(context.Background(), rt); err != nil || fresh || objs.opens != 1 {
			t.Fatalf("resume: fresh %v err %v opens %d; want the placed copy kept", fresh, err, objs.opens)
		}
		if names := supersededEntries(t, b, rt.Host); len(names) != 0 {
			t.Fatalf("set aside %q", names)
		}
	})
}

func TestFailedRestoreLeavesNoMarker(t *testing.T) {
	t.Run("bucket error", func(t *testing.T) {
		b := testExecBackend(t)
		rt := fleetRoute(b, assignB, false)
		localCopy(t, rt.DBPath, assignA)
		swapRestoreReplica(t, func(context.Context, string, string, string, string) (bool, error) {
			return false, errors.New("injected: bucket unreachable")
		})
		rb, err := wakeOn(t, b, rt, nil)
		if err == nil || rb.starts != 0 {
			t.Fatalf("err %v starts %d; want a failed wake", err, rb.starts)
		}
		if _, ok := markerAt(t, rt.DBPath); ok {
			t.Fatal("a failed restore left a marker")
		}
	})
	t.Run("corrupt replica", func(t *testing.T) {
		b := testExecBackend(t)
		rt := fleetRoute(b, assignA, false)
		swapRestoreReplica(t, func(_ context.Context, out, _, _, _ string) (bool, error) {
			return true, os.WriteFile(out, []byte("not a database"), 0o600)
		})
		rb, err := wakeOn(t, b, rt, nil)
		if err == nil || rb.starts != 0 {
			t.Fatalf("err %v starts %d; want a failed wake", err, rb.starts)
		}
		if _, ok := markerAt(t, rt.DBPath); ok {
			t.Fatal("a corrupt restore left a marker")
		}
	})
}

// walCopy builds a WAL-mode database whose last rows live only in its
// -wal (the tail litestream had not shipped), and copies the pair to
// dbPath while the writer still holds them, so no checkpoint folds the
// tail in.
func walCopy(t *testing.T, dbPath string, rows int) {
	t.Helper()
	src := filepath.Join(t.TempDir(), "w.db")
	db, err := sql.Open("sqlite", src)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, q := range []string{"PRAGMA journal_mode=WAL", "PRAGMA wal_autocheckpoint=0",
		"CREATE TABLE t (id INTEGER PRIMARY KEY)"} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < rows; i++ {
		if _, err := db.Exec("INSERT INTO t VALUES (?)", i); err != nil {
			t.Fatal(err)
		}
	}
	for _, suf := range []string{"", "-wal"} {
		body, err := os.ReadFile(src + suf)
		if err != nil {
			t.Fatal(err)
		}
		if suf == "-wal" && len(body) == 0 {
			t.Fatal("the tail is not in the WAL")
		}
		if err := os.WriteFile(dbPath+suf, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func countRows(t *testing.T, dbPath string) int {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow("SELECT count(*) FROM t").Scan(&n); err != nil {
		t.Fatalf("read %s: %v", dbPath, err)
	}
	return n
}

func TestUnreplicatedTailSurvives(t *testing.T) {
	t.Run("set aside with its WAL", func(t *testing.T) {
		b := testExecBackend(t)
		rt := fleetRoute(b, assignB, false)
		walCopy(t, rt.DBPath, 7)
		writeAssignedMarker(t, rt.DBPath, assignA)
		replicaCalls(t, true) // the replica holds one row: the tail is newer
		if _, err := b.Restore(context.Background(), rt); err != nil {
			t.Fatalf("Restore: %v", err)
		}
		names := supersededEntries(t, b, rt.Host)
		if len(names) != 1 {
			t.Fatalf("entries %q", names)
		}
		aside := filepath.Join(b.DataDir, supersededDirName, rt.Host, names[0], ruleHost+".db")
		if n := countRows(t, aside); n != 7 {
			t.Fatalf("the set-aside copy holds %d rows, want 7: the WAL tail was lost", n)
		}
		if n := countRows(t, rt.DBPath); n != 1 {
			t.Fatalf("live copy holds %d rows, want the replica's 1", n)
		}
	})
	t.Run("kept with its WAL under the same assignment", func(t *testing.T) {
		b := testExecBackend(t)
		rt := fleetRoute(b, assignA, false)
		walCopy(t, rt.DBPath, 7)
		writeAssignedMarker(t, rt.DBPath, assignA)
		restores := replicaCalls(t, true)
		if fresh, err := b.Restore(context.Background(), rt); err != nil || fresh || *restores != 0 {
			t.Fatalf("fresh %v err %v restores %d; want the warm copy", fresh, err, *restores)
		}
		if n := countRows(t, rt.DBPath); n != 7 {
			t.Fatalf("warm copy holds %d rows, want 7", n)
		}
	})
}

// TestEveryFreshBootPathConsultsTheRule is the guard over the fresh-boot
// call sites. Structurally: every function in the package that can put a
// database in place without a kept copy (asks the bucket for the replica,
// places a seed, or keeps a placed seed) also consults startAllowed and
// runs reconcileAssignment, except the HA restore, which keeps the HA
// rules unchanged (controller ruling). Behaviourally: each such path, on a
// fleet row with a set-aside copy (or a moved record) and nothing to
// restore, refuses with ErrNothingToRestore and places nothing.
func TestEveryFreshBootPathConsultsTheRule(t *testing.T) {
	sinks := map[string]bool{"restoreReplica": true, "restoreRootReplica": true, "placeSeed": true, "seedPlacedAt": true}
	exempt := map[string]string{
		"restoreHA": "an HA host restores by the HA rules (hawake.go), unchanged",
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	sinkFuncs := map[string][]string{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			uses := map[string]bool{}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.Ident:
					uses[x.Name] = true
				case *ast.SelectorExpr:
					uses[x.Sel.Name] = true
				}
				return true
			})
			var hit []string
			for s := range sinks {
				if uses[s] {
					hit = append(hit, s)
				}
			}
			if len(hit) == 0 || fd.Name.Name == "seedPlacedAt" {
				continue
			}
			sort.Strings(hit)
			sinkFuncs[fd.Name.Name] = hit
			if _, ok := exempt[fd.Name.Name]; ok {
				continue
			}
			if !uses["startAllowed"] {
				t.Errorf("%s (%s) reaches %v without consulting startAllowed", fd.Name.Name, fset.Position(fd.Pos()), hit)
			}
			if !uses["establishAssignment"] && !uses["restorePlain"] {
				t.Errorf("%s (%s) reaches %v without establishing the assignment marker", fd.Name.Name, fset.Position(fd.Pos()), hit)
			}
			if !uses["reconcileAssignment"] && !uses["restorePlain"] {
				t.Errorf("%s (%s) reaches %v without reconcileAssignment", fd.Name.Name, fset.Position(fd.Pos()), hit)
			}
		}
	}
	// The guard must be looking at the real call sites. The plain restore's
	// body is restorePlainStaging (restorePlain is its one-line wrapper,
	// staging on), so that is where its sink is.
	for _, name := range []string{"restorePlainStaging", "seededRestore"} {
		if _, ok := sinkFuncs[name]; !ok {
			t.Fatalf("the guard found no fresh-boot sink in %s: the sink names moved (%v)", name, sinkFuncs)
		}
	}

	// Behaviour: every fresh-boot path refuses.
	setAside := func(b *ExecBackend, host string) {
		if err := os.MkdirAll(filepath.Join(b.DataDir, supersededDirName, host, "1"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	type path struct {
		name  string
		route func(t *testing.T) (*ExecBackend, registry.Route, *fakeSeedObjects)
	}
	plain := func(t *testing.T) (*ExecBackend, registry.Route, *fakeSeedObjects) {
		b := testExecBackend(t)
		return b, fleetRoute(b, assignA, false), nil
	}
	seeded := func(state string) func(t *testing.T) (*ExecBackend, registry.Route, *fakeSeedObjects) {
		return func(t *testing.T) (*ExecBackend, registry.Route, *fakeSeedObjects) {
			noOwnReplica(t)
			b, rt := nestedBackend(t, &fakeControl{}, &fakeUnit{})
			rt.Assigned = assignA
			rt, objs, _ := seededRoute(t, b, rt, state)
			return b, rt, objs
		}
	}
	paths := []path{
		{"plain restore, no replica", plain},
		{"seed placement", seeded(seeds.StateReady)},
		{"placed seed, own replica missing", seeded(seeds.StatePlaced)},
	}
	for _, p := range paths {
		for _, why := range []string{"set aside", "moved"} {
			t.Run(p.name+"/"+why, func(t *testing.T) {
				b, rt, objs := p.route(t)
				if why == "set aside" {
					setAside(b, rt.Host)
				} else {
					rt.Moved = true
				}
				replicaCalls(t, false)
				fresh, err := b.Restore(context.Background(), rt)
				if fresh || !errors.Is(err, ErrNothingToRestore) {
					t.Fatalf("fresh %v err %v; want ErrNothingToRestore", fresh, err)
				}
				if objs != nil && objs.opens != 0 {
					t.Fatalf("the seed snapshot was opened %d times", objs.opens)
				}
				if _, err := os.Lstat(rt.DBPath); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("a database was placed: %v", err)
				}
			})
		}
	}
	// A placed seed an earlier wake left under no marker is a stale copy
	// too: set aside, then refused, never kept.
	t.Run("placed seed kept by an interrupted wake", func(t *testing.T) {
		b, rt, objs := seeded(seeds.StateReady)(t)
		replicaCalls(t, false)
		if fresh, err := b.Restore(context.Background(), fleetUnlabelled(rt)); err != nil || fresh {
			t.Fatalf("placing the seed (unlabelled): fresh %v err %v", fresh, err)
		}
		fresh, err := b.Restore(context.Background(), rt)
		if fresh || !errors.Is(err, ErrNothingToRestore) || objs.opens != 1 {
			t.Fatalf("fresh %v err %v opens %d; want the placed copy set aside and a refusal", fresh, err, objs.opens)
		}
		if len(supersededEntries(t, b, rt.Host)) != 1 {
			t.Fatal("the placed seed was not set aside")
		}
	})
}

func fleetUnlabelled(rt registry.Route) registry.Route {
	rt.Assigned, rt.Moved = "", false
	return rt
}

// An instance deleted and created again under the same name (#1969): a box
// that set the old one's copy aside keeps it under that name, so it refuses
// the new one too. Any other box, and any other name on this one, starts
// empty.
func TestCreatedAgainWhereTheOldCopyWasSetAside(t *testing.T) {
	b := testExecBackend(t)
	old := fleetRoute(b, assignA, true)
	want := localCopy(t, old.DBPath, "")
	replicaCalls(t, false)
	if _, err := wakeOn(t, b, old, nil); !errors.Is(err, ErrNothingToRestore) {
		t.Fatalf("err %v; want the old instance refused", err)
	}
	again := fleetRoute(b, assignB, false) // a new record, never moved
	if rb, err := wakeOn(t, b, again, nil); !errors.Is(err, ErrNothingToRestore) || rb.starts != 0 {
		t.Fatalf("same name, same box: err %v starts %d; want refused", err, rb.starts)
	}
	assertSetAside(t, b, old.Host, want)

	elsewhere := testExecBackend(t)
	if rb, err := wakeOn(t, elsewhere, fleetRoute(elsewhere, assignB, false), nil); err != nil || rb.starts != 1 {
		t.Fatalf("same name, another box: err %v starts %d; want started", err, rb.starts)
	}
	other := again
	other.Host = "shop2.example.com"
	other.DBPath = strings.Replace(again.DBPath, "shop.example.com", "shop2.example.com", 1)
	if other.DBPath == again.DBPath {
		t.Fatalf("the test's database path %s does not carry the host", again.DBPath)
	}
	if err := os.MkdirAll(filepath.Dir(other.DBPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if rb, err := wakeOn(t, b, other, nil); err != nil || rb.starts != 1 {
		t.Fatalf("another name, same box: err %v starts %d; want started", err, rb.starts)
	}
}
