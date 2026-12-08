//go:build linux && rootrunner

package host

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/instancectl"
)

// Production-wired process-size witnesses (#1743, plan Task 4; spec rev 10
// §6.4, §6.6, §8 drill): a copy's web and its capped worker on real
// systemd, on the fleet box of process_sizes_fixtures_rootrunner_linux_test.go.
// They are the evidence Reviews A and B close on; the run is posted on #1743.

// TestRootWorkerSliceParity is spec §6.4's comparison test: web at xlarge
// and sidekiq capped at 4g, with the copy's allow 10.0.5.20, after one
// sweep. The worker slice carries what the copy's slice carries, row by
// row, except the size-derived rows, which are each slice's own size's.
func TestRootWorkerSliceParity(t *testing.T) {
	b := newPsBox(t)
	b.startWeb(t)
	b.startCappedWorker(t)
	b.egress.Sweep(t.Context())
	b.wantNoSweepFailure(t, "the sweep")
	b.wantEgressReport(t, "after the sweep", psAllowed)
	b.wantHostSlices(t, "after the starts and a sweep", b.copySlice, b.workerSlice)

	// The rows with the same rule on both slices: equal, and the allow
	// the copy's.
	for _, p := range []string{"IPAddressAllow", "IPAddressDeny", "TasksMax"} {
		w, c := egressShow(t, b.workerSlice, p), egressShow(t, b.copySlice, p)
		if w != c {
			t.Errorf("%s differs: worker slice %q, copy's slice %q", p, w, c)
		} else {
			t.Logf("WITNESS parity %s ok: %q on both", p, w)
		}
	}
	for _, s := range []string{b.workerSlice, b.copySlice} {
		if got := egressShow(t, s, "IPAddressAllow"); got != psAllowed+"/32" {
			t.Errorf("%s IPAddressAllow = %q, want the copy's %q", s, got, psAllowed+"/32")
		}
	}

	// The size rows: each slice its own size's.
	for _, c := range []struct {
		slice string
		row   psSliceRow
	}{{b.workerSlice, psWorkerRow}, {b.copySlice, psCopyRow}} {
		got := sizeShow(t, c.slice, "MemoryMax", "MemoryHigh", "MemorySwapMax", "CPUWeight", "CPUQuotaPerSecUSec", "IOWeight")
		want := map[string]string{"MemoryMax": c.row.max, "MemoryHigh": c.row.high, "MemorySwapMax": c.row.swap,
			"CPUWeight": c.row.cpuWeight, "CPUQuotaPerSecUSec": c.row.quota, "IOWeight": c.row.ioWeight}
		for k, v := range want {
			if got[k] != v {
				t.Errorf("%s %s = %q, want %q (%s)", c.slice, k, got[k], v, c.row.name)
			}
		}
		if !t.Failed() {
			t.Logf("WITNESS size %s ok: %s %v", c.row.name, c.slice, got)
		}
	}

	// Every property root set on one slice and not the other shows as a
	// runtime drop-in on one only. Nothing persistent on either.
	w, c := psRuntimeDropIns(t, b.workerSlice), psRuntimeDropIns(t, b.copySlice)
	if len(w) == 0 || !slices.Equal(w, c) {
		t.Errorf("runtime drop-ins differ: worker slice %q, copy's slice %q", w, c)
	} else {
		t.Logf("WITNESS parity drop-ins ok: %q on both", w)
	}
	for _, s := range []string{b.workerSlice, b.copySlice} {
		if _, err := os.Lstat(filepath.Join("/etc/systemd/system.control", s+".d")); err == nil || !os.IsNotExist(err) {
			t.Errorf("%s has persistent set-property drop-ins: %v", s, err)
		}
	}

	// Placement: the worker in its own slice, web in the copy's, and the
	// kernel's cap on the worker slice.
	if got, want := egressShow(t, b.workerUnit, "ControlGroup"), psOwnGroup(b.workerSlice, b.workerUnit); got != want {
		t.Errorf("worker ControlGroup = %q, want %q", got, want)
	}
	if got, want := egressShow(t, b.webUnit, "ControlGroup"), psOwnGroup(b.copySlice, b.webUnit); got != want {
		t.Errorf("web ControlGroup = %q, want %q", got, want)
	}
	if got := psCgroupFile(t, b.workerSlice, "memory.max"); got != psWorkerRow.max {
		t.Errorf("%s memory.max = %q, want %q", b.workerSlice, got, psWorkerRow.max)
	} else {
		t.Logf("WITNESS placement ok: worker in %s, memory.max %s", b.workerSlice, got)
	}

	// Reach: the copy's allow, and nothing more.
	allowed, denied := b.targets[psAllowed], b.targets[psDenied]
	if !psUntil(egressLiveBound, func() bool { return b.workerReaches(t, allowed) }) {
		for _, u := range []string{b.workerUnit, b.workerSlice, instancectl.InstancesSlice, "carlos.slice"} {
			out, _ := egressCtl("show", "-p", "IPAddressAllow", "-p", "IPAddressDeny", "-p", "ControlGroup", "-p", "ActiveState", u)
			t.Logf("diag: %s: %q", u, out)
		}
		t.Errorf("the worker does not reach %s (%s), the copy's allow", psAllowed, allowed)
	}
	if b.workerReaches(t, denied) {
		t.Errorf("the worker reaches %s (%s), which nothing allows", psDenied, denied)
	}
	if !t.Failed() {
		t.Logf("WITNESS reach ok: the worker reaches %s and not %s", psAllowed, psDenied)
	}
}

// psOOMAlloc is what the worker is asked to allocate: past its 4 GiB cap,
// well inside the box.
const psOOMAlloc = 5 << 30

// TestRootWorkerSliceOOMSparesWeb is the drill's OOM step (spec §8): the
// worker allocates past its 4 GiB cap and its unit ends with result
// oom-kill, while web, in the copy's slice, keeps the same invocation,
// stays active and answers every GET / asked on each 100 ms tick from the
// allocation to 2 s past the kill.
func TestRootWorkerSliceOOMSparesWeb(t *testing.T) {
	psNoSwap(t)
	b := newPsBox(t)
	b.startWeb(t)
	b.startCappedWorker(t)
	if got, want := egressShow(t, b.workerUnit, "ControlGroup"), psOwnGroup(b.workerSlice, b.workerUnit); got != want {
		t.Fatalf("worker ControlGroup = %q, want %q: the OOM would not be the worker slice's", got, want)
	}
	webInvocation := egressShow(t, b.webUnit, "InvocationID")
	copyKills, workerKills := psOOMKills(t, b.copySlice), psOOMKills(t, b.workerSlice)

	// Web is asked GET / on every tick from the allocation to past the
	// kill, each on a short timeout: one miss is a failure.
	webProbe := egressTenantClient(psWebSocket())
	webProbe.Timeout = time.Second
	var webOK, webMissed int
	var webMisses []string
	askWeb := func() {
		resp, err := webProbe.Get("http://tenant/")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				webOK++
				return
			}
			err = errors.New(resp.Status)
		}
		webMissed++
		if len(webMisses) < 10 {
			webMisses = append(webMisses, time.Now().Format(time.StampMilli)+": "+err.Error())
		}
	}

	// The allocation's answer, if it ever comes: a worker that holds more
	// than its cap was never capped.
	conn, err := net.DialTimeout("unix", psWorkerSocket(), 2*time.Second)
	if err != nil {
		t.Fatal("worker socket:", err)
	}
	t.Cleanup(func() { conn.Close() })
	answered := make(chan string, 1)
	go func() {
		conn.SetDeadline(time.Now().Add(6 * time.Minute))
		fmt.Fprintf(conn, "alloc %d\n", psOOMAlloc)
		reply, err := bufio.NewReader(conn).ReadString('\n')
		if err != nil {
			answered <- "no answer: " + err.Error()
			return
		}
		answered <- strings.TrimSpace(reply)
	}()

	// The poll ends at the worker's first state that is not active (or
	// deactivating, while its ExecStopPost runs), or at an answer.
	var state, heldAnswer string
	ended := psUntil(5*time.Minute, func() bool {
		askWeb()
		select {
		case a := <-answered:
			if strings.HasPrefix(a, "held ") {
				heldAnswer = a
				return true
			}
		default:
		}
		state = egressShow(t, b.workerUnit, "ActiveState")
		return state != "active" && state != "deactivating"
	})
	result := egressShow(t, b.workerUnit, "Result")
	if heldAnswer != "" {
		psMemoryDiag(t, b.workerSlice)
		t.Fatalf("the worker allocated %d bytes and answered %q: its 4g cap is not in force", int64(psOOMAlloc), heldAnswer)
	}
	if !ended {
		psMemoryDiag(t, b.workerSlice)
		t.Fatalf("the worker unit is still %s, result %q, 5 minutes after it was asked to allocate %d bytes\n%s",
			state, result, int64(psOOMAlloc), ixrJournal(b.workerUnit))
	}
	if result != "oom-kill" {
		psMemoryDiag(t, b.workerSlice)
		t.Fatalf("the worker unit ended %s with result %q, not oom-kill\n%s", state, result, ixrJournal(b.workerUnit))
	}
	// Web once more after the kill: it must answer.
	okBefore := webOK
	psUntil(2*time.Second, func() bool { askWeb(); return false })
	if webOK == okBefore {
		t.Errorf("web did not answer once in the 2 s after the worker's OOM kill")
	}
	if webMissed != 0 {
		t.Errorf("web missed %d of %d asks during and after the worker's OOM kill: %q", webMissed, webOK+webMissed, webMisses)
	} else {
		t.Logf("WITNESS web served ok: %d of %d asks answered during and after the OOM kill", webOK, webOK)
	}
	if got := psOOMKills(t, b.workerSlice); got <= workerKills {
		t.Errorf("%s memory.events oom_kill %d -> %d: the kill was not in the worker slice", b.workerSlice, workerKills, got)
	}
	t.Logf("WITNESS oom ok: %s ended %s, result %s; %s oom_kill %d -> %d", b.workerUnit, state, result, b.workerSlice, workerKills, psOOMKills(t, b.workerSlice))

	// Web: untouched.
	if got := psOOMKills(t, b.copySlice); got != copyKills {
		t.Errorf("%s memory.events oom_kill %d -> %d: the copy's slice saw an OOM kill", b.copySlice, copyKills, got)
	}
	if got := egressShow(t, b.webUnit, "ActiveState"); got != "active" {
		t.Errorf("web is %s after the worker's OOM kill\n%s", got, ixrJournal(b.webUnit))
	}
	if got := egressShow(t, b.webUnit, "InvocationID"); got != webInvocation {
		t.Errorf("web's invocation changed from %s to %s: it was restarted", webInvocation, got)
	}
	if !t.Failed() {
		t.Logf("WITNESS web spared ok: %s active, invocation %s, serving", b.webUnit, webInvocation)
	}
}

// TestRootWorkerSliceTeardown is spec §6.6 at a proven stop (Fable P2-2):
// the worker slice is reverted and stopped, so its cgroup is gone,
// HostSlices lists the copy's slice alone, and a sweep does not write the
// slice back; an uncapped start then runs the worker in the copy's slice.
// The second sweep is proven to have run: the copy's allow changes before
// it and the copy's slice holds the change after it, and the asserter
// logged no sweep failure (Task 5's teardown, f87abfefb).
func TestRootWorkerSliceTeardown(t *testing.T) {
	b := newPsBox(t)
	b.startWeb(t)
	b.startCappedWorker(t)
	b.egress.Sweep(t.Context())
	b.wantNoSweepFailure(t, "the first sweep")
	b.wantEgressReport(t, "after the first sweep", psAllowed)
	b.wantHostSlices(t, "before the stop", b.copySlice, b.workerSlice)
	if len(psRuntimeDropIns(t, b.workerSlice)) == 0 {
		t.Fatalf("%s carries no runtime drop-ins before the stop: nothing for the teardown to remove", b.workerSlice)
	}

	if err := b.client.StopRootfs(t.Context(), psHost, instancectl.RoleWorker, 0, psWorker, false); err != nil {
		t.Fatalf("POST /stop sidekiq: %v\n%s", err, ixrJournal(b.workerUnit))
	}
	if _, err := os.Lstat(psSliceDir(b.workerSlice)); !os.IsNotExist(err) {
		t.Fatalf("%s's cgroup is still there after the worker's proven stop (%v): the slice was not stopped", b.workerSlice, err)
	}
	b.wantHostSlices(t, "after the stop", b.copySlice)
	if err := psNoRuntimeDropInDir(b.workerSlice); err != nil {
		t.Errorf("after the stop: %v: the slice was not reverted", err)
	}
	t.Logf("WITNESS teardown ok: %s's cgroup and runtime drop-ins are gone", b.workerSlice)

	// A sweep that ran: the copy's allow changes first, so the sweep has
	// something to write, and the copy's slice must hold the new allow
	// after it, while the worker slice stays gone.
	if err := b.reg.SetPolicy(psHost, psAllowed+" "+psDenied, "", "", egressExpiry()); err != nil {
		t.Fatal(err)
	}
	b.egress.Sweep(t.Context())
	b.wantNoSweepFailure(t, "the second sweep")
	b.wantEgressReport(t, "after the second sweep", psAllowed, psDenied)
	got := strings.Fields(egressShow(t, b.copySlice, "IPAddressAllow"))
	slices.Sort(got)
	if want := []string{psAllowed + "/32", psDenied + "/32"}; !slices.Equal(got, want) {
		t.Fatalf("after a sweep, %s IPAddressAllow = %q, want the changed allow %q: the sweep did not assert the copy", b.copySlice, got, want)
	}
	if err := psNoRuntimeDropInDir(b.workerSlice); err != nil {
		t.Fatalf("after a sweep: %v: the sweep wrote the slice back", err)
	}
	if _, err := os.Lstat(psSliceDir(b.workerSlice)); !os.IsNotExist(err) {
		t.Fatalf("after a sweep, %s's cgroup is back: %v", b.workerSlice, err)
	}
	b.wantHostSlices(t, "after a sweep", b.copySlice)
	t.Logf("WITNESS sweep ok: the copy's slice took the changed allow; nothing written back to %s", b.workerSlice)

	resp := b.startUncappedWorker(t)
	if resp.Slice != "" {
		t.Errorf("an uncapped start answered slice %q, want none", resp.Slice)
	}
	if got, want := egressShow(t, b.workerUnit, "ControlGroup"), psOwnGroup(b.copySlice, b.workerUnit); got != want {
		t.Errorf("uncapped worker ControlGroup = %q, want %q", got, want)
	}
	if _, err := os.Lstat(psSliceDir(b.workerSlice)); !os.IsNotExist(err) {
		t.Errorf("%s's cgroup is back after an uncapped start: %v", b.workerSlice, err)
	}
	b.wantHostSlices(t, "after an uncapped start", b.copySlice)
	if !t.Failed() {
		t.Logf("WITNESS uncapped ok: %s runs in %s", b.workerUnit, b.copySlice)
	}
}

// TestRootWorkerSlicePolicyChangeBeforeSweep is the capped start's own
// reconcile on real systemd (review A P1-1; b4dea4547, 6c7c17142): a
// capped worker start brings every slice of the copy to one allow before
// the worker execs, and a worker slice's allow is never more than web's
// slice was read back to hold. No sweep runs between a policy change and
// the start that must carry it: the fixture's control service runs Serve
// alone, never the asserter's Loop, and the test calls no Sweep after the
// first.
func TestRootWorkerSlicePolicyChangeBeforeSweep(t *testing.T) {
	b := newPsBox(t)
	web := b.startWeb(t)
	allowed, denied := b.targets[psAllowed], b.targets[psDenied]
	both := []string{psAllowed + "/32", psDenied + "/32"}

	// Web running under the allow 10.0.5.20: one sweep puts it on the
	// copy's slice.
	b.egress.Sweep(t.Context())
	b.wantNoSweepFailure(t, "the sweep")
	b.wantEgressReport(t, "web under 10.0.5.20", psAllowed)
	b.wantAllow(t, "web under 10.0.5.20", b.copySlice, psAllowed+"/32")
	if !egressReach(t, web, allowed) || egressReach(t, web, denied) {
		t.Fatalf("web under 10.0.5.20: want %s reached and %s not", psAllowed, psDenied)
	}

	// A grant, then a capped start, with no sweep between them.
	if err := b.reg.SetPolicy(psHost, psAllowed+" "+psDenied, "", "", egressExpiry()); err != nil {
		t.Fatal(err)
	}
	b.startCappedWorker(t)
	b.wantAllow(t, "the grant, at the capped start", b.copySlice, both...)
	b.wantAllow(t, "the grant, at the capped start", b.workerSlice, both...)
	b.wantEgressReport(t, "the grant, at the capped start", psAllowed, psDenied)
	if !egressReach(t, web, denied) {
		t.Errorf("the grant, at the capped start: web does not reach %s: its running service did not take the change", psDenied)
	}
	if !b.workerReaches(t, denied) {
		t.Errorf("the grant, at the capped start: the worker does not reach %s", psDenied)
	}
	if t.Failed() {
		t.FailNow()
	}
	t.Logf("WITNESS grant ok: the capped start put %q on both slices; web and the worker reach %s, with no sweep", both, psDenied)

	// A revoke, then the worker stopped and capped-started again, with no
	// sweep. The revoke may restart web (a revoke a running service cannot
	// take live): its invocation is logged, and it must serve again.
	webInvocation := egressShow(t, b.webUnit, "InvocationID")
	if err := b.reg.SetPolicy(psHost, psAllowed, "", "", egressExpiry()); err != nil {
		t.Fatal(err)
	}
	if err := b.client.StopRootfs(t.Context(), psHost, instancectl.RoleWorker, 0, psWorker, false); err != nil {
		t.Fatalf("POST /stop sidekiq: %v\n%s", err, ixrJournal(b.workerUnit))
	}
	t.Logf("before the second capped start, the copy's slice holds %q", egressShow(t, b.copySlice, "IPAddressAllow"))
	b.startCappedWorker(t)
	b.wantAllow(t, "the revoke, at the capped start", b.copySlice, psAllowed+"/32")
	b.wantAllow(t, "the revoke, at the capped start", b.workerSlice, psAllowed+"/32")
	b.wantEgressReport(t, "the revoke, at the capped start", psAllowed)
	egressServingBy(t, b.webUnit, web, time.Now().Add(egressRestartBound))
	if egressReach(t, web, denied) {
		t.Errorf("the revoke, at the capped start: web still reaches %s", psDenied)
	}
	if !egressReach(t, web, allowed) {
		t.Errorf("the revoke, at the capped start: web no longer reaches %s", psAllowed)
	}
	if b.workerReaches(t, denied) {
		t.Errorf("the revoke, at the capped start: the worker reaches %s", psDenied)
	}
	if !b.workerReaches(t, allowed) {
		t.Errorf("the revoke, at the capped start: the worker does not reach %s", psAllowed)
	}
	b.wantNoSweepFailure(t, "the end")
	if !t.Failed() {
		t.Logf("WITNESS revoke ok: both slices hold only %s/32; web (invocation %s, was %s) and the worker no longer reach %s, with no sweep",
			psAllowed, egressShow(t, b.webUnit, "InvocationID"), webInvocation, psDenied)
	}
}
