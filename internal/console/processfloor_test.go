package console

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// #1743 Task 12: release.ProcessSizesFloor on boxes and publications, and
// the permanent first-use console floor (spec §6.8, Paul's ruling 7). App
// shop, worker sidekiq, fleet pi, console host console.example.com.

const (
	// psfBelow is the newest release from before process sizes: above
	// every other floor, below release.ProcessSizesFloor.
	psfBelow = "v0.55.0"
	// psfC12 is PZ-12 at the floor.
	psfC12 = "process sizes need v0.56.0 or later in the console, on every box the app can run on, and on the channels those boxes follow. update them and try again"
	// psfC18 is PZ-18 at the floor: sizes in a table with no first-use
	// obligation.
	psfC18 = "process sizes are in use, so the platform cannot move below v0.56.0. clear every process size first. making apps smaller does not help"
	// psfC49 is PZ-49 at the floor: the permanent refusal once the
	// first-use obligation exists, with or without sizes.
	psfC49 = "this console refuses to publish a platform release older than v0.56.0: the deployment once set a process size, and clearing every process size does not lift this permanent floor"
	// psfFloors is the prefix the bucket policy denies deletes under
	// (infra/modules/deployment-buckets/main.tf).
	psfFloors = "control/console-floors/"
)

// psfStore is the deployment bucket as the floor's tests see it: it counts
// every call, can fail the put of the floor key, and refuses any delete
// under control/console-floors/ as the bucket policy does, recording that
// one was tried.
type psfStore struct {
	release.Store
	mu          sync.Mutex
	calls, puts int
	failPut     bool
	// putGate, when set, runs in every put of the floor key before it
	// reaches the bucket.
	putGate       func()
	deletes       int
	floorDeletes  []string
	floorKeyReads int
}

func (f *psfStore) note() {
	f.mu.Lock()
	f.calls++
	f.mu.Unlock()
}

func (f *psfStore) count() (calls, puts int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls, f.puts
}

func (f *psfStore) reset() {
	f.mu.Lock()
	f.calls, f.puts = 0, 0
	f.mu.Unlock()
}

func (f *psfStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	f.note()
	if key == release.ConsoleProcessSizesFloorKey {
		f.mu.Lock()
		f.floorKeyReads++
		f.mu.Unlock()
	}
	return f.Store.Get(ctx, key)
}

func (f *psfStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	f.note()
	if key == release.ConsoleProcessSizesFloorKey {
		f.mu.Lock()
		f.puts++
		fail, gate := f.failPut, f.putGate
		f.mu.Unlock()
		if gate != nil {
			gate()
		}
		if fail {
			return "", os.ErrDeadlineExceeded
		}
	}
	return f.Store.Put(ctx, key, body, ifMatch)
}

func (f *psfStore) List(ctx context.Context, prefix string) ([]string, error) {
	f.note()
	return f.Store.List(ctx, prefix)
}

func (f *psfStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	f.note()
	return f.Store.ListDirs(ctx, prefix)
}

func (f *psfStore) Delete(ctx context.Context, key string) error {
	f.note()
	f.mu.Lock()
	f.deletes++
	if strings.HasPrefix(key, psfFloors) {
		f.floorDeletes = append(f.floorDeletes, key)
		f.mu.Unlock()
		return fmt.Errorf("AccessDenied: delete %s", key)
	}
	f.mu.Unlock()
	return f.Store.Delete(ctx, key)
}

// psfWorld is a console with a store, a bucket behind psfStore and an app
// shop in a test account; nothing else.
type psfWorld struct {
	srv    *Server
	st     *Store
	bucket *psfStore
	dir    *release.DirStore
	acct   int64
}

func newPsfWorld(t *testing.T) *psfWorld {
	t.Helper()
	st := openTestStore(t)
	dir := release.NewDirStore(t.TempDir())
	bucket := &psfStore{Store: dir}
	w := &psfWorld{srv: &Server{store: st, cfg: Config{Releases: bucket}}, st: st, bucket: bucket, dir: dir, acct: tempStoreAccount(t, st)}
	if _, err := st.CreateAppIn(w.acct, "shop", "owner@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	return w
}

// set is the setting's transaction as Task 14's door will run it: the
// size (or its clearing, size "") and the first-use obligation together.
func (w *psfWorld) set(t *testing.T, size string) {
	t.Helper()
	life := mustLife(t, w.st, w.acct, "shop").Lifetime
	ctx := context.Background()
	if err := psInTx(t, w.st, func(tx *sql.Tx) error {
		if err := setAppProcessSizeTx(ctx, tx, life, "sidekiq", size, "owner@example.com", psStoreNow); err != nil {
			return err
		}
		if size == "" {
			return nil
		}
		return ensureFloorObligationTx(ctx, tx, psStoreNow)
	}); err != nil {
		t.Fatal(err)
	}
}

func (w *psfWorld) obligation(t *testing.T, wantExists, wantConfirmed bool, when string) {
	t.Helper()
	exists, confirmed, err := w.st.FloorObligation(context.Background())
	if err != nil || exists != wantExists || confirmed != wantConfirmed {
		t.Fatalf("%s: obligation = %v, %v, %v; want %v, %v", when, exists, confirmed, err, wantExists, wantConfirmed)
	}
}

func (w *psfWorld) keyExists(t *testing.T) bool {
	t.Helper()
	_, _, err := w.dir.Get(context.Background(), release.ConsoleProcessSizesFloorKey)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

// ensure runs ensureProcessSizesConsoleFloor and returns its answer with
// the bucket calls and floor puts it made.
func (w *psfWorld) ensure(t *testing.T) (confirmedNow bool, err error, calls, puts int) {
	t.Helper()
	w.bucket.reset()
	confirmedNow, err = w.srv.ensureProcessSizesConsoleFloor(context.Background())
	calls, puts = w.bucket.count()
	return confirmedNow, err, calls, puts
}

// TestEnsureFloorFollowsTheObligation: the key is put because the
// obligation says so, and for no other reason. No obligation: no store
// call. A failed put leaves it unconfirmed. A successful one confirms it
// and reports true, once. After that there is no store call at all, so no
// repeated PUT. The current sizes are never read: the put is made with the
// table empty.
func TestEnsureFloorFollowsTheObligation(t *testing.T) {
	t.Run("the whole life", func(t *testing.T) {
		w := newPsfWorld(t)
		if now, err, calls, _ := w.ensure(t); now || err != nil || calls != 0 {
			t.Fatalf("no obligation: %v, %v with %d store calls; want false, nil, 0", now, err, calls)
		}
		w.obligation(t, false, false, "before any set")

		w.set(t, "12g")
		w.obligation(t, true, false, "after the first set")
		w.bucket.failPut = true
		now, err, calls, puts := w.ensure(t)
		if now || err == nil || !errors.Is(err, os.ErrDeadlineExceeded) || calls != 1 || puts != 1 {
			t.Fatalf("put fails: %v, %v with %d calls and %d puts; want false, the put's error, 1, 1", now, err, calls, puts)
		}
		w.obligation(t, true, false, "after a failed put")
		if w.keyExists(t) {
			t.Fatal("a failed put left a key")
		}

		// Every size is cleared and the table is empty: the obligation is
		// still owed, and the put is still made.
		w.set(t, "")
		if apps, err := w.st.ProcessSizeApps(context.Background()); err != nil || len(apps) != 0 {
			t.Fatalf("after the clear: %v, %v", apps, err)
		}
		w.bucket.failPut = false
		now, err, calls, puts = w.ensure(t)
		if !now || err != nil || calls != 1 || puts != 1 {
			t.Fatalf("put succeeds: %v, %v with %d calls and %d puts; want true, nil, 1, 1", now, err, calls, puts)
		}
		w.obligation(t, true, true, "after the put")
		if !w.keyExists(t) {
			t.Fatal("the floor key is not in the bucket")
		}

		for i := range 3 {
			if now, err, calls, _ := w.ensure(t); now || err != nil || calls != 0 {
				t.Fatalf("call %d after confirmation: %v, %v with %d store calls; want false, nil, 0", i, now, err, calls)
			}
		}
		// A later set does not reopen it either.
		w.set(t, "8g")
		if now, err, calls, _ := w.ensure(t); now || err != nil || calls != 0 {
			t.Fatalf("after a later set: %v, %v with %d store calls", now, err, calls)
		}
		if w.bucket.floorKeyReads != 0 {
			t.Fatalf("the floor key's body was read %d times", w.bucket.floorKeyReads)
		}
	})
	t.Run("another console put the key", func(t *testing.T) {
		w := newPsfWorld(t)
		theirs := []byte(`{"schema":1,"capability":"carlos-console-capability:process-sizes.v1","at":"2026-12-01T00:00:00Z"}` + "\n")
		if _, err := w.dir.Put(context.Background(), release.ConsoleProcessSizesFloorKey, theirs, ""); err != nil {
			t.Fatal(err)
		}
		w.set(t, "12g")
		now, err, _, puts := w.ensure(t)
		if !now || err != nil || puts != 1 {
			t.Fatalf("existing key: %v, %v with %d puts; want true, nil, 1", now, err, puts)
		}
		w.obligation(t, true, true, "after finding the key")
		if body, _, _ := w.dir.Get(context.Background(), release.ConsoleProcessSizesFloorKey); !bytes.Equal(body, theirs) {
			t.Fatalf("the existing key was replaced: %s", body)
		}
	})
	t.Run("no bucket", func(t *testing.T) {
		w := newPsfWorld(t)
		w.srv.cfg.Releases = nil
		if now, err := w.srv.ensureProcessSizesConsoleFloor(context.Background()); now || err != nil {
			t.Fatalf("no obligation, no bucket: %v, %v", now, err)
		}
		w.set(t, "12g")
		if now, err := w.srv.ensureProcessSizesConsoleFloor(context.Background()); now || !errors.Is(err, errProcessSizesFloorNoStore) {
			t.Fatalf("obligation, no bucket: %v, %v", now, err)
		}
		w.obligation(t, true, false, "with no bucket")
	})
}

// TestConcurrentEnsuresConfirmOnce: two ensures that both find the
// obligation unconfirmed both put the key (create-only, so both succeed),
// and exactly one is told it confirmed it: the first-use notice (PZ-37)
// shows once. Both are parked in their put, so both have read the
// obligation before either confirms.
func TestConcurrentEnsuresConfirmOnce(t *testing.T) {
	w := newPsfWorld(t)
	w.set(t, "12g")
	arrived, proceed := make(chan struct{}, 2), make(chan struct{})
	w.bucket.putGate = func() {
		arrived <- struct{}{}
		<-proceed
	}
	type answer struct {
		now bool
		err error
	}
	answers := make(chan answer, 2)
	for range 2 {
		go func() {
			now, err := w.srv.ensureProcessSizesConsoleFloor(context.Background())
			answers <- answer{now, err}
		}()
	}
	<-arrived
	<-arrived
	close(proceed)
	first := 0
	for range 2 {
		a := <-answers
		if a.err != nil {
			t.Fatalf("a concurrent ensure failed: %v", a.err)
		}
		if a.now {
			first++
		}
	}
	if first != 1 {
		t.Fatalf("%d of two concurrent ensures reported confirmedNow, want exactly 1", first)
	}
	if _, puts := w.bucket.count(); puts != 2 {
		t.Fatalf("%d puts, want both callers' (2)", puts)
	}
	w.obligation(t, true, true, "after both")
	w.bucket.putGate = nil
	if now, err, calls, _ := w.ensure(t); now || err != nil || calls != 0 {
		t.Fatalf("a later ensure: %v, %v with %d store calls", now, err, calls)
	}
}

// psfStageConsoles stages two console builds for console.example.com in a
// box's opt directory: "older", from before process sizes, and "newer",
// which carries the capability.
func psfStageConsoles(t *testing.T) (opt string) {
	t.Helper()
	older := tinyProgramForConsole(t, release.ConsoleProgram)
	newer := append(older[:len(older):len(older)], release.ConsoleProcessSizesCapability...)
	opt = t.TempDir()
	for ver, body := range map[string][]byte{"older": older, "newer": newer} {
		if err := release.StageArtifact(opt, "bab", ver, "console", body); err != nil {
			t.Fatal(err)
		}
	}
	return opt
}

// TestDowngradeBeforeAndAfterConfirmation: the bucket key is the only thing
// a box can see. While the obligation is unconfirmed (the put failed) a box
// still admits an older console build. Once the floor is confirmed the
// same build is refused, and stays refused after every size is cleared and
// the app purged.
func TestDowngradeBeforeAndAfterConfirmation(t *testing.T) {
	ctx := context.Background()
	w := newPsfWorld(t)
	opt := psfStageConsoles(t)
	// box is a box's admission of ver, reading the bucket itself.
	box := func(ver string) error {
		return release.CheckConsoleFloor(ctx, w.dir, opt, "console.example.com", "bab", ver, "console")
	}

	w.set(t, "12g")
	w.bucket.failPut = true
	if now, err, _, _ := w.ensure(t); now || err == nil {
		t.Fatalf("ensure with a failing put = %v, %v", now, err)
	}
	w.obligation(t, true, false, "after the failed put")
	if err := box("older"); err != nil {
		t.Fatalf("unconfirmed: the older console was refused: %v", err)
	}

	w.bucket.failPut = false
	if now, err, _, _ := w.ensure(t); !now || err != nil {
		t.Fatalf("ensure = %v, %v; want true, nil", now, err)
	}
	refused := func(when string) {
		t.Helper()
		err := box("older")
		if !errors.Is(err, release.ErrConsoleFloor) || !strings.Contains(err.Error(), "this console build predates process sizes") {
			t.Fatalf("%s: older console = %v, want ErrConsoleFloor (PZ-33)", when, err)
		}
		if err := box("newer"); err != nil {
			t.Fatalf("%s: the newer console was refused: %v", when, err)
		}
	}
	refused("confirmed")

	w.set(t, "")
	refused("every size cleared")
	if err := w.st.TrashAppRow(w.acct, "shop", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := w.st.PurgeAppRow(w.acct, "shop"); err != nil {
		t.Fatal(err)
	}
	if err := w.st.SweepInteractive(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	refused("the app purged")
	if now, err, calls, _ := w.ensure(t); now || err != nil || calls != 0 {
		t.Fatalf("ensure after the purge: %v, %v with %d store calls", now, err, calls)
	}
	w.obligation(t, true, true, "after the purge")
	refused("after a later ensure")
}

// TestConsoleFloorIsNeverDeleted: the bucket refuses any delete under
// control/console-floors/ and none is tried. Driven through what exists at
// Task 12 (pre-flight ruling C12): ensureProcessSizesConsoleFloor, a
// store-level clear, and a purge of the app's bucket objects and row. The
// door's leg is Task 14's and the re-sign's is Task 15's.
func TestConsoleFloorIsNeverDeleted(t *testing.T) {
	ctx := context.Background()
	w := newPsfWorld(t)
	w.set(t, "12g")
	w.bucket.failPut = true
	w.ensure(t)
	w.bucket.failPut = false
	if now, err, _, _ := w.ensure(t); !now || err != nil {
		t.Fatalf("ensure = %v, %v", now, err)
	}
	w.ensure(t)

	// Clear, then purge the app: its bucket objects through the guarded
	// store (the purge does delete; the fake must see it), then its row.
	w.set(t, "")
	w.ensure(t)
	if _, err := w.bucket.Put(ctx, release.AppPrefix("tst", "shop")+"notes.json", []byte("{}"), ""); err != nil {
		t.Fatal(err)
	}
	if err := release.TrashApp(ctx, w.bucket, "tst", "shop", "owner@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := release.PurgeApp(ctx, w.bucket, pub, "tst", "shop", time.Now()); err != nil {
		t.Fatalf("purge the app's objects: %v", err)
	}
	if w.bucket.deletes == 0 {
		t.Fatal("the purge deleted nothing, so this test saw no delete path")
	}
	if err := w.st.TrashAppRow(w.acct, "shop", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := w.st.PurgeAppRow(w.acct, "shop"); err != nil {
		t.Fatal(err)
	}
	if err := w.st.SweepInteractive(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	w.ensure(t)

	if len(w.bucket.floorDeletes) != 0 {
		t.Fatalf("deletes under %s were tried: %v", psfFloors, w.bucket.floorDeletes)
	}
	if !w.keyExists(t) {
		t.Fatal("the floor key is gone")
	}
	w.obligation(t, true, true, "at the end")
	// The fake is the bucket policy: a delete of the key is refused.
	if err := w.bucket.Delete(ctx, release.ConsoleProcessSizesFloorKey); err == nil {
		t.Fatal("the fake allowed a delete under control/console-floors/")
	}
}

// psfBeat writes box's heartbeat on fleet: fresh, rootfs-ready, nested,
// 32 GiB, at release rel with its rollback binary at prev, following
// system channel ch ("" is stable); mut, when not nil, edits the metrics.
func psfBeat(t *testing.T, fx *consoleFixture, fleet, box, rel, prev, ch string, mut func(*status.BoxMetrics)) {
	t.Helper()
	total, avail := int64(32768)<<20, int64(16384)<<20
	m := &status.BoxMetrics{Layout: &status.LayoutReport{Mode: "nested"}, RootfsReady: true, Release: rel, PrevRelease: prev,
		SystemChannel: ch, MemTotalBytes: &total, MemAvailBytes: &avail}
	if mut != nil {
		mut(m)
	}
	b := status.Box{Label: box, GeneratedAt: time.Now(), Metrics: m}
	if err := status.WriteBox(context.Background(), release.NewPrefixStore(fx.rel, "fleets/"+fleet+"/"), b); err != nil {
		t.Fatal(err)
	}
}

// psfSize gives shop (the fixture's account) process size sidekiq=size in
// the console's table; "" clears it.
func psfSize(t *testing.T, fx *consoleFixture, size string) {
	t.Helper()
	mustSetProcessSize(t, fx.st, mustLife(t, fx.st, OpsAccountID, "shop").Lifetime, "sidekiq", size)
}

// TestProcessSizesBoxAtFloor: a box is at the floor when its release is and
// no automatic rollback can take it below, judged as the fleet-sizes pair
// is; host claims and gVisor are read from its heartbeat; and every view
// of a box carries the same facts.
func TestProcessSizesBoxAtFloor(t *testing.T) {
	for _, c := range []struct {
		build string
		want  bool
	}{{release.ProcessSizesFloor, true}, {"v0.56.1", true}, {"v1.0.0", true}, {psfBelow, false}, {"v0.52.0", false},
		{release.FleetSizesFloor, false}, {"ac9ee36", false}, {"", false}, {"none", false}} {
		if got := atProcessSizesFloor(c.build); got != c.want {
			t.Errorf("atProcessSizesFloor(%q) = %v, want %v", c.build, got, c.want)
		}
		s := &Server{consoleBuild: c.build}
		if got := s.processSizesConsoleAtFloor(); c.build != "" && got != c.want {
			t.Errorf("a console at %q: processSizesConsoleAtFloor = %v, want %v", c.build, got, c.want)
		}
	}

	floor := release.ProcessSizesFloor
	gvisor := &status.LayoutReport{Mode: "nested", ExecSandbox: &status.ExecSandbox{Configured: "gvisor", Effective: string(execsandbox.EffectiveGVisor), Ready: true}}
	systemd := &status.LayoutReport{Mode: "nested", ExecSandbox: &status.ExecSandbox{Configured: "systemd", Effective: string(execsandbox.EffectiveSystemd), Ready: true}}
	// A box at the floor whose root did not say which sandbox it runs: a
	// transport failure, a stale build or an older root leaves the report
	// out, and that is unknown, never "no gVisor".
	noReport := &status.LayoutReport{Mode: "nested"}
	strange := &status.LayoutReport{Mode: "nested", ExecSandbox: &status.ExecSandbox{Configured: "kata", Effective: "kata", Ready: true}}
	blank := &status.LayoutReport{Mode: "nested", ExecSandbox: &status.ExecSandbox{Configured: "systemd"}}
	cases := []struct {
		name                         string
		m                            *status.BoxMetrics
		at, rollback, claims, gvisor bool
		known, admissible            bool
	}{
		{"at the floor, no rollback binary", &status.BoxMetrics{Release: floor, PrevRelease: "none", Layout: systemd}, true, true, false, false, true, true},
		{"above the floor, prev at the floor", &status.BoxMetrics{Release: "v0.57.0", PrevRelease: floor, Layout: systemd}, true, true, false, false, true, true},
		{"below the floor", &status.BoxMetrics{Release: psfBelow, PrevRelease: "none", Layout: systemd}, false, true, false, false, true, false},
		{"prev below, apply unfinished", &status.BoxMetrics{Release: floor, PrevRelease: psfBelow, Layout: systemd}, true, false, false, false, true, false},
		{"prev below, apply finished", &status.BoxMetrics{Release: floor, PrevRelease: psfBelow, ApplyFinished: true, Layout: systemd}, true, true, false, false, true, true},
		{"prev unknown", &status.BoxMetrics{Release: floor, Layout: systemd}, true, false, false, false, true, false},
		{"not a release", &status.BoxMetrics{Release: "ac9ee36", PrevRelease: "none", Layout: systemd}, false, true, false, false, true, false},
		{"host claims", &status.BoxMetrics{Release: floor, PrevRelease: "none", HostClaimEnabled: true, Layout: systemd}, true, true, true, false, true, false},
		{"gVisor", &status.BoxMetrics{Release: floor, PrevRelease: "none", Layout: gvisor}, true, true, false, true, true, false},
		{"at the floor, no layout", &status.BoxMetrics{Release: floor, PrevRelease: "none"}, true, true, false, false, false, false},
		{"at the floor, no sandbox report", &status.BoxMetrics{Release: floor, PrevRelease: "none", Layout: noReport}, true, true, false, false, false, false},
		{"at the floor, a sandbox this console does not know", &status.BoxMetrics{Release: floor, PrevRelease: "none", Layout: strange}, true, true, false, false, false, false},
		{"at the floor, no effective sandbox", &status.BoxMetrics{Release: floor, PrevRelease: "none", Layout: blank}, true, true, false, false, false, false},
		{"no metrics", nil, false, false, false, false, false, false},
	}
	now := time.Now()
	for i, c := range cases {
		label := fmt.Sprintf("pi-%d", i+1)
		boxes := []fleetBoxView{{Label: label}}
		joinBeats(boxes, []status.Box{{Label: label, GeneratedAt: now, Metrics: c.m}}, now)
		v := boxes[0]
		if v.AtProcessSizesFloor != c.at || v.RollbackAtProcessSizesFloor != c.rollback || v.HostClaims != c.claims || v.GVisor != c.gvisor || v.SandboxKnown != c.known {
			t.Errorf("%s: view at %v rollback %v claims %v gvisor %v known %v; want %v %v %v %v %v", c.name,
				v.AtProcessSizesFloor, v.RollbackAtProcessSizesFloor, v.HostClaims, v.GVisor, v.SandboxKnown, c.at, c.rollback, c.claims, c.gvisor, c.known)
		}
		sb := v.sizeBox("pi")
		if sb.atProcessFloor != (c.at && c.rollback) || sb.hostClaims != c.claims || sb.gvisor != c.gvisor || sb.sandboxKnown != c.known {
			t.Errorf("%s: the view's sizeBox = %+v", c.name, sb)
		}
		var direct sizeBox
		direct.setProcessFacts(c.m)
		if direct.atProcessFloor != sb.atProcessFloor || direct.hostClaims != sb.hostClaims || direct.gvisor != sb.gvisor || direct.sandboxKnown != sb.sandboxKnown {
			t.Errorf("%s: a report's sizeBox %+v differs from the view's %+v", c.name, direct, sb)
		}
		// The one judgment the doors ask, on each view of the box.
		if got := v.processSizeAdmissible(); got != c.admissible {
			t.Errorf("%s: the view is admissible = %v, want %v", c.name, got, c.admissible)
		}
		if got := sb.processSizeAdmissible(); got != c.admissible {
			t.Errorf("%s: the sizeBox is admissible = %v, want %v", c.name, got, c.admissible)
		}
		if got := processSizesBoxAtFloor(c.m); got != (c.at && c.rollback) {
			t.Errorf("%s: processSizesBoxAtFloor = %v", c.name, got)
		}
	}
	// A box with no heartbeat has none of the facts.
	silent := []fleetBoxView{{Label: "pi-9"}}
	if unheard := joinBeats(silent, nil, now); !unheard || silent[0].AtProcessSizesFloor || silent[0].RollbackAtProcessSizesFloor || silent[0].sizeBox("pi").atProcessFloor {
		t.Errorf("a box with no heartbeat: %+v", silent[0])
	}

	// The doors' own read of a fleet's boxes (sizeBoxes) carries them.
	fx, _, _ := fleetBoxWorld(t, "code-psf-boxes", "pi-1", "pi-2", "pi-3", "pi-4")
	psfBeat(t, fx, "pi", "pi-1", floor, "none", "", func(m *status.BoxMetrics) { m.Layout = systemd })
	// pi-4 is at the floor and its root sent no sandbox report.
	psfBeat(t, fx, "pi", "pi-4", floor, "none", "", nil)
	psfBeat(t, fx, "pi", "pi-2", psfBelow, "none", "", func(m *status.BoxMetrics) { m.HostClaimEnabled = true })
	psfBeat(t, fx, "pi", "pi-3", floor, "none", "", func(m *status.BoxMetrics) { m.Layout = gvisor })
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil || acct == nil {
		t.Fatalf("account: %v, %v", acct, err)
	}
	boxes, complete, _, err := fx.srv.sizeBoxes(context.Background(), acct, nil, nil, "pi")
	if err != nil || !complete || len(boxes) != 4 {
		t.Fatalf("sizeBoxes = %+v, %v, %v", boxes, complete, err)
	}
	for i, want := range []sizeBox{{atProcessFloor: true, sandboxKnown: true}, {hostClaims: true}, {atProcessFloor: true, gvisor: true, sandboxKnown: true}, {atProcessFloor: true}} {
		got := boxes[i]
		if got.atProcessFloor != want.atProcessFloor || got.hostClaims != want.hostClaims || got.gvisor != want.gvisor || got.sandboxKnown != want.sandboxKnown {
			t.Errorf("%s: at %v claims %v gvisor %v known %v; want %v %v %v %v", got.Box, got.atProcessFloor, got.hostClaims, got.gvisor, got.sandboxKnown,
				want.atProcessFloor, want.hostClaims, want.gvisor, want.sandboxKnown)
		}
		if admissible := got.processSizeAdmissible(); admissible != (i == 0) {
			t.Errorf("%s: admissible = %v, want %v", got.Box, admissible, i == 0)
		}
	}
}

// psfFirstSet is the door's first set as the store sees it: shop's
// sidekiq=size and the deployment's first-use obligation, in one
// transaction.
func psfFirstSet(t *testing.T, fx *consoleFixture, size string) {
	t.Helper()
	life := mustLife(t, fx.st, OpsAccountID, "shop").Lifetime
	ctx := context.Background()
	if err := psInTx(t, fx.st, func(tx *sql.Tx) error {
		if err := setAppProcessSizeTx(ctx, tx, life, "sidekiq", size, "owner@example.com", psStoreNow); err != nil {
			return err
		}
		return ensureFloorObligationTx(ctx, tx, psStoreNow)
	}); err != nil {
		t.Fatal(err)
	}
}

// TestPromotionBelowProcessFloorRefusedWhileInUse: once the deployment has
// set a process size, every system publication below
// release.ProcessSizesFloor is refused with PZ-49, on every channel, and
// clearing every size does not lift it (Paul's ruling 7): the first-use
// obligation decides, confirmed or not. A size in a table with no
// obligation row is refused with PZ-18. A deployment that never set one is
// not touched.
func TestPromotionBelowProcessFloorRefusedWhileInUse(t *testing.T) {
	world := func(t *testing.T, code string) *consoleFixture {
		fx, _, _ := fleetBoxWorld(t, code, "pi-1")
		fx.srv.consoleBuild = release.ProcessSizesFloor
		fx.srv.cfg.Key = fx.priv
		psfBeat(t, fx, "pi", "pi-1", release.ProcessSizesFloor, "none", "", nil)
		putFleetRecord(t, fx, "shop", "shop-a.example.com", nil)
		return fx
	}
	publish := func(fx *consoleFixture, channel, v string) error {
		_, err := fx.srv.promoteHostUpdate(context.Background(), fcRelease(v), "router", channel, release.SystemPromoteOptions{})
		return err
	}
	refusedWith := func(t *testing.T, fx *consoleFixture, want, when, channel, v string) {
		t.Helper()
		if err := publish(fx, channel, v); !errors.Is(err, errReplicaFloorPromotion) || err.Error() != want {
			t.Fatalf("%s: publish %s to %s = %v; want %q", when, v, channel, err, want)
		}
	}
	// refused is the permanent floor (PZ-49); inUse the table's backstop
	// (PZ-18).
	refused := func(t *testing.T, fx *consoleFixture, when, channel, v string) {
		t.Helper()
		refusedWith(t, fx, psfC49, when, channel, v)
	}
	inUse := func(t *testing.T, fx *consoleFixture, when, channel, v string) {
		t.Helper()
		refusedWith(t, fx, psfC18, when, channel, v)
	}
	t.Run("the first set holds every channel for good", func(t *testing.T) {
		fx := world(t, "code-psf-judge")
		psfFirstSet(t, fx, "12g")
		// The obligation is unconfirmed here: the publication floor does
		// not wait for the bucket key.
		for _, v := range []string{psfBelow, "v0.51.0"} {
			refused(t, fx, "in use", "stable", v)
			// canary is followed by no box of the app's fleet. It may be the
			// console host's channel: refused all the same.
			refused(t, fx, "in use", "canary", v)
		}
		for _, ch := range []string{"stable", "canary"} {
			if v := rfPointer(t, fx, ch); v != "" {
				t.Fatalf("%s = %q after a refused publication", ch, v)
			}
			if err := publish(fx, ch, release.ProcessSizesFloor); err != nil {
				t.Fatalf("publish the floor to %s = %v", ch, err)
			}
			if err := publish(fx, ch, "v0.56.1"); err != nil {
				t.Fatalf("publish above the floor to %s = %v", ch, err)
			}
			// A rollback of the channel below the floor is the same judgment.
			refused(t, fx, "a move back", ch, psfBelow)
			if v := rfPointer(t, fx, ch); v != "v0.56.1" {
				t.Fatalf("%s = %q", ch, v)
			}
		}

		// Every size cleared: the floor does NOT lift.
		psfSize(t, fx, "")
		if apps, err := fx.st.ProcessSizeApps(context.Background()); err != nil || len(apps) != 0 {
			t.Fatalf("after the clear: %v, %v", apps, err)
		}
		refused(t, fx, "every size cleared", "stable", psfBelow)
		refused(t, fx, "every size cleared", "canary", psfBelow)
		refused(t, fx, "every size cleared", "beta", "v0.51.0")

		// Confirmed, and the app purged: still held.
		if _, err := fx.st.ConfirmFloorObligation(context.Background(), psStoreNow); err != nil {
			t.Fatal(err)
		}
		if err := fx.st.TrashAppRow(OpsAccountID, "shop", time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := fx.st.PurgeAppRow(OpsAccountID, "shop"); err != nil {
			t.Fatal(err)
		}
		refused(t, fx, "confirmed and purged", "stable", psfBelow)
		refused(t, fx, "confirmed and purged", "canary", psfBelow)
		// The refusal needs no fleet or bucket listing.
		fx.srv.cfg.Releases = &psfNoList{Store: fx.rel}
		if err := fx.srv.replicaFloorJudge(context.Background(), "stable", nil, psfBelow); !errors.Is(err, errReplicaFloorPromotion) || err.Error() != psfC49 {
			t.Fatalf("judge over a bucket that cannot be listed = %v; want PZ-49", err)
		}
		// A pointer that already names the target is no way round the
		// permanent floor (Review D P1-1): a channel left below it when the
		// first size was set is not republished there.
		cur := &release.SystemPointer{}
		cur.Current.Version = psfBelow
		if err := fx.srv.replicaFloorJudge(context.Background(), "stable", cur, psfBelow); !errors.Is(err, errReplicaFloorPromotion) || err.Error() != psfC49 {
			t.Fatalf("judge a pointer that already names the target = %v; want PZ-49", err)
		}
		// At or above the floor, a pointer that names the target still passes.
		cur.Current.Version = release.ProcessSizesFloor
		if err := fx.srv.replicaFloorJudge(context.Background(), "stable", cur, release.ProcessSizesFloor); err != nil {
			t.Fatalf("judge a pointer that already names the floor = %v", err)
		}
	})
	// A channel that sat below the floor before the first size: publishing
	// the same release there again is refused once the obligation exists.
	t.Run("a channel already below the floor is not republished", func(t *testing.T) {
		fx := world(t, "code-psf-judge-republish")
		if err := publish(fx, "canary", psfBelow); err != nil {
			t.Fatalf("publish below the floor before any size = %v", err)
		}
		// No obligation yet: the same release goes out again as it always did.
		if err := publish(fx, "canary", psfBelow); err != nil {
			t.Fatalf("republish before any size = %v", err)
		}
		psfFirstSet(t, fx, "12g")
		refused(t, fx, "a republication", "canary", psfBelow)
		if v := rfPointer(t, fx, "canary"); v != psfBelow {
			t.Fatalf("canary = %q after a refused republication", v)
		}
	})
	// The backstop for a table that holds a size with no obligation row (a
	// writer that skipped it): judged by use, as fleet sizes are.
	t.Run("a size with no obligation row", func(t *testing.T) {
		fx := world(t, "code-psf-judge-norow")
		psfSize(t, fx, "12g")
		inUse(t, fx, "in use", "stable", psfBelow)
		if err := publish(fx, "canary", psfBelow); err != nil {
			t.Fatalf("publish to canary, which no box follows = %v", err)
		}
		if err := fx.st.TrashAppRow(OpsAccountID, "shop", time.Now()); err != nil {
			t.Fatal(err)
		}
		inUse(t, fx, "a trashed sized app", "stable", psfBelow)
	})
	t.Run("a size with no obligation row, unknown channel", func(t *testing.T) {
		fx := world(t, "code-psf-judge-unknown")
		psfSize(t, fx, "12g")
		if err := status.WriteBox(context.Background(), release.NewPrefixStore(fx.rel, "fleets/pi/"), status.Box{Label: "pi-1", GeneratedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		err := publish(fx, "stable", psfBelow)
		if err == nil || errors.Is(err, errReplicaFloorPromotion) || !strings.Contains(err.Error(), "process sizes floor") {
			t.Fatalf("publish with a box whose channel is unknown = %v; want an unread refusal", err)
		}
	})
	t.Run("never set", func(t *testing.T) {
		fx := world(t, "code-psf-judge-none")
		// The plain case reads the console's tables and one bucket key, the
		// permanent floor's, by a one-key listing (branch review R1: a
		// restored database has no obligation, the bucket keeps the key).
		// A listing that fails refuses a target below the floor, the
		// same-version shortcut included, and nothing at or above it.
		fx.srv.cfg.Releases = &psfNoList{Store: fx.rel}
		same := &release.SystemPointer{}
		same.Current.Version = psfBelow
		for _, cur := range []*release.SystemPointer{nil, same} {
			if err := fx.srv.replicaFloorJudge(context.Background(), "stable", cur, psfBelow); err == nil || errors.Is(err, errReplicaFloorPromotion) || !strings.Contains(err.Error(), "process sizes floor") {
				t.Fatalf("judge %s (pointer %v) over a bucket that cannot be listed = %v; want an unread refusal", psfBelow, cur, err)
			}
		}
		same.Current.Version = release.ProcessSizesFloor
		for _, cur := range []*release.SystemPointer{nil, same} {
			if err := fx.srv.replicaFloorJudge(context.Background(), "stable", cur, release.ProcessSizesFloor); err != nil {
				t.Fatalf("judge the floor (pointer %v) over a bucket that cannot be listed = %v", cur, err)
			}
		}
		fx.srv.cfg.Releases = fx.rel
		for _, ch := range []string{"stable", "canary"} {
			if err := publish(fx, ch, psfBelow); err != nil {
				t.Fatalf("publish %s to %s on a deployment that never set a process size = %v", psfBelow, ch, err)
			}
		}
	})
}

// TestRestoredDatabaseKeepsThePermanentFloor (branch review R1, Astra
// P1): the console database is restored from a backup taken before the
// first set, so it has no first-use obligation and no sized app, and the
// bucket keeps the permanent key. Every platform publication below
// release.ProcessSizesFloor is refused (PZ-49) on the key's existence
// alone: an ordinary one, and the same release published again on a
// channel no box follows. A key that cannot be read refuses too. A target
// at the floor passes, and a deployment with no key and no obligation
// passes as before ("never set" above).
func TestRestoredDatabaseKeepsThePermanentFloor(t *testing.T) {
	ctx := context.Background()
	fx, _, _ := fleetBoxWorld(t, "code-psf-restore", "pi-1")
	fx.srv.consoleBuild = release.ProcessSizesFloor
	fx.srv.cfg.Key = fx.priv
	psfBeat(t, fx, "pi", "pi-1", release.ProcessSizesFloor, "none", "", nil)
	putFleetRecord(t, fx, "shop", "shop-a.example.com", nil)
	publish := func(channel, v string) error {
		_, err := fx.srv.promoteHostUpdate(ctx, fcRelease(v), "router", channel, release.SystemPromoteOptions{})
		return err
	}
	// Before the first set, canary (which no box follows) sits below the floor.
	if err := publish("canary", psfBelow); err != nil {
		t.Fatalf("publish below the floor before any size = %v", err)
	}
	psfFirstSet(t, fx, "12g")
	if _, err := fx.srv.ensureProcessSizesConsoleFloor(ctx); err != nil {
		t.Fatalf("put the floor: %v", err)
	}
	if _, _, err := fx.rel.Get(ctx, release.ConsoleProcessSizesFloorKey); err != nil {
		t.Fatalf("the floor key after the first set: %v", err)
	}
	// The restore: the database as it was before the first set.
	for _, table := range []string{"console_obligations", "app_process_sizes", "app_process_size_publication", "app_process_sizes_tracked"} {
		if _, err := fx.st.db.Exec(`DELETE FROM ` + table); err != nil {
			t.Fatal(err)
		}
	}
	if exists, _, err := fx.st.FloorObligation(ctx); err != nil || exists {
		t.Fatalf("the restored database's obligation = %v, %v; want none", exists, err)
	}
	if apps, err := fx.st.ProcessSizeApps(ctx); err != nil || len(apps) != 0 {
		t.Fatalf("the restored database's sized apps = %v, %v; want none", apps, err)
	}

	for _, c := range []struct{ what, channel, v string }{
		{"an ordinary publication", "stable", psfBelow},
		{"an older one", "stable", "v0.51.0"},
		{"the same release again, on a channel no box follows", "canary", psfBelow},
	} {
		if err := publish(c.channel, c.v); !errors.Is(err, errReplicaFloorPromotion) || err.Error() != psfC49 {
			t.Fatalf("%s: publish %s to %s = %v; want PZ-49", c.what, c.v, c.channel, err)
		}
	}
	if v := rfPointer(t, fx, "stable"); v != "" {
		t.Fatalf("stable = %q after a refused publication", v)
	}
	if v := rfPointer(t, fx, "canary"); v != psfBelow {
		t.Fatalf("canary = %q after a refused republication", v)
	}
	if err := publish("stable", release.ProcessSizesFloor); err != nil {
		t.Fatalf("publish the floor = %v", err)
	}

	// The key cannot be read: below the floor is refused, not passed, and
	// the refusal says it was the floor key that could not be read (branch
	// review R2), not the database's obligation.
	fx.srv.cfg.Releases = &psfNoList{Store: fx.rel}
	same := &release.SystemPointer{}
	same.Current.Version = psfBelow
	for _, cur := range []*release.SystemPointer{nil, same} {
		err := fx.srv.replicaFloorJudge(ctx, "canary", cur, psfBelow)
		if err == nil || errors.Is(err, errReplicaFloorPromotion) || !strings.Contains(err.Error(), "process sizes floor") {
			t.Fatalf("judge %s (pointer %v) with the key unreadable = %v; want an unread refusal", psfBelow, cur, err)
		}
		if !strings.Contains(err.Error(), "floor key "+release.ConsoleProcessSizesFloorKey) || strings.Contains(err.Error(), "first-use obligation") {
			t.Errorf("judge %s (pointer %v) with the key unreadable = %v; want it to name the floor key %s", psfBelow, cur, err, release.ConsoleProcessSizesFloorKey)
		}
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("judge %s (pointer %v) = %v; want the listing error wrapped", psfBelow, cur, err)
		}
	}
	// A target at the floor skips the check, with the key still unreadable.
	if err := fx.srv.replicaFloorJudge(ctx, "canary", nil, release.ProcessSizesFloor); err != nil {
		t.Fatalf("judge %s with the key unreadable = %v; want no check", release.ProcessSizesFloor, err)
	}
}

// psfNoList fails every listing.
type psfNoList struct{ release.Store }

func (psfNoList) List(context.Context, string) ([]string, error) {
	return nil, os.ErrDeadlineExceeded
}

func (psfNoList) ListDirs(context.Context, string) ([]string, error) {
	return nil, os.ErrDeadlineExceeded
}

// TestProcessFloorChannelBarrier: the ProcessSizesFloor barrier over the
// channels the app's boxes follow. A followed pointer below the floor
// refuses with PZ-12; one that cannot be read, or a box with no report, is
// a 503; a followed channel with no pointer and a channel no box follows
// pass.
func TestProcessFloorChannelBarrier(t *testing.T) {
	world := func(t *testing.T, code string) (*consoleFixture, *Account) {
		fx, _, _ := fleetBoxWorld(t, code, "pi-1")
		fx.srv.consoleBuild = release.ProcessSizesFloor
		fx.srv.cfg.Key = fx.priv
		psfBeat(t, fx, "pi", "pi-1", release.ProcessSizesFloor, "none", "", nil)
		putFleetRecord(t, fx, "shop", "shop-a.example.com", nil)
		acct, err := fx.st.AccountBySqid(fx.sqid)
		if err != nil || acct == nil {
			t.Fatalf("account: %v, %v", acct, err)
		}
		return fx, acct
	}
	barrier := func(fx *consoleFixture, acct *Account) *doorRefusal {
		return fx.srv.replicaPolicyBarrier(context.Background(), acct, "shop", release.ProcessSizesFloor)
	}
	want := func(t *testing.T, what string, got *doorRefusal, code int, msg string) {
		t.Helper()
		if code == 0 {
			if got != nil {
				t.Fatalf("%s = %d %q; want no refusal", what, got.Status, got.Msg)
			}
			return
		}
		if got == nil || got.Status != code || got.Msg != msg {
			t.Fatalf("%s = %+v; want %d %q", what, got, code, msg)
		}
	}
	t.Run("below", func(t *testing.T) {
		fx, acct := world(t, "code-psf-ch-below")
		want(t, "no pointer", barrier(fx, acct), 0, "")
		rfPublish(t, fx, "stable", "v0.51.0")
		want(t, "stable at v0.51.0", barrier(fx, acct), http.StatusConflict, psfC12)
		rfPublish(t, fx, "stable", psfBelow)
		want(t, "stable at "+psfBelow, barrier(fx, acct), http.StatusConflict, psfC12)
		// The fleet-sizes barrier over the same boxes is satisfied there.
		want(t, "the fleet sizes barrier at "+psfBelow, fx.srv.replicaPolicyBarrier(context.Background(), acct, "shop", release.FleetSizesFloor), 0, "")
		rfPublish(t, fx, "stable", release.ProcessSizesFloor)
		want(t, "stable at the floor", barrier(fx, acct), 0, "")
	})
	t.Run("a channel no box follows", func(t *testing.T) {
		fx, acct := world(t, "code-psf-ch-other")
		rfPublish(t, fx, "canary", "v0.51.0")
		want(t, "canary below, followed by nobody", barrier(fx, acct), 0, "")
		psfBeat(t, fx, "pi", "pi-1", release.ProcessSizesFloor, "none", "canary", nil)
		want(t, "pi-1 on canary below", barrier(fx, acct), http.StatusConflict, psfC12)
	})
	t.Run("unreadable pointer", func(t *testing.T) {
		fx, acct := world(t, "code-psf-ch-unread")
		fsBreakPointer(t, fx, "stable")
		want(t, "stable unreadable", barrier(fx, acct), http.StatusServiceUnavailable, sizeUnreadMsg)
	})
	t.Run("a box with no report", func(t *testing.T) {
		fx, acct := world(t, "code-psf-ch-silent")
		if err := status.WriteBox(context.Background(), release.NewPrefixStore(fx.rel, "fleets/pi/"), status.Box{Label: "pi-1", GeneratedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		want(t, "pi-1 reports no metrics", barrier(fx, acct), http.StatusServiceUnavailable, sizeUnreadMsg)
	})
	t.Run("the boxes given", func(t *testing.T) {
		fx, _ := world(t, "code-psf-ch-direct")
		rfPublish(t, fx, "stable", "v0.51.0")
		beat := status.Box{Label: "pi-1", Metrics: &status.BoxMetrics{}}
		boxes := []sizeBox{{Box: "pi-1", fleet: "pi", report: &beat}}
		got := fx.srv.fleetFloorChannelBarrier(context.Background(), boxes, release.ProcessSizesFloor, "refused here")
		want(t, "fleetFloorChannelBarrier", got, http.StatusConflict, "refused here")
		want(t, "fleetSizesChannelBarrier", fx.srv.fleetSizesChannelBarrier(context.Background(), boxes), 0, "")
	})
}
