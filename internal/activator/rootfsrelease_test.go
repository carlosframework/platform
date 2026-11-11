package activator

// Group R, R1a: what decides a release is due and its bound, the lease
// signal it runs under, the writer its output goes through, and its
// environment on a first boot. R1b: the operation (runRelease) over a fake
// backend, its record, its lease supervision and the classification of
// every result. The harness half is rootfs_release_backend_test.go. Not
// parallel where a test shrinks the release's package vars.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rolloutwords"
)

func TestReleaseDue(t *testing.T) {
	t.Parallel()
	good := release.StagedIdentity{Version: "v1", StagedPath: "/opt/v1", Digest: "aa11"}
	rootfs := registry.Route{Host: "shop.example.com", Runtime: registry.RuntimeRootfsV1, GoodVersion: "v1", GoodDigest: "aa11"}
	binary := rootfs
	binary.Runtime = ""
	withRelease := map[string]release.Process{release.ProcessWeb: {Command: []string{"/app/serve"}}, release.ProcessRelease: {Command: []string{"/app/migrate"}}}
	webOnly := map[string]release.Process{release.ProcessWeb: {Command: []string{"/app/serve"}}}
	for _, c := range []struct {
		name  string
		rt    registry.Route
		id    release.StagedIdentity
		procs map[string]release.Process
		want  bool
	}{
		{"rootfs, B is not the good build", rootfs, release.StagedIdentity{Version: "v2", StagedPath: "/opt/v2", Digest: "bb22"}, withRelease, true},
		{"B is the good build, version and digest", rootfs, good, withRelease, false},
		{"B is the good build, digest in upper case", rootfs, release.StagedIdentity{Version: "v1", StagedPath: "/opt/v1", Digest: "AA11"}, withRelease, false},
		{"same version, another digest", rootfs, release.StagedIdentity{Version: "v1", StagedPath: "/opt/v1", Digest: "cc33"}, withRelease, true},
		{"no good build yet", func() registry.Route { r := rootfs; r.GoodVersion, r.GoodDigest = "", ""; return r }(), good, withRelease, true},
		{"no release process", rootfs, release.StagedIdentity{Version: "v2", StagedPath: "/opt/v2", Digest: "bb22"}, webOnly, false},
		{"no processes", rootfs, release.StagedIdentity{Version: "v2", StagedPath: "/opt/v2", Digest: "bb22"}, nil, false},
		{"a binary row", binary, release.StagedIdentity{Version: "v2", StagedPath: "/opt/v2", Digest: "bb22"}, withRelease, false},
	} {
		if got := releaseDue(c.rt, c.id, c.procs); got != c.want {
			t.Errorf("%s: releaseDue = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestReleaseTimeoutBounds(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		sec  int
		want time.Duration
	}{
		{0, 600 * time.Second},
		{-5, 600 * time.Second},
		{120, 120 * time.Second},
		{7 * 60 * 60, 6 * time.Hour},
	} {
		if got := releaseTimeout(release.Process{Command: []string{"/app/migrate"}, TimeoutSec: c.sec}); got != c.want {
			t.Errorf("timeout_sec %d: releaseTimeout = %s, want %s", c.sec, got, c.want)
		}
	}
}

// The lease signal: a wake's lease and an incumbent's replica each read as
// a leaseWatch; a lease or replica without the signal reads as none.
func TestReleaseLeaseWatchOf(t *testing.T) {
	t.Parallel()
	if w := watchOf(noopLeaseForWatch{}); w != nil {
		t.Errorf("watchOf(a lease with no deadline) = %T, want nil", w)
	}
	if w := watchOf(nil); w != nil {
		t.Errorf("watchOf(nil) = %T, want nil", w)
	}
	rep := newOwnedRep(&fakeRep{}, time.Now().Add(time.Hour))
	t.Cleanup(func() { rep.timer.Stop() })
	w := watchOf(rep)
	if w == nil {
		t.Fatal("watchOf(a replica with the lease's signal) = nil")
	}
	if until, err := w.SafeUntil(); err != nil || time.Until(until) < 50*time.Minute {
		t.Errorf("SafeUntil = %v, %v", until, err)
	}
	rep.lose(fmt.Errorf("renewal failed"))
	select {
	case <-w.Lost():
	default:
		t.Error("Lost did not close on the loss")
	}
	if _, err := w.SafeUntil(); err == nil {
		t.Error("SafeUntil answered a deadline after the loss")
	}
	if w.Err() == nil {
		t.Error("Err is nil after the loss")
	}
}

// noopLeaseForWatch is a Lease with no signal of its own.
type noopLeaseForWatch struct{}

func (noopLeaseForWatch) Replicate(context.Context, string, time.Duration) (Rep, error) {
	return nil, nil
}
func (noopLeaseForWatch) Release(context.Context) error { return nil }

// releaseLines collects what a releaseOutput writes, one Write a line.
type releaseLines struct {
	mu    sync.Mutex
	lines []string
}

func (c *releaseLines) emit(s string) {
	c.mu.Lock()
	c.lines = append(c.lines, s)
	c.mu.Unlock()
}

func (c *releaseLines) got() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.lines)
}

// The release's output writer alone [pf R1.5]: two streams copying at once
// reach the emitter in whole lines, a last line with no newline included;
// past the cap the lines stop, with one diagnostic in the journal.
func TestReleaseOutputReachesTheAppLog(t *testing.T) {
	var c releaseLines
	o := newReleaseOutput("shop.example.com", lineEmitter(c.emit), 1<<20)
	want := map[string]bool{}
	var wg sync.WaitGroup
	for _, name := range []string{"out", "err"} {
		w := o.stream()
		var all bytes.Buffer
		for i := range 300 {
			line := fmt.Sprintf("%s line %03d of the migration", name, i)
			want[line] = true
			all.WriteString(line + "\n")
		}
		all.WriteString(name + " tail")
		want[name+" tail"] = true
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Small chunks that end mid-line, as a socket read does.
			raw := all.Bytes()
			for len(raw) > 0 {
				n := min(7, len(raw))
				_, _ = w.Write(raw[:n])
				raw = raw[n:]
			}
			w.(streamEnder).endStream()
		}()
	}
	wg.Wait()
	got := c.got()
	if len(got) != len(want) {
		t.Fatalf("%d lines reached the emitter, want %d", len(got), len(want))
	}
	for _, l := range got {
		if !want[l] {
			t.Errorf("a line arrived broken or interleaved: %q", l)
		}
	}

	// The cap: three 30-byte lines fit in 100, the fourth does not, and
	// nothing after it is written, a short line included.
	logs := captureLog(t)
	var capped releaseLines
	o = newReleaseOutput("shop.example.com", lineEmitter(capped.emit), 100)
	w := o.stream()
	for i := range 6 {
		fmt.Fprintf(w, "%029d\n", i)
	}
	fmt.Fprintf(w, "x\n")
	if got := capped.got(); len(got) != 3 {
		t.Errorf("%d lines past a 100-byte cap, want 3: %q", len(got), got)
	}
	if n := strings.Count(logs.String(), "the release command's output passed 100 bytes"); n != 1 {
		t.Errorf("the cap logged %d diagnostics, want 1: %q", n, logs.String())
	}
	if strings.Contains(logs.String(), "00000000000000000000000000004") {
		t.Errorf("a dropped line was logged: %q", logs.String())
	}

	// A nil writer, and a nil emitter, discard.
	o = newReleaseOutput("shop.example.com", nil, 100)
	if _, err := o.stream().Write([]byte("dropped\n")); err != nil {
		t.Errorf("a nil writer: %v", err)
	}
	if n, err := lineEmitter(nil).Write([]byte("dropped")); n != 7 || err != nil {
		t.Errorf("a nil emitter: %d, %v", n, err)
	}
}

// The writer behind a real cmd stream: the unit's last line, with no
// newline, reaches the emitter once the stream ends (cmdStream's endStream).
func TestReleaseOutputLastLineThroughACmdStream(t *testing.T) {
	t.Parallel()
	dir, err := os.MkdirTemp("", "rl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	var c releaseLines
	o := newReleaseOutput("shop.example.com", lineEmitter(c.emit), 1<<20)
	sock := filepath.Join(dir, "cmd.sock")
	s, err := listenCmdStream(sock, o.stream())
	if err != nil {
		t.Skipf("cannot bind here (%v)", err)
	}
	conn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = conn.Write([]byte("migrating\ndone, no newline"))
	conn.Close()
	if err := s.Drain(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	if got := c.got(); !slices.Equal(got, []string{"migrating", "done, no newline"}) {
		t.Errorf("lines %q", got)
	}
}

// [pf R1.3] On a first boot nothing is on disk: ReleaseEnv mints the admin
// token and the instance key as the run role would, and the web start's
// prepare after it finds the same ones (one mint).
func TestReleaseEnvOnAFirstBoot(t *testing.T) {
	t.Parallel()
	b, _ := newRootfsBackend(t)
	b.Region = "eu-west-2"
	rt := rootfsRoute(b)
	p := b.pathsFor(rt)
	if _, err := os.Stat(p.envFile); !os.IsNotExist(err) {
		t.Fatalf("the instance's env file exists before the first boot: %v", err)
	}
	env, err := b.ReleaseEnv(context.Background(), rt)
	if err != nil {
		t.Fatalf("ReleaseEnv on a first boot: %v", err)
	}
	token, key := env["CARLOS_ADMIN_TOKEN"], env[InstanceKeyVar]
	if len(token) < 20 || len(key) < 20 {
		t.Fatalf("ReleaseEnv did not mint: token %d bytes, key %d bytes", len(token), len(key))
	}
	want := map[string]string{
		"CARLOS_SOCKET": rt.Socket,
		"CARLOS_DB":     provision.NestedDBPath(b.DataDir, rt.Host),
		"CARLOS_HOST":   rt.Host,
		"CARLOS_REGION": "eu-west-2",
	}
	for k, v := range want {
		if env[k] != v {
			t.Errorf("%s = %q, want %q", k, env[k], v)
		}
	}
	for _, k := range []string{"CARLOS_CONTROL_SOCKET", "CARLOS_PURGE", "CARLOS_RUN_ID", "CARLOS_RUN_DIR"} {
		if v, ok := env[k]; ok {
			t.Errorf("a release carries %s=%q", k, v)
		}
	}
	// The web start's prepare reads the same token and key.
	sock := nestedGenSocketIn(p.runDir, 7)
	_, ctl, logs, fileEnv, _, err := b.prepareKeyedAt(rt, instancectl.RoleRun, sock, 7, nil)
	if err != nil {
		t.Fatalf("the web start's prepare: %v", err)
	}
	if ctl != nil {
		ctl.Close()
	}
	if logs != nil {
		logs.Close()
	}
	if fileEnv["CARLOS_ADMIN_TOKEN"] != token || fileEnv[InstanceKeyVar] != key {
		t.Errorf("the web start minted again: its token or key differs from the release's")
	}
	again, err := b.ReleaseEnv(context.Background(), rt)
	if err != nil || again["CARLOS_ADMIN_TOKEN"] != token || again[InstanceKeyVar] != key {
		t.Errorf("a second ReleaseEnv minted again (%v)", err)
	}
	raw, err := os.ReadFile(p.envFile)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(raw), InstanceKeyVar+"="); n != 1 {
		t.Errorf("the env file holds %d instance keys, want 1", n)
	}
}

// StartRelease gives each of the unit's two streams its own line splitter
// over the one capped sink: lines written to stdout and stderr in
// interleaved pieces, as systemd's two connections deliver them, still
// reach out whole.
func TestReleaseStartSplitsEachStreamApart(t *testing.T) {
	t.Parallel()
	b, ctl := newRootfsBackend(t)
	rt := rootfsRoute(b)
	id := stagedRootfsIdentity(t, b, "v2")
	ctl.cmdInv = "inv-rel"
	env, err := b.ReleaseEnv(context.Background(), rt)
	if err != nil {
		t.Fatal(err)
	}
	var c releaseLines
	u, err := b.StartRelease(context.Background(), rt, id, env, lineEmitter(c.emit))
	if err != nil || u == nil {
		t.Fatalf("StartRelease = %v, %v", u, err)
	}
	cu := u.(*cmdUnit)
	var conns []net.Conn
	for _, name := range []string{string(instancectl.RoleCmd), cmdErrSocket} {
		conn, err := net.Dial("unix", b.logSocketNamed(rt.Host, name))
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, conn)
	}
	for _, piece := range []struct {
		stream int
		text   string
	}{{0, "stdout o"}, {1, "stderr o"}, {0, "ne\nstdout tw"}, {1, "ne\nstderr tw"}, {0, "o\n"}, {1, "o\n"}} {
		if _, err := conns[piece.stream].Write([]byte(piece.text)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, conn := range conns {
		conn.Close()
	}
	if err := errors.Join(cu.io.out.Drain(5*time.Second), cu.io.errs.Drain(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	got := c.got()
	slices.Sort(got)
	if want := []string{"stderr one", "stderr two", "stdout one", "stdout two"}; !slices.Equal(got, want) {
		t.Errorf("lines %q, want %q", got, want)
	}
}

// ReleaseEnv mints nothing on a row that is not nested: a conflicting
// row's paths, and those of one not on the nested defaults, are the box's
// flat directory.
func TestReleaseEnvRefusesARowThatIsNotNested(t *testing.T) {
	t.Parallel()
	b, _ := newRootfsBackend(t)
	conflict := rootfsRoute(b)
	flat := conflict
	flat.DBPath = provision.DefaultDBPath(b.DataDir, flat.Host)
	b.LayoutFacts.SameID = func(a, b string) bool { return true }
	b.LayoutFacts.Peers = func() ([]registry.Route, error) {
		return []registry.Route{{Host: "other.example.com", Kind: "instance", Hibernate: true, Socket: "/nonexistent/other.sock"}}, nil
	}
	if p := b.pathsFor(conflict); p.layout != LayoutConflict {
		t.Fatalf("the row is %s, want conflict", p.layout)
	}
	check := func(name string, rt registry.Route) {
		t.Helper()
		env, err := b.ReleaseEnv(context.Background(), rt)
		if env != nil || !errors.Is(err, errRootfsRefused) {
			t.Errorf("ReleaseEnv on a %s row = %v, %v; want a marked refusal", name, sortedKeys(env), err)
		}
		for _, f := range []string{filepath.Join(b.DataDir, rt.Host+".env"), filepath.Join(provision.InstanceDir(b.DataDir, rt.Host), rt.Host+".env")} {
			if _, err := os.Stat(f); !os.IsNotExist(err) {
				t.Errorf("%s was written for a %s row (%v)", f, name, err)
			}
		}
	}
	check("conflicting", conflict)
	b.LayoutFacts.Peers = nil
	if p := b.pathsFor(flat); p.layout == LayoutNested {
		t.Fatal("the row on the flat database reads as nested")
	}
	check("not nested", flat)
	binary := conflict
	binary.Runtime = ""
	check("binary", binary)
}

// ---- R1b: the operation over a fake backend ---------------------------

// releaseDeclared is a build declaring web and a release process.
func releaseDeclared() map[string]release.Process {
	return map[string]release.Process{
		release.ProcessWeb:     {Command: []string{"/app/serve"}},
		release.ProcessRelease: {Command: []string{"/app/bin/rails", "db:migrate"}, TimeoutSec: 120},
	}
}

// ownedLease is a wake's lease with the lease's own signal [pf R1.1]: a
// fakeLease whose Lost closes, and whose reads answer the loss, once lose
// is called or (expire) at until, as the renewer latches it. setUntil is a
// renewal.
type ownedLease struct {
	*fakeLease
	mu    sync.Mutex
	until time.Time
	err   error
	lost  chan struct{}
}

func newOwnedLease(until time.Time, expire bool) *ownedLease {
	o := &ownedLease{fakeLease: &fakeLease{}, until: until, lost: make(chan struct{})}
	if expire {
		time.AfterFunc(time.Until(until), func() { o.lose(lease.ErrLost) })
	}
	return o
}

func (o *ownedLease) Lost() <-chan struct{} { return o.lost }

func (o *ownedLease) SafeUntil() (time.Time, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.err != nil {
		return time.Time{}, o.err
	}
	return o.until, nil
}

func (o *ownedLease) Err() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.err
}

func (o *ownedLease) setUntil(t time.Time) {
	o.mu.Lock()
	o.until = t
	o.mu.Unlock()
}

// fail latches a failed renewal without closing Lost yet: the moment
// between the renewer's error and its close, when only a read sees it.
func (o *ownedLease) fail(err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.err = err
}

func (o *ownedLease) lose(err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.err != nil {
		return
	}
	o.err = err
	close(o.lost)
}

var _ leaseWatch = (*ownedLease)(nil)

// releaseUnit is a release's unit as the fake backend hands it out: Poll
// waits for the test's next answer (or the context), StopAndSettle counts
// each attempt with its time and answers settle's verdict (nil: proven).
type releaseUnit struct {
	answers chan pollAnswer
	mu      sync.Mutex
	stops   []time.Time
	settle  func(n int) error
	proven  bool
}

type pollAnswer struct {
	st  instancectl.CmdStatus
	err error
}

func newReleaseUnit() *releaseUnit { return &releaseUnit{answers: make(chan pollAnswer, 8)} }

func (u *releaseUnit) Invocation() string { return "inv-release" }

func (u *releaseUnit) Poll(ctx context.Context) (instancectl.CmdStatus, error) {
	select {
	case a := <-u.answers:
		return a.st, a.err
	case <-ctx.Done():
		return instancectl.CmdStatus{}, ctx.Err()
	}
}

func (u *releaseUnit) Terminal() Terminal { return nil }
func (u *releaseUnit) StopAndSettle(context.Context) error {
	u.mu.Lock()
	u.stops = append(u.stops, time.Now())
	n, f := len(u.stops), u.settle
	u.mu.Unlock()
	var err error
	if f != nil {
		err = f(n)
	}
	if err == nil {
		u.mu.Lock()
		u.proven = true
		u.mu.Unlock()
	}
	return err
}

func (u *releaseUnit) stopTimes() []time.Time {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.stops)
}

func (u *releaseUnit) done(code, status, result string) {
	u.answers <- pollAnswer{st: instancectl.CmdStatus{State: instancectl.CmdDone, InvocationID: "inv-release", Code: code, Status: status, Result: result}}
}

// releaseFake is fakeBackend with the release seam and the process read:
// Processes answers procs (or procsErr), StartRelease runs onStart, then
// hands out unit (nil with startErr when set).
type releaseFake struct {
	*fakeBackend
	rmu      sync.Mutex
	procs    map[string]release.Process
	procsErr error
	envErr   error
	startErr error
	noUnit   bool
	unit     *releaseUnit
	starts   int
	started  chan struct{}
	onStart  func()
}

func (b *releaseFake) Processes(registry.Route, release.StagedIdentity) (map[string]release.Process, error) {
	b.rmu.Lock()
	defer b.rmu.Unlock()
	return b.procs, b.procsErr
}

func (b *releaseFake) ReleaseEnv(_ context.Context, rt registry.Route) (map[string]string, error) {
	b.rmu.Lock()
	defer b.rmu.Unlock()
	if b.envErr != nil {
		return nil, b.envErr
	}
	return map[string]string{"CARLOS_SOCKET": rt.Socket}, nil
}

func (b *releaseFake) StartRelease(ctx context.Context, rt registry.Route, id release.StagedIdentity, env map[string]string, out io.Writer) (CmdUnit, error) {
	b.rmu.Lock()
	b.starts++
	hook, u, err, noUnit := b.onStart, b.unit, b.startErr, b.noUnit
	b.rmu.Unlock()
	if hook != nil {
		hook()
	}
	// The exec gate, as startRootfsCmd asks it right before root.
	if gerr := runExecGate(ctx); gerr != nil {
		return nil, gerr
	}
	defer close(b.started)
	if noUnit {
		return nil, err
	}
	return u, err
}

func (b *releaseFake) startCount() int {
	b.rmu.Lock()
	defer b.rmu.Unlock()
	return b.starts
}

var (
	_ ReleaseBackend = (*releaseFake)(nil)
	_ ProcessReader  = (*releaseFake)(nil)
)

// releaseRig is a Service over releaseFake with an awake rootfs instance
// of shop.example.com on build v1, build v2 staged declaring a release,
// its events captured and the generations file on disk.
type releaseRig struct {
	a    *Service
	b    *releaseFake
	clk  *fakeClock
	e    *actEntry
	rt   registry.Route
	id   release.StagedIdentity
	sink *rootfsSink
	held *ownedLease
}

func newReleaseRig(t *testing.T) *releaseRig {
	t.Helper()
	b := &releaseFake{fakeBackend: &fakeBackend{}, procs: releaseDeclared(), unit: newReleaseUnit(), started: make(chan struct{})}
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	a := New(Config{Bucket: "test-bucket", Idle: time.Hour}, b, reg)
	a.now = clk.now
	sink := &rootfsSink{}
	a.Logs = sink
	a.GenerationsFile = filepath.Join(t.TempDir(), "generations.json")
	rt := testRoute("shop.example.com")
	rt.Runtime, rt.App, rt.Account, rt.Version = registry.RuntimeRootfsV1, "shop", "acme", "v1"
	rt.GoodVersion, rt.GoodDigest = "v1", "aa11"
	e := &actEntry{host: rt.Host, route: rt, state: actAwake}
	a.mu.Lock()
	a.entries[rt.Host] = e
	a.mu.Unlock()
	id := release.StagedIdentity{Version: "v2", StagedPath: filepath.Join(t.TempDir(), "v2", "rootfs.squashfs"), Digest: "bb22"}
	t.Cleanup(func() { waitBackground(t, a) })
	return &releaseRig{a: a, b: b, clk: clk, e: e, rt: rt, id: id, sink: sink, held: newOwnedLease(time.Now().Add(time.Hour), false)}
}

// gate is the site's ownership gate: the entry is still the host's.
func (r *releaseRig) gate() error {
	r.a.mu.Lock()
	defer r.a.mu.Unlock()
	if r.a.entries[r.rt.Host] != r.e {
		return errSwapSuperseded
	}
	return nil
}

type releaseResult struct {
	executed bool
	err      error
}

// run runs the release in the background; its result arrives on the
// channel.
func (r *releaseRig) run(ctx context.Context) <-chan releaseResult {
	ch := make(chan releaseResult, 1)
	go func() {
		ex, err := r.a.runRelease(ctx, r.e, r.rt, r.id, r.held, r.gate)
		ch <- releaseResult{ex, err}
	}()
	return ch
}

func (r *releaseRig) runNow(t *testing.T) (bool, error) {
	t.Helper()
	select {
	case res := <-r.run(context.Background()):
		return res.executed, res.err
	case <-time.After(30 * time.Second):
		t.Fatal("runRelease did not return")
	}
	return false, nil
}

func (r *releaseRig) waitStarted(t *testing.T) {
	t.Helper()
	select {
	case <-r.b.started:
	case <-time.After(10 * time.Second):
		t.Fatal("StartRelease was never called")
	}
}

func wait(t *testing.T, ch <-chan releaseResult) releaseResult {
	t.Helper()
	select {
	case res := <-ch:
		return res
	case <-time.After(30 * time.Second):
		t.Fatal("runRelease did not return")
	}
	return releaseResult{}
}

func (r *releaseRig) record() *releaseOp {
	r.a.mu.Lock()
	defer r.a.mu.Unlock()
	return r.a.releaseOps[r.rt.Host]
}

func (r *releaseRig) events() []string { return r.sink.msgs() }

// noRecord fails t if a record is left for the host.
func (r *releaseRig) noRecord(t *testing.T, when string) {
	t.Helper()
	if op := r.record(); op != nil {
		t.Errorf("%s: a release record is left for the host (state %d)", when, op.state)
	}
}

// pinned reports whether the generations file on disk names build v under
// the host. Publication writes the sequence marker before the generations
// file, so pinnedSettled retries reads made between those two writes.
func pinned(t *testing.T, a *Service, host, v string) bool {
	t.Helper()
	return pinnedSettled(t, a, host, v)
}

// pinnedNow is pinned without the retry: one read, and a half-written file
// fails. For a check whose point is ordering (the file is complete before
// something else happens), where waiting for the write would hide the bug.
func pinnedNow(t *testing.T, a *Service, host, v string) bool {
	t.Helper()
	g, err := release.ReadGenerations(a.GenerationsFile)
	if err != nil {
		t.Fatalf("the generations file: %v", err)
	}
	return g != nil && slices.Contains(g.Hosts[host], v)
}

// shrinkRelease shrinks the lease lead, the recheck and the retries. Not
// parallel: they are package vars.
func shrinkRelease(t *testing.T, lead, recheck time.Duration) {
	t.Helper()
	oldLead, oldRecheck, oldPoll, oldSettle := releaseStopLead, releaseLeaseRecheck, releasePollRetry, releaseSettleRetry
	releaseStopLead, releaseLeaseRecheck, releasePollRetry, releaseSettleRetry = lead, recheck, 10*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() {
		releaseStopLead, releaseLeaseRecheck, releasePollRetry, releaseSettleRetry = oldLead, oldRecheck, oldPoll, oldSettle
	})
}

func TestReleasePassesAndEachExitIsMapped(t *testing.T) {
	for _, c := range []struct {
		name                 string
		code, status, result string
		want                 error // nil: a pass
		event                string
	}{
		{"exit 0", "1", "0", "success", nil, fmt.Sprintf(rolloutwords.EventReleaseDone, "v2", "0s")},
		{"exit 0, code as a word", "exited", "0", "success", nil, fmt.Sprintf(rolloutwords.EventReleaseDone, "v2", "0s")},
		{"exit 3", "1", "3", "exit-code", &ReleaseError{Build: "v2", Exit: 3}, fmt.Sprintf(rolloutwords.EventReleaseFailed, "v2", 3)},
		{"SIGKILL", "2", "9", "signal", &ReleaseError{Build: "v2", Signal: "9"}, fmt.Sprintf(rolloutwords.EventReleaseSignal, "v2", "9")},
		{"core dump", "dumped", "11", "core-dump", &ReleaseError{Build: "v2", Signal: "11"}, fmt.Sprintf(rolloutwords.EventReleaseSignal, "v2", "11")},
		{"status 0 with a failed result", "1", "0", "exit-code", &ReleaseError{Build: "v2", Exit: 0}, fmt.Sprintf(rolloutwords.EventReleaseFailed, "v2", 0)},
		{"no exit recorded", "0", "0", "success", errReleaseNoExit, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newReleaseRig(t)
			r.b.unit.done(c.code, c.status, c.result)
			ex, err := r.runNow(t)
			if !ex {
				t.Error("executed = false for a started unit")
			}
			var rerr *ReleaseError
			switch want := c.want.(type) {
			case nil:
				if err != nil {
					t.Fatalf("runRelease = %v, want a pass", err)
				}
			case *ReleaseError:
				if !errors.As(err, &rerr) || rerr.Exit != want.Exit || rerr.Signal != want.Signal || rerr.TimedOut || rerr.Build != "v2" {
					t.Fatalf("runRelease = %#v, want %#v", err, want)
				}
				if err.Error() != c.event {
					t.Errorf("ReleaseError text %q, want the event's %q", err.Error(), c.event)
				}
			default:
				if !errors.Is(err, want) || errors.As(err, &rerr) {
					t.Fatalf("runRelease = %v, want %v and no ReleaseError", err, want)
				}
			}
			evs := r.events()
			if len(evs) == 0 || evs[0] != fmt.Sprintf(rolloutwords.EventReleaseStarted, "v2") {
				t.Errorf("events %q, want C03 first", evs)
			}
			if c.event != "" && !slices.Contains(evs, c.event) {
				t.Errorf("events %q, want %q", evs, c.event)
			}
			if c.event == "" && len(evs) != 1 {
				t.Errorf("events %q, want C03 alone", evs)
			}
			if n := len(r.b.unit.stopTimes()); n != 1 {
				t.Errorf("the unit was stopped %d times, want once", n)
			}
			r.noRecord(t, "after the proof")
			if pinned(t, r.a, r.rt.Host, "v2") {
				t.Error("the generations file still names v2 after the proof")
			}
		})
	}
}

func TestReleaseBuildPublishedBeforeExec(t *testing.T) {
	r := newReleaseRig(t)
	sawPin, sawRecord := false, false
	r.b.onStart = func() {
		// Strict: the file must already be complete when the release
		// starts, so a write still in flight is a failure, not a wait.
		sawPin = pinnedNow(t, r.a, r.rt.Host, "v2")
		sawRecord = r.record() != nil
	}
	r.b.unit.done("1", "0", "success")
	if _, err := r.runNow(t); err != nil {
		t.Fatalf("runRelease = %v", err)
	}
	if !sawPin || !sawRecord {
		t.Errorf("at StartRelease: the file names v2 %v, the record exists %v; want both", sawPin, sawRecord)
	}

	// A write that fails: the build cannot be named, so nothing runs.
	r = newReleaseRig(t)
	notDir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r.a.GenerationsFile = filepath.Join(notDir, "generations.json")
	ex, err := r.runNow(t)
	if ex || !errors.Is(err, errStagedBuildNotPublished) {
		t.Fatalf("runRelease = %v, %v; want errStagedBuildNotPublished, not executed", ex, err)
	}
	if n := r.b.startCount(); n != 0 {
		t.Errorf("StartRelease called %d times", n)
	}
	if classifyRelease(err, false) != releaseRefused {
		t.Errorf("classified %v, want refused", classifyRelease(err, false))
	}
	r.noRecord(t, "after the failed write")
}

func TestReleaseRefusedWhenTheManifestIsNotTheImage(t *testing.T) {
	for name, perr := range map[string]error{
		"no manifest beside the image (marked)": refuseRootfs(errNoStagedManifest),
		"a read error the reader left unmarked": errors.New("read manifest: permission denied"),
	} {
		t.Run(name, func(t *testing.T) {
			r := newReleaseRig(t)
			r.b.procsErr = perr
			ex, err := r.runNow(t)
			if ex || !errors.Is(err, errRootfsRefused) {
				t.Fatalf("runRelease = %v, %v; want a marked refusal", ex, err)
			}
			if n := r.b.startCount(); n != 0 {
				t.Errorf("StartRelease called %d times", n)
			}
			if evs := r.events(); len(evs) != 0 {
				t.Errorf("events %q, want none", evs)
			}
			r.noRecord(t, "after the refusal")
		})
	}
}

func TestReleaseNotDueStartsNothing(t *testing.T) {
	for name, set := range map[string]func(r *releaseRig){
		"no release process": func(r *releaseRig) {
			r.b.procs = map[string]release.Process{release.ProcessWeb: {Command: []string{"/app/serve"}}}
		},
		"already the good build": func(r *releaseRig) {
			r.rt.GoodVersion, r.rt.GoodDigest = r.id.Version, strings.ToUpper(r.id.Digest)
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newReleaseRig(t)
			set(r)
			ex, err := r.runNow(t)
			if ex || err != nil || r.b.startCount() != 0 || len(r.events()) != 0 {
				t.Fatalf("runRelease = %v, %v (starts %d, events %q); want nothing", ex, err, r.b.startCount(), r.events())
			}
			r.noRecord(t, "not due")
		})
	}
}

func TestReleaseRefusedWhileARunHoldsTheUnit(t *testing.T) {
	r := newReleaseRig(t)
	r.a.mu.Lock()
	r.e.cmd = newCmdHold("r1", instancectl.RoleCmd, nil, r.a.now)
	r.a.mu.Unlock()
	ex, err := r.runNow(t)
	if ex || !errors.Is(err, errSwapBusy) || r.b.startCount() != 0 {
		t.Fatalf("runRelease = %v, %v (starts %d); want errSwapBusy, nothing started", ex, err, r.b.startCount())
	}
	r.noRecord(t, "beside a run")
	// A run released but not proven settled holds the unit too.
	r.a.mu.Lock()
	left := newCmdHold("r0", instancectl.RoleCmd, nil, r.a.now)
	r.e.cmd, r.e.cmdLeft = nil, []*cmdHold{left}
	r.a.mu.Unlock()
	if _, err := r.runNow(t); !errors.Is(err, errSwapBusy) || r.b.startCount() != 0 {
		t.Fatalf("beside an unproven run: %v (starts %d)", err, r.b.startCount())
	}
}

// Fix round 2: a session whose start is in flight refuses the release at
// its admission, before anything runs (not executed, no record, no
// start), so the attempt takes the ordinary retry; once the session's
// start has returned, the same release runs beside it.
func TestReleaseRefusedWhileASessionStarts(t *testing.T) {
	r := newReleaseRig(t)
	ses := newCmdHold("ses_a", instancectl.RoleTTY, func() {}, r.a.now)
	ses.starting = true
	r.a.mu.Lock()
	r.e.tty = ses
	r.a.mu.Unlock()
	r.b.unit.done("1", "0", "success") // a release that ran would pass at once
	ex, err := r.runNow(t)
	if ex || !errors.Is(err, errSwapBusy) || r.b.startCount() != 0 {
		t.Fatalf("runRelease = %v, %v (starts %d); want errSwapBusy, not executed, nothing started", ex, err, r.b.startCount())
	}
	r.noRecord(t, "beside a session's start")
	close(ses.started) // the start returned (no unit: nothing of it runs)
	ex, err = r.runNow(t)
	if !ex || err != nil {
		t.Fatalf("runRelease beside a started session = %v, %v; want executed and passed", ex, err)
	}
}

func TestReleaseRefusedBesideALiveResize(t *testing.T) {
	for name, c := range map[string]struct {
		set  func(e *actEntry)
		want error
	}{
		"a live resize":    {func(e *actEntry) { e.ops.resizing = true }, errSwapBusy},
		"a raised parent":  {func(e *actEntry) { e.ops.raised = true }, errSwapBusy},
		"a worker":         {func(e *actEntry) { e.worker = true }, errSwapKind},
		"a sidecar row":    {func(e *actEntry) { e.route.Kind = "sidecar" }, errSwapKind},
		"a foreign layout": {nil, errSwapLayout},
	} {
		t.Run(name, func(t *testing.T) {
			r := newReleaseRig(t)
			if c.set == nil {
				r.b.layoutFn = func(registry.Route) (Layout, string) { return LayoutForeign, "" }
			} else {
				r.a.mu.Lock()
				c.set(r.e)
				r.a.mu.Unlock()
			}
			ex, err := r.runNow(t)
			if ex || !errors.Is(err, c.want) || r.b.startCount() != 0 {
				t.Fatalf("runRelease = %v, %v (starts %d); want %v, nothing started", ex, err, r.b.startCount(), c.want)
			}
			if classifyRelease(err, false) != releaseRefused {
				t.Errorf("classified %v, want refused", classifyRelease(err, false))
			}
			r.noRecord(t, name)
		})
	}
}

func TestReleaseRefusedWhileAnotherIsOpen(t *testing.T) {
	r := newReleaseRig(t)
	ch := r.run(context.Background())
	r.waitStarted(t)
	// A second release of the host, while the first runs.
	ex, err := r.a.runRelease(context.Background(), r.e, r.rt, r.id, r.held, r.gate)
	if ex || !errors.Is(err, errReleaseOpen) || !errors.Is(err, errSwapBusy) || r.b.startCount() != 1 {
		t.Fatalf("second runRelease = %v, %v (starts %d); want errReleaseOpen", ex, err, r.b.startCount())
	}
	if classifyRelease(err, true) != releaseRefused {
		t.Errorf("errReleaseOpen over another's record classified %v, want refused", classifyRelease(err, true))
	}
	r.b.unit.done("1", "0", "success")
	if res := wait(t, ch); res.err != nil {
		t.Fatalf("the first release = %v", res.err)
	}
}

func TestReleaseGatedOnOwnership(t *testing.T) {
	shrinkRelease(t, 200*time.Millisecond, 10*time.Millisecond)
	for name, c := range map[string]struct {
		set   func(r *releaseRig)
		gate  error
		lease bool // the error is the lease's: errSwapLeaseLost
	}{
		"entry superseded": {set: func(r *releaseRig) {
			r.a.mu.Lock()
			r.a.entries[r.rt.Host] = &actEntry{host: r.rt.Host, route: r.rt, state: actWaking}
			r.a.mu.Unlock()
		}},
		"fence raised":         {gate: ErrFenced},
		"shutdown":             {gate: errSwapShutdown},
		"the lease errs":       {set: func(r *releaseRig) { r.held.lose(lease.ErrLost) }, lease: true},
		"the deadline is near": {set: func(r *releaseRig) { r.held.setUntil(time.Now().Add(100 * time.Millisecond)) }, lease: true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newReleaseRig(t)
			if c.set != nil {
				c.set(r)
			}
			gate := r.gate
			if c.gate != nil {
				gate = func() error { return c.gate }
			}
			ex, err := r.a.runRelease(context.Background(), r.e, r.rt, r.id, r.held, gate)
			if ex || err == nil || r.b.startCount() != 0 {
				t.Fatalf("runRelease = %v, %v (starts %d); want a refusal, nothing started", ex, err, r.b.startCount())
			}
			if c.lease && (!errors.Is(err, errSwapLeaseLost) || verdictOf(err) != gateNoOwnership) {
				t.Errorf("runRelease = %v, want errSwapLeaseLost", err)
			}
			if c.gate != nil && !errors.Is(err, c.gate) {
				t.Errorf("runRelease = %v, want the gate's %v", err, c.gate)
			}
			if o := classifyRelease(err, false); o != releaseRefused && o != releaseCancelled {
				t.Errorf("classified %v, want refused or cancelled", o)
			}
			if evs := r.events(); len(evs) != 0 {
				t.Errorf("events %q, want none", evs)
			}
			r.noRecord(t, name)
		})
	}
}

// The exec gate StartRelease asks right before root is the same ownership
// check: a lease lost after the admission refuses there, launchRefused,
// and the record goes.
func TestReleaseExecGateIsTheOwnershipCheck(t *testing.T) {
	shrinkRelease(t, 200*time.Millisecond, time.Hour)
	r := newReleaseRig(t)
	r.b.onStart = func() { r.held.setUntil(time.Now().Add(50 * time.Millisecond)) }
	ex, err := r.runNow(t)
	var refused launchRefused
	if ex || !errors.As(err, &refused) || !errors.Is(err, errSwapLeaseLost) {
		t.Fatalf("runRelease = %v, %v; want launchRefused over the lease", ex, err)
	}
	r.noRecord(t, "after the exec gate refused")
	if n := len(r.b.unit.stopTimes()); n != 0 {
		t.Errorf("a unit that never started was stopped %d times", n)
	}
}

func TestReleaseNeedsAWatchableLease(t *testing.T) {
	r := newReleaseRig(t)
	ex, err := r.a.runRelease(context.Background(), r.e, r.rt, r.id, nil, r.gate)
	if ex || !errors.Is(err, errReleaseNoLease) || !errors.Is(err, errRootfsRefused) || r.b.startCount() != 0 {
		t.Fatalf("runRelease = %v, %v (starts %d); want errReleaseNoLease marked, nothing started", ex, err, r.b.startCount())
	}
	r.noRecord(t, "with no lease")
	// A backend without the release seam refuses too.
	if got := watchOf(noopLeaseForWatch{}); got != nil {
		t.Fatalf("watchOf(noop) = %v, want nil", got)
	}
}

func TestReleaseStopsOnLostLease(t *testing.T) {
	shrinkRelease(t, 200*time.Millisecond, time.Hour)
	r := newReleaseRig(t)
	until := time.Now().Add(time.Hour)
	r.held = newOwnedLease(until, true)
	ch := r.run(context.Background())
	r.waitStarted(t)
	op := r.record()
	if op == nil {
		t.Fatal("no record while the release runs")
	}
	if evs := r.events(); slices.Contains(evs, fmt.Sprintf(rolloutwords.EventReleaseLeaseLost, "v2")) {
		t.Fatalf("C29 before the loss: %q", evs)
	}
	r.held.lose(lease.ErrLost)
	res := wait(t, ch)
	var rerr *ReleaseError
	if !res.executed || !errors.Is(res.err, errSwapLeaseLost) || !errors.Is(res.err, errReleaseLeaseLost) || errors.As(res.err, &rerr) {
		t.Fatalf("runRelease = %v, %v; want the lease-loss error, no ReleaseError", res.executed, res.err)
	}
	if o := classifyRelease(res.err, false); o != releaseCancelled {
		t.Errorf("classified %v, want cancelled", o)
	}
	stops := r.b.unit.stopTimes()
	if len(stops) != 1 || !stops[0].Before(until) {
		t.Fatalf("stops %v, want one before the safety deadline %v", stops, until)
	}
	op.hold.mu.Lock()
	reason := op.hold.reason
	op.hold.mu.Unlock()
	if reason != StopLeaseLost {
		t.Errorf("the stop's reason %q, want %q", reason, StopLeaseLost)
	}
	if evs := r.events(); !slices.Contains(evs, fmt.Sprintf(rolloutwords.EventReleaseLeaseLost, "v2")) {
		t.Errorf("events %q, want C29 after the proof", evs)
	}
	r.noRecord(t, "after the proof")
}

func TestReleaseStopsBeforeTheSafetyDeadline(t *testing.T) {
	lead, recheck := 200*time.Millisecond, 10*time.Millisecond
	shrinkRelease(t, lead, recheck)
	r := newReleaseRig(t)
	until := time.Now().Add(lead + 300*time.Millisecond)
	r.held = newOwnedLease(until, false) // renewals stall: Lost never closes
	ch := r.run(context.Background())
	res := wait(t, ch)
	if !errors.Is(res.err, errSwapLeaseLost) || !errors.Is(res.err, errReleaseLeaseLost) {
		t.Fatalf("runRelease = %v, want the lease-loss error", res.err)
	}
	stops := r.b.unit.stopTimes()
	if len(stops) != 1 {
		t.Fatalf("stopped %d times, want once", len(stops))
	}
	// The stop starts by until-lead+recheck (slack for the scheduler) and
	// is proven before until.
	if latest := until.Add(-lead).Add(recheck + 100*time.Millisecond); stops[0].After(latest) {
		t.Errorf("the stop began at %v, after %v", stops[0], latest)
	}
	if !stops[0].Before(until) {
		t.Errorf("the stop began at %v, not before the safety deadline %v", stops[0], until)
	}
	select {
	case <-r.held.Lost():
		t.Error("the test's lease closed Lost: the deadline alone must stop the release")
	default:
	}
}

func TestReleaseKeepsRunningWhileTheLeaseRenews(t *testing.T) {
	shrinkRelease(t, 200*time.Millisecond, 10*time.Millisecond)
	r := newReleaseRig(t)
	r.held = newOwnedLease(time.Now().Add(time.Second), false)
	renew := make(chan struct{})
	go func() {
		tk := time.NewTicker(20 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-renew:
				return
			case <-tk.C:
				r.held.setUntil(time.Now().Add(time.Second))
			}
		}
	}()
	defer close(renew)
	ch := r.run(context.Background())
	r.waitStarted(t)
	time.Sleep(1500 * time.Millisecond) // past the first until: only renewals keep it
	if n := len(r.b.unit.stopTimes()); n != 0 {
		t.Fatalf("the release was stopped %d times while the lease renewed", n)
	}
	r.b.unit.done("1", "0", "success")
	res := wait(t, ch)
	if res.err != nil || !res.executed {
		t.Fatalf("runRelease = %v, %v; want a pass", res.executed, res.err)
	}
	if !slices.ContainsFunc(r.events(), func(s string) bool { return strings.HasPrefix(s, "the release command of build v2 finished in ") }) {
		t.Errorf("events %q, want C04", r.events())
	}
}

func TestReleaseLeaseLossUnprovenLeavesTheHold(t *testing.T) {
	// The settle loop, the supervisor and the lease deadline all read the real
	// clock, so under load a settle could start after the deadline by sleep
	// overshoot alone. A synctest bubble gives them one fake clock: sleeps are
	// exact and the deadline comparison is deterministic.
	synctest.Test(t, func(t *testing.T) {
		shrinkRelease(t, 200*time.Millisecond, 10*time.Millisecond)
		r := newReleaseRig(t)
		until := time.Now().Add(800 * time.Millisecond)
		r.held = newOwnedLease(until, false)
		var stuck sync.Mutex
		isStuck := true
		r.b.unit.settle = func(int) error {
			stuck.Lock()
			defer stuck.Unlock()
			if isStuck {
				return errors.New("processes remained in the unit's cgroup")
			}
			return nil
		}
		ch := r.run(context.Background())
		r.waitStarted(t)
		r.held.lose(lease.ErrLost)
		res := wait(t, ch)
		if !errors.Is(res.err, errReleaseUnproven) || !errors.Is(res.err, errSwapLeaseLost) {
			t.Fatalf("runRelease = %v, want errReleaseUnproven and errSwapLeaseLost", res.err)
		}
		if o := classifyRelease(res.err, true); o != releaseUnproven {
			t.Errorf("classified %v, want unproven", o)
		}
		stops := r.b.unit.stopTimes()
		if len(stops) < 2 {
			t.Errorf("the settle was tried %d times after the trip, want it retried until the deadline", len(stops))
		}
		if last := stops[len(stops)-1]; last.After(until) {
			t.Errorf("a settle began at %v, after the deadline %v", last, until)
		}
		op := r.record()
		if op == nil {
			t.Fatal("the record went with its unit unproven")
		}
		r.a.mu.Lock()
		state := op.state
		r.a.mu.Unlock()
		if state != releaseNotProven {
			t.Errorf("record state %d, want releaseNotProven (the reaper's)", state)
		}
		if evs := r.events(); slices.Contains(evs, fmt.Sprintf(rolloutwords.EventReleaseLeaseLost, "v2")) {
			t.Errorf("C29 with the unit unproven: %q", evs)
		}
		if !pinned(t, r.a, r.rt.Host, "v2") {
			t.Error("the generations file does not name v2 while its unit is unproven")
		}
		// The reaper owns it now: once the group empties, the sweep's pass
		// proves it.
		n := len(stops)
		r.a.mu.Lock()
		r.a.finishPendingStops()
		r.a.mu.Unlock()
		time.Sleep(50 * time.Millisecond)
		if got := len(r.b.unit.stopTimes()); got != n {
			t.Fatalf("the reaper retried %d times inside actStopTimeout", got-n)
		}
		stuck.Lock()
		isStuck = false
		stuck.Unlock()
		r.clk.advance(actStopTimeout)
		r.a.mu.Lock()
		r.a.finishPendingStops()
		r.a.mu.Unlock()
		waitFor(t, "the reaper's proof", func() bool { return r.record() == nil })
		waitFor(t, "the pin to go", func() bool { return !pinned(t, r.a, r.rt.Host, "v2") })
	})
}

func TestReleaseLeaseLossRacesExit(t *testing.T) {
	shrinkRelease(t, 200*time.Millisecond, time.Hour)
	for i := 0; i < 20; i++ {
		r := newReleaseRig(t)
		r.held = newOwnedLease(time.Now().Add(time.Hour), false)
		// The settle ends only once the loss has landed: whichever of the
		// two reached runRelease first, the lease is gone by its verdict.
		r.b.unit.settle = func(int) error { <-r.held.Lost(); return nil }
		ch := r.run(context.Background())
		r.waitStarted(t)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); r.held.lose(lease.ErrLost) }()
		go func() { defer wg.Done(); r.b.unit.done("1", "0", "success") }()
		wg.Wait()
		res := wait(t, ch)
		if res.err == nil || !errors.Is(res.err, errSwapLeaseLost) || !errors.Is(res.err, errReleaseLeaseLost) {
			t.Fatalf("round %d: runRelease = %v, want the lease-loss error, never nil", i, res.err)
		}
		if n := len(r.b.unit.stopTimes()); n != 1 {
			t.Fatalf("round %d: %d settles, want one", i, n)
		}
	}
	// The renewal has failed but Lost has not closed yet, and the
	// supervisor's next read is an hour away: the unit's exit 0 is still
	// not a pass, since the box no longer holds the lease.
	r := newReleaseRig(t)
	failed := make(chan struct{})
	r.b.unit.settle = func(int) error { <-failed; return nil }
	ch := r.run(context.Background())
	r.waitStarted(t)
	r.b.unit.done("1", "0", "success")
	r.held.fail(lease.ErrLost)
	close(failed)
	res := wait(t, ch)
	if !errors.Is(res.err, errSwapLeaseLost) || !errors.Is(res.err, errReleaseLeaseLost) {
		t.Fatalf("a latched loss: runRelease = %v, want the lease-loss error, never nil", res.err)
	}
}

func TestReleasePollGoneIsNeverAPass(t *testing.T) {
	shrinkRelease(t, 200*time.Millisecond, time.Hour)
	transport := pollAnswer{err: errors.New("dial unix: connection refused")}
	gone := pollAnswer{st: instancectl.CmdStatus{State: instancectl.CmdGone, InvocationID: "other"}}
	running := pollAnswer{st: instancectl.CmdStatus{State: instancectl.CmdRunning, InvocationID: "inv-release"}}
	ok := pollAnswer{st: instancectl.CmdStatus{State: instancectl.CmdDone, InvocationID: "inv-release", Code: "1", Status: "0", Result: "success"}}
	for name, c := range map[string]struct {
		answers []pollAnswer
		pass    bool
	}{
		"gone":                         {[]pollAnswer{gone}, false},
		"a transport error, then gone": {[]pollAnswer{transport, gone}, false},
		"gone after it ran":            {[]pollAnswer{running, gone, ok}, false},
		"a transport error, then done": {[]pollAnswer{transport, running, ok}, true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newReleaseRig(t)
			for _, a := range c.answers {
				r.b.unit.answers <- a
			}
			ex, err := r.runNow(t)
			if c.pass {
				if err != nil {
					t.Fatalf("runRelease = %v; a transport error is never an exit", err)
				}
				return
			}
			if err == nil || !errors.Is(err, errReleaseVanished) || !ex {
				t.Fatalf("runRelease = %v, %v; want errReleaseVanished", ex, err)
			}
			if o := classifyRelease(err, false); o != releaseCancelled {
				t.Errorf("classified %v, want cancelled", o)
			}
			if len(r.events()) != 1 {
				t.Errorf("events %q, want C03 alone", r.events())
			}
			if n := len(r.b.unit.stopTimes()); n != 1 {
				t.Errorf("stopped %d times, want once", n)
			}
		})
	}
}

// A start that may have begun (a unit and an error): the unit is still
// stopped and proven, and the error is never the build's failure.
func TestReleaseStartThatMayHaveBegunIsSettled(t *testing.T) {
	r := newReleaseRig(t)
	r.b.startErr = errors.New("start release: unexpected EOF")
	ex, err := r.runNow(t)
	if !ex || err == nil || !strings.Contains(err.Error(), "unexpected EOF") {
		t.Fatalf("runRelease = %v, %v; want the start error, executed", ex, err)
	}
	if n := len(r.b.unit.stopTimes()); n != 1 {
		t.Errorf("stopped %d times, want once", n)
	}
	if o := classifyRelease(err, false); o != releaseRefused {
		t.Errorf("classified %v, want refused", o)
	}
	r.noRecord(t, "after the proof")

	// A refused start (no unit) removes the record; nothing is stopped.
	r = newReleaseRig(t)
	r.b.noUnit, r.b.startErr = true, refuseRootfs(fmt.Errorf("start release: %w", instancectl.ErrStagedImage))
	ex, err = r.runNow(t)
	if ex || !errors.Is(err, errRootfsRefused) {
		t.Fatalf("runRelease = %v, %v; want the refusal, not executed", ex, err)
	}
	if n := len(r.b.unit.stopTimes()); n != 0 {
		t.Errorf("stopped %d times", n)
	}
	r.noRecord(t, "after the refused start")
	if pinned(t, r.a, r.rt.Host, "v2") {
		t.Error("the generations file still names v2 after the refused start")
	}
}

// The caller's context ending (a fence, a stop, Shutdown) settles the unit
// and returns the context's error, with no result event.
func TestReleaseCallerContextEndsIt(t *testing.T) {
	r := newReleaseRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	ch := r.run(ctx)
	r.waitStarted(t)
	cancel()
	res := wait(t, ch)
	if !errors.Is(res.err, context.Canceled) || classifyRelease(res.err, false) != releaseCancelled {
		t.Fatalf("runRelease = %v, want context.Canceled (cancelled)", res.err)
	}
	if n := len(r.b.unit.stopTimes()); n != 1 {
		t.Errorf("stopped %d times, want once", n)
	}
	if len(r.events()) != 1 {
		t.Errorf("events %q, want C03 alone", r.events())
	}
	r.noRecord(t, "after the proof")
}

// INV-R3: every result has exactly one class, and only a ReleaseError is
// the build's failure.
func TestEveryReleaseResultIsClassified(t *testing.T) {
	t.Parallel()
	rerr := &ReleaseError{Build: "v2", Exit: 3}
	rows := []struct {
		name   string
		err    error
		record bool
		want   releaseOutcome
	}{
		{"nil", nil, false, releasePassed},
		{"a ReleaseError", rerr, false, releaseFailed},
		{"a wrapped ReleaseError", fmt.Errorf("swap: %w", rerr), false, releaseFailed},
		{"a timed-out ReleaseError", &ReleaseError{Build: "v2", TimedOut: true, Took: time.Minute}, false, releaseFailed},
		{"a signal's ReleaseError", &ReleaseError{Build: "v2", Signal: "9"}, false, releaseFailed},
		{"errReleaseUnproven", errReleaseUnproven, true, releaseUnproven},
		{"errReleaseUnproven after a lease trip", fmt.Errorf("%w: %w: %w (x)", errSwapLeaseLost, errReleaseLeaseLost, errReleaseUnproven), true, releaseUnproven},
		{"errReleaseOpen over another's record", errReleaseOpen, true, releaseRefused},
		{"errReleaseOpen, no record", errReleaseOpen, false, releaseRefused},
		{"errSwapBusy", errSwapBusy, false, releaseRefused},
		{"errSwapKind", errSwapKind, false, releaseRefused},
		{"errSwapLayout", errSwapLayout, false, releaseRefused},
		{"the lease lost", fmt.Errorf("%w: %w", errSwapLeaseLost, errReleaseLeaseLost), false, releaseCancelled},
		{"the lease's Err", fmt.Errorf("%w: %v", errSwapLeaseLost, lease.ErrLost), false, releaseCancelled},
		{"context.Canceled", context.Canceled, false, releaseCancelled},
		{"a stop of the owner", fmt.Errorf("%w: %v", context.Canceled, errSwapStopped), true, releaseCancelled},
		{"context.DeadlineExceeded", context.DeadlineExceeded, false, releaseCancelled},
		{"ErrFenced", ErrFenced, false, releaseCancelled},
		{"the vanished unit", errReleaseVanished, false, releaseCancelled},
		{"no exit recorded", errReleaseNoExit, false, releaseCancelled},
		{"errReleaseNoLease (marked)", refuseRootfs(errReleaseNoLease), false, releaseRefused},
		{"a Processes refusal", refuseRootfs(errNoStagedManifest), false, releaseRefused},
		{"root's ErrStagedImage (marked)", refuseRootfs(fmt.Errorf("start release: %w", instancectl.ErrStagedImage)), false, releaseRefused},
		{"root's ErrStartRefused (marked)", refuseRootfs(fmt.Errorf("start release: %w", instancectl.ErrStartRefused)), false, releaseRefused},
		{"errStagedBuildNotPublished", errStagedBuildNotPublished, false, releaseRefused},
		{"launchRefused", launchRefused{errors.New("the exec gate said no")}, false, releaseRefused},
		{"errBuildStateUnwritten", fmt.Errorf("%w: x", errBuildStateUnwritten), false, releaseRefused},
		{"superseded", errSwapSuperseded, false, releaseRefused},
		{"shutdown", errSwapShutdown, false, releaseRefused},
		{"an unknown error with a record", errors.New("start release: unexpected EOF"), true, releaseUnproven},
		{"an unknown error with no record", errors.New("start release: unexpected EOF"), false, releaseRefused},
	}
	for _, c := range rows {
		got := classifyRelease(c.err, c.record)
		if got != c.want {
			t.Errorf("%s: classifyRelease = %v, want %v", c.name, got, c.want)
		}
		var re *ReleaseError
		if got == releaseFailed && !errors.As(c.err, &re) {
			t.Errorf("%s: failed without a ReleaseError", c.name)
		}
		if got < releasePassed || got > releaseCancelled {
			t.Errorf("%s: outcome %d is not one of the five", c.name, got)
		}
	}
	// A release result that holds the host is never the resident's failure.
	for name, err := range map[string]error{
		"errReleaseOpen":             errReleaseOpen,
		"errReleaseNoLease (marked)": refuseRootfs(errReleaseNoLease),
		"errReleaseUnproven":         errReleaseUnproven,
	} {
		if residentFailure(err) {
			t.Errorf("%s: residentFailure = true", name)
		}
	}
	// Resident accounting (R1c): a release's own result counts toward the
	// resident's backoff only when classifyRelease reads it as failed,
	// bare or inside a wake's error.
	for _, c := range []struct {
		name string
		err  error
		want releaseOutcome
	}{
		{"a ReleaseError", rerr, releaseFailed},
		{"a timed-out ReleaseError", &ReleaseError{Build: "v2", TimedOut: true, Took: time.Minute}, releaseFailed},
		{"a signal's ReleaseError", &ReleaseError{Build: "v2", Signal: "9"}, releaseFailed},
		{"errReleaseUnproven", errReleaseUnproven, releaseUnproven},
		{"errReleaseUnproven after a lease trip", fmt.Errorf("%w: %w: %w (x)", errSwapLeaseLost, errReleaseLeaseLost, errReleaseUnproven), releaseUnproven},
		{"errReleaseOpen", errReleaseOpen, releaseRefused},
		{"errReleaseNoLease (marked)", refuseRootfs(errReleaseNoLease), releaseRefused},
		{"errReleaseNoLease (bare)", errReleaseNoLease, releaseRefused},
		{"the lease lost", fmt.Errorf("%w: %w", errSwapLeaseLost, errReleaseLeaseLost), releaseCancelled},
		{"the vanished unit", errReleaseVanished, releaseCancelled},
		{"no exit recorded", errReleaseNoExit, releaseCancelled},
	} {
		if !isReleaseResult(c.err) {
			t.Errorf("%s: not read as a release's result", c.name)
		}
		for _, err := range []error{c.err, fmt.Errorf("start shop.example.com: %w", c.err)} {
			if got := classifyRelease(err, false); got != c.want {
				t.Errorf("%s: classifyRelease = %v, want %v", c.name, got, c.want)
			}
			if got, want := residentFailure(err), c.want == releaseFailed; got != want {
				t.Errorf("%s (%v): residentFailure = %v, want %v", c.name, err, got, want)
			}
		}
	}
	if residentFailure(nil) {
		t.Error("a passed release counts as a resident failure")
	}
	// The wake sites (R3): a hold's pinned wake and a planned first wake
	// read every result the same way. Only a failure is the hold's
	// SwapDown and B's recorded failure; every other result abandons the
	// hold and records nothing of B, with execution as the release left it.
	a := New(Config{Bucket: "test-bucket"}, &fakeBackend{}, nil)
	boot := release.StagedIdentity{Version: "v2", StagedPath: "/opt/carlos/versions/v2/app", Digest: "bb22"}
	rt := testRoute("shop.example.com")
	rt.Runtime = registry.RuntimeRootfsV1
	for _, c := range rows {
		if c.err == nil {
			continue
		}
		failed := c.want == releaseFailed
		executed := c.want != releaseRefused
		if ho := holdOf(c.err, executed, c.record); (ho.Outcome == SwapDown) != failed || ho.Outcome == SwapDone || ho.Executed != executed {
			t.Errorf("%s, a hold: %+v; want down only for a failure, executed %v", c.name, ho, executed)
		}
		w := &wokenInstance{stopOutcome: &stopObservation{}}
		plan := WakePlan{Boot: boot, Mode: ModeOverlap, FirstWake: true}
		_, _, _, err := a.spawnPlannedRelease(context.Background(), &actEntry{host: rt.Host}, rt, plan, w, nil, false, executed, c.err)
		if err == nil || (w.failed != nil) != failed || w.fellBack || w.bootRan != (executed || failed) {
			t.Errorf("%s, a planned first wake: err %v, failed %v, fellBack %v, bootRan %v; want B failed only for a failure, ran %v",
				c.name, err, w.failed != nil, w.fellBack, w.bootRan, executed || failed)
		}
	}
}

// What a member reads for a failed wake that carries a release result
// [pf R0.9]: a ReleaseError's approved text whole; an unproven or open
// release, the fence's existing text, never the diagnostic.
func TestReleaseMemberWords(t *testing.T) {
	t.Parallel()
	rerr := &ReleaseError{Build: "v2", Exit: 3}
	if got, want := memberSafeWakeReason(fmt.Errorf("start shop.example.com: %w", rerr)), "wake failed: "+fmt.Sprintf(rolloutwords.EventReleaseFailed, "v2", 3); got != want {
		t.Errorf("a ReleaseError reads %q, want %q", got, want)
	}
	timedOut := &ReleaseError{Build: "v2", TimedOut: true, Took: 10 * time.Minute}
	if got, want := memberSafeWakeReason(timedOut), "wake failed: "+fmt.Sprintf(rolloutwords.EventReleaseTimedOut, "v2", "10m0s"); got != want {
		t.Errorf("a timeout reads %q, want %q", got, want)
	}
	fence := memberSafeWakeReason(ErrFenced)
	for name, err := range map[string]error{
		"errReleaseUnproven": fmt.Errorf("%w: processes remained", errReleaseUnproven),
		"errReleaseOpen":     errReleaseOpen,
	} {
		if got := memberSafeWakeReason(err); got != fence {
			t.Errorf("%s reads %q, want the fence's %q", name, got, fence)
		}
	}
}

// --- R1c: every consumer reads the record; Shutdown drains it ----------------

// releaseCmdFake is cmdFakeBackend (a nested layout and the run seam) with
// releaseFake's release seam and process read on the same fakeBackend, so
// one Service has an awake instance, its runs and its release.
type releaseCmdFake struct {
	*cmdFakeBackend
	rel *releaseFake
}

func (b *releaseCmdFake) Processes(rt registry.Route, id release.StagedIdentity) (map[string]release.Process, error) {
	return b.rel.Processes(rt, id)
}

func (b *releaseCmdFake) ReleaseEnv(ctx context.Context, rt registry.Route) (map[string]string, error) {
	return b.rel.ReleaseEnv(ctx, rt)
}

func (b *releaseCmdFake) StartRelease(ctx context.Context, rt registry.Route, id release.StagedIdentity, env map[string]string, out io.Writer) (CmdUnit, error) {
	return b.rel.StartRelease(ctx, rt, id, env, out)
}

var (
	_ ReleaseBackend = (*releaseCmdFake)(nil)
	_ ProcessReader  = (*releaseCmdFake)(nil)
	_ CmdBackend     = (*releaseCmdFake)(nil)
)

// consumerRig is a Service over releaseCmdFake with shop.example.com woken
// through the ordinary path (a process, a replica, the lease), so every
// stop path, the sweep and RunCmd act on a real entry. rrt is the same row
// as a release reads it: rootfs, good on v1, with v2 staged.
type consumerRig struct {
	a    *Service
	cb   *cmdFakeBackend
	rel  *releaseFake
	clk  *fakeClock
	sink *rootfsSink
	rt   registry.Route
	rrt  registry.Route
	e    *actEntry
	id   release.StagedIdentity
	held *ownedLease
}

func newConsumerRig(t *testing.T, gens bool) *consumerRig {
	t.Helper()
	fb := &fakeBackend{layoutFn: func(registry.Route) (Layout, string) { return LayoutNested, "" }}
	cb := &cmdFakeBackend{fakeBackend: fb}
	cb.unit = &fakeCmdUnit{rep: fb.lastRep}
	rel := &releaseFake{fakeBackend: fb, procs: releaseDeclared(), unit: newReleaseUnit(), started: make(chan struct{})}
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	a := New(Config{Bucket: "test-bucket", Idle: time.Hour}, &releaseCmdFake{cmdFakeBackend: cb, rel: rel}, reg)
	a.now = clk.now
	a.gens = gens
	sink := &rootfsSink{}
	a.Logs = sink
	a.GenerationsFile = filepath.Join(t.TempDir(), "generations.json")
	rt := testRoute("shop.example.com")
	arrangeAwake(t, a, rt)
	a.mu.Lock()
	e := a.entries[rt.Host]
	a.mu.Unlock()
	rrt := rt
	rrt.Runtime, rrt.App, rrt.Account, rrt.Version = registry.RuntimeRootfsV1, "shop", "acme", "v1"
	rrt.GoodVersion, rrt.GoodDigest = "v1", "aa11"
	id := release.StagedIdentity{Version: "v2", StagedPath: filepath.Join(t.TempDir(), "v2", "rootfs.squashfs"), Digest: "bb22"}
	return &consumerRig{a: a, cb: cb, rel: rel, clk: clk, sink: sink, rt: rt, rrt: rrt, e: e, id: id,
		held: newOwnedLease(time.Now().Add(time.Hour), false)}
}

// gate is the site's ownership gate: the entry is still the host's and
// awake.
func (r *consumerRig) gate() error {
	r.a.mu.Lock()
	defer r.a.mu.Unlock()
	if r.a.entries[r.rt.Host] != r.e || r.e.state != actAwake {
		return errSwapSuperseded
	}
	return nil
}

// start runs a release for the entry in the background and waits for its
// unit to start; its result arrives on the channel.
func (r *consumerRig) start(t *testing.T, ctx context.Context) <-chan releaseResult {
	t.Helper()
	ch := make(chan releaseResult, 1)
	go func() {
		ex, err := r.a.runRelease(ctx, r.e, r.rrt, r.id, r.held, r.gate)
		ch <- releaseResult{ex, err}
	}()
	select {
	case <-r.rel.started:
	case res := <-ch:
		t.Fatalf("runRelease returned before its start: %v, %v", res.executed, res.err)
	case <-time.After(10 * time.Second):
		t.Fatal("StartRelease was never called")
	}
	return ch
}

// endRun stops and releases a run, its unit proven settled.
func endRun(t *testing.T, h CmdHandle) {
	t.Helper()
	if err := h.Stop(context.Background()); err != nil {
		t.Fatalf("the run's stop: %v", err)
	}
	h.Release()
}

// fresh gives the fake a new unit and start signal, for a second release.
func (r *consumerRig) fresh() {
	r.rel.rmu.Lock()
	r.rel.unit, r.rel.started = newReleaseUnit(), make(chan struct{})
	r.rel.rmu.Unlock()
}

func (r *consumerRig) record() *releaseOp {
	r.a.mu.Lock()
	defer r.a.mu.Unlock()
	return r.a.releaseOps[r.rt.Host]
}

// awake reports whether the entry is still the host's, awake, and asked to
// stop by nothing.
func (r *consumerRig) awake() bool {
	r.a.mu.Lock()
	defer r.a.mu.Unlock()
	return r.a.entries[r.rt.Host] == r.e && r.e.state == actAwake && r.e.stopWhy == ""
}

// pendingStop reports whether the entry is still the host's, stopping with
// its stop pending.
func (r *consumerRig) pendingStop() bool {
	r.a.mu.Lock()
	defer r.a.mu.Unlock()
	return r.a.entries[r.rt.Host] == r.e && r.e.state == actStopping && r.e.pendingStop
}

// sweepUntilGone sweeps until the entry's pending stop has finished (a
// sweep skips an entry whose last proof is still in flight).
func (r *consumerRig) sweepUntilGone(t *testing.T) {
	t.Helper()
	for i := 0; i < 100 && r.a.entryCount() > 0; i++ {
		r.a.sweepOnce()
		time.Sleep(20 * time.Millisecond)
	}
	waitFor(t, "the stop to finish", func() bool { return r.a.entryCount() == 0 })
}

// sweepPass runs finishPendingStops as the sweep and Shutdown run it.
func (r *consumerRig) sweepPass() {
	r.a.mu.Lock()
	r.a.finishPendingStops()
	r.a.mu.Unlock()
}

// stuckUnit makes every settle of u fail until the returned func is called.
func stuckUnit(u *releaseUnit) (unstick func()) {
	var mu sync.Mutex
	stuck := true
	u.mu.Lock()
	u.settle = func(int) error {
		mu.Lock()
		defer mu.Unlock()
		if stuck {
			return errors.New("processes remained in the unit's cgroup")
		}
		return nil
	}
	u.mu.Unlock()
	return func() {
		mu.Lock()
		stuck = false
		mu.Unlock()
	}
}

// INV-R1: with a record for the host, every consumer of "is a release
// running or unproven here" reads the record, and proceeds once it is
// proven gone.
func TestReleaseOpConsumersReadTheRecord(t *testing.T) {
	t.Run("a run and a second release", func(t *testing.T) {
		r := newConsumerRig(t, false)
		ch := r.start(t, context.Background())
		if _, err := r.a.RunCmd(context.Background(), r.rt, CmdSpec{RunID: "run_a"}); !errors.Is(err, ErrCmdBusy) {
			t.Fatalf("RunCmd during a release = %v, want ErrCmdBusy", err)
		}
		if r.cb.cmdStarts != 0 {
			t.Fatal("a run started its unit beside a release")
		}
		if _, err := r.a.runRelease(context.Background(), r.e, r.rrt, r.id, r.held, r.gate); !errors.Is(err, errReleaseOpen) {
			t.Fatalf("a second release = %v, want errReleaseOpen", err)
		}
		if n := r.rel.startCount(); n != 1 {
			t.Fatalf("%d release starts, want 1", n)
		}
		if !pinned(t, r.a, r.rt.Host, "v2") {
			t.Fatal("the generations file does not name the release's build")
		}
		r.rel.unit.done("1", "0", "success")
		if res := wait(t, ch); res.err != nil {
			t.Fatalf("the release = %v", res.err)
		}
		// Proven: each proceeds.
		if pinned(t, r.a, r.rt.Host, "v2") {
			t.Fatal("the pin outlived the record")
		}
		h, err := r.a.RunCmd(context.Background(), r.rt, CmdSpec{RunID: "run_b"})
		if err != nil {
			t.Fatalf("RunCmd after the proof = %v", err)
		}
		endRun(t, h)
		r.fresh()
		ch = r.start(t, context.Background())
		r.rel.unit.done("1", "0", "success")
		if res := wait(t, ch); res.err != nil {
			t.Fatalf("a release after the proof = %v", res.err)
		}
	})

	// The sweep's three stops of an awake owner: deferred while the record
	// is open, taken on the first sweep after it goes.
	for _, arm := range []struct {
		name    string
		install func(r *consumerRig)
	}{
		{"idle", func(r *consumerRig) { r.clk.advance(2 * time.Hour) }},
		{"the awake ceiling", func(r *consumerRig) {
			r.a.SetMaxRunFor(func(registry.Route) time.Duration { return time.Minute })
			r.clk.advance(2 * time.Minute)
		}},
		{"plan-disabled", func(r *consumerRig) { r.a.SetDisabledFor(func(registry.Route) bool { return true }) }},
	} {
		t.Run("the sweep: "+arm.name, func(t *testing.T) {
			r := newConsumerRig(t, false)
			ch := r.start(t, context.Background())
			arm.install(r)
			r.a.sweepOnce()
			if !r.awake() {
				t.Fatalf("the sweep stopped the owner of an open release (stopWhy %q)", r.a.stopWhyOf(r.rt.Host))
			}
			r.rel.unit.done("1", "0", "success")
			if res := wait(t, ch); res.err != nil {
				t.Fatalf("the release = %v", res.err)
			}
			r.a.sweepOnce()
			if r.awake() {
				t.Fatal("the first sweep after the proof did not stop the owner")
			}
			waitFor(t, "the stop", func() bool { return r.a.entryCount() == 0 })
		})
	}

	// A stop of the owner keeps its lease while the record is open:
	// releasable is false and finishStop keeps the stop pending, with the
	// replica open, under either generations setting.
	for _, gens := range []bool{false, true} {
		t.Run(fmt.Sprintf("a stop of the owner, gens %v", gens), func(t *testing.T) {
			r := newConsumerRig(t, gens)
			unstick := stuckUnit(r.rel.unit)
			ch := r.start(t, context.Background())
			rep := r.cb.lastRep()
			r.a.Bounce(r.rt.Host)
			res := wait(t, ch)
			if !errors.Is(res.err, errReleaseUnproven) {
				t.Fatalf("the release = %v, want errReleaseUnproven", res.err)
			}
			waitFor(t, "the stop to be kept pending", r.pendingStop)
			if r.a.releasable(r.e) {
				t.Fatal("releasable is true with the record open")
			}
			for i := 0; i < 3; i++ {
				r.a.sweepOnce()
			}
			time.Sleep(50 * time.Millisecond)
			if !r.pendingStop() || rep.isClosed() {
				t.Fatalf("the stop finished over an open record (pending %v, replica closed %v)", r.pendingStop(), rep.isClosed())
			}
			unstick()
			r.clk.advance(actStopTimeout)
			r.a.sweepOnce()
			waitFor(t, "the reaper's proof", func() bool { return r.record() == nil })
			r.sweepUntilGone(t)
			if !rep.isClosed() {
				t.Fatal("the replica was not closed after the proof")
			}
		})
	}

	// The owner gone (R3's failed wake leaves owner nil): a wake of the
	// host, the resident tick and a fence are refused while the record is
	// open, before any lease; once it is proven the host wakes.
	t.Run("the owner gone", func(t *testing.T) {
		r := newConsumerRig(t, true)
		unstick := stuckUnit(r.rel.unit)
		ctx, cancel := context.WithCancel(context.Background())
		ch := r.start(t, ctx)
		cancel()
		if res := wait(t, ch); !errors.Is(res.err, errReleaseUnproven) {
			t.Fatalf("the release = %v, want errReleaseUnproven", res.err)
		}
		r.a.mu.Lock()
		delete(r.a.entries, r.rt.Host)
		r.a.releaseOps[r.rt.Host].owner = nil
		r.a.rememberStopLocked(r.rt.Host, &stopObservation{mainStop: true, mainExited: true, sidecarStop: true, sidecarExited: true, replicaClosed: true, leaseReleased: true})
		r.a.mu.Unlock()
		acquires := r.cb.acquireCount()

		w := httptest.NewRecorder()
		r.a.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://"+r.rt.Host+"/", nil), r.rt, okHandler())
		if w.Code == http.StatusOK {
			t.Fatal("a request woke the host over an open release record")
		}
		if _, err := r.a.beginRequest(context.Background(), r.rt); !errors.Is(err, errWakeUnproven) {
			t.Fatalf("a wake of the host = %v, want errWakeUnproven", err)
		}
		fctx, fcancel := context.WithTimeout(context.Background(), 5*time.Second)
		if _, err := r.a.FenceAndStop(fctx, r.rt.Host, 1); !errors.Is(err, ErrStopUnproven) {
			t.Errorf("a fence over an open release record = %v, want ErrStopUnproven", err)
		}
		fcancel()
		r.a.LiftFence(r.rt.Host, 1)
		armRootfsForTest(r.a)
		r.a.residentJitter = func() float64 { return 0 }
		res := residentRoute(r.rt.Host)
		r.a.residentLister = &fakeResidents{routes: []registry.Route{res}}
		var reserved atomic.Int32
		r.a.residentGatesPassed = func(string) { reserved.Add(1) }
		tickSettled(t, r.a)
		if r.a.hasEntry(r.rt.Host) || reserved.Load() != 0 {
			t.Fatalf("the resident tick reserved the host %d times over an open release record", reserved.Load())
		}
		if got := r.cb.acquireCount(); got != acquires {
			t.Fatalf("%d lease acquires over an open release record", got-acquires)
		}

		unstick()
		r.clk.advance(actStopTimeout)
		r.sweepPass()
		waitFor(t, "the reaper's proof", func() bool { return r.record() == nil })
		// The wake after the proof starts from a staged identity (a rootfs
		// row with none refuses, R3 [pf R3.6]) of a build that declares no
		// release, so it starts web at once.
		startsFromStagedIdentity(r.cb.fakeBackend)
		r.rel.rmu.Lock()
		r.rel.procs = map[string]release.Process{release.ProcessWeb: {Command: []string{"/app/serve"}}}
		r.rel.rmu.Unlock()
		tickSettled(t, r.a)
		if r.a.awakeEntry(r.rt.Host) == nil {
			t.Fatal("the resident tick did not start the host after the proof")
		}
		if got := r.cb.acquireCount(); got != acquires+1 {
			t.Fatalf("%d lease acquires after the proof, want 1", got-acquires)
		}
	})

	// A claims-on wake asks the same record at its head.
	t.Run("a claimed wake", func(t *testing.T) {
		read := false
		a := &Service{cfg: Config{HostWrites: hostwrite.Config{Enabled: true}, Claims: &ClaimRuntime{Box: "box",
			Read: func(context.Context, string) (hostclaim.Observed, error) {
				read = true
				return claimedObs("x.example"), nil
			},
			StopForeign: func(context.Context, string) error { return nil }}}}
		a.releaseOps = map[string]*releaseOp{"x.example": {host: "x.example"}}
		e := &actEntry{host: "x.example", route: registry.Route{Host: "x.example", Kind: "instance"}}
		if _, err := a.doClaimWake(context.Background(), e); !errors.Is(err, errWakeUnproven) {
			t.Fatalf("doClaimWake = %v, want errWakeUnproven", err)
		}
		if read {
			t.Fatal("the claim was read for a host with an open release record")
		}
	})

	// A rootfs worker's start (Group W, [pf W0.1]): a restart is refused
	// while the host's record exists, asking root nothing, and starts on
	// the first tick after the record is gone.
	t.Run("a worker start", func(t *testing.T) {
		r := newWorkerRig(t, workerHost(), "jobs")
		r.wake(t)
		r.b.lastWorker(t, "jobs").exit("exited", "1")
		r.tick(t)
		openReleaseRecord(r.a, r.host)
		r.clk.advance(sidecarRestartMax)
		r.tick(t)
		if n := len(r.b.workers("jobs")); n != 1 {
			t.Fatalf("root was asked for %d worker starts over an open release record", n-1)
		}
		r.a.mu.Lock()
		delete(r.a.releaseOps, r.host)
		r.a.mu.Unlock()
		r.clk.advance(sidecarRestartMax)
		r.tick(t)
		if n := len(r.b.workers("jobs")); n != 2 {
			t.Fatalf("%d worker starts after the record went, want 1", n-1)
		}
	})
}

// INV-R2: an unproven release of an awake incumbent, whose owner never
// stops, is retried by the sweep's pass alone, and once proven its pin
// goes and the host takes a release and a run again.
func TestUnprovenReleaseOnAnAwakeIncumbentIsRetried(t *testing.T) {
	r := newConsumerRig(t, true)
	unstick := stuckUnit(r.rel.unit)
	ch := r.start(t, context.Background())
	r.rel.unit.done("1", "0", "success")
	res := wait(t, ch)
	if !errors.Is(res.err, errReleaseUnproven) || classifyRelease(res.err, true) != releaseUnproven {
		t.Fatalf("the release = %v, want errReleaseUnproven", res.err)
	}
	op := r.record()
	if op == nil {
		t.Fatal("the record went with its unit unproven")
	}
	r.a.mu.Lock()
	state := op.state
	r.a.mu.Unlock()
	if state != releaseNotProven || !r.awake() {
		t.Fatalf("state %d, owner awake %v; want releaseNotProven beside an awake owner", state, r.awake())
	}
	// The sweep's pass is its one retrier, at most every actStopTimeout.
	n := len(r.rel.unit.stopTimes())
	r.a.sweepOnce()
	time.Sleep(50 * time.Millisecond)
	if got := len(r.rel.unit.stopTimes()); got != n {
		t.Fatalf("the sweep's pass made %d settle attempts inside actStopTimeout", got-n)
	}
	r.clk.advance(actStopTimeout)
	r.a.sweepOnce()
	waitFor(t, "the sweep's retry", func() bool { return len(r.rel.unit.stopTimes()) == n+1 })
	if !pinned(t, r.a, r.rt.Host, "v2") {
		t.Fatal("the pin went with the unit unproven")
	}
	if _, err := r.a.RunCmd(context.Background(), r.rt, CmdSpec{RunID: "run_a"}); !errors.Is(err, ErrCmdBusy) {
		t.Fatalf("RunCmd over an unproven release = %v, want ErrCmdBusy", err)
	}
	unstick()
	r.clk.advance(actStopTimeout)
	r.a.sweepOnce()
	waitFor(t, "the reaper's proof", func() bool { return r.record() == nil })
	waitFor(t, "the pin to leave the file", func() bool { return !pinned(t, r.a, r.rt.Host, "v2") })
	if !r.awake() {
		t.Fatal("the owner was stopped")
	}
	r.a.mu.Lock()
	history := r.a.stopHistory[r.rt.Host]
	r.a.mu.Unlock()
	if history != nil {
		t.Errorf("the proof of an owned record wrote a stop history %+v over the live owner", history)
	}
	h, err := r.a.RunCmd(context.Background(), r.rt, CmdSpec{RunID: "run_b"})
	if err != nil {
		t.Fatalf("RunCmd after the proof = %v", err)
	}
	endRun(t, h)
	r.fresh()
	ch = r.start(t, context.Background())
	r.rel.unit.done("1", "0", "success")
	if res := wait(t, ch); res.err != nil {
		t.Fatalf("a release after the proof = %v", res.err)
	}
}

// captureLockedLog sends the package log to a buffer goroutines may write
// to, for one test. Not parallel.
func captureLockedLog(t *testing.T) *lockedBuffer {
	t.Helper()
	buf := &lockedBuffer{}
	log.SetOutput(buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return buf
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// shutdownIn runs Shutdown with budget in the background; the channel
// closes when it returns.
func shutdownIn(a *Service, budget time.Duration) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), budget)
		defer cancel()
		a.Shutdown(ctx)
		close(done)
	}()
	return done
}

func returned(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// INV-R2: Shutdown runs the one retry path until every record is proven or
// its budget ends, and names each record it leaves.
func TestShutdownDrainsReleaseOps(t *testing.T) {
	// orphan leaves the rig's record ownerless (R3's failed wake), its
	// entry gone and its lease owed.
	orphan := func(t *testing.T, r *consumerRig) (unstick func(), owed *fakeLease) {
		t.Helper()
		unstick = stuckUnit(r.rel.unit)
		ctx, cancel := context.WithCancel(context.Background())
		ch := r.start(t, ctx)
		cancel()
		if res := wait(t, ch); !errors.Is(res.err, errReleaseUnproven) {
			t.Fatalf("the release = %v, want errReleaseUnproven", res.err)
		}
		owed = &fakeLease{b: r.cb.fakeBackend}
		r.a.mu.Lock()
		delete(r.a.entries, r.rt.Host)
		op := r.a.releaseOps[r.rt.Host]
		op.owner, op.owed = nil, owed
		r.a.mu.Unlock()
		return unstick, owed
	}

	// Astra R1 P1: the record stays the host's obligation until its
	// cleanup is done. A lease return that blocks after the proof keeps
	// Shutdown waiting and a fence refused; a failed one hands the
	// obligation to owedReleases with no gap.
	t.Run("the lease's return blocks after the proof", func(t *testing.T) {
		r := newConsumerRig(t, true)
		unstick, _ := orphan(t, r)
		gl := newGatedLease(nil)
		r.a.mu.Lock()
		r.a.releaseOps[r.rt.Host].owed = gl
		r.a.rememberStopLocked(r.rt.Host, &stopObservation{mainStop: true, mainExited: true, sidecarStop: true, sidecarExited: true, replicaClosed: true, leaseReleased: true})
		r.a.mu.Unlock()
		unstick()
		r.clk.advance(actStopTimeout)
		done := shutdownIn(r.a, 10*time.Second)
		select {
		case <-gl.entered:
		case <-time.After(5 * time.Second):
			t.Fatal("the proven record's lease was never given back")
		}
		time.Sleep(300 * time.Millisecond)
		if returned(done) {
			t.Fatal("Shutdown returned while the proven record's lease return was in flight")
		}
		if r.record() == nil {
			t.Fatal("the record went before its lease was given back")
		}
		fctx, fcancel := context.WithTimeout(context.Background(), 2*time.Second)
		if _, err := r.a.FenceAndStop(fctx, r.rt.Host, 1); !errors.Is(err, ErrStopUnproven) {
			t.Errorf("a fence during the lease return = %v, want ErrStopUnproven", err)
		}
		fcancel()
		r.a.LiftFence(r.rt.Host, 1)
		close(gl.gate)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("Shutdown did not return once the lease was given back")
		}
		r.a.mu.Lock()
		history := r.a.stopHistory[r.rt.Host]
		left := r.a.releaseOps[r.rt.Host]
		r.a.mu.Unlock()
		if left != nil || history == nil || !history.uncertain || !history.leaseReleased {
			t.Fatalf("record %v, history %+v; want the record gone over an uncertain history with the lease released", left, history)
		}
	})

	t.Run("a failed lease return is handed to owedReleases", func(t *testing.T) {
		r := newConsumerRig(t, true)
		unstick, _ := orphan(t, r)
		gl := newGatedLease(errors.New("store: DeleteObject timed out"))
		gl.setRetryErr(errors.New("store: DeleteObject timed out"))
		r.a.mu.Lock()
		r.a.releaseOps[r.rt.Host].owed = gl
		r.a.rememberStopLocked(r.rt.Host, &stopObservation{mainStop: true, mainExited: true, sidecarStop: true, sidecarExited: true, replicaClosed: true, leaseReleased: true})
		r.a.mu.Unlock()
		// Watch the obligation the whole way: the record, or the owed
		// release over an uncertain history.
		var gap atomic.Bool
		stop := make(chan struct{})
		watched := make(chan struct{})
		go func() {
			defer close(watched)
			for {
				r.a.mu.Lock()
				owed := false
				for o := range r.a.owedReleases {
					owed = owed || o.host == r.rt.Host
				}
				h := r.a.stopHistory[r.rt.Host]
				if r.a.releaseOps[r.rt.Host] == nil && (!owed || h == nil || !h.uncertain) {
					gap.Store(true)
				}
				r.a.mu.Unlock()
				select {
				case <-stop:
					return
				default:
				}
			}
		}()
		unstick()
		r.clk.advance(actStopTimeout)
		r.sweepPass()
		select {
		case <-gl.entered:
		case <-time.After(5 * time.Second):
			t.Fatal("the proven record's lease was never given back")
		}
		close(gl.gate)
		waitFor(t, "the record to go", func() bool { return r.record() == nil })
		close(stop)
		<-watched
		if gap.Load() {
			t.Fatal("the obligation had a gap: no record and no owed release over an uncertain history")
		}
		r.a.mu.Lock()
		history := r.a.stopHistory[r.rt.Host]
		r.a.mu.Unlock()
		if history == nil || !history.uncertain || history.leaseReleased {
			t.Fatalf("history %+v; want uncertain with the lease not released", history)
		}
		// Shutdown now waits on the owed release, and returns once its
		// retry lands.
		done := shutdownIn(r.a, 10*time.Second)
		time.Sleep(300 * time.Millisecond)
		if returned(done) {
			t.Fatal("Shutdown returned with the lease release still owed")
		}
		gl.setRetryErr(nil)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("Shutdown did not return once the retry landed")
		}
	})

	t.Run("an ownerless record with an owed lease", func(t *testing.T) {
		r := newConsumerRig(t, true)
		unstick, _ := orphan(t, r)
		releases := r.cb.releaseCount()
		tries := len(r.rel.unit.stopTimes())
		r.clk.advance(actStopTimeout)
		done := shutdownIn(r.a, 10*time.Second)
		waitFor(t, "Shutdown's pass to retry the settle", func() bool { return len(r.rel.unit.stopTimes()) > tries })
		time.Sleep(300 * time.Millisecond)
		if returned(done) {
			t.Fatal("Shutdown returned with the record unproven inside its budget")
		}
		unstick()
		r.clk.advance(actStopTimeout)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("Shutdown did not return once the record could be proven")
		}
		if r.record() != nil {
			t.Fatal("Shutdown returned with the record left")
		}
		if got := r.cb.releaseCount(); got != releases+1 {
			t.Fatalf("%d lease releases, want the owed lease given back once", got-releases)
		}
		r.a.mu.Lock()
		history := r.a.stopHistory[r.rt.Host]
		r.a.mu.Unlock()
		if history == nil || !history.uncertain {
			t.Errorf("stop history %+v, want the uncertainty kept", history)
		}
	})

	t.Run("a stopping incumbent", func(t *testing.T) {
		r := newConsumerRig(t, true)
		unstick := stuckUnit(r.rel.unit)
		ch := r.start(t, context.Background())
		rep := r.cb.lastRep()
		var provenAtClose atomic.Bool
		rep.setOnClose(func() { provenAtClose.Store(r.record() == nil && r.rel.unit.isProven()) })
		done := shutdownIn(r.a, 10*time.Second)
		if res := wait(t, ch); !errors.Is(res.err, errReleaseUnproven) || classifyRelease(res.err, true) != releaseUnproven {
			t.Fatalf("the release = %v, want errReleaseUnproven", res.err)
		}
		time.Sleep(300 * time.Millisecond)
		if returned(done) || rep.isClosed() {
			t.Fatalf("Shutdown returned %v, replica closed %v, with the release unproven", returned(done), rep.isClosed())
		}
		unstick()
		r.clk.advance(actStopTimeout)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("Shutdown did not return once the release was proven")
		}
		if !rep.isClosed() || !provenAtClose.Load() {
			t.Fatalf("replica closed %v, the release proven at its close %v", rep.isClosed(), provenAtClose.Load())
		}
	})

	t.Run("still unproven at the deadline", func(t *testing.T) {
		r := newConsumerRig(t, true)
		orphan(t, r)
		buf := captureLockedLog(t)
		select {
		case <-shutdownIn(r.a, 300*time.Millisecond):
		case <-time.After(5 * time.Second):
			t.Fatal("Shutdown outlived its budget")
		}
		if r.record() == nil {
			t.Fatal("the record went unproven")
		}
		out := buf.String()
		if !strings.Contains(out, "release command(s) not proven stopped") || !strings.Contains(out, "shop.example.com (build v2)") {
			t.Fatalf("the exit log does not name the record:\n%s", out)
		}
	})
}

func (u *releaseUnit) isProven() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.proven
}

// A stop of the owner while the release polls cancels it: its unit is
// stopped and proven before the replica closes, and a run asked for
// meanwhile starts no unit. Run with -race.
func TestStopSettlesARunningRelease(t *testing.T) {
	for _, gens := range []bool{false, true} {
		t.Run(fmt.Sprintf("gens %v", gens), func(t *testing.T) {
			r := newConsumerRig(t, gens)
			var omu sync.Mutex
			var order []string
			note := func(s string) {
				omu.Lock()
				order = append(order, s)
				omu.Unlock()
			}
			// The settle is held until the run has had its say, so the
			// record is open for the run's whole admission.
			hold := make(chan struct{})
			r.rel.unit.settle = func(int) error { <-hold; note("release settled"); return nil }
			ch := r.start(t, context.Background())
			rep := r.cb.lastRep()
			rep.setOnClose(func() { note("replica closed") })
			var wg sync.WaitGroup
			var runErr error
			wg.Add(2)
			go func() {
				defer wg.Done()
				ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
				defer cancel()
				_, runErr = r.a.RunCmd(ctx, r.rt, CmdSpec{RunID: "run_a"})
			}()
			go func() { defer wg.Done(); r.a.Bounce(r.rt.Host) }()
			wg.Wait()
			close(hold)
			res := wait(t, ch)
			if !errors.Is(res.err, context.Canceled) || classifyRelease(res.err, false) != releaseCancelled {
				t.Fatalf("the release = %v, want a cancellation", res.err)
			}
			if runErr == nil {
				t.Fatal("a run was admitted during the release")
			}
			if r.cb.cmdStarts != 0 {
				t.Fatal("a run started its unit during the release")
			}
			waitFor(t, "the record to go", func() bool { return r.record() == nil })
			r.sweepUntilGone(t)
			omu.Lock()
			got := slices.Clone(order)
			omu.Unlock()
			if want := []string{"release settled", "replica closed"}; !slices.Equal(got, want) {
				t.Fatalf("order %q, want %q", got, want)
			}
		})
	}
}

// gatedLease is a lease whose Release blocks until gate closes (entered
// closes as it is asked) and then answers err; RetryRelease answers the
// retry error set at the time.
type gatedLease struct {
	gate     chan struct{}
	entered  chan struct{}
	once     sync.Once
	err      error
	mu       sync.Mutex
	retryErr error
}

func newGatedLease(err error) *gatedLease {
	return &gatedLease{gate: make(chan struct{}), entered: make(chan struct{}), err: err}
}

func (l *gatedLease) Replicate(context.Context, string, time.Duration) (Rep, error) {
	return nil, errors.New("not used")
}

func (l *gatedLease) Release(ctx context.Context) error {
	l.once.Do(func() { close(l.entered) })
	select {
	case <-l.gate:
		return l.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *gatedLease) RetryRelease(context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.retryErr
}

func (l *gatedLease) setRetryErr(err error) {
	l.mu.Lock()
	l.retryErr = err
	l.mu.Unlock()
}

var _ releaseRetrier = (*gatedLease)(nil)
