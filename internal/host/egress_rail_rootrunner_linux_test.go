//go:build linux && rootrunner

package host

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// Final review F2 (#328): the wholly-nested rail decides from root's own
// evidence, so a flat process that removed its registry row is still
// seen. Fixtures are in egress_fixtures_rootrunner_linux_test.go.

// The stand-in agent: this test binary as /opt/carlos/carlos, run by
// systemd in a carlos-edge.service unit (User=carlos, Delegate=), does the
// agent's delegation dance (cgroup.Setup: the agent moves to its supervise
// leaf), then starts one flat child, of its own uid, and moves it into
// carlos-exec@<host> in its delegated subtree, as the activator places a
// flat exec child. Both then sleep until the unit is stopped.
const (
	egressFlatAgentArg = "egress-flat-agent"
	egressFlatChildArg = "egress-flat-child"
	egressFlatHost     = "flat.example.com"
)

func init() {
	switch {
	case len(os.Args) == 3 && os.Args[1] == egressFlatAgentArg:
		os.Exit(egressFlatAgent(os.Args[2]))
	case len(os.Args) == 2 && os.Args[1] == egressFlatChildArg:
		for {
			time.Sleep(time.Hour)
		}
	}
}

func egressFlatAgent(host string) int {
	logf := func(f string, a ...any) { fmt.Fprintf(os.Stderr, f+"\n", a...) }
	m := cgroup.Setup(logf)
	if m == nil {
		logf("no delegated subtree")
		return 3
	}
	dir := filepath.Join(m.Root(), cgroup.ExecName(host))
	if err := os.Mkdir(dir, 0o755); err != nil {
		logf("%v", err)
		return 3
	}
	child := &syscall.ProcAttr{Files: []uintptr{0, 1, 2}}
	pid, err := syscall.ForkExec(instancectl.SystemBinary, []string{instancectl.SystemBinary, egressFlatChildArg}, child)
	if err != nil {
		logf("start the flat child: %v", err)
		return 3
	}
	if err := os.WriteFile(filepath.Join(dir, "cgroup.procs"), []byte(strconv.Itoa(pid)), 0o644); err != nil {
		logf("place the flat child: %v", err)
		return 3
	}
	logf("flat child %d runs in %s", pid, dir)
	for {
		time.Sleep(time.Hour)
	}
}

// egressStandInAgent installs and starts carlos-edge.service running the
// stand-in agent for host, and returns the flat child's cgroup. The unit
// and its file are removed in t.Cleanup; the unit's cgroup subtree goes
// with it.
func egressStandInAgent(t *testing.T, host string) string {
	t.Helper()
	path := filepath.Join("/run/systemd/system", agentUnit)
	if state := egressShow(t, agentUnit, "LoadState"); state != "not-found" {
		t.Fatal("unit already present", agentUnit, state)
	}
	if _, err := os.Lstat(filepath.Join("/etc/systemd/system", agentUnit)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("unit file already installed", agentUnit, err)
	}
	body := "[Unit]\nDescription=carlos egress witness agent stand-in\n\n[Service]\n" +
		"User=" + serviceUser + "\nGroup=" + serviceUser + "\n" +
		"Slice=carlos.slice\nDelegate=cpu memory io pids\n" +
		"ExecStart=" + instancectl.SystemBinary + " " + egressFlatAgentArg + " " + host + "\n"
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, werr := f.WriteString(body)
	if err := errors.Join(werr, f.Close()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if out, _ := egressCtl("show", "-p", "LoadState", "--value", agentUnit); out != "not-found" {
			if out, err := egressCtl("stop", agentUnit); err != nil {
				t.Errorf("stop %s: %v: %s", agentUnit, err, out)
			}
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Error(err)
		}
		if out, err := egressCtl("daemon-reload"); err != nil {
			t.Errorf("daemon-reload: %v: %s", err, out)
		}
		egressCtl("reset-failed", agentUnit)
	})
	egressMustCtl(t, "daemon-reload")
	if out, err := egressCtl("start", agentUnit); err != nil {
		t.Fatalf("start %s: %v: %s\n%s", agentUnit, err, out, egressJournal(agentUnit))
	}
	cg := egressShow(t, agentUnit, "ControlGroup")
	root := filepath.Join("/sys/fs/cgroup", strings.TrimPrefix(cg, "/"))
	flat := filepath.Join(root, cgroup.ExecName(host))
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if ev, err := os.ReadFile(filepath.Join(flat, "cgroup.events")); err == nil && slices.Contains(strings.Split(string(ev), "\n"), "populated 1") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the stand-in agent's flat child is not running in %s\n%s", flat, egressJournal(agentUnit))
		}
	}
	// The agent is in its own leaf, and nothing else of the subtree runs
	// but the flat child.
	if procs, err := os.ReadFile(filepath.Join(root, cgroup.SuperviseLeaf, "cgroup.procs")); err != nil || strings.TrimSpace(string(procs)) != egressShow(t, agentUnit, "MainPID") {
		t.Fatalf("the agent's leaf holds %q (%v), want only its MainPID", procs, err)
	}
	return flat
}

// TestRootEgressFlatProcessFalsifiedRow is final review F2's witness,
// through real systemd, real cgroup delegation and the production
// pre-claim asserter. The run unit serves with 10.0.5.20 allowed. A flat
// tenant is registered, starts running (in carlos-exec@flat.example.com
// under a carlos-edge.service of User=carlos with Delegate=), and then
// falsifies the registry as the agent's user can: it deletes its own row
// and gives the nested host a wider allow with a future expiry. Every row
// left is nested, so the rows alone would pass. POST /egress must leave
// the slice holding nothing, close 10.0.5.20 for the running unit, and
// report not_nested naming the flat child's cgroup. Once the flat process
// has exited, the next POST /egress grants again.
func TestRootEgressFlatProcessFalsifiedRow(t *testing.T) {
	b := newEgressPreClaimBox(t)
	ctx := t.Context()
	target := b.targets["10.0.5.20"]
	run := instancectl.UnitName(instancectl.RoleRun, b.host)
	c := b.startRun(t)
	b.wantAllowed(t, "start")
	if !egressReach(t, c, target) {
		t.Fatal("start: the tenant cannot reach 10.0.5.20")
	}

	// The flat tenant: registered, running, then its row gone and the
	// nested host's allow widened by its hand.
	if err := b.reg.Upsert(registry.Route{Host: egressFlatHost, Kind: "instance", Account: "abc", App: "shop-b", Channel: "stable", Hibernate: true, Status: "ready",
		DBPath: provision.DefaultDBPath("/data", egressFlatHost), Socket: provision.DefaultSocket(egressFlatHost)}); err != nil {
		t.Fatal(err)
	}
	flat := egressStandInAgent(t, egressFlatHost)
	if err := b.reg.Delete(egressFlatHost); err != nil {
		t.Fatal(err)
	}
	if err := b.reg.SetPolicy(b.host, "10.0.5.20 10.0.5.21", "", "", egressExpiry()); err != nil {
		t.Fatal(err)
	}
	rows, err := b.reg.List()
	if err != nil {
		t.Fatal(err)
	}
	if ok, reason := boxWhollyNested(rows, "/data", func(string) (bool, error) { return false, nil }); !ok {
		t.Fatalf("fixture: the rows alone already refuse (%s); the witness needs a falsified registry", reason)
	}

	before := b.runInvocation(t)
	if err := b.client.Egress(ctx, b.host); err != nil {
		t.Fatal("POST /egress:", err)
	}
	// No parent allow: the reset to empty restarts the run unit.
	deadline := egressRevokeDeadline(true)
	if got := b.allow(t); got != "" {
		t.Fatalf("falsified registry: slice holds %q, want nothing", got)
	}
	if after := b.runInvocation(t); after == before {
		t.Fatalf("falsified registry: the run unit kept invocation %s", before)
	}
	egressServingBy(t, run, c, deadline)
	for _, a := range []string{"10.0.5.20", "10.0.5.21"} {
		if !egressWithin(t, deadline, c, false, b.targets[a]) {
			egressFirewallDiag(t, run, b.slice, c, b.targets[a])
			t.Fatalf("falsified registry: %s reachable at the revoke's deadline", a)
		}
	}
	rep := b.report(t)
	want := cgroup.ExecName(egressFlatHost) + " runs in the agent's cgroup"
	if rep.State != instancectl.EgressNotNested || len(rep.Allowed) != 0 || !strings.Contains(rep.Detail, want) {
		t.Fatalf("falsified registry: GET /egress = %+v, want not_nested with %q and nothing allowed", rep, want)
	}

	// The flat process exits: nothing of the agent's user runs outside the
	// agent's leaf, and the allow is granted again.
	procs, err := os.ReadFile(filepath.Join(flat, "cgroup.procs"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range strings.Fields(string(procs)) {
		pid, err := strconv.Atoi(f)
		if err != nil {
			t.Fatal(err)
		}
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if ev, err := os.ReadFile(filepath.Join(flat, "cgroup.events")); err == nil && slices.Contains(strings.Split(string(ev), "\n"), "populated 0") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the flat child did not exit")
		}
	}
	if err := b.reg.SetPolicy(b.host, "10.0.5.20", "", "", egressExpiry()); err != nil {
		t.Fatal(err)
	}
	if err := b.client.Egress(ctx, b.host); err != nil {
		t.Fatal("POST /egress after the flat process exited:", err)
	}
	b.wantAllowed(t, "after the flat process exited")
	if !egressWithin(t, time.Now().Add(egressLiveBound), c, true, target) {
		t.Fatal("after the flat process exited: 10.0.5.20 not reachable 2 s after POST /egress")
	}
}
