//go:build linux

package host

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/groupadmission"
	"github.com/carlosframework/platform/internal/release"
)

// testFence is a fence fixture owned by this test's user.
func testFence(t *testing.T) fenceLocation {
	t.Helper()
	root := t.TempDir()
	if err := os.Chmod(root, 0755); err != nil {
		t.Fatal(err)
	}
	return fenceLocation{root: root, dir: filepath.Join(root, "carlos-group-fence"), owner: os.Geteuid()}
}

// The fence is on persistent storage (§25.15 R3.1, Task 7's reboot gap):
// /var/lib/carlos-group-fence, root's, so a member that reboots in the
// middle of a transaction comes back fenced. It is never under /run, a
// tmpfs a reboot empties. The production location is read and written
// from the real root, through the same protected-ancestor walk the
// fixtures below exercise; under a root laid out like a box (var/lib,
// 0755) the verb's install creates the directory 0755 and the file 0644,
// and a fresh location value (a new process after the reboot) reads it.
func TestStartFenceIsPersistent(t *testing.T) {
	want := fenceLocation{root: "/", dir: "/var/lib/carlos-group-fence", owner: 0}
	if groupStartFence != want || groupFenceDir != want.dir {
		t.Fatalf("production fence %+v (dir %q), want %+v", groupStartFence, groupFenceDir, want)
	}
	if strings.HasPrefix(groupFenceDir, "/run/") || strings.HasPrefix(groupFenceDir, "/tmp/") {
		t.Fatalf("fence dir %q is on a tmpfs", groupFenceDir)
	}
	root := t.TempDir()
	must(t, os.Chmod(root, 0755))
	must(t, os.MkdirAll(filepath.Join(root, "var", "lib"), 0755))
	rel, err := filepath.Rel("/", groupFenceDir)
	must(t, err)
	l := fenceLocation{root: root, dir: filepath.Join(root, rel), owner: os.Geteuid()}
	must(t, l.install("t1", time.Unix(100, 0)))
	if st, err := os.Stat(l.dir); err != nil || st.Mode().Perm() != 0755 {
		t.Fatalf("fence dir: %v %v, want 0755", st, err)
	}
	if st, err := os.Stat(filepath.Join(l.dir, groupFenceFile)); err != nil || st.Mode().Perm() != 0644 {
		t.Fatalf("fence file: %v %v, want 0644", st, err)
	}
	after := fenceLocation{root: root, dir: filepath.Join(root, rel), owner: os.Geteuid()}
	if s := after.read(); !s.Present || s.Err != nil || s.Transaction != "t1" {
		t.Fatalf("after a restart: %+v, want t1's fence", s)
	}
	must(t, after.remove("t1"))
}

func TestStartFenceInstallReadRemove(t *testing.T) {
	l := testFence(t)
	if s := l.read(); s.Present {
		t.Fatalf("no fence yet: %+v", s)
	}
	if err := l.remove("t1"); err != nil {
		t.Fatalf("removing no fence: %v", err)
	}
	if err := l.install("t1", time.Unix(100, 0)); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(l.dir, groupFenceFile))
	if err != nil || st.Mode().Perm() != 0644 {
		t.Fatalf("fence file: %v %v, want 0644", st, err)
	}
	if dst, _ := os.Stat(l.dir); dst.Mode().Perm() != 0755 {
		t.Fatalf("fence dir mode %v, want 0755", dst.Mode().Perm())
	}
	if s := l.read(); !s.Present || s.Err != nil || s.Transaction != "t1" {
		t.Fatalf("read: %+v", s)
	}
	if err := l.install("t1", time.Now()); err != nil {
		t.Fatalf("same transaction again: %v", err)
	}
	if err := l.install("t2", time.Now()); !errors.Is(err, errFenceOther) {
		t.Fatalf("another transaction's install: %v, want refused", err)
	}
	if err := l.remove("t2"); !errors.Is(err, errFenceOther) {
		t.Fatalf("another transaction's remove: %v, want refused", err)
	}
	if s := l.read(); s.Transaction != "t1" {
		t.Fatalf("a refused remove changed the fence: %+v", s)
	}
	if err := l.remove("../x"); err == nil {
		t.Fatal("a bad transaction id was accepted")
	}
	if err := l.remove("t1"); err != nil {
		t.Fatal(err)
	}
	if s := l.read(); s.Present {
		t.Fatalf("fence after remove: %+v", s)
	}
}

// Anything unexpected is a fence (fail closed): garbage, a symlink, a
// file writable by others, two links.
func TestStartFenceFailsClosed(t *testing.T) {
	for _, kind := range []string{"garbage", "unknown-field", "symlink", "group-writable", "hardlink", "dir-writable", "oversize"} {
		t.Run(kind, func(t *testing.T) {
			l := testFence(t)
			if err := l.install("t1", time.Now()); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(l.dir, groupFenceFile)
			switch kind {
			case "garbage":
				must(t, os.WriteFile(file, []byte("{"), 0644))
			case "unknown-field":
				must(t, os.WriteFile(file, []byte(`{"v":1,"transaction":"t1","at":1,"x":1}`), 0644))
			case "oversize":
				must(t, os.WriteFile(file, []byte(`{"v":1,"transaction":"t1","at":1}`+strings.Repeat(" ", groupFenceMax)), 0644))
			case "symlink":
				other := filepath.Join(t.TempDir(), "f")
				must(t, os.WriteFile(other, []byte(`{"v":1,"transaction":"t1","at":1}`), 0644))
				must(t, os.Remove(file))
				must(t, os.Symlink(other, file))
			case "group-writable":
				must(t, os.Chmod(file, 0666))
			case "hardlink":
				must(t, os.Link(file, filepath.Join(l.dir, "second")))
			case "dir-writable":
				must(t, os.Chmod(l.dir, 0777))
			}
			s := l.read()
			if !s.Present || s.Err == nil {
				t.Fatalf("%s: %+v, want a fence of unknown transaction", kind, s)
			}
			if err := l.remove("t1"); err == nil {
				t.Fatalf("%s: an invalid fence was removed", kind)
			}
		})
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// The fence refuses every start, and a restarted agent (a new admission
// over the same disk) is fenced too until the fence goes.
func TestStartFenceRefusesStartsAcrossRestart(t *testing.T) {
	l := testFence(t)
	defer func(prev func() bool) { startFenced = prev }(startFenced)
	startFenced = l.fenced
	admit := func() *fixedAdmission {
		a := readyGroupAdmission(t)
		a.observe(groupadmission.Facts{TerminationStarted: true})
		a.tick(t.Context())
		return a
	}
	a := admit()
	if !a.startAllowed() {
		t.Fatal("an admitted member without a fence refuses starts")
	}
	must(t, l.install("t1", time.Now()))
	if a.startAllowed() || a.departureAllowed() {
		t.Fatal("a fenced member allows a start")
	}
	restarted := admit()
	if restarted.startAllowed() {
		t.Fatal("a restarted agent is not fenced")
	}
	must(t, l.remove("t1"))
	if !restarted.startAllowed() || !a.startAllowed() {
		t.Fatal("starts still refused after fence-clear")
	}
}

// The drain socket serves the agent's own user only: the drain call child
// after it dropped to that user (hadrain_call.go), never root.
func TestDrainSocketServesTheAgentUserOnly(t *testing.T) {
	me := uint32(os.Geteuid())
	if !drainPeerAllowed(me) || drainPeerAllowed(me+1) || (me != 0 && drainPeerAllowed(0)) {
		t.Fatalf("peer rule: self %v, another uid %v, root %v", drainPeerAllowed(me), drainPeerAllowed(me+1), drainPeerAllowed(0))
	}
	dir, err := os.MkdirTemp("", "hd")
	must(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "s", "drain.sock")
	d := newDrainDriver(&fakeDrainAct{}, &fakeDrainEdge{}, &fakeMarks{}, func() fenceState { return fenceState{} })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); serveHADrainSocket(ctx, path, d) }()
	t.Cleanup(func() { cancel(); <-done })
	waitSocket(t, path)
	c := newDrainClient(path)
	setDrainPeer(t, func(uint32) bool { return false })
	if _, err := c.status(context.Background()); err == nil {
		t.Fatal("a refused peer was served")
	}
	drainPeerSeam.Store(nil) // production's rule: this test's user is the agent's
	s, err := c.status(context.Background())
	if err != nil || s.Incarnation != agentIncarnation || s.Result != "none" {
		t.Fatalf("status: %+v %v", s, err)
	}
	// An unknown path, a query, a bad body: refused, nothing started.
	for _, req := range []struct{ method, path, body string }{
		{"POST", "/v1/drain/stop", `{"transaction":"t1"}`},
		{"GET", "/v1/drain/status?x=1", ""},
		{"POST", "/v1/drain/withdraw", `{"transaction":"../x"}`},
		{"POST", "/v1/drain/withdraw", `{"transaction":"t1","extra":1}`},
	} {
		r, _ := http.NewRequest(req.method, "http://agent"+req.path, strings.NewReader(req.body))
		resp, err := c.c.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			t.Fatalf("%s %s answered 200", req.method, req.path)
		}
	}
	if d.status().Transaction != "" {
		t.Fatal("a refused ask started a drain")
	}
}

func waitSocket(t *testing.T, path string) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if c, err := net.Dial("unix", path); err == nil {
			c.Close()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the socket never listened")
}

// verbDrain is the verbs' fixture with a fence and a drain socket served
// by d.
func verbDrain(t *testing.T, d *drainDriver) (*groupMaintenanceCommand, fenceLocation) {
	t.Helper()
	_, _, cmd := maintenanceVerbFixture(t)
	l := fenceLocation{root: cmd.root, dir: filepath.Join(cmd.root, "carlos-group-fence"), owner: os.Geteuid()}
	cmd.fence = &l
	dir, err := os.MkdirTemp("", "hv")
	must(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "s", "drain.sock")
	setDrainPeer(t, func(uint32) bool { return true })
	if d != nil {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); serveHADrainSocket(ctx, path, d) }()
		t.Cleanup(func() { cancel(); <-done })
		waitSocket(t, path)
	}
	cmd.drainCall = socketDrainCall(newDrainClient(path))
	drainSocketPaths.Store(cmd, path)
	t.Cleanup(func() { drainSocketPaths.Delete(cmd) })
	cmd.txn = ""
	// The verb always names its population; these fixtures' boxes come
	// from the fake fold.
	cmd.peers = []string{}
	return cmd, l
}

func runDrainVerb(t *testing.T, cmd *groupMaintenanceCommand, verb, txn string) (*drainReport, error) {
	t.Helper()
	cmd.txn = txn
	out, err := runMaintenanceVerb(cmd, verb, nil)
	if len(out) == 0 {
		return nil, err
	}
	var rep drainReport
	if jerr := json.Unmarshal(out, &rep); jerr != nil {
		t.Fatalf("report %q: %v", out, jerr)
	}
	return &rep, err
}

// drain: withdraw, then the fence, then the move; the report printed; the
// fence stays. drain --cancel and fence-clear refuse a wrong transaction.
func TestDrainVerbFenceAndCancel(t *testing.T) {
	act, ed, marks := healthyDrain()
	var d *drainDriver
	var fenceAtMove fenceState
	act.onBeginMove = func(string) {
		fenceAtMove = d.fence()
	}
	d = newDrainDriver(act, ed, marks, nil)
	cmd, l := verbDrain(t, d)
	d.fence = l.read
	// Another transaction's fence refuses before anything is asked.
	must(t, l.install("other", time.Now()))
	if _, err := runDrainVerb(t, cmd, "drain", "t1"); !errors.Is(err, errFenceOther) {
		t.Fatalf("drain over another fence: %v", err)
	}
	if begun, _, _ := marks.counts(); begun != 0 {
		t.Fatal("the agent was asked under another transaction's fence")
	}
	if _, err := runDrainVerb(t, cmd, "fence-clear", "t1"); !errors.Is(err, errFenceOther) {
		t.Fatalf("fence-clear of the wrong transaction: %v", err)
	}
	if _, err := runDrainVerb(t, cmd, "drain-cancel", "t1"); !errors.Is(err, errFenceOther) {
		t.Fatalf("cancel of the wrong transaction: %v", err)
	}
	if _, err := runDrainVerb(t, cmd, "fence-clear", "other"); err != nil {
		t.Fatal(err)
	}
	rep, err := runDrainVerb(t, cmd, "drain", "t1")
	if err != nil || rep == nil || rep.Result != "ok" || rep.Fence != "t1" || rep.Incarnation != agentIncarnation {
		t.Fatalf("drain: %+v %v", rep, err)
	}
	if fenceAtMove.Transaction != "t1" {
		t.Fatalf("the fence at the first move: %+v, want t1's", fenceAtMove)
	}
	if s := l.read(); s.Transaction != "t1" {
		t.Fatalf("the fence after the drain: %+v", s)
	}
	// Status shows the fence, the drain and the incarnation.
	out, err := runMaintenanceVerb(cmd, "status", nil)
	if err != nil {
		t.Fatal(err)
	}
	var st groupMaintenanceStatus
	must(t, json.Unmarshal(out, &st))
	if st.Fence.State != "present" || *st.Fence.Transaction != "t1" || st.Drain.State != "known" || *st.Drain.Incarnation != agentIncarnation || *st.Drain.Result != "ok" || *st.Drain.Transaction != "t1" {
		t.Fatalf("status: %s", out)
	}
	// A wrong transaction's cancel is refused by the fence and by the agent.
	if _, err := runDrainVerb(t, cmd, "drain-cancel", "t2"); !errors.Is(err, errFenceOther) {
		t.Fatalf("cancel t2: %v", err)
	}
	must(t, d.cancel(context.Background(), "t1")) // the agent forgot t1...
	must(t, d.startWithdrawForTest("t3"))         // ...and now drains t3
	// The agent refuses; the verb says so, but t1's fence goes: removing
	// it reads only root's fence file, never the agent's answer.
	if _, err := runDrainVerb(t, cmd, "drain-cancel", "t1"); err == nil || !strings.Contains(err.Error(), errDrainOtherTxn.Error()) {
		t.Fatalf("cancel of t1 while the agent drains t3: %v", err)
	}
	if l.read().Present {
		t.Fatal("cancel kept t1's fence because the agent refused")
	}
	must(t, d.cancel(context.Background(), "t3"))
	if _, err := runDrainVerb(t, cmd, "drain-cancel", "t1"); err != nil {
		t.Fatal(err)
	}
	if _, _, cleared := marks.counts(); l.read().Present || cleared == 0 {
		t.Fatalf("after cancel: fence %+v, drain state cleared %d times", l.read(), cleared)
	}
}

// drain --cancel with no agent running removes the fence (no agent holds
// drain state); fence-clear needs no agent at all.
func TestDrainCancelWithoutAgent(t *testing.T) {
	cmd, l := verbDrain(t, nil)
	// systemctl answered MainPID 0: the edge is confirmed stopped.
	cmd.edge = func(context.Context) (int, string, error) { return 0, "", errEdgeStopped }
	must(t, l.install("t1", time.Now()))
	if _, err := runDrainVerb(t, cmd, "drain-cancel", "t1"); err != nil {
		t.Fatal(err)
	}
	if l.read().Present {
		t.Fatal("fence left")
	}
	must(t, l.install("t1", time.Now()))
	if _, err := runDrainVerb(t, cmd, "fence-clear", "t1"); err != nil {
		t.Fatal(err)
	}
	if l.read().Present {
		t.Fatal("fence left")
	}
	// A drain with no agent fails before installing a fence.
	if _, err := runDrainVerb(t, cmd, "drain", "t1"); err == nil || l.read().Present {
		t.Fatalf("drain with no agent: %v, fence %+v", err, l.read())
	}
}

// A failed withdraw installs no fence; a failed move keeps it.
func TestDrainVerbFailures(t *testing.T) {
	act, ed, marks := healthyDrain()
	ed.ack = func(string) (bool, error) { return false, nil }
	defer shorten(&drainAckBound, 50*time.Millisecond)()
	defer shorten(&drainAckEvery, 10*time.Millisecond)()
	d := newDrainDriver(act, ed, marks, nil)
	cmd, l := verbDrain(t, d)
	d.fence = l.read
	rep, err := runDrainVerb(t, cmd, "drain", "t1")
	if !errors.Is(err, errDrainFailed) || rep.Result != "failed" || rep.Step != "withdraw" || l.read().Present {
		t.Fatalf("withdraw failure: %+v %v fence %+v", rep, err, l.read())
	}
	ed.ack = nil
	ed.takeErr = errors.New("boom")
	rep, err = runDrainVerb(t, cmd, "drain", "t1")
	if !errors.Is(err, errDrainFailed) || rep.Result != "failed" || rep.Step != "move" || l.read().Transaction != "t1" {
		t.Fatalf("move failure: %+v %v fence %+v", rep, err, l.read())
	}
}

// A drain verb run with no --peers (an older operator tool) refuses before
// anything moves: the agent answers errDrainNoPeers, and no fence is
// installed. A malformed list never reaches the agent's driver.
func TestDrainVerbWithoutPeersRefuses(t *testing.T) {
	act, ed, marks := healthyDrain()
	d := newDrainDriver(act, ed, marks, nil)
	cmd, l := verbDrain(t, d)
	d.fence = l.read
	cmd.peers = nil
	_, err := runDrainVerb(t, cmd, "drain", "t1")
	if err == nil || !strings.Contains(err.Error(), errDrainNoPeers.Error()) || l.read().Present {
		t.Fatalf("no list: %v fence %+v", err, l.read())
	}
	if begun, _, _ := marks.counts(); begun != 0 || act.endedMoves() != 0 {
		t.Fatalf("a refused drain began: %d", begun)
	}
	// The socket refuses a malformed list outright.
	path := socketPathOf(t, cmd)
	bad := []string{"a", "a"}
	r, err := socketDrainCall(newDrainClient(path))(context.Background(), "withdraw", "t1", bad)
	if err != nil || r.err() == nil || begunOf(marks) != 0 {
		t.Fatalf("a duplicate list: %+v %v", r, err)
	}
}

func begunOf(m *fakeMarks) int { b, _, _ := m.counts(); return b }

func TestDrainVerbArguments(t *testing.T) {
	for _, tc := range []struct {
		args       []string
		verb, txn  string
		shouldFail bool
	}{
		{[]string{"drain", "t1"}, "drain", "t1", false},
		{[]string{"drain", "--peers=adi,g-0123456789abcdef0123", "t1"}, "drain", "t1", false},
		{[]string{"drain", "--peers=", "t1"}, "drain", "t1", false},
		{[]string{"drain", "--peers=adi,adi", "t1"}, "", "", true},
		{[]string{"drain", "--peers=a;b", "t1"}, "", "", true},
		{[]string{"drain", "--peers=adi"}, "", "", true},
		{[]string{"drain", "--cancel", "t1"}, "drain-cancel", "t1", false},
		{[]string{"fence-clear", "t1"}, "fence-clear", "t1", false},
		{[]string{"drain"}, "", "", true},
		{[]string{"drain", "../x"}, "", "", true},
		{[]string{"drain", "--cancel"}, "", "", true},
		{[]string{"drain-cancel", "t1"}, "", "", true},
		{[]string{"fence-clear"}, "", "", true},
		{[]string{"drain", "t1", "extra"}, "", "", true},
		{[]string{"fence-clear", "-x"}, "", "", true},
	} {
		verb, txn, err := maintenanceArguments(tc.args)
		if (err != nil) != tc.shouldFail || verb != tc.verb || txn != tc.txn {
			t.Fatalf("%v: %q %q %v", tc.args, verb, txn, err)
		}
	}
}

// drain --cancel removes its transaction's fence whatever the agent
// answers (root's decision reads only its own file; an agent holding drain
// state keeps its own start gate closed). It exits non-zero when it cannot
// reach the agent unless the edge is confirmed stopped: a running edge, or
// a probe that cannot tell (timed out, a systemctl failure, a malformed
// MainPID, a failed process-identity read).
func TestDrainCancelNeedsAConfirmedStop(t *testing.T) {
	for _, tc := range []struct {
		name string
		pid  int
		err  error
		want error
	}{
		{"running", 4242, nil, errDrainSocketDown},
		{"probe timed out", 0, context.DeadlineExceeded, errDrainEdgeAbsent},
		{"systemctl failed", 0, errors.New("exit status 1"), errDrainEdgeAbsent},
		{"malformed MainPID", 0, errEdgeMainPID, errDrainEdgeAbsent},
		{"identity read failed", 0, &os.PathError{Op: "open", Path: "/proc/4242/stat", Err: os.ErrNotExist}, errDrainEdgeAbsent},
		{"no PID and no error", 0, nil, errDrainEdgeAbsent},
		{"confirmed stopped", 0, errEdgeStopped, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd, l := verbDrain(t, nil)
			cmd.edge = func(context.Context) (int, string, error) { return tc.pid, "99", tc.err }
			must(t, l.install("t1", time.Now()))
			_, err := runDrainVerb(t, cmd, "drain-cancel", "t1")
			if !errors.Is(err, tc.want) && !(tc.want == nil && err == nil) {
				t.Fatalf("cancel: %v, want %v", err, tc.want)
			}
			if l.read().Present {
				t.Fatalf("fence kept after %s", tc.name)
			}
		})
	}
}

// systemctl's MainPID answer: only 0 is a confirmed stop.
func TestMaintenanceMainPID(t *testing.T) {
	for in, want := range map[string]error{"0\n": errEdgeStopped, "": errEdgeMainPID, "x": errEdgeMainPID, "-1": errEdgeMainPID} {
		if _, err := maintenanceMainPID([]byte(in)); err != want {
			t.Fatalf("%q: %v, want %v", in, err, want)
		}
	}
	if pid, err := maintenanceMainPID([]byte("4242\n")); pid != 4242 || err != nil {
		t.Fatalf("4242: %d %v", pid, err)
	}
	if errEdgeStopped.Error() != "edge MainPID unavailable" || errEdgeMainPID.Error() != errEdgeStopped.Error() {
		t.Fatal("status's edge error text changed")
	}
}

func setDrainPeer(t *testing.T, f func(uint32) bool) {
	t.Helper()
	drainPeerSeam.Store(&f)
	t.Cleanup(func() { drainPeerSeam.Store(nil) })
}

// Branch review r1, Fable B1.1: a roll restarts the agent behind the
// fence. The restarted agent has no driver drain state, but from its first
// publication its edges file says draining (which every peer's placement
// reads as withdrawn, wakeplacement.go) and its own placement is denied,
// until fence-clear; then the next tick publishes it placeable again. No
// ha_drain mark is published: the fence is not a drain transaction's
// acknowledgement.
func TestFencedRestartedAgentIsWithdrawnUntilFenceClear(t *testing.T) {
	ctx := context.Background()
	l := testFence(t)
	must(t, l.install("t1", time.Unix(100, 0)))
	st := release.NewDirStore(t.TempDir())
	reg := edgesTestRegistry(t)
	seedRoute(t, reg, "shop.example.com")

	restarted := newHADrainState() // a new process: no driver state
	restarted.setFenceSource(l.fenced)
	if !restarted.IsDraining() {
		t.Fatal("a fenced agent places on itself")
	}
	var last []byte
	pass := func() map[string]json.RawMessage {
		t.Helper()
		restarted.refreshFence() // the edges loop's tick
		ident := edgesFile{Box: "box", DrainSource: restarted, DrainPublishRequired: restarted.needsPublish()}
		ident.Draining, ident.HADrained, ident.HADrain = restarted.want()
		must(t, edgesFilePass(ctx, st, reg, ident, "203.0.113.1", &last))
		body, _, err := st.Get(ctx, edgesFileKey("box"))
		must(t, err)
		var f map[string]json.RawMessage
		must(t, json.Unmarshal(body, &f))
		return f
	}
	f := pass()
	if string(f["draining"]) != "true" {
		t.Fatalf("the restarted fenced agent's first publication: draining %s, want true", f["draining"])
	}
	if _, ok := f["ha_drain"]; ok {
		t.Fatalf("a fence alone published a drain mark: %s", f["ha_drain"])
	}
	if _, ok := f["ha_drained"]; ok {
		t.Fatal("a fence alone published ha_drained")
	}
	if restarted.needsPublish() {
		t.Fatal("published, still due")
	}
	// Still fenced: still withdrawn on the next ticks.
	if f = pass(); string(f["draining"]) != "true" || !restarted.IsDraining() {
		t.Fatalf("second tick: draining %s", f["draining"])
	}

	must(t, l.remove("t1")) // fence-clear
	restarted.refreshFence()
	if restarted.IsDraining() {
		t.Fatal("withdrawn after fence-clear")
	}
	if !restarted.needsPublish() {
		t.Fatal("a fence change did not make the tick a pass")
	}
	if f = pass(); len(f["draining"]) != 0 {
		t.Fatalf("after fence-clear the file still says draining %s", f["draining"])
	}

	// A fence read that fails reads as fenced (fenceLocation.read fails
	// closed), so it withdraws too.
	broken := newHADrainState()
	broken.setFenceSource(func() bool { return true })
	if d, _, m := broken.want(); !d || m != nil {
		t.Fatalf("fenced want %v %+v", d, m)
	}
	// A box with no fence source (a fixed box) is unchanged.
	if newHADrainState().IsDraining() {
		t.Fatal("a box without a fence drains")
	}
}
