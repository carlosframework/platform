//go:build linux

package demobuild

import (
	"context"
	"github.com/carlosframework/platform/internal/execsandbox"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fakeUnitController(t *testing.T) {
	t.Helper()
	oldCtl, oldRoot, oldCG := systemctl, unitRoot, buildCgroupRoot
	unitRoot = t.TempDir()
	buildCgroupRoot = t.TempDir()
	systemctl = func(_ context.Context, args ...string) (string, error) {
		if args[0] == "show" {
			return "LoadState=not-found\nActiveState=inactive\nMainPID=0\nControlPID=0\nSubState=dead\nJob=\n", nil
		}
		return "", nil
	}
	t.Cleanup(func() { systemctl, unitRoot, buildCgroupRoot = oldCtl, oldRoot, oldCG })
}

func TestDemoBuildCleanupRecovery(t *testing.T) {
	fakeUnitController(t)
	w, j, _, _ := workerFixture(t)
	dir := filepath.Join(w.root, j.ID, "1")
	if err := os.MkdirAll(dir+"/work/out", 0700); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	sentinel := filepath.Join(outside, "keep")
	os.WriteFile(sentinel, []byte("keep"), 0600)
	os.Symlink(outside, dir+"/work/link")
	os.Mkdir(filepath.Join(w.root, "unrelated"), 0700)
	l, err := layoutIn(w.root, dir)
	if err != nil {
		t.Fatal(err)
	}
	os.Mkdir(filepath.Join(unitRoot, l.unit+".d"), 0700)
	os.WriteFile(filepath.Join(unitRoot, l.unit+".d/50-job.conf"), []byte("job"), 0600)
	if err = w.recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("job scratch survived", err)
	}
	for _, p := range []string{sentinel, filepath.Join(w.root, "unrelated")} {
		if _, err = os.Stat(p); err != nil {
			t.Fatal("unrelated path removed", err)
		}
	}
}

func TestDemoBuildCleanupRefusesLiveDescendant(t *testing.T) {
	fakeUnitController(t)
	w, j, _, _ := workerFixture(t)
	dir := filepath.Join(w.root, j.ID, "1")
	os.MkdirAll(dir+"/work", 0700)
	l, err := layoutIn(w.root, dir)
	if err != nil {
		t.Fatal(err)
	}
	os.Mkdir(filepath.Join(buildCgroupRoot, l.unit), 0755)
	os.WriteFile(filepath.Join(buildCgroupRoot, l.unit, "cgroup.events"), []byte("populated 1\n"), 0600)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err = w.cleanUnit(ctx, l); err == nil {
		t.Fatal("removed live job")
	}
	if _, err = os.Stat(dir); err != nil {
		t.Fatal("removed scratch without termination proof", err)
	}
	os.WriteFile(filepath.Join(buildCgroupRoot, l.unit, "cgroup.events"), []byte("populated 0\n"), 0600)
	if err = w.cleanUnit(context.Background(), l); err != nil {
		t.Fatal(err)
	}
}

func TestDemoBuildFixedPaths(t *testing.T) {
	_, j, _, _ := workerFixture(t)
	for _, p := range []string{"/caller/path", BuildRoot + "/../outside/1", BuildRoot + "/" + j.ID + "/01", BuildRoot + "/" + j.ID + "/0", BuildRoot + "/" + j.ID + "/1/extra"} {
		if _, err := layout(p); err == nil {
			t.Fatal("accepted", p)
		}
	}
	l, err := layout(BuildRoot + "/" + j.ID + "/1")
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(l.unit, "/ \n%") || len(l.unit) > 255 || !strings.HasPrefix(l.unit, "carlos-demo-build@") {
		t.Fatal(l.unit)
	}
	if bindsEqual("/correct:/work /extra:/etc", []string{"/correct:/work"}) || bindsEqual("/wrong:/work", []string{"/correct:/work"}) {
		t.Fatal("accepted unexpected bind")
	}
}

func TestDemoBuildStartupSwitch(t *testing.T) {
	called := false
	w, err := NewWorker(func(k string) string {
		if k != "CARLOS_DEMO_BUILD_WORKER" {
			t.Fatal("off switch read", k)
		}
		return ""
	}, func(context.Context) error { called = true; return nil }, func() (execsandbox.Family, error) { return execsandbox.FamilySystemd, nil })
	if w != nil || err != nil || called {
		t.Fatal(w, err, called)
	}
	for _, value := range []string{"0", "1", "true"} {
		if _, err := NewWorker(func(k string) string {
			if k == "CARLOS_DEMO_BUILD_WORKER" {
				return value
			}
			return ""
		}, func(context.Context) error { return nil }, func() (execsandbox.Family, error) { return execsandbox.FamilySystemd, nil }); err == nil {
			t.Fatal("worker without root box tuple")
		}
	}
}

func TestDemoBuildBudgetReadback(t *testing.T) {
	fakeUnitController(t)
	w := &Worker{slots: make(chan struct{}, 3)}
	systemctl = func(context.Context, ...string) (string, error) {
		return "MemoryMax=3221225472\nMemorySwapMax=0\nTasksMax=384\nCPUQuotaPerSecUSec=1.500000s\n", nil
	}
	if err := w.assertBudget(context.Background()); err != nil {
		t.Fatal("canonical systemd 257 readback refused", err)
	}
}

func TestDemoBuildCleanupHasIndependentDeadline(t *testing.T) {
	fakeUnitController(t)
	w, j, _, _ := workerFixture(t)
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Minute))
	defer cancel()
	// Refuse preparation after its cleanup closure exists, before any mount starts.
	os.Remove(unitRoot)
	cleanup, err := w.prepareUnit(ctx, filepath.Join(w.root, j.ID, "1"), Source{})
	if err == nil || cleanup == nil {
		t.Fatalf("prepare: cleanup=%v err=%v", cleanup != nil, err)
	}
	if err := os.Mkdir(unitRoot, 0700); err != nil {
		t.Fatal(err)
	}
	ctl := systemctl
	calls := 0
	systemctl = func(ctx context.Context, args ...string) (string, error) {
		calls++
		deadline, ok := ctx.Deadline()
		remaining := time.Until(deadline)
		if !ok || remaining < 4*time.Second || remaining > BuildStopSeconds*time.Second {
			t.Errorf("cleanup inherited expired job deadline: remaining=%s", remaining)
		}
		return ctl(ctx, args...)
	}
	if err := cleanup(); err != nil {
		t.Fatal(err)
	}
	if calls == 0 {
		t.Fatal("cleanup did not stop unit")
	}
}
