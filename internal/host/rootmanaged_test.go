//go:build linux

package host

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/managedboot/roottest"
)

// resetRootManagedBoxForTest forgets the process's one rootManagedBox
// answer, so the next call reads loadRootManagedIdentity again.
func resetRootManagedBoxForTest() { rootManagedOnce = new(rootManagedAnswer) }

// rootManagedLoaderAt points root's identity read at a fake root owned by
// the test's uid (the walk is production's, with that uid as the expected
// owner), forgets any earlier answer and restores both afterwards. calls
// counts the reads.
func rootManagedLoaderAt(t *testing.T, root string) *int {
	t.Helper()
	calls := new(int)
	prev := loadRootManagedIdentity
	loadRootManagedIdentity = func() (managedboot.Identity, bool, error) {
		*calls++
		return managedboot.LoadIdentityAs(root, managedboot.RootOwner{UID: os.Getuid()})
	}
	resetRootManagedBoxForTest()
	t.Cleanup(func() {
		loadRootManagedIdentity = prev
		resetRootManagedBoxForTest()
	})
	return calls
}

// TestRootManagedBoxDecision (Task 9): root's answer to "is this a managed
// box" is the root-owned identity read through LoadIdentity's no-follow,
// ownership-checked walk, once per process. Only a present identity that
// passes every check says managed; absent, unsafe or malformed says not.
func TestRootManagedBoxDecision(t *testing.T) {
	cases := map[string]struct {
		spoil func(t *testing.T, m *roottest.ManagedRoot)
		want  bool
	}{
		"valid identity": {func(*testing.T, *roottest.ManagedRoot) {}, true},
		"absent": {func(t *testing.T, m *roottest.ManagedRoot) {
			if err := os.Remove(m.Path(managedboot.IdentityPath)); err != nil {
				t.Fatal(err)
			}
		}, false},
		"no /etc/carlos": {func(t *testing.T, m *roottest.ManagedRoot) {
			if err := os.RemoveAll(m.Path("etc/carlos")); err != nil {
				t.Fatal(err)
			}
		}, false},
		"group-writable /etc/carlos": {func(t *testing.T, m *roottest.ManagedRoot) {
			if err := os.Chmod(m.Path("etc/carlos"), 0o775); err != nil {
				t.Fatal(err)
			}
		}, false},
		"symlinked managed-box.json": {func(t *testing.T, m *roottest.ManagedRoot) {
			p := m.Path(managedboot.IdentityPath)
			elsewhere := filepath.Join(t.TempDir(), "managed-box.json")
			if err := os.Rename(p, elsewhere); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(elsewhere, p); err != nil {
				t.Fatal(err)
			}
		}, false},
		"malformed JSON": {func(t *testing.T, m *roottest.ManagedRoot) {
			if err := os.WriteFile(m.Path(managedboot.IdentityPath), []byte("{\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			m := roottest.NewManagedRoot(t)
			c.spoil(t, m)
			rootManagedLoaderAt(t, m.Root)
			if got := rootManagedBox(); got != c.want {
				t.Fatalf("rootManagedBox() = %v, want %v", got, c.want)
			}
		})
	}
	t.Run("computed once", func(t *testing.T) {
		m := roottest.NewManagedRoot(t)
		calls := rootManagedLoaderAt(t, m.Root)
		if !rootManagedBox() {
			t.Fatal("valid identity read as not managed")
		}
		if err := os.Remove(m.Path(managedboot.IdentityPath)); err != nil {
			t.Fatal(err)
		}
		if !rootManagedBox() || *calls != 1 {
			t.Fatalf("second call re-read the identity: %d reads", *calls)
		}
	})
}

// TestRootManagedLoaderExpectsRoot (Task 9, Astra r1 #9): the package's
// tests replace loadRootManagedIdentity, so this pins the production read
// in its source: LoadIdentity from "/", which expects uid 0, never
// LoadIdentityAs with a caller-chosen owner.
func TestRootManagedLoaderExpectsRoot(t *testing.T) {
	src, err := os.ReadFile("rootmanaged.go")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(src, []byte(`{ return managedboot.LoadIdentity("/") }`)) || bytes.Contains(src, []byte("LoadIdentityAs")) {
		t.Fatal(`rootmanaged.go: the production loader must be managedboot.LoadIdentity("/")`)
	}
}

// TestRootApplyManagedIgnoresGroupMarker (Task 9, 2b-2 parked P2-1): root
// apply on a managed box ignores a stray group marker on the live /etc,
// so system apply needs no operator permit there and the group-only unit
// handling is off. BYO, an identity that fails its checks, a staging tree
// and an agent's own decision keep today's behaviour.
func TestRootApplyManagedIgnoresGroupMarker(t *testing.T) {
	automatic := []string{systemUpdatePathUnit, "carlos-system-update.service", systemRecoverUnit, imageEnsureUnit}
	type world struct {
		f     *applyFixture
		stage string
		reads *int // the strict marker/permit reader
		loads *int // root's identity reads
	}
	// setup lays out a box root with a stray live marker; identity is
	// "valid", "none" or "invalid"; live says whether its etc is liveEtc.
	setup := func(t *testing.T, identity string, live bool) world {
		f, root, stage := managedApplyFixture(t, append([]string{"carlos-edge.service"}, automatic...)...)
		switch identity {
		case "valid":
			writeRootIdentityT(t, root, nil)
		case "invalid":
			writeRootIdentityT(t, root, []byte("{\n"))
		}
		writeFileT(t, filepath.Join(f.a.etcDir, "carlos", "group.json"), "{}")
		reads := new(int)
		f.a.groupMaintenance = &groupMaintenance{dir: t.TempDir(), owner: os.Getuid(), bootID: func() string { return "boot" },
			read: func(string, int, os.FileMode) ([]byte, error) { *reads++; return nil, errors.New("no permit") }}
		loads := rootManagedLoaderAt(t, root)
		prevEtc, prevArmed := liveEtc, armedAgentStartup.Load()
		if live {
			liveEtc = f.a.etcDir
		} else {
			liveEtc = filepath.Join(t.TempDir(), "etc")
		}
		armedAgentStartup.Store(nil)
		t.Cleanup(func() { liveEtc = prevEtc; armedAgentStartup.Store(prevArmed) })
		return world{f: f, stage: stage, reads: reads, loads: loads}
	}
	apply := func(t *testing.T, w world) (ran bool, err error) {
		err = w.f.a.runLocked(context.Background(), false, func(ctx context.Context) error {
			ran = true
			return w.f.a.installUnits(ctx, w.stage, nil)
		})
		return ran, err
	}
	refused := func(t *testing.T, w world) {
		t.Helper()
		ran, err := apply(t, w)
		if !errors.Is(err, errGroupMaintenance) || ran {
			t.Fatalf("marker not honoured: ran=%v err=%v", ran, err)
		}
		if *w.reads == 0 {
			t.Fatal("the marker was honoured without the strict reader")
		}
	}

	t.Run("managed box ignores a stray live marker", func(t *testing.T) {
		w := setup(t, "valid", true)
		if err := w.f.a.requireGroupMaintenance("check"); err != nil {
			t.Fatalf("check: %v", err)
		}
		ran, err := apply(t, w)
		if err != nil || !ran {
			t.Fatalf("apply: ran=%v err=%v", ran, err)
		}
		if *w.reads != 0 {
			t.Fatalf("read the marker or a permit %d times", *w.reads)
		}
		if groupUnitHandling(t, w.f.a.etcDir, automatic) {
			t.Fatal("group unit handling on a managed box")
		}
	})
	// The positive control for the assertions above: a BYO group box whose
	// marker is honoured and whose operator permit allows the apply gets
	// the group path (protection drop-in, automatic units masked).
	t.Run("permitted group box keeps group unit handling", func(t *testing.T) {
		f, _ := maintenanceFixture(t)
		f.a.maintenance().clearHairpin = func() error { return nil }
		stage := t.TempDir()
		writeFileT(t, filepath.Join(stage, "etc/tmpfiles.d/carlos.conf"), "d /run/carlos\n")
		writeFileT(t, filepath.Join(stage, "etc/sysusers.d/carlos.conf"), "g carlos-sockets -\n")
		for _, u := range append([]string{"carlos-edge.service"}, automatic...) {
			writeFileT(t, filepath.Join(stage, "etc/systemd/system", u), "[Service]\nExecStart=/opt/carlos/carlos x\n")
		}
		loads := rootManagedLoaderAt(t, filepath.Dir(f.a.etcDir))
		prevEtc, prevArmed := liveEtc, armedAgentStartup.Load()
		liveEtc = f.a.etcDir
		armedAgentStartup.Store(nil)
		t.Cleanup(func() { liveEtc = prevEtc; armedAgentStartup.Store(prevArmed) })
		ran, err := apply(t, world{f: f, stage: stage})
		if err != nil || !ran || *loads != 1 {
			t.Fatalf("permitted apply: ran=%v err=%v loads=%d", ran, err, *loads)
		}
		if !groupUnitHandling(t, f.a.etcDir, automatic) {
			t.Fatal("no group unit handling on a permitted group box")
		}
	})
	t.Run("BYO box honours the marker", func(t *testing.T) {
		refused(t, setup(t, "none", true))
	})
	t.Run("invalid identity honours the marker", func(t *testing.T) {
		refused(t, setup(t, "invalid", true))
	})
	t.Run("staging tree honours the marker", func(t *testing.T) {
		refused(t, setup(t, "valid", false))
	})
	t.Run("agent decision governs", func(t *testing.T) {
		w := setup(t, "valid", true)
		armedAgentStartup.Store(&agentStartup{})
		if !groupMarkerPresent(liveEtc) {
			t.Fatal("an agent that decided BYO ignored the marker")
		}
		refused(t, w)
		armedAgentStartup.Store(&agentStartup{join: &managedJoin{}})
		*w.reads = 0
		if groupMarkerPresent(liveEtc) {
			t.Fatal("an agent that decided managed honoured the marker")
		}
		if err := w.f.a.requireGroupMaintenance("check"); err != nil || *w.reads != 0 {
			t.Fatalf("check: %v (%d reads)", err, *w.reads)
		}
		if *w.loads != 0 {
			t.Fatalf("an agent process read root's identity %d times", *w.loads)
		}
	})
}

// groupUnitHandling reports whether installUnits took the group path under
// etc: true when carlos-edge carries the group protection drop-in and every
// automatic unit is masked to /dev/null; false when there is no drop-in and
// every automatic unit is a published unit file. Anything else fails.
func groupUnitHandling(t *testing.T, etc string, automatic []string) bool {
	t.Helper()
	unitDir := filepath.Join(etc, "systemd", "system")
	_, err := os.Lstat(filepath.Join(unitDir, "carlos-edge.service.d", "50-group.conf"))
	protected := err == nil
	if !protected && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	for _, u := range automatic {
		p := filepath.Join(unitDir, u)
		st, err := os.Lstat(p)
		if err != nil {
			t.Fatalf("%s: %v", u, err)
		}
		to, _ := os.Readlink(p)
		if masked := to == "/dev/null"; masked != protected || (!masked && !st.Mode().IsRegular()) {
			t.Fatalf("%s: masked=%v regular=%v with protection drop-in %v", u, masked, st.Mode().IsRegular(), protected)
		}
	}
	return protected
}

// writeRootIdentityT writes root's managed identity file with the modes the
// first boot's commit gives it (body nil: a valid identity).
func writeRootIdentityT(t *testing.T, root string, body []byte) {
	t.Helper()
	if body == nil {
		var err error
		if body, err = managedboot.EncodeIdentity(roottest.NewManagedRoot(t).ID); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{"etc", "etc/carlos"} {
		p := filepath.Join(root, d)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	p := filepath.Join(root, managedboot.IdentityPath)
	if err := os.WriteFile(p, body, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
}
