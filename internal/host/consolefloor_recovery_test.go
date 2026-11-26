package host

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/release"
)

// Witnesses for the console floor on this package's repoint paths (store
// write credential design §12-§13, Paul's option A): named-unit recovery of
// a stopped unit (repair) and of an active one (recover), and root's two
// rollback resumes (resumeRootRestart, resumeHistoryRestart). Each meets a
// floor with a console build from before it, and a floor read that fails,
// and points nothing live; "no floor" is the control, the same path
// repointing. internal/release has the same for adoption and the held
// stage.

var (
	floorConsoleOnce sync.Once
	floorConsoleOld  []byte
	floorConsoleErr  error
)

// floorConsoles is a console build from before store writers (a Go program
// whose main package is the console's) and one that knows them (the
// marker in its bytes). Built once per test binary.
func floorConsoles(t *testing.T) (old, aware []byte) {
	t.Helper()
	floorConsoleOnce.Do(func() {
		dir, err := os.MkdirTemp("", "carlos-floor-console-")
		if err != nil {
			floorConsoleErr = err
			return
		}
		defer os.RemoveAll(dir)
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module "+release.ConsoleProgram+"\n\ngo 1.22\n"), 0o644); err != nil {
			floorConsoleErr = err
			return
		}
		if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
			floorConsoleErr = err
			return
		}
		out := filepath.Join(dir, "bin")
		cmd := exec.Command("go", "build", "-trimpath", "-ldflags=-s -w", "-o", out, ".")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH=arm64", "CGO_ENABLED=0", "GOFLAGS=-buildvcs=false")
		if b, err := cmd.CombinedOutput(); err != nil {
			floorConsoleErr = errors.Join(err, errors.New(string(b)))
			return
		}
		floorConsoleOld, floorConsoleErr = os.ReadFile(out)
	})
	if floorConsoleErr != nil {
		t.Fatalf("build a console program: %v", floorConsoleErr)
	}
	if release.ArtifactProgram(floorConsoleOld) != release.ConsoleProgram {
		t.Fatal("the built program is not the console")
	}
	old = floorConsoleOld
	return old, append(old[:len(old):len(old)], release.ConsoleStoreWritersCapability...)
}

// consoleFloorUnreadable fails the floor's listing and nothing else.
type consoleFloorUnreadable struct{ release.Store }

func (f consoleFloorUnreadable) List(ctx context.Context, prefix string) ([]string, error) {
	if prefix == release.ConsoleStoreWritersFloorKey {
		return nil, os.ErrDeadlineExceeded
	}
	return f.Store.List(ctx, prefix)
}

func (f consoleFloorUnreadable) ListPage(ctx context.Context, prefix, after string, limit int) ([]string, error) {
	if prefix == release.ConsoleStoreWritersFloorKey {
		return nil, os.ErrDeadlineExceeded
	}
	if pl, ok := f.Store.(release.PageLister); ok {
		return pl.ListPage(ctx, prefix, after, limit)
	}
	return f.Store.List(ctx, prefix)
}

func putConsoleFloor(t *testing.T, s release.Store) {
	t.Helper()
	if err := release.PutConsoleStoreWritersFloor(context.Background(), s, time.Now()); err != nil {
		t.Fatal(err)
	}
}

var floorModes = []string{"no floor", "floor", "floor read fails"}

// Stopped-unit recovery (repair): the unit is failed on v1, a writer-aware
// console, and the signed head v2 is a console from before writers.
func TestNamedRepairMeetsTheConsoleFloor(t *testing.T) {
	t.Parallel()
	old, aware := floorConsoles(t)
	for _, mode := range floorModes {
		t.Run(mode, func(t *testing.T) {
			e, rt, u, _, pub := plan14AdoptionFixtureWith(t, aware, old)
			u.props.ActiveState, u.props.SubState, u.props.MainPID = "failed", "failed", 0
			var store release.Store = e.store
			switch mode {
			case "floor":
				putConsoleFloor(t, e.store)
			case "floor read fails":
				store = consoleFloorUnreadable{e.store}
			}
			source := &proofBindingSource{store: store, sys: u, optDir: u.opt, openFile: os.Open, unitDirs: []string{filepath.Dir(u.props.FragmentPath)}}
			n := namedUnitRecovery{source: source, pub: pub, readLive: os.Readlink}
			done, err := n.repair(t.Context(), rt.Host)
			live, _ := release.LiveVersion(u.opt, rt.Host)
			if mode == "no floor" {
				if !done || err != nil || live != "v2" {
					t.Fatalf("control: %v %v, live %q", done, err, live)
				}
				return
			}
			if !done || !errors.Is(err, release.ErrConsoleFloor) || live != "v1" || len(u.effects) != 0 {
				t.Fatalf("repair below the floor: done %v, err %v, live %q, effects %v", done, err, live, u.effects)
			}
		})
	}
}

// Active-unit recovery (recover): the unit runs v1, a writer-aware console,
// and the signed head v2 is a console from before writers. A refusal
// captures no rollback attempt for root's resume to settle.
func TestNamedActiveRecoveryMeetsTheConsoleFloor(t *testing.T) {
	// Not parallel: signedRecoveryFixture sets the release key with t.Setenv.
	old, aware := floorConsoles(t)
	for _, mode := range floorModes {
		t.Run(mode, func(t *testing.T) {
			e, u, c, source, pub := signedRecoveryFixtureWith(t, aware, old)
			switch mode {
			case "floor":
				putConsoleFloor(t, e.store)
			case "floor read fails":
				source.store = consoleFloorUnreadable{e.store}
			}
			n := namedUnitRecovery{source: source, pub: pub, readLive: os.Readlink}
			handled, err := n.recover(t.Context(), observedHost, c, func(string) string { return "5s" }, e.root.reg)
			live, _ := release.LiveVersion(u.opt, observedHost)
			if mode == "no floor" {
				if !handled || err != nil || live != "v2" || len(u.effects) != 1 {
					t.Fatalf("control: %v %v, live %q, effects %v", handled, err, live, u.effects)
				}
				return
			}
			if !handled || !errors.Is(err, release.ErrConsoleFloor) || live != "v1" || len(u.effects) != 0 {
				t.Fatalf("recovery below the floor: handled %v, err %v, live %q, effects %v", handled, err, live, u.effects)
			}
			disk, err := c.attempts()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := readRollbackAttempt(disk, observedHost); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a refused recovery captured a rollback attempt: %v", err)
			}
		})
	}
}

// Root's rollback resume after a crash (resumeRootRestart): adoption moved
// v1, a console from before writers, to v2, a writer-aware one, and the
// root pass died during the restart. The resume's rollback onto v1 meets
// the floor: the link stays on v2 and v1 is not started.
func TestRootRollbackResumeMeetsTheConsoleFloor(t *testing.T) {
	t.Parallel()
	old, aware := floorConsoles(t)
	for _, mode := range floorModes {
		t.Run(mode, func(t *testing.T) {
			e, rt, u, c, pub := plan14AdoptionFixtureWith(t, old, aware)
			u.crashNew = true
			if mode == "floor" {
				putConsoleFloor(t, e.store)
			}
			forward := rootRestartRouteWith(e.root.reg, u, u.opt, func(string) string { return "5s" }, nil, c)
			crashed := errors.New("root process exited")
			func() {
				defer func() {
					if got := recover(); got != crashed {
						t.Fatalf("crash boundary: %v", got)
					}
				}()
				_ = release.Pass(t.Context(), e.root.reg, e.store, pub, u.opt, func(host string) error {
					_ = forward(host)
					panic(crashed)
				}, release.BakeDir(e.bake), release.WithRestartFailurePropagation())
			}()
			if live, _ := release.LiveVersion(u.opt, rt.Host); live != "v2" {
				t.Fatalf("the forward adoption did not reach v2: %q", live)
			}
			c.floor = func(context.Context) (release.Store, error) {
				if mode == "floor read fails" {
					return consoleFloorUnreadable{e.store}, nil
				}
				return e.store, nil
			}
			before := len(u.effects)
			c.started = &sync.Map{}
			err := recoverRootRestarts(context.Background(), u, u.opt, func(string) string { return "5s" }, c, hostwrite.Config{})
			live, _ := release.LiveVersion(u.opt, rt.Host)
			v1 := release.VersionPath(u.opt, rt.Account, "v1", rt.App)
			if mode == "no floor" {
				if err != nil || live != "v1" || u.exe != v1 {
					t.Fatalf("control: %v, live %q, exe %s", err, live, u.exe)
				}
				return
			}
			if !errors.Is(err, release.ErrConsoleFloor) || live != "v2" || u.exe == v1 || len(u.effects) != before {
				t.Fatalf("resume below the floor: err %v, live %q, exe %s, effects %v", err, live, u.exe, u.effects[before:])
			}
		})
	}
}

// Root's history rollback (resumeHistoryRestart), reached from active
// recovery: v1, a console from before writers, runs; recovery moves it to
// the signed head v2, a writer-aware console, whose restart fails. The
// rollback onto v1 meets the floor: the link stays on v2 and v1 is not
// started.
func TestRootHistoryRollbackMeetsTheConsoleFloor(t *testing.T) {
	// Not parallel: signedRecoveryFixture sets the release key with t.Setenv.
	old, aware := floorConsoles(t)
	for _, mode := range floorModes {
		t.Run(mode, func(t *testing.T) {
			e, u, c, source, pub := signedRecoveryFixtureWith(t, old, aware)
			u.crashNew = true
			if mode == "floor" {
				putConsoleFloor(t, e.store)
			}
			c.floor = func(context.Context) (release.Store, error) {
				if mode == "floor read fails" {
					return consoleFloorUnreadable{e.store}, nil
				}
				return e.store, nil
			}
			n := namedUnitRecovery{source: source, pub: pub, readLive: os.Readlink}
			handled, err := n.recover(t.Context(), observedHost, c, func(string) string { return "5s" }, e.root.reg)
			live, _ := release.LiveVersion(u.opt, observedHost)
			v1 := release.VersionPath(u.opt, "bab", "v1", "console")
			if mode == "no floor" {
				if !handled || err == nil || live != "v1" || u.exe != v1 {
					t.Fatalf("control: %v %v, live %q, exe %s", handled, err, live, u.exe)
				}
				return
			}
			if !handled || !errors.Is(err, release.ErrConsoleFloor) || live != "v2" || u.exe == v1 || len(u.effects) != 1 {
				t.Fatalf("history rollback below the floor: handled %v, err %v, live %q, exe %s, effects %v", handled, err, live, u.exe, u.effects)
			}
		})
	}
}

// deploymentOutage is the deployment store going down at the floor's
// downAt-th listing (1-based) and staying down, every call failing, until
// up() is called: an outage that lasts through the swap and anything after
// it, the cleanup included.
type deploymentOutage struct {
	release.Store
	downAt, floorReads int
	down               bool
}

func (o *deploymentOutage) up() { o.down, o.downAt = false, 0 }

func (o *deploymentOutage) check(key string) error {
	if key == release.ConsoleStoreWritersFloorKey {
		o.floorReads++
		if o.downAt > 0 && o.floorReads == o.downAt {
			o.down = true
		}
	}
	if o.down {
		return os.ErrDeadlineExceeded
	}
	return nil
}

func (o *deploymentOutage) Get(ctx context.Context, key string) ([]byte, string, error) {
	if err := o.check(key); err != nil {
		return nil, "", err
	}
	return o.Store.Get(ctx, key)
}

func (o *deploymentOutage) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if err := o.check(key); err != nil {
		return "", err
	}
	return o.Store.Put(ctx, key, body, ifMatch)
}

func (o *deploymentOutage) List(ctx context.Context, prefix string) ([]string, error) {
	if err := o.check(prefix); err != nil {
		return nil, err
	}
	return o.Store.List(ctx, prefix)
}

func (o *deploymentOutage) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	if err := o.check(prefix); err != nil {
		return nil, err
	}
	return o.Store.ListDirs(ctx, prefix)
}

func (o *deploymentOutage) Delete(ctx context.Context, key string) error {
	if err := o.check(key); err != nil {
		return err
	}
	return o.Store.Delete(ctx, key)
}

func (o *deploymentOutage) ListPage(ctx context.Context, prefix, after string, limit int) ([]string, error) {
	if err := o.check(prefix); err != nil {
		return nil, err
	}
	if pl, ok := o.Store.(release.PageLister); ok {
		return pl.ListPage(ctx, prefix, after, limit)
	}
	return o.Store.List(ctx, prefix)
}

// noPoison is the abort rule's promise after a refused attempt, once root's
// resume has run: no rollback state left, no history attempt pending, no
// refusal recorded.
func noPoison(t *testing.T, c rootRestartChecks, h *release.RootHistory, b release.HistoryBinding) {
	t.Helper()
	disk, err := c.attempts()
	if err != nil {
		t.Fatal(err)
	}
	if names, _ := disk.Names(); len(names) != 0 {
		t.Fatalf("rollback state left behind: %v", names)
	}
	if p, err := h.Pending(b); err != nil || p != nil {
		t.Fatalf("a history attempt left pending: %+v, %v", p, err)
	}
	if refs, err := h.Refusals(b); err != nil || len(refs) != 0 {
		t.Fatalf("the untried build was refused: %+v, %v", refs, err)
	}
}

// Paul's choice A (2026-11-25), adoption under root history with
// production's callbacks (linkRootHistory's Prepare and Abort, c.history):
// the deployment store goes down at the swap's floor read and stays down
// through the cleanup. The attempt is cancelled from local state alone and
// nothing poisons the build; root's resume finds nothing to settle; once
// the store answers, the next pass adopts the same build.
func TestAdoptionOutageThroughTheSwapLeavesNoPoison(t *testing.T) {
	t.Parallel()
	old, aware := floorConsoles(t)
	e, rt, u, c, pub, source := plan14AdoptionFixtureSource(t, old, aware)
	outage := &deploymentOutage{Store: e.store, downAt: 2}
	source.store = outage
	h := seedHostRootHistory(t, rt)
	b := release.HistoryBinding{Host: rt.Host, Account: rt.Account, App: rt.App}
	// This route has run the console (D2's program history).
	if err := h.RecordInstalledProgram(b, release.ConsoleProgram); err != nil {
		t.Fatal(err)
	}
	deps := boundRootHistory(h, c.resolve, e.root.obs)
	getenv := func(string) string { return "5s" }
	linkRootHistory(deps, c, u.opt, getenv)
	c.history = func() (*release.RootHistoryPass, error) { return deps, nil }
	pass := func() error {
		forward := rootRestartRouteWith(e.root.reg, u, u.opt, getenv, e.root.obs.recordSettled(e.bake), c)
		return release.Pass(context.Background(), e.root.reg, outage, pub, u.opt, forward,
			release.BakeDir(e.bake), release.WithRootHistory(deps), release.WithRestartFailurePropagation(),
			release.WithRollbackRestart(rollbackUnitRestart(e.root.reg, u, u.opt, getenv, c)))
	}
	_ = pass()
	if !outage.down {
		t.Fatal("the outage never began: the swap's floor read was not reached")
	}
	if live, _ := release.LiveVersion(u.opt, rt.Host); live != "v1" || len(u.effects) != 0 {
		t.Fatalf("refusal at the swap: live %q, effects %v", live, u.effects)
	}
	noPoison(t, c, h, b)
	outage.up()
	c.started = &sync.Map{}
	if err := recoverRootRestarts(context.Background(), u, u.opt, getenv, c, hostwrite.Config{}); err != nil || len(u.effects) != 0 {
		t.Fatalf("root's resume after the refusal: %v, effects %v", err, u.effects)
	}
	noPoison(t, c, h, b)
	if err := pass(); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if live, _ := release.LiveVersion(u.opt, rt.Host); live != "v2" || len(u.effects) != 1 {
		t.Fatalf("retry: live %q, effects %v", live, u.effects)
	}
}

// The same for active named-unit recovery: its floor check passes, the
// rollback attempt is captured, and the store goes down at the swap's
// floor read and stays down. The capture is undone from local state; once
// the store answers, the same signed head recovers.
func TestNamedActiveRecoveryOutageThroughTheSwapLeavesNoPoison(t *testing.T) {
	// Not parallel: signedRecoveryFixture sets the release key with t.Setenv.
	old, aware := floorConsoles(t)
	e, u, c, source, pub := signedRecoveryFixtureWith(t, old, aware)
	rt, err := e.root.reg.Get(observedHost)
	if err != nil {
		t.Fatal(err)
	}
	h := seedHostRootHistory(t, *rt)
	b := release.HistoryBinding{Host: rt.Host, Account: rt.Account, App: rt.App}
	c.history = func() (*release.RootHistoryPass, error) { return &release.RootHistoryPass{History: h}, nil }
	outage := &deploymentOutage{Store: e.store, downAt: 2}
	source.store = outage
	n := namedUnitRecovery{source: source, pub: pub, readLive: os.Readlink}
	getenv := func(string) string { return "5s" }
	handled, err := n.recover(t.Context(), observedHost, c, getenv, e.root.reg)
	if live, _ := release.LiveVersion(u.opt, observedHost); !handled || !errors.Is(err, release.ErrConsoleFloor) || !outage.down || live != "v1" || len(u.effects) != 0 {
		t.Fatalf("refusal at the swap: handled %v, err %v, down %v, live %q, effects %v", handled, err, outage.down, live, u.effects)
	}
	noPoison(t, c, h, b)
	outage.up()
	c.started = &sync.Map{}
	if err := recoverRootRestarts(t.Context(), u, u.opt, getenv, c, hostwrite.Config{}); err != nil || len(u.effects) != 0 {
		t.Fatalf("root's resume after the refusal: %v, effects %v", err, u.effects)
	}
	noPoison(t, c, h, b)
	handled, err = n.recover(t.Context(), observedHost, c, getenv, e.root.reg)
	if live, _ := release.LiveVersion(u.opt, observedHost); !handled || err != nil || live != "v2" || len(u.effects) != 1 {
		t.Fatalf("retry: handled %v, err %v, live %q, effects %v", handled, err, live, u.effects)
	}
}

// Root's rollback resume (resumeRootRestart): adoption moved v1 to v2, both
// writer-aware, and the root pass died during the restart. The resume's
// rollback onto v1 meets a deployment outage at the floor read: the journal
// is left exactly as it was (no Recovering mark for a rollback that never
// ran), and once the store answers the next resume rolls back.
func TestRootRollbackResumeOutageLeavesTheJournal(t *testing.T) {
	t.Parallel()
	_, aware := floorConsoles(t)
	e, rt, u, c, pub := plan14AdoptionFixtureWith(t, aware, append(aware[:len(aware):len(aware)], 0))
	u.crashNew = true
	getenv := func(string) string { return "5s" }
	forward := rootRestartRouteWith(e.root.reg, u, u.opt, getenv, nil, c)
	crashed := errors.New("root process exited")
	func() {
		defer func() {
			if got := recover(); got != crashed {
				t.Fatalf("crash boundary: %v", got)
			}
		}()
		_ = release.Pass(t.Context(), e.root.reg, e.store, pub, u.opt, func(host string) error {
			_ = forward(host)
			panic(crashed)
		}, release.BakeDir(e.bake), release.WithRestartFailurePropagation())
	}()
	outage := &deploymentOutage{Store: e.store, downAt: 1}
	c.floor = func(context.Context) (release.Store, error) { return outage, nil }
	disk, err := c.attempts()
	if err != nil {
		t.Fatal(err)
	}
	before, err := disk.Read(rollbackJournalKey(rt.Host))
	if err != nil {
		t.Fatal(err)
	}
	c.started = &sync.Map{}
	err = recoverRootRestarts(context.Background(), u, u.opt, getenv, c, hostwrite.Config{})
	if live, _ := release.LiveVersion(u.opt, rt.Host); !errors.Is(err, release.ErrConsoleFloor) || live != "v2" {
		t.Fatalf("rollback at the outage: %v, live %q", err, live)
	}
	if after, _ := disk.Read(rollbackJournalKey(rt.Host)); string(after) != string(before) {
		t.Fatalf("the refused rollback changed the journal:\n before %s\n after  %s", before, after)
	}
	outage.up()
	c.started = &sync.Map{}
	if err := recoverRootRestarts(context.Background(), u, u.opt, getenv, c, hostwrite.Config{}); err != nil {
		t.Fatalf("resume once the store answers: %v", err)
	}
	if live, _ := release.LiveVersion(u.opt, rt.Host); live != "v1" || u.exe != release.VersionPath(u.opt, rt.Account, "v1", rt.App) {
		t.Fatalf("resume once the store answers: live %q, exe %s", live, u.exe)
	}
}

// Root's history rollback (resumeHistoryRestart), from active recovery: v1
// runs, recovery moves it to the signed head v2 (both writer-aware), v2's
// restart fails, and the rollback onto v1 meets a deployment outage at the
// floor read. The attempt is left as it stood before the rollback began
// (failed, not recovering); once the store answers, root's resume rolls
// back.
func TestRootHistoryRollbackOutageLeavesTheJournal(t *testing.T) {
	// Not parallel: signedRecoveryFixture sets the release key with t.Setenv.
	_, aware := floorConsoles(t)
	e, u, c, source, pub := signedRecoveryFixtureWith(t, aware, append(aware[:len(aware):len(aware)], 0))
	u.crashNew = true
	outage := &deploymentOutage{Store: e.store, downAt: 1}
	c.floor = func(context.Context) (release.Store, error) { return outage, nil }
	n := namedUnitRecovery{source: source, pub: pub, readLive: os.Readlink}
	getenv := func(string) string { return "5s" }
	handled, err := n.recover(t.Context(), observedHost, c, getenv, e.root.reg)
	if live, _ := release.LiveVersion(u.opt, observedHost); !handled || !errors.Is(err, release.ErrConsoleFloor) || live != "v2" {
		t.Fatalf("history rollback at the outage: handled %v, err %v, live %q", handled, err, live)
	}
	disk, err := c.attempts()
	if err != nil {
		t.Fatal(err)
	}
	a, err := readRollbackAttempt(disk, observedHost)
	if err != nil || !a.Failed || a.Recovering || a.Settled {
		t.Fatalf("the refused rollback changed the attempt: %+v, %v", a, err)
	}
	outage.up()
	c.started = &sync.Map{}
	if err := recoverRootRestarts(t.Context(), u, u.opt, getenv, c, hostwrite.Config{}); err != nil {
		t.Fatalf("resume once the store answers: %v", err)
	}
	if live, _ := release.LiveVersion(u.opt, observedHost); live != "v1" || u.exe != release.VersionPath(u.opt, "bab", "v1", "console") {
		t.Fatalf("resume once the store answers: live %q, exe %s", live, u.exe)
	}
}
