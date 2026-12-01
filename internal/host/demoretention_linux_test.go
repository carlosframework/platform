package host

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rootstate"
	"golang.org/x/sys/unix"
)

// A demo build that only root's generation ledger names (a worker launched
// from it, and the row and the links have moved on) survives retention.
// The pin comes from the production source (generationPinSource over the
// ledger), not a stand-in.
func TestDemoRetentionKeepsARootOnlyGenerationPin(t *testing.T) {
	f, disk, _ := generationLaunchFixture(t)
	permit, err := f.root.generations.reserve(t.Context(), f.root, f.peer, f.req)
	if err != nil {
		t.Fatal(err)
	}
	b := newRetentionBox(t, f.root.generations.optDir)
	b.rootPins = generationPinSource{open: func() (rootstate.Store, error) { return disk, nil }, verify: func(context.Context, []release.GenerationReservation) error { return nil }}
	app := demoAppName("red")
	b.addDemo("red", true)
	b.ship("shop", app, demoVer(1))
	b.pass(b.retention(true), true)

	held := permit.reservation.Binding
	held.Attempt, held.Invocation = "demo-worker", "demo-worker"
	held.Binding.Account, held.Binding.App, held.Version = "shop", app, demoVer(1)
	held.Path = release.VersionPath(b.opt, "shop", demoVer(1), app)
	held.Tree = filepath.Dir(held.Path)
	for path, dst := range map[string]*rootstate.FileIdentity{held.Path: &held.Executable, held.Tree: &held.TreeIdentity} {
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		*dst, err = rootstate.Identity(file)
		file.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := permit.ledger.Reserve(held); err != nil {
		t.Fatal(err)
	}
	for i := 2; i <= 4; i++ {
		b.ship("shop", app, demoVer(i))
		b.pass(b.retention(true), true)
	}
	rt := b.route("red")
	if slices.Contains(rowPins(rt), demoVer(1)) {
		t.Fatalf("fixture: the row still names v1: %+v", rowPins(rt))
	}
	got := b.outputs("shop", app)
	if !slices.Contains(got, demoVer(1)) {
		t.Fatalf("the root generation's build was removed: %v", got)
	}
	if slices.Contains(got, demoVer(2)) {
		t.Fatalf("v2, which nothing names, survived: %v", got)
	}
}

// lockHeld reports whether some other open file description holds the adopt
// pass lock: a non-blocking exclusive flock from a fresh descriptor fails.
func lockHeld(t *testing.T, dataDir string) bool {
	t.Helper()
	f, err := os.OpenFile(adoptPassLockPath(dataDir), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if err == nil {
		_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
		return false
	}
	if !errors.Is(err, unix.EWOULDBLOCK) {
		t.Fatal(err)
	}
	return true
}

// Concurrent adoption. The first pass holds the adopt pass lock (as RunAdopt
// takes it) from before its first pin read until after its last removal:
// at each of those seams, a second pass cannot take it. The second pass,
// blocked on the lock until the first releases it, then runs its own
// adoption and retention and deletes nothing the first adopted.
func TestDemoRetentionConcurrentAdoptionIsSerialized(t *testing.T) {
	b := newRetentionBox(t, "")
	app := demoAppName("red")
	b.addDemo("red", true)
	b.addDemo("blue", true)
	for i := 1; i <= 2; i++ {
		b.ship("shop", app, demoVer(i))
		b.pass(b.retention(true), true)
	}
	b.ship("shop", app, demoVer(3))

	unlock, err := lockAdoptPass(b.data)
	if err != nil {
		t.Fatal(err)
	}
	first := b.retention(true)
	var seams, removals int
	first.onPins = func() {
		seams++
		if !lockHeld(t, b.data) {
			t.Error("a pin read ran without the adopt pass lock held")
		}
	}
	first.onRemove = func(string) {
		removals++
		if !lockHeld(t, b.data) {
			t.Error("a removal ran without the adopt pass lock held")
		}
	}
	// The second pass starts now and blocks on the lock.
	b.ship("shop", demoAppName("blue"), demoVer(1))
	waiting := make(chan struct{})
	done := make(chan []string)
	go func() {
		close(waiting)
		unlock2, err := lockAdoptPass(b.data)
		if err != nil {
			t.Error(err)
			done <- nil
			return
		}
		defer unlock2()
		second := b.retention(true)
		ctx := context.Background()
		if err := second.around(ctx, false, func(demo ...release.PassOption) error {
			return release.Pass(ctx, b.reg, b.store, b.pub, b.opt, nil, append([]release.PassOption{release.BakeDir(b.data)}, demo...)...)
		})(); err != nil {
			t.Error(err)
		}
		done <- b.outputs("shop", app)
	}()
	<-waiting
	b.pass(first, false)
	if seams == 0 || removals == 0 {
		t.Fatalf("the first pass read pins %d times and removed %d builds; the witness needs both", seams, removals)
	}
	adopted := b.route("red")
	unlock()
	got := <-done
	if adopted.Version != demoVer(3) {
		t.Fatalf("first pass left red at %q", adopted.Version)
	}
	for _, v := range rowPins(adopted) {
		if !slices.Contains(got, v) {
			t.Fatalf("the second pass deleted %s, which the first adopted or kept as its rollback: %v", v, got)
		}
	}
	if b.route("blue").Version != demoVer(1) {
		t.Fatal("the second pass did not run")
	}
}

// A sibling app's root generation reserves the tree that holds the demo's
// output (<ver>/<account>, its Tree): retention keeps every output inside
// it, as generationWriteCheck refuses writes there (Astra round 1 P1-1).
// The reservation is a real one in root's ledger, read through the
// production source.
func TestDemoRetentionKeepsOutputsInsideAReservedTree(t *testing.T) {
	f, disk, _ := generationLaunchFixture(t)
	permit, err := f.root.generations.reserve(t.Context(), f.root, f.peer, f.req)
	if err != nil {
		t.Fatal(err)
	}
	b := newRetentionBox(t, f.root.generations.optDir)
	b.rootPins = generationPinSource{open: func() (rootstate.Store, error) { return disk, nil }, verify: func(context.Context, []release.GenerationReservation) error { return nil }}
	app := demoAppName("red")
	b.addDemo("red", true)
	b.ship("shop", app, demoVer(1))
	b.pass(b.retention(true), true)
	if err := release.StageArtifact(b.opt, "shop", demoVer(1), "blog", []byte("blog build")); err != nil {
		t.Fatal(err)
	}

	held := permit.reservation.Binding
	held.Attempt, held.Invocation = "blog-worker", "blog-worker"
	held.Binding.Account, held.Binding.App, held.Version = "shop", "blog", demoVer(1)
	held.Path = release.VersionPath(b.opt, "shop", demoVer(1), "blog")
	held.Tree = filepath.Dir(held.Path)
	for path, dst := range map[string]*rootstate.FileIdentity{held.Path: &held.Executable, held.Tree: &held.TreeIdentity} {
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		*dst, err = rootstate.Identity(file)
		file.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := permit.ledger.Reserve(held); err != nil {
		t.Fatal(err)
	}
	for i := 2; i <= 4; i++ {
		b.ship("shop", app, demoVer(i))
		b.pass(b.retention(true), true)
	}
	got := b.outputs("shop", app)
	if !slices.Contains(got, demoVer(1)) {
		t.Fatalf("the demo output inside the reserved tree was removed: %v", got)
	}
	if slices.Contains(got, demoVer(2)) {
		t.Fatalf("v2, outside every reserved tree, survived: %v", got)
	}
}

// A pin on any directory above an output keeps it, whether the pin and the
// output are spelled through the store's own path or its real path.
func TestDemoRetentionPinnedByAnAncestorUnderEitherSpelling(t *testing.T) {
	real := t.TempDir()
	opt := filepath.Join(t.TempDir(), "opt")
	if err := os.Symlink(real, opt); err != nil {
		t.Fatal(err)
	}
	app := demoAppName("red")
	if err := os.MkdirAll(filepath.Join(real, "versions", demoVer(1), "shop"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(release.VersionPath(real, "shop", demoVer(1), app), []byte("build"), 0o755); err != nil {
		t.Fatal(err)
	}
	o := demoOutput{demoAppKey: demoAppKey{"shop", app}, version: demoVer(1)}
	for _, c := range []struct {
		pin  string
		want bool
	}{
		{filepath.Join(opt, "versions", demoVer(1), "shop"), true},
		{filepath.Join(opt, "versions", demoVer(1)), true},
		{filepath.Join(real, "versions", demoVer(1), "shop"), true},
		{filepath.Join(real, "versions", demoVer(1)), true},
		{filepath.Join(opt, "versions", demoVer(1), "shop", "blog"), false},
		{filepath.Join(opt, "versions", demoVer(2), "shop"), false},
		{filepath.Join(opt, "versions", demoVer(1), "sho"), false},
	} {
		if got := pinned([]string{c.pin}, opt, o); got != c.want {
			t.Errorf("pin %s: pinned = %v, want %v", c.pin, got, c.want)
		}
	}
}
