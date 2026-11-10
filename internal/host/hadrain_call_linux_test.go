//go:build linux

package host

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/groupadmission"
)

// The drain call child (hadrain_call.go), re-executed from this test
// binary by TestDrainCallChildEndToEnd. Production drops to carlos first
// (registryChildHarden), which needs root; here the body runs as the
// test's own user against the test's socket, named in the environment
// the test adds to production's empty one.
func init() {
	if len(os.Args) > 1 && os.Args[1] == drainCallCommand {
		p := os.Getenv("HADRAIN_CALL_TEST_SOCKET")
		if p == "" {
			os.Exit(RunDrainCall(os.Args[2:], os.Stdout))
		}
		closeRegistryExecutable()
		if err := runDrainCallBody(context.Background(), os.Args[2:], p, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
}

// The child's command: the pinned executable, the private command, op and
// transaction; an empty environment, "/" and no stdin. It runs through the
// registry child's start (no new privileges) and drops to carlos itself.
func TestDrainCallCommand(t *testing.T) {
	cmd, err := drainCallExec("move", "t1", []string{"adi", "g-0123456789abcdef0123"})
	must(t, err)
	if cmd.Path != "/proc/self/fd/3" || strings.Join(cmd.Args, " ") != "/proc/self/fd/3 __drain-call move t1 --peers=adi,g-0123456789abcdef0123" {
		t.Fatalf("command %q %q", cmd.Path, cmd.Args)
	}
	if cmd, _ = drainCallExec("withdraw", "t1", nil); strings.Join(cmd.Args[1:], " ") != "__drain-call withdraw t1" {
		t.Fatalf("no list: %q", cmd.Args)
	}
	if cmd, _ = drainCallExec("withdraw", "t1", []string{}); strings.Join(cmd.Args[1:], " ") != "__drain-call withdraw t1 --peers=" {
		t.Fatalf("empty list: %q", cmd.Args)
	}
	if cmd.Env == nil || len(cmd.Env) != 0 || cmd.Dir != "/" || cmd.Stdin != nil || len(cmd.ExtraFiles) != 1 || cmd.ExtraFiles[0] != registryExecutable {
		t.Fatalf("env %q dir %q stdin %v extra %v", cmd.Env, cmd.Dir, cmd.Stdin, cmd.ExtraFiles)
	}
	if cmd, _ = drainCallExec("status", "", nil); strings.Join(cmd.Args[1:], " ") != "__drain-call status -" {
		t.Fatalf("status args %q", cmd.Args)
	}
	if _, err := execDrainCall(context.Background(), "stop", "t1", nil); err == nil {
		t.Fatal("an unknown op ran a child")
	}
	if _, err := execDrainCall(context.Background(), "withdraw", "t1", []string{"a", "a"}); err == nil {
		t.Fatal("a duplicate peer ran a child")
	}
}

func TestDrainCallArgs(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		op, txn string
		bad     bool
	}{
		{[]string{"withdraw", "t1", "--peers=adi,g-0123456789abcdef0123"}, "withdraw", "t1", false},
		{[]string{"move", "t1", "--peers="}, "move", "t1", false},
		{[]string{"withdraw", "t1", "--peers=adi,adi"}, "", "", true},
		{[]string{"withdraw", "t1", "--peers=a b"}, "", "", true},
		{[]string{"withdraw", "t1", "--peers=,"}, "", "", true},
		{[]string{"cancel", "t1", "--peers="}, "", "", true},
		{[]string{"status", "-", "--peers="}, "", "", true},
		{[]string{"withdraw", "t1"}, "withdraw", "t1", false},
		{[]string{"move", "t1"}, "move", "t1", false},
		{[]string{"cancel", "t1"}, "cancel", "t1", false},
		{[]string{"status", "-"}, "status", "", false},
		{[]string{"status", "t1"}, "", "", true},
		{[]string{"stop", "t1"}, "", "", true},
		{[]string{"move", "../x"}, "", "", true},
		{[]string{"move", "-x"}, "", "", true},
		{[]string{"move"}, "", "", true},
		{[]string{"move", "t1", "x"}, "", "", true},
	} {
		op, txn, _, err := drainCallArgs(tc.args)
		if (err != nil) != tc.bad || op != tc.op || txn != tc.txn {
			t.Fatalf("%q: %q %q %v", tc.args, op, txn, err)
		}
	}
}

// Root reads exactly one known JSON object, bounded.
func TestParseDrainCall(t *testing.T) {
	if r, err := parseDrainCall([]byte(`{"v":1,"report":{"v":1,"transaction":"t1","result":"ok"}}` + "\n")); err != nil || r.Report == nil || r.Report.Result != "ok" {
		t.Fatalf("good answer: %+v %v", r, err)
	}
	for _, bad := range []string{``, `{}`, `{"v":2}`, `{"v":1,"extra":1}`, `{"v":1}{"v":1}`, `{"v":1} x`, `[1]`, `{"v":1,"report":{"unknown":1}}`} {
		if _, err := parseDrainCall([]byte(bad)); err == nil {
			t.Fatalf("%q was accepted", bad)
		}
	}
	if _, err := parseDrainCall(bytes.Repeat([]byte(" "), drainCallMax+1)); err == nil {
		t.Fatal("an oversized answer was accepted")
	}
	c := &cappedBuffer{max: 4}
	c.Write([]byte("abc"))
	c.Write([]byte("de"))
	if !c.overflow || c.buf.String() != "abcd" {
		t.Fatalf("capped %q %v", c.buf.String(), c.overflow)
	}
}

// End to end: root's caller runs the real child from the pinned
// executable, which dials the agent's socket and answers; a refusal is an
// answer, a missing agent is agent_down, and the verb's whole drain runs
// through it.
func TestDrainCallChildEndToEnd(t *testing.T) {
	act, ed, marks := healthyDrain()
	d := newDrainDriver(act, ed, marks, nil)
	cmd, l := verbDrain(t, d)
	d.fence = l.read
	path := socketPathOf(t, cmd)
	child := func(ctx context.Context, op, txn string, peers []string) (drainCallResult, error) {
		c, err := drainCallExec(op, txn, peers)
		if err != nil {
			return drainCallResult{}, err
		}
		c.Env = []string{"HADRAIN_CALL_TEST_SOCKET=" + path}
		return runDrainCallChild(ctx, c)
	}
	r, err := child(context.Background(), "status", "", nil)
	if err != nil || r.err() != nil || r.Status == nil || r.Status.Incarnation != agentIncarnation {
		t.Fatalf("status through the child: %+v %v", r, err)
	}
	cmd.drainCall = child
	rep, err := runDrainVerb(t, cmd, "drain", "t1")
	if err != nil || rep.Result != "ok" || l.read().Transaction != "t1" {
		t.Fatalf("drain through the child: %+v %v fence %+v", rep, err, l.read())
	}
	if !marks.startsClosed() {
		t.Fatal("the agent's own start gate is open after the withdrawal")
	}
	// A refusal comes back as the agent's answer, not a caller failure.
	if r, err = child(context.Background(), "cancel", "t2", nil); err != nil || !strings.Contains(r.Error, errDrainOtherTxn.Error()) || r.AgentDown {
		t.Fatalf("refused cancel: %+v %v", r, err)
	}
	if _, err = runDrainVerb(t, cmd, "drain-cancel", "t1"); err != nil || l.read().Present || marks.startsClosed() {
		t.Fatalf("cancel through the child: %v fence %+v closed %v", err, l.read(), marks.startsClosed())
	}
	// No agent: agent_down.
	other := filepath.Join(filepath.Dir(path), "none.sock")
	c, _ := drainCallExec("status", "", nil)
	c.Env = []string{"HADRAIN_CALL_TEST_SOCKET=" + other}
	if r, err = runDrainCallChild(context.Background(), c); err != nil || !r.AgentDown {
		t.Fatalf("no agent: %+v %v", r, err)
	}
	// A child that fails or is killed is a caller error, not an answer.
	c, _ = drainCallExec("status", "", nil)
	c.Env = []string{"HADRAIN_CALL_TEST_SOCKET=" + path}
	c.Args = []string{c.Args[0], drainCallCommand, "status", "t1"}
	if _, err = runDrainCallChild(context.Background(), c); err == nil {
		t.Fatal("a child that refused its arguments answered")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c, _ = drainCallExec("status", "", nil)
	c.Env = []string{"HADRAIN_CALL_TEST_SOCKET=" + path}
	if _, err = runDrainCallChild(ctx, c); err == nil {
		t.Fatal("a cancelled call answered")
	}
}

// Without the test's socket the child is production's: as a non-root
// user it cannot drop to carlos and refuses before dialing anything.
func TestDrainCallChildRefusesWithoutDrop(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("as root the child would drop to carlos")
	}
	c, err := drainCallExec("status", "", nil)
	must(t, err)
	out := &cappedBuffer{max: 4096}
	errOut := &cappedBuffer{max: 4096}
	c.Stdout, c.Stderr = out, errOut
	must(t, registryChildCloseExec())
	if err := registryChildStart(c); err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(); err == nil || out.buf.Len() != 0 {
		t.Fatalf("the undropped child ran: %v %q", err, out.buf.String())
	}
	if _, ok := err.(*exec.ExitError); !ok && err != nil {
		t.Logf("child: %v", err)
	}
}

// Root never dials the agent's socket: outside the child's body
// (hadrain_call.go) and the socket's own file, no production file builds a
// drain socket client, and the verbs reach the agent only through
// cmd.agent().
func TestRootNeverDialsTheDrainSocket(t *testing.T) {
	files, err := filepath.Glob("*.go")
	must(t, err)
	client := regexp.MustCompile(`newDrainClient\(|haDrainSocketPath`)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		must(t, err)
		if !client.Match(b) {
			continue
		}
		switch f {
		case "hadrain_call.go", "hadrain_call_linux.go", "hadrain_socket.go", "agent.go":
			// the child's body and entry, the socket itself, the agent's listener
		default:
			t.Errorf("%s reaches the drain socket directly", f)
		}
	}
	b, err := os.ReadFile("agent.go")
	must(t, err)
	if n := len(client.FindAll(b, -1)); n != 1 || !bytes.Contains(b, []byte("serveHADrainSocket(healthCtx, haDrainSocketPath, driver)")) {
		t.Errorf("agent.go names the socket %d times; want only its listener", n)
	}
}

// A rerun of drain joins the move step it finds running for its
// transaction (branch review r1, Fable B1.2): the first verb's caller goes
// away mid-move (a dropped session), the agent keeps moving, and drain
// again asks for the move, not a withdraw it would refuse, and returns the
// same drain's report.
func TestDrainRerunJoinsTheRunningMove(t *testing.T) {
	act, ed, marks := healthyDrain()
	release := make(chan struct{})
	entered := make(chan struct{}, 1)
	act.onBeginMove = func(string) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
	}
	d := newDrainDriver(act, ed, marks, nil)
	cmd, l := verbDrain(t, d)
	d.fence = l.read
	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() {
		cmd.txn = "t1"
		_, err := cmd.runDrainForTest(ctx)
		first <- err
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the move never started")
	}
	cancel() // the session drops
	if err := <-first; err == nil {
		t.Fatal("the dropped call reported success")
	}
	if s := d.status(); s.Step != "move" || s.Result != "running" {
		t.Fatalf("the agent stopped moving when the caller went: %+v", s)
	}
	rerun := make(chan error, 1)
	var out []byte
	go func() {
		var err error
		out, err = cmd.runDrainForTest(context.Background())
		rerun <- err
	}()
	time.Sleep(50 * time.Millisecond)
	close(release)
	if err := <-rerun; err != nil {
		t.Fatalf("rerun: %v (%s)", err, out)
	}
	var rep drainReport
	must(t, json.Unmarshal(out, &rep))
	if rep.Result != "ok" || rep.Step != "move" || rep.Transaction != "t1" {
		t.Fatalf("rerun report: %s", out)
	}
	if begun, _, _ := marks.counts(); begun != 1 {
		t.Fatalf("the rerun withdrew again (%d withdrawals)", begun)
	}
	// A rerun after the move finished answers its report at once.
	out, err := cmd.runDrainForTest(context.Background())
	if err != nil || !bytes.Contains(out, []byte(`"result":"ok"`)) {
		t.Fatalf("rerun after the move: %v %s", err, out)
	}
}

// The agent's own start gate closes with an acknowledged withdrawal and
// opens only at cancel: lifting the fence (fence-clear, or a cancel whose
// agent call failed) never opens a drain in progress.
func TestDrainStartGateFollowsTheAgentNotTheFence(t *testing.T) {
	// The state itself: closeStarts until clear, nothing else opens it.
	s := newHADrainState()
	s.closeStarts()
	must(t, s.begin("t1"))
	must(t, s.setDrained())
	s.setFenceSource(func() bool { return false })
	if !s.startClosed() {
		t.Fatal("the agent's start gate opened without clear")
	}
	s.clear()
	if s.startClosed() {
		t.Fatal("clear left the gate closed")
	}

	// Through the verbs and the start gate.
	act, ed, marks := healthyDrain()
	d := newDrainDriver(act, ed, marks, nil)
	cmd, l := verbDrain(t, d)
	d.fence = l.read
	if marks.startsClosed() {
		t.Fatal("closed before any drain")
	}
	if _, err := runDrainVerb(t, cmd, "drain", "t1"); err != nil {
		t.Fatal(err)
	}
	if !marks.startsClosed() {
		t.Fatal("the agent's start gate is open after the drain")
	}
	if _, err := runDrainVerb(t, cmd, "fence-clear", "t1"); err != nil || l.read().Present {
		t.Fatalf("fence-clear: %v", err)
	}
	if !marks.startsClosed() {
		t.Fatal("fence-clear opened a draining agent's start gate")
	}
	saved := drainStartsClosed
	drainStartsClosed = marks.startsClosed
	defer func() { drainStartsClosed = saved }()
	savedFence := startFenced
	startFenced = func() bool { return false }
	defer func() { startFenced = savedFence }()
	a := admittedGroupMember(t)
	if a.startAllowed() {
		t.Fatal("a draining agent with no fence allows starts")
	}
	if _, err := runDrainVerb(t, cmd, "drain-cancel", "t1"); err != nil {
		t.Fatal(err)
	}
	if marks.startsClosed() || !a.startAllowed() {
		t.Fatal("cancel did not open the agent's start gate")
	}
	// A withdrawal that fails closes nothing.
	ed.ack = func(string) (bool, error) { return false, nil }
	defer shorten(&drainAckBound, 50*time.Millisecond)()
	defer shorten(&drainAckEvery, 10*time.Millisecond)()
	if _, err := runDrainVerb(t, cmd, "drain", "t2"); err == nil || marks.startsClosed() {
		t.Fatalf("failed withdraw: %v, closed %v", err, marks.startsClosed())
	}
}

func socketPathOf(t *testing.T, cmd *groupMaintenanceCommand) string {
	t.Helper()
	p, ok := drainSocketPaths.Load(cmd)
	if !ok {
		t.Fatal("no socket recorded for the fixture")
	}
	return p.(string)
}

// drainSocketPaths records each verbDrain fixture's socket path.
var drainSocketPaths sync.Map

func (cmd *groupMaintenanceCommand) runDrainForTest(ctx context.Context) ([]byte, error) {
	var out bytes.Buffer
	err := cmd.run(ctx, "drain", bytes.NewReader(nil), &out)
	return out.Bytes(), err
}

// admittedGroupMember is an admitted group member's admission.
func admittedGroupMember(t *testing.T) *fixedAdmission {
	t.Helper()
	a := readyGroupAdmission(t)
	a.observe(groupadmission.Facts{TerminationStarted: true})
	a.tick(t.Context())
	return a
}
