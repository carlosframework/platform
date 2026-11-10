//go:build linux || darwin

package grouproll

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

// The planned handovers against the held fake: ports of
// held-floor-sha-map's scripts/region_group_held_test.py ReplaceTests,
// CancelDrainTests, RemoveTests, RemoveMinimumTests, DrainedRollTests and
// the departure halves of FloorTests (the floor itself is floor_test.go's).

const heldTx = "t6-held"

// newHeldHarness is HeldBase.setUp: the held config (ha_floor v0.35.0, a
// data bucket and prefix), the held fake, every live box at the floor,
// the template pinned at v0.35.0 and the golden router pointer. configure,
// when set, changes the config further before the state opens.
func newHeldHarness(t *testing.T, members int, configure func(c *Config)) *harness {
	t.Helper()
	return newHeldHarnessAt(t, stateRoot(t), members, configure)
}

// newHeldHarnessAt is newHeldHarness with its state under root (the
// depart simulation gives each seed its own directory).
func newHeldHarnessAt(t *testing.T, root string, members int, configure func(c *Config)) *harness {
	t.Helper()
	h := newHarnessWith(t, root, members, func(c *Config) {
		floor, prefix, bucket := "v0.35.0", "instances", "example-bucket"
		c.HAFloor, c.DataPrefix, c.DataBucket = &floor, &prefix, &bucket
		c.FixedBoxes = []string{"adi"}
		if configure != nil {
			configure(c)
		}
	})
	f := h.f
	f.version = "v0.35.0"
	f.haTake, f.haHandover = map[string]any{}, map[string]any{}
	f.fixed = map[string]fixedEdges{"adi": {haHandover: int64(1), age: 5 * time.Second}}
	f.templateRelease = "v0.35.0"
	f.pointers = map[string][]byte{"stable": floorFixture(t, "router-pointer-golden.json")}
	f.held = newHeldFake(f)
	return h
}

func (h *harness) depart(kind, tx string) error {
	return h.locked(func(e *Engine) error { return e.Depart(bg, fakeIID, kind, tx) })
}

func (h *harness) cancelDrain(iid, tx string) error {
	return h.locked(func(e *Engine) error { return e.CancelDrain(bg, iid, tx) })
}

// verbs is HeldBase.verbs: every group write and box action asked of the
// provider, answered or not, in order.
func (h *harness) verbs() []string {
	out := []string{}
	for _, c := range h.f.calls {
		switch c.Op {
		case "minimum", "enter", "exit", "terminate", "desired":
			out = append(out, c.Op)
		case "session":
			if v := c.Args["verb"]; v != "status" {
				out = append(out, v.(string))
			}
		}
	}
	return out
}

func (h *harness) mustH4() {
	h.t.Helper()
	if len(h.f.held.h4) != 0 || h.f.states[fakePeer] == "Terminated" {
		h.t.Fatalf("H4 violated: %v, peer %s", h.f.held.h4, h.f.states[fakePeer])
	}
	if len(h.f.violations) != 0 {
		h.t.Fatalf("protocol breaches: %v", h.f.violations)
	}
}

func drainCancelText(tx string) string {
	return Text("drain_cancel", "config", "/etc/carlos-group/test.json", "iid", fakeIID, "transaction", tx)
}

// mustReturned is assert_returned: after a failed drain the member is
// back in service with the shape restored, nothing was stopped or
// terminated, and the fence stays for drain --cancel.
func (h *harness) mustReturned(tx string) {
	h.t.Helper()
	f := h.f
	if f.states[fakeIID] != "InService" {
		h.t.Fatalf("member %s", f.states[fakeIID])
	}
	if f.minimum != f.maximum || f.desired != f.maximum {
		h.t.Fatalf("shape %d %d %d", f.minimum, f.desired, f.maximum)
	}
	for _, v := range []string{"terminate", "edge-stop", "fence-clear"} {
		if countOf(h.verbs(), v) != 0 {
			h.t.Fatalf("%s sent: %v", v, h.verbs())
		}
	}
	if f.held.fence != tx {
		h.t.Fatalf("fence %q, want %q", f.held.fence, tx)
	}
	if h.activeTx() != "" {
		h.t.Fatalf("transaction %s still open", h.activeTx())
	}
	if !strings.Contains(h.out.String(), drainCancelText(tx)) {
		h.t.Fatalf("output lacks the cancel-drain instruction: %s", h.out.String())
	}
	if done, _ := h.txJournal(tx).Last("done", nil); done["outcome"] != "drain-failed" {
		h.t.Fatalf("done %v", done)
	}
	h.mustH4()
}

// drainReasons is the last drain-failed row's reasons.
func (h *harness) drainReasons(tx string) []any {
	h.t.Helper()
	row, ok := h.txJournal(tx).Last("drain-failed", nil)
	if !ok {
		h.t.Fatal("no drain-failed row")
	}
	r, _ := row["reasons"].([]any)
	return r
}

func (h *harness) mustDrainReasons(tx string, want ...string) {
	h.t.Helper()
	got := h.drainReasons(tx)
	w := make([]any, len(want))
	for i, s := range want {
		w[i] = s
	}
	if !reflect.DeepEqual(got, w) {
		h.t.Fatalf("drain-failed reasons %v, want %v", got, w)
	}
}

func rowsOf(j *Journal, kind string) []Row {
	var out []Row
	for _, r := range j.Rows() {
		if r["kind"] == kind {
			out = append(out, r)
		}
	}
	return out
}

func indexOfKind(j *Journal, kind string) int {
	for i, r := range j.Rows() {
		if r["kind"] == kind {
			return i
		}
	}
	return -1
}

func refusedWith(t *testing.T, err error, key string) {
	t.Helper()
	if refusalKey(err) != key {
		t.Fatalf("err = %v, want the %s refusal", err, key)
	}
}

// test_replace_order_restores_shape_and_watches.
func TestDepartReplaceOrderRestoresShapeAndWatches(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	if err := h.depart("replace", heldTx); err != nil {
		t.Fatalf("%v\n%s", err, h.out.String())
	}
	f := h.f
	want := []string{"minimum", "enter", "drain", "edge-stop", "terminate", "desired", "minimum"}
	if !reflect.DeepEqual(h.verbs(), want) {
		t.Fatalf("verbs %v, want %v", h.verbs(), want)
	}
	if f.minimum != 2 || f.desired != 2 || f.maximum != 2 {
		t.Fatalf("shape %d %d %d", f.minimum, f.desired, f.maximum)
	}
	if f.states[fakeIID] != "Terminated" || f.states[replacementIID] != "InService" || f.launches != 0 {
		t.Fatalf("states %v launches %d", f.states, f.launches)
	}
	if !f.held.departed[ref(fakeIID)] {
		t.Fatal("the member's edges file was never seen gone")
	}
	h.mustH4()
	if h.activeTx() != "" {
		t.Fatal("transaction still open")
	}
	j := h.txJournal(heldTx)
	// The H5 check is the last thing before the stop, and the stop is
	// proven before the provider call.
	if !(indexOfKind(j, "drained") < indexOfKind(j, "pre-action-checked") &&
		indexOfKind(j, "pre-action-checked") < indexOfKind(j, "edge-stopped")) {
		t.Fatal("drained, pre-action-checked and edge-stopped out of order")
	}
	terminate, _ := j.Last("intent", map[string]any{"op": "terminate"})
	stopped, _ := j.Last("edge-stopped", nil)
	if rowSeq(stopped) >= rowSeq(terminate) {
		t.Fatal("terminate before the stop was proven")
	}
	if !sameValue(terminate["args"], map[string]any{"iid": fakeIID, "decrement": false}) {
		t.Fatalf("terminate args %v", terminate["args"])
	}
	floor, _ := j.Last("floor", nil)
	live, _ := floor["live"].([]any)
	var names []string
	for _, l := range live {
		names = append(names, l.(string))
	}
	sort.Strings(names)
	if floor["rule"] != "drain" || !reflect.DeepEqual(names, []string{"adi", ref(fakeIID), ref(fakePeer)}) {
		t.Fatalf("floor %v", floor)
	}
	for _, k := range []string{"fence-moot", "replacement-admitted"} {
		if _, ok := j.Last(k, nil); !ok {
			t.Fatalf("no %s row", k)
		}
	}
	report, _ := j.Last("report", nil)
	if !sameValue(report["hosts_moved"], 1) || !sameValue(report["longest_hold_ms"], 1500) ||
		!sameValue(report["todays_answer"], 0) || report["replacement"] != replacementIID {
		t.Fatalf("report %v", report)
	}
	if done, _ := j.Last("done", nil); done["outcome"] != "replaced" {
		t.Fatalf("done %v", done)
	}
	for _, s := range []string{Text("rule_drain"), Text("fence_moot"), Text("replaced")} {
		if !strings.Contains(h.out.String(), s) {
			t.Fatalf("output lacks %q", s)
		}
	}
	// Store calls, counted: each lock sweep is one delimiter listing, one
	// exact-key listing per host (3 here) and one GET per lock that exists
	// (idle has none). It runs twice per transaction, before and after the
	// edge stop, never on a timer. (The script counted one listing page
	// per host; release.Store pages inside ListDirs.)
	ops := h.f.ops()
	if countOf(ops, "lock_hosts") != 2 || countOf(ops, "lock_list") != 2*3 || countOf(ops, "lock_get") != 2*2 {
		t.Fatalf("lock reads: hosts %d keys %d gets %d", countOf(ops, "lock_hosts"), countOf(ops, "lock_list"),
			countOf(ops, "lock_get"))
	}
}

// test_replace_resumes_after_every_write: a death before or after any of
// the seven writes is resumed to a finished replace, and a terminate cut
// before it reached the provider is sent again.
func TestDepartReplaceResumesAfterEveryWrite(t *testing.T) {
	for _, before := range []bool{false, true} {
		for boundary := 1; boundary <= 7; boundary++ {
			t.Run(fmt.Sprintf("before=%v/%d", before, boundary), func(t *testing.T) {
				h := newHeldHarness(t, 2, nil)
				h.f.fault, h.f.faultAt, h.f.failBefore = "death", boundary, before
				if !expectDeath(t, func() { h.depart("replace", heldTx) }) {
					t.Fatal("no death")
				}
				if err := h.resume(); err != nil {
					t.Fatalf("resume: %v\n%s", err, h.out.String())
				}
				f := h.f
				if f.minimum != 2 || f.desired != 2 || f.states[fakeIID] != "Terminated" ||
					f.states[replacementIID] != "InService" {
					t.Fatalf("shape %d %d states %v", f.minimum, f.desired, f.states)
				}
				if countOf(f.writes, "terminate") != 1 || h.activeTx() != "" {
					t.Fatalf("writes %v active %q", f.writes, h.activeTx())
				}
				h.mustH4()
			})
		}
	}
}

// test_failed_drain_returns_member_and_prints_cancel.
func TestDepartFailedDrainReturnsMemberAndPrintsCancel(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	h.f.held.drainMode = "fail"
	refusedWith(t, h.depart("replace", heldTx), "drain_failed")
	if want := []string{"minimum", "enter", "drain", "exit", "minimum"}; !reflect.DeepEqual(h.verbs(), want) {
		t.Fatalf("verbs %v, want %v", h.verbs(), want)
	}
	h.mustReturned(heldTx)
	if !strings.Contains(h.out.String(), Text("drain_reason", "reason", "the connections did not drain")) {
		t.Fatalf("output lacks the drain's reason: %s", h.out.String())
	}
}

// test_uncertain_drain_session_is_a_failed_drain.
func TestDepartUncertainDrainSessionIsAFailedDrain(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	h.f.held.drainMode = "uncertain"
	if err := h.depart("replace", heldTx); !isRefusal(err) {
		t.Fatalf("depart = %v", err)
	}
	f := h.f
	if f.states[fakeIID] != "InService" || f.minimum != 2 || f.desired != 2 || countOf(h.verbs(), "terminate") != 0 {
		t.Fatalf("states %v shape %d %d verbs %v", f.states, f.minimum, f.desired, h.verbs())
	}
	if !strings.Contains(h.out.String(), drainCancelText(heldTx)) {
		t.Fatal("no cancel-drain instruction")
	}
	if f.held.drainCalls != 0 {
		t.Fatalf("drain calls %d", f.held.drainCalls)
	}
	if n := countOf(h.verbs(), "drain"); n != DrainTries {
		t.Fatalf("drain sessions %d, want %d", n, DrainTries)
	}
}

// test_dropped_drain_session_rerun_joins_the_move.
func TestDepartDroppedDrainSessionRerunJoinsTheMove(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	h.f.held.drainMode = "drop-once"
	if err := h.depart("replace", heldTx); err != nil {
		t.Fatal(err)
	}
	if h.f.states[fakeIID] != "Terminated" || h.f.held.drainCalls != 2 {
		t.Fatalf("state %s drain calls %d", h.f.states[fakeIID], h.f.held.drainCalls)
	}
	j := h.txJournal(heldTx)
	if u, _ := j.Last("drain-uncertain", nil); !sameValue(u["attempt"], 1) {
		t.Fatalf("drain-uncertain %v", u)
	}
	if _, ok := j.Last("drain-failed", nil); ok {
		t.Fatal("a drain-failed row")
	}
}

// cancelThenResume is the operator's recovery from a stop while the drain
// may still move hosts: cancel-drain, then resume, which returns the
// member and closes drain-failed.
func cancelThenResume(t *testing.T, h *harness) {
	t.Helper()
	if err := h.cancelDrain(fakeIID, heldTx); err != nil {
		t.Fatalf("cancel-drain: %v", err)
	}
	if h.f.held.fence != "" {
		t.Fatal("the fence survived cancel-drain")
	}
	refusedWith(t, h.resume(), "drain_failed")
	f := h.f
	if f.states[fakeIID] != "InService" || f.minimum != 2 || f.desired != 2 ||
		countOf(h.verbs(), "terminate") != 0 || f.held.fence != "" || h.activeTx() != "" {
		t.Fatalf("states %v shape %d %d verbs %v fence %q active %q", f.states, f.minimum, f.desired,
			h.verbs(), f.held.fence, h.activeTx())
	}
}

// test_failed_drain_never_returns_a_member_still_moving: every session
// drops while the agent's move runs, so the member stays in Standby;
// cancel-drain works on the stopped transaction; the return completes.
func TestDepartFailedDrainNeverReturnsAMemberStillMoving(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	h.f.held.drainMode = "drop-running"
	err := h.depart("replace", heldTx)
	if !isStop(err, "drain-moving") {
		t.Fatalf("depart = %v", err)
	}
	if h.f.held.drainCalls != DrainTries || h.f.states[fakeIID] != "Standby" ||
		countOf(h.verbs(), "exit") != 0 || countOf(h.verbs(), "terminate") != 0 || h.activeTx() != heldTx {
		t.Fatalf("drain calls %d state %s verbs %v active %q", h.f.held.drainCalls, h.f.states[fakeIID],
			h.verbs(), h.activeTx())
	}
	cancelThenResume(t, h)
}

// test_remote_timeout_reruns_and_joins: the remote bound's exit 124 is
// not a failed drain.
func TestDepartRemoteTimeoutRerunsAndJoins(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	h.f.held.drainMode = "remote-timeout"
	if err := h.depart("replace", heldTx); err != nil {
		t.Fatal(err)
	}
	if h.f.states[fakeIID] != "Terminated" || h.f.held.drainCalls != 2 {
		t.Fatalf("state %s drain calls %d", h.f.states[fakeIID], h.f.held.drainCalls)
	}
	j := h.txJournal(heldTx)
	if u, _ := j.Last("drain-uncertain", nil); !sameValue(u["attempt"], 1) {
		t.Fatalf("drain-uncertain %v", u)
	}
	if _, ok := j.Last("drain-failed", nil); ok {
		t.Fatal("a drain-failed row")
	}
}

// test_unknown_drain_status_never_returns_the_member: every session drops
// while the move runs, and status cannot reach the agent: unknown is not
// proof the move ended.
func TestDepartUnknownDrainStatusNeverReturnsTheMember(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	h.f.held.drainMode = "drop-running"
	h.f.held.statusDrain = func(map[string]any) map[string]any {
		return map[string]any{"state": "unknown", "incarnation": nil, "transaction": nil, "step": nil,
			"result": nil, "error": "context deadline exceeded"}
	}
	if err := h.depart("replace", heldTx); !isStop(err, "drain-moving") {
		t.Fatalf("depart = %v", err)
	}
	if h.f.states[fakeIID] != "Standby" || countOf(h.verbs(), "exit") != 0 || h.activeTx() != heldTx {
		t.Fatalf("state %s verbs %v active %q", h.f.states[fakeIID], h.verbs(), h.activeTx())
	}
	row, _ := h.txJournal(heldTx).Last("return-refused-moving", nil)
	if d, _ := row["drain"].(map[string]any); d["state"] != "unknown" {
		t.Fatalf("return-refused-moving %v", row)
	}
	if !strings.Contains(h.out.String(), Text("drain_moving", "config", "/etc/carlos-group/test.json",
		"iid", fakeIID, "transaction", heldTx)) {
		t.Fatal("no drain-moving instruction")
	}
	h.f.held.statusDrain = nil
	cancelThenResume(t, h)
}

// test_dropped_sessions_after_a_finished_move_return_fenced.
func TestDepartDroppedSessionsAfterAFinishedMoveReturnFenced(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	h.f.held.drainMode = "drop-done"
	refusedWith(t, h.depart("replace", heldTx), "drain_failed")
	if h.f.held.drainCalls != DrainTries {
		t.Fatalf("drain calls %d", h.f.held.drainCalls)
	}
	h.mustReturned(heldTx)
}

// test_lock_still_naming_member_refuses_action.
func TestDepartLockStillNamingMemberRefusesAction(t *testing.T) {
	for _, owner := range []string{
		fmt.Sprintf("box/v1;ref=%s;iid=%s;pid=9;ha=1", ref(fakeIID), fakeIID),
		fmt.Sprintf("box/v1;ref=other;iid=%s;pid=9;ha=1", fakeIID),
		ref(fakeIID) + ":4242",
	} {
		t.Run(owner, func(t *testing.T) {
			h := newHeldHarness(t, 2, nil)
			l := heldLock(ref(fakePeer), fakePeer)
			l["owner"] = owner
			h.f.held.locks["blog"] = l
			if err := h.depart("replace", heldTx); !isRefusal(err) {
				t.Fatalf("depart = %v", err)
			}
			h.mustReturned(heldTx)
			h.mustDrainReasons(heldTx, Text("lock_held", "hosts", "blog"))
		})
	}
}

// test_marker_and_other_owner_locks_pass.
func TestDepartMarkerAndOtherOwnerLocksPass(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	h.f.held.locks["a"] = heldMarker(ref(fakeIID))
	h.f.held.locks["b"] = heldLock(ref(fakeIID)+"x", fakePeer)
	if err := h.depart("replace", heldTx); err != nil {
		t.Fatal(err)
	}
	if h.f.states[fakeIID] != "Terminated" {
		t.Fatalf("state %s", h.f.states[fakeIID])
	}
	// Every host was listed: shop, blog, idle, a and b.
	row, _ := h.txJournal(heldTx).Last("response", map[string]any{"op": "lock_hosts"})
	if !sameValue(row["result"], []any{"a", "b", "blog", "idle", "shop"}) {
		t.Fatalf("hosts %v", row["result"])
	}
}

// test_stale_incarnation_refuses_action: the agent no longer reports this
// drain.
func TestDepartStaleIncarnationRefusesAction(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	h.f.held.afterDrain = func() { h.f.held.drainState = idleDrain(heldRestarted) }
	if err := h.depart("replace", heldTx); !isRefusal(err) {
		t.Fatalf("depart = %v", err)
	}
	h.mustReturned(heldTx)
	h.mustDrainReasons(heldTx, Text("drain_void"))
}

// test_failed_drain_after_agent_restart_still_returns: the drain fails
// because the agent restarted; the member still returns, fenced.
func TestDepartFailedDrainAfterAgentRestartStillReturns(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	h.f.held.afterDrain = h.f.restartAgent
	if err := h.depart("replace", heldTx); !isRefusal(err) {
		t.Fatalf("depart = %v", err)
	}
	h.mustReturned(heldTx)
	if h.f.edge(fakeIID)["identity"] == "boot-"+fakeIID+":100:100" {
		t.Fatal("the agent did not restart")
	}
	if h.f.held.tenantStart() {
		t.Fatal("a fenced member started a tenant")
	}
}

// test_lock_sweep_bucket_is_the_config: the member's edges file names
// another bucket: refuse, never sweep it.
func TestDepartLockSweepBucketIsTheConfig(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	h.f.held.edgesBody = func(r string, body map[string]any) {
		if r == ref(fakeIID) {
			body["data_bucket"] = "other-bucket"
		}
	}
	if err := h.depart("replace", heldTx); !isRefusal(err) {
		t.Fatalf("depart = %v", err)
	}
	h.mustReturned(heldTx)
	if n := countOf(h.f.ops(), "lock_hosts") + countOf(h.f.ops(), "lock_list"); n != 0 {
		t.Fatalf("%d data bucket listings", n)
	}
	h.mustDrainReasons(heldTx, Text("data_bucket_mismatch", "bucket", "other-bucket"))
}

// test_lock_sweep_must_see_moved_hosts: the drain moved blog; a sweep
// that finds no blog lock looked in the wrong place.
func TestDepartLockSweepMustSeeMovedHosts(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	h.f.held.locks["blog"] = nil
	if err := h.depart("replace", heldTx); !isRefusal(err) {
		t.Fatalf("depart = %v", err)
	}
	h.mustReturned(heldTx)
	h.mustDrainReasons(heldTx, Text("lock_sweep_missed", "host", "blog"))
}

// test_changed_incarnation_with_finished_drain_refuses: a second agent
// that reports the same finished drain is still void.
func TestDepartChangedIncarnationWithFinishedDrainRefuses(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	h.f.held.afterDrain = func() { h.f.held.drainState["incarnation"] = heldRestarted }
	if err := h.depart("replace", heldTx); !isRefusal(err) {
		t.Fatalf("depart = %v", err)
	}
	h.mustReturned(heldTx)
	h.mustDrainReasons(heldTx, Text("incarnation"))
}

// test_missing_fence_refuses_action.
func TestDepartMissingFenceRefusesAction(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	h.f.held.afterDrain = func() { h.f.held.fence = "" }
	if err := h.depart("replace", heldTx); !isRefusal(err) {
		t.Fatalf("depart = %v", err)
	}
	if h.f.states[fakeIID] != "InService" || countOf(h.verbs(), "terminate") != 0 {
		t.Fatalf("state %s verbs %v", h.f.states[fakeIID], h.verbs())
	}
	h.mustDrainReasons(heldTx, Text("fence_missing"))
}

// test_edge_still_running_holds_standby_until_proven.
func TestDepartEdgeStillRunningHoldsStandbyUntilProven(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	h.f.held.edgeStops = false
	refusedWith(t, h.depart("replace", heldTx), "edge_running")
	f := h.f
	if f.states[fakeIID] != "Standby" || f.minimum != 1 || f.desired != 1 || countOf(h.verbs(), "terminate") != 0 ||
		h.activeTx() != heldTx {
		t.Fatalf("state %s shape %d %d verbs %v", f.states[fakeIID], f.minimum, f.desired, h.verbs())
	}
	f.held.edgeStops = true
	if err := h.resume(); err != nil {
		t.Fatal(err)
	}
	if f.states[fakeIID] != "Terminated" || countOf(h.verbs(), "edge-stop") != 2 {
		t.Fatalf("state %s verbs %v", f.states[fakeIID], h.verbs())
	}
	// The resumed stop read the locks again after the edge was gone.
	j := h.txJournal(heldTx)
	stops := rowsOf(j, "edge-stopped")
	last := rowSeq(stops[len(stops)-1])
	read := false
	for _, r := range j.Rows() {
		if r["kind"] == "intent" && r["op"] == "lock_hosts" && rowSeq(r) > last {
			read = true
		}
	}
	if !read {
		t.Fatal("no lock sweep after the proven stop")
	}
	h.mustH4()
}

// Go-only: the stop is proven only by MainPID 0 and an inactive or failed
// unit; either half alone holds the member in Standby.
func TestDepartEdgeStopNeedsMainPIDZeroAndInactive(t *testing.T) {
	for _, answer := range []map[string]any{
		{"main_pid": int64(4242), "active_state": "inactive"},
		{"main_pid": int64(4242), "active_state": "failed"},
		{"main_pid": int64(0), "active_state": "deactivating"},
	} {
		t.Run(fmt.Sprint(answer), func(t *testing.T) {
			h := newHeldHarness(t, 2, nil)
			h.f.held.edgeStops, h.f.held.edgeStopAnswer = false, answer
			refusedWith(t, h.depart("replace", heldTx), "edge_running")
			if h.f.states[fakeIID] != "Standby" || countOf(h.verbs(), "terminate") != 0 {
				t.Fatalf("state %s verbs %v", h.f.states[fakeIID], h.verbs())
			}
		})
	}
}

// Go-only: a fence of another transaction is no fence of this one, before
// the action and after the stop.
func TestDepartOtherTransactionsFenceRefuses(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	h.f.held.afterDrain = func() { h.f.held.fence = "other-tx" }
	if err := h.depart("replace", heldTx); !isRefusal(err) {
		t.Fatalf("depart = %v", err)
	}
	h.mustDrainReasons(heldTx, Text("fence_missing"))
	h = newHeldHarness(t, 2, nil)
	h.f.before = func(op string, args map[string]any) error {
		if op == "session" && args["verb"] == "edge-stop" {
			h.f.held.fence = "other-tx"
		}
		return nil
	}
	refusedWith(t, h.depart("replace", heldTx), "fence_missing")
	if h.f.states[fakeIID] != "Standby" || countOf(h.verbs(), "terminate") != 0 {
		t.Fatalf("state %s verbs %v", h.f.states[fakeIID], h.verbs())
	}
}

// Go-only: the report must be this transaction's finished, fenced move
// from a known incarnation; anything else is a failed drain naming the
// report's own reasons when it gives some for this transaction.
func TestDepartDrainReportMustBeThisFencedMove(t *testing.T) {
	cases := map[string]struct {
		edit func(r map[string]any)
		want []string
	}{
		"other fence":         {func(r map[string]any) { r["fence"] = "other-tx" }, []string{Text("drain_report")}},
		"other step":          {func(r map[string]any) { r["step"] = "quiesce" }, []string{Text("drain_report")}},
		"short incarnation":   {func(r map[string]any) { r["incarnation"] = "1234" }, []string{Text("drain_report")}},
		"other transaction":   {func(r map[string]any) { r["transaction"], r["reasons"] = "other-tx", []any{"x"} }, []string{Text("drain_report")}},
		"reasons of this one": {func(r map[string]any) { r["result"], r["reasons"] = "failed", []any{"a", "b"} }, []string{"a", "b"}},
		"no report":           {func(r map[string]any) { delete(r, "v") }, nil},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHeldHarness(t, 2, nil)
			h.f.held.reportEdit = c.edit
			if name == "no report" {
				h.f.held.drainMode = "refused"
				c.want = []string{Text("drain_report")}
			}
			refusedWith(t, h.depart("replace", heldTx), "drain_failed")
			h.mustDrainReasons(heldTx, c.want...)
			if _, ok := h.txJournal(heldTx).Last("drained", nil); ok {
				t.Fatal("a drained row")
			}
		})
	}
}

// Go-only: before the action the agent must report this transaction's
// move finished ok; a move it reports running or failed voids the drain.
func TestDepartPreActionNeedsTheFinishedMove(t *testing.T) {
	for _, result := range []string{"running", "failed"} {
		t.Run(result, func(t *testing.T) {
			h := newHeldHarness(t, 2, nil)
			h.f.held.afterDrain = func() { h.f.held.drainState["result"] = result }
			if err := h.depart("replace", heldTx); !isRefusal(err) {
				t.Fatalf("depart = %v", err)
			}
			h.mustDrainReasons(heldTx, Text("drain_void"))
		})
	}
}

// test_restart_after_last_check_is_fenced_and_stopped: the provider call
// is delayed by 30 s and the agent restarts after the tool's final check;
// its tenant start is refused by the fence, which is still this
// transaction's when the provider acts.
func TestDepartRestartAfterLastCheckIsFencedAndStopped(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	var finalCheck int64 = -1
	h.afterEvent = func(kind string, row Row) {
		if kind == "edge-stopped" {
			finalCheck = rowSeq(row)
		}
	}
	var start *bool
	fence := ""
	h.f.before = func(op string, _ map[string]any) error {
		if op == "terminate" && start == nil {
			h.f.sleep(30 * time.Second)
			h.f.restartAgent()
			s := h.f.held.tenantStart()
			start, fence = &s, h.f.held.fence
		}
		return nil
	}
	if err := h.depart("replace", heldTx); err != nil {
		t.Fatal(err)
	}
	if finalCheck < 0 || start == nil || *start || fence != heldTx || h.f.states[fakeIID] != "Terminated" {
		t.Fatalf("final check %d start %v fence %q state %s", finalCheck, start, fence, h.f.states[fakeIID])
	}
	h.mustH4()
}

// test_entering_standby_is_waited_for.
func TestDepartEnteringStandbyIsWaitedFor(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	h.f.held.enteringPolls = 3
	h.f.after = func(name string) {
		if name == "enter" {
			// Entry is asynchronous: still registered while it settles.
			h.f.states[fakeIID], h.f.tg[fakeIID] = "EnteringStandby", "draining"
		}
	}
	var polls []string
	h.f.wrap = func(op string, _ map[string]any, result any, err error) (any, error) {
		if op == "group" && err == nil {
			polls = append(polls, result.(GroupView).Members[fakeIID].Raw)
		}
		return result, err
	}
	if err := h.depart("replace", heldTx); err != nil {
		t.Fatal(err)
	}
	if countOf(polls, "EnteringStandby") == 0 || h.f.states[fakeIID] != "Terminated" {
		t.Fatalf("polls %v state %s", polls, h.f.states[fakeIID])
	}
	// Nothing ran against the member before the settled Standby state.
	if want := []string{"minimum", "enter", "drain", "edge-stop", "terminate", "desired", "minimum"}; !reflect.DeepEqual(h.verbs(), want) {
		t.Fatalf("verbs %v", h.verbs())
	}
}

// cutTerminateRows is cut_terminate_rows: the process dies writing the
// terminate's error row, so the journal keeps only its intent.
func cutTerminateRows(h *harness) {
	h.beforeEvent = func(kind string, data map[string]any) {
		if kind == "error" && data["op"] == "terminate" {
			panic(fakeDeath{"cut"})
		}
	}
}

func mustUnanswered(t *testing.T, h *harness) {
	t.Helper()
	j := h.txJournal(heldTx)
	if _, ok := j.Last("intent", map[string]any{"op": "terminate"}); !ok {
		t.Fatal("no terminate intent")
	}
	for _, k := range []string{"error", "response"} {
		if _, ok := j.Last(k, map[string]any{"op": "terminate"}); ok {
			t.Fatalf("a terminate %s row", k)
		}
	}
}

// test_hard_cut_after_terminate_intent_resumes: the process dies after
// the durable terminate intent and before any error or response row.
func TestDepartHardCutAfterTerminateIntentResumes(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	h.f.fault, h.f.faultAt, h.f.failBefore = "death", 5, true
	cutTerminateRows(h)
	if !expectDeath(t, func() { h.depart("replace", heldTx) }) {
		t.Fatal("no death")
	}
	mustUnanswered(t, h)
	if h.f.states[fakeIID] != "Standby" {
		t.Fatalf("state %s", h.f.states[fakeIID])
	}
	h.beforeEvent = nil
	if err := h.resume(); err != nil {
		t.Fatal(err)
	}
	f := h.f
	if countOf(f.writes, "terminate") != 1 || f.states[fakeIID] != "Terminated" || f.minimum != 2 || f.desired != 2 ||
		h.activeTx() != "" {
		t.Fatalf("writes %v state %s shape %d %d", f.writes, f.states[fakeIID], f.minimum, f.desired)
	}
	h.mustH4()
}

// test_sent_terminate_is_not_repeated: a cut after the provider received
// the terminate, before any row: the member still reads Standby for a
// while, but the provider's activity shows the terminate, so resume waits
// instead of resending.
func TestDepartSentTerminateIsNotRepeated(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	h.f.fault, h.f.faultAt = "death", 5
	cutTerminateRows(h)
	if !expectDeath(t, func() { h.depart("replace", heldTx) }) {
		t.Fatal("no death")
	}
	f := h.f
	if countOf(f.writes, "terminate") != 1 {
		t.Fatalf("writes %v", f.writes)
	}
	f.states[fakeIID] = "Standby"
	f.held.terminatedAt = time.Time{}
	f.activity = append(f.activity, Activity{ID: "terminate-1", Kind: "terminate", Status: "InProgress",
		Time: f.now.UnixMilli()})
	f.held.settles = append(f.held.settles, termSettle{at: f.now.Add(20 * time.Second)})
	h.beforeEvent = nil
	if err := h.resume(); err != nil {
		t.Fatal(err)
	}
	if countOf(f.writes, "terminate") != 1 || f.states[fakeIID] != "Terminated" || h.activeTx() != "" {
		t.Fatalf("writes %v state %s", f.writes, f.states[fakeIID])
	}
}

// test_failed_or_cancelled_activity_after_unanswered_intent_is_retried.
func TestDepartFailedOrCancelledActivityAfterUnansweredIntentIsRetried(t *testing.T) {
	for _, status := range []string{"Failed", "Cancelled"} {
		t.Run(status, func(t *testing.T) {
			h := newHeldHarness(t, 2, nil)
			h.f.held.outcomes = []termOutcome{{status: status}}
			h.f.fault, h.f.faultAt = "death", 5
			cutTerminateRows(h)
			if !expectDeath(t, func() { h.depart("replace", heldTx) }) {
				t.Fatal("no death")
			}
			mustUnanswered(t, h)
			if h.f.states[fakeIID] != "Standby" {
				t.Fatalf("state %s", h.f.states[fakeIID])
			}
			h.beforeEvent = nil
			start := len(h.f.calls)
			if err := h.resume(); err != nil {
				t.Fatal(err)
			}
			f := h.f
			if f.states[fakeIID] != "Terminated" || countOf(f.writes, "terminate") != 2 {
				t.Fatalf("state %s writes %v", f.states[fakeIID], f.writes)
			}
			// The retry re-ran the stop proof, the fence read and the lock
			// sweep before the provider call.
			var after []string
			for _, c := range f.calls[start:] {
				name := c.Op
				if c.Op == "session" {
					name = "session:" + c.Args["verb"].(string)
				}
				after = append(after, name)
			}
			second := indexOf(after, "terminate", 0)
			stop := indexOf(after, "session:edge-stop", 0)
			if stop < 0 || stop > second || indexOf(after, "session:status", stop) > second ||
				indexOf(after, "session:status", stop) < 0 || indexOf(after, "lock_hosts", stop) > second ||
				indexOf(after, "lock_hosts", stop) < 0 {
				t.Fatalf("calls after resume %v", after)
			}
			if f.minimum != 2 || f.desired != 2 {
				t.Fatalf("shape %d %d", f.minimum, f.desired)
			}
			row, _ := h.txJournal(heldTx).Last("terminate-decision", map[string]any{"action": "retry"})
			facts, _ := row["facts"].(map[string]any)
			acts, _ := facts["activities"].([]any)
			if len(acts) == 0 || acts[len(acts)-1].(map[string]any)["status"] != status {
				t.Fatalf("retry decision %v", row)
			}
			h.mustH4()
		})
	}
}

func indexOf(xs []string, x string, from int) int {
	for i := from; i < len(xs); i++ {
		if xs[i] == x {
			return i
		}
	}
	return -1
}

// test_quick_failure_then_accepted_retry_is_not_resent: the first attempt
// fails at once; the retry, inside the 5 s skew allowance, is accepted but
// its activity is not listed for 20 s. The old Failed activity must not
// resend or stop it.
func TestDepartQuickFailureThenAcceptedRetryIsNotResent(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	h.f.held.outcomes = []termOutcome{{status: "Failed"}, {lagging: true}}
	if err := h.depart("replace", heldTx); err != nil {
		t.Fatal(err)
	}
	if countOf(h.f.writes, "terminate") != 2 || h.f.states[fakeIID] != "Terminated" {
		t.Fatalf("writes %v state %s", h.f.writes, h.f.states[fakeIID])
	}
	j := h.txJournal(heldTx)
	var intents []Row
	for _, r := range rowsOf(j, "intent") {
		if r["op"] == "terminate" {
			intents = append(intents, r)
		}
	}
	if len(intents) != 2 || rowAtMS(intents[1])-rowAtMS(intents[0]) >= 5000 {
		t.Fatalf("intents %v", intents)
	}
	var waits []map[string]any
	for _, r := range rowsOf(j, "terminate-decision") {
		if r["action"] == "wait" {
			waits = append(waits, r["facts"].(map[string]any))
		}
	}
	if len(waits) == 0 || waits[0]["activity_id"] != "terminate-lagging" {
		t.Fatalf("waits %v", waits)
	}
	// The first attempt's Failed activity is known as a previous one.
	retry, _ := j.Last("terminate-decision", map[string]any{"action": "retry"})
	acts := retry["facts"].(map[string]any)["activities"].([]any)
	failed := acts[len(acts)-1].(map[string]any)
	if failed["status"] != "Failed" || !containsValue(waits[0]["previous_ids"], failed["id"].(string)) {
		t.Fatalf("failed %v previous %v", failed, waits[0]["previous_ids"])
	}
	resp, _ := j.Last("response", map[string]any{"op": "terminate"})
	if resp["result"].(map[string]any)["activity"] != "terminate-lagging" {
		t.Fatalf("response %v", resp)
	}
	h.mustH4()
}

// test_persistent_failure_is_an_explicit_recoverable_fail.
func TestDepartPersistentFailureIsAnExplicitRecoverableFail(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	for i := 0; i < 1+TerminateRetries; i++ {
		h.f.held.outcomes = append(h.f.held.outcomes, termOutcome{status: "Failed"})
	}
	refusedWith(t, h.depart("replace", heldTx), "terminate_failed")
	f := h.f
	if countOf(f.writes, "terminate") != 1+TerminateRetries || f.states[fakeIID] != "Standby" ||
		h.activeTx() != heldTx || !f.now.Before(fakeStart.Add(standbyWait)) {
		t.Fatalf("writes %v state %s now %v", f.writes, f.states[fakeIID], f.now)
	}
	// The provider is fixed: resume decides afresh and completes.
	if err := h.resume(); err != nil {
		t.Fatal(err)
	}
	if f.states[fakeIID] != "Terminated" || f.minimum != 2 || f.desired != 2 || h.activeTx() != "" {
		t.Fatalf("state %s shape %d %d", f.states[fakeIID], f.minimum, f.desired)
	}
}

// test_provider_changing_desired_on_terminate_fails: the provider check
// behind H4 is a failed probe, which blocks further rolls.
func TestDepartProviderChangingDesiredOnTerminateFails(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	h.f.after = func(name string) {
		if name == "terminate" {
			h.f.desired++
		}
	}
	if err := h.depart("replace", heldTx); !isStop(err, "failed-probe") {
		t.Fatalf("depart = %v", err)
	}
	if !blockedFlag(h) || countOf(h.verbs(), "desired") != 0 {
		t.Fatalf("blocked %v verbs %v", blockedFlag(h), h.verbs())
	}
}

// CancelDrainTests.

func failedDrain(t *testing.T) *harness {
	t.Helper()
	h := newHeldHarness(t, 2, nil)
	h.f.held.drainMode = "fail"
	if err := h.depart("replace", heldTx); !isRefusal(err) {
		t.Fatalf("depart = %v", err)
	}
	if h.f.held.fence != heldTx {
		t.Fatalf("fence %q", h.f.held.fence)
	}
	return h
}

// test_cancel_lifts_fence_after_failed_drain.
func TestCancelDrainLiftsFenceAfterFailedDrain(t *testing.T) {
	h := failedDrain(t)
	if err := h.cancelDrain(fakeIID, heldTx); err != nil {
		t.Fatal(err)
	}
	if h.f.held.fence != "" || !h.f.held.tenantStart() || !strings.Contains(h.out.String(), Text("cancelled")) {
		t.Fatalf("fence %q output %s", h.f.held.fence, h.out.String())
	}
	j := h.txJournal(heldTx)
	if _, ok := j.Last("drain-cancelled", nil); !ok {
		t.Fatal("no drain-cancelled row")
	}
	intent, _ := j.Last("intent", map[string]any{"op": "session"})
	if !sameValue(intent["args"], map[string]any{"iid": fakeIID, "verb": "drain-cancel", "transaction": heldTx}) {
		t.Fatalf("intent %v", intent)
	}
	if h.activeTx() != "" {
		t.Fatal("cancel-drain opened a transaction")
	}
}

// test_refused_cancel_keeps_fence.
func TestCancelDrainRefusedKeepsFence(t *testing.T) {
	h := failedDrain(t)
	h.f.held.cancel = "refused"
	err := h.cancelDrain(fakeIID, heldTx)
	refusedWith(t, err, "cancel_failed")
	if !strings.Contains(err.Error(), "the fence stays") || h.f.held.fence != heldTx {
		t.Fatalf("err %v fence %q", err, h.f.held.fence)
	}
	if _, ok := h.txJournal(heldTx).Last("drain-cancel-failed", nil); !ok {
		t.Fatal("no drain-cancel-failed row")
	}
}

// test_cancel_proven_by_status: the verb exits 0 but status still shows
// the fence: not cancelled.
func TestCancelDrainProvenByStatus(t *testing.T) {
	h := failedDrain(t)
	h.f.held.cancel = "status-disagrees"
	refusedWith(t, h.cancelDrain(fakeIID, heldTx), "cancel_failed")
	if strings.Contains(h.out.String(), Text("cancelled")) {
		t.Fatal("said cancelled")
	}
	if _, ok := h.txJournal(heldTx).Last("drain-cancelled", nil); ok {
		t.Fatal("a drain-cancelled row")
	}
}

// test_cancel_only_for_a_failed_drain_of_this_member.
func TestCancelDrainOnlyForAFailedDrainOfThisMember(t *testing.T) {
	h := failedDrain(t)
	refusedWith(t, h.cancelDrain(fakePeer, heldTx), "cancel_refused")
	if err := h.cancelDrain(fakeIID, "missing"); err == nil {
		t.Fatal("cancel-drain of a missing journal")
	}
	for _, tx := range []string{"-x", "a b", ""} {
		refusedWith(t, h.cancelDrain(fakeIID, tx), "record")
	}
	h = newHeldHarness(t, 2, nil)
	if err := h.depart("replace", heldTx); err != nil {
		t.Fatal(err)
	}
	refusedWith(t, h.cancelDrain(fakeIID, heldTx), "cancel_refused")
	if countOf(h.verbs(), "drain-cancel") != 0 {
		t.Fatal("drain-cancel sent")
	}
}

// The departure halves of FloorTests: a floor below the rule closes the
// transaction floor-refused before any write; one that cannot be read
// refuses with no rule and leaves the transaction for resume or abandon.

func mustFloorRefused(t *testing.T, h *harness, reason string) {
	t.Helper()
	refusedWith(t, h.depart("replace", heldTx), "floor_refused")
	if len(h.verbs()) != 0 || h.activeTx() != "" {
		t.Fatalf("verbs %v active %q", h.verbs(), h.activeTx())
	}
	out := h.out.String()
	if !strings.Contains(out, Text("rule_dr4")) || !strings.Contains(out, reason) {
		t.Fatalf("output %s lacks the rule or %q", out, reason)
	}
	j := h.txJournal(heldTx)
	done, _ := j.Last("done", nil)
	floor, _ := j.Last("floor", nil)
	if done["outcome"] != "floor-refused" || floor["rule"] != "dr4" {
		t.Fatalf("done %v floor %v", done, floor)
	}
}

func TestDepartFloorRefused(t *testing.T) {
	t.Run("member without ha_handover", func(t *testing.T) {
		h := newHeldHarness(t, 2, nil)
		h.f.haHandover[ref(fakePeer)] = nil
		mustFloorRefused(t, h, Text("floor_box", "box", ref(fakePeer)))
	})
	t.Run("member with other ha_handover", func(t *testing.T) {
		h := newHeldHarness(t, 2, nil)
		h.f.haHandover[ref(fakeIID)] = int64(2)
		mustFloorRefused(t, h, Text("floor_box", "box", ref(fakeIID)))
	})
	t.Run("fixed forwarder without ha_handover", func(t *testing.T) {
		h := newHeldHarness(t, 2, nil)
		h.f.fixed["adi"] = fixedEdges{age: 5 * time.Second}
		mustFloorRefused(t, h, Text("floor_box", "box", "adi"))
	})
	t.Run("old pinned template", func(t *testing.T) {
		h := newHeldHarness(t, 2, nil)
		h.f.templateRelease = "v0.34.9"
		mustFloorRefused(t, h, Text("floor_template", "release", "v0.34.9"))
	})
	for _, key := range []string{"ha_floor", "data_prefix", "data_bucket"} {
		t.Run("no "+key, func(t *testing.T) {
			h := newHeldHarness(t, 2, func(c *Config) {
				switch key {
				case "ha_floor":
					c.HAFloor = nil
				case "data_prefix":
					c.DataPrefix = nil
				default:
					c.DataBucket = nil
				}
			})
			mustFloorRefused(t, h, Text("floor_config"))
		})
	}
}

// assert_floor_error at the departure: unreadable edges files and an
// uncomparable template refuse before any write and record no rule.
func TestDepartFloorErrorRefusesWithoutDR4(t *testing.T) {
	cases := map[string]struct {
		setup  func(h *harness)
		reason string
	}{
		"uncomparable template": {func(h *harness) { h.f.templateRelease = "v0.35.0-rc1" },
			Text("floor_template", "release", "v0.35.0-rc1")},
		"unreadable edges file": {func(h *harness) {
			h.f.wrap = func(op string, args map[string]any, result any, err error) (any, error) {
				if op == "edges" && args["box_ref"] == "adi" {
					return nil, Uncertain{Key: "api"}
				}
				return result, err
			}
		}, Text("floor_unreadable", "key", "control/edges/adi.json")},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHeldHarness(t, 2, nil)
			c.setup(h)
			refusedWith(t, h.depart("replace", heldTx), "floor_error")
			if len(h.verbs()) != 0 || strings.Contains(h.out.String(), Text("rule_dr4")) ||
				!strings.Contains(h.out.String(), c.reason) {
				t.Fatalf("verbs %v output %s", h.verbs(), h.out.String())
			}
			j := h.txJournal(heldTx)
			if _, ok := j.Last("floor", nil); ok {
				t.Fatal("a floor row")
			}
			if _, ok := j.Last("floor-error", nil); !ok {
				t.Fatal("no floor-error row")
			}
			// The transaction stays open; nothing was written, so abandon closes it.
			if h.activeTx() != heldTx {
				t.Fatalf("active %q", h.activeTx())
			}
			if err := h.locked(func(e *Engine) error { return e.Abandon(bg, heldTx) }); err != nil {
				t.Fatalf("abandon: %v", err)
			}
		})
	}
}

// test_stale_box_is_not_live, through a whole replace.
// The floor counts every present edges file whatever its age (held floor
// capability ruling, 2026-11-10): an hours-old file that says
// ha_handover: 1 is counted and met, and one without it is DR-4.
func TestDepartCountsOldEdgesFiles(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	h.f.fixed["old"] = fixedEdges{haHandover: int64(1), age: 6 * time.Hour}
	if err := h.depart("replace", heldTx); err != nil {
		t.Fatal(err)
	}
	floor, _ := h.txJournal(heldTx).Last("floor", nil)
	if h.f.states[fakeIID] != "Terminated" || floor["rule"] != "drain" || !containsValue(floor["live"], "old") {
		t.Fatalf("state %s floor %v", h.f.states[fakeIID], floor)
	}
	h = newHeldHarness(t, 2, nil)
	h.f.fixed["old"] = fixedEdges{haTake: int64(1), age: 6 * time.Hour}
	mustFloorRefused(t, h, Text("floor_box", "box", "old"))
}

// A declared fixed box whose first PUT failed has no file: the depart is
// floor-refused, naming it, before any write.
func TestDepartDeclaredFixedBoxWithoutAFile(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	delete(h.f.fixed, "adi")
	mustFloorRefused(t, h, Text("floor_fixed_missing", "box", "adi"))
}

// The drain request names the floor's population, read once: every box
// the floor row counted, the member excluded (held floor capability
// ruling, 2026-11-10). An old file and a fixed box are on it like a peer.
func TestDepartDrainNamesTheFloorPopulation(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	h.f.fixed["olden"] = fixedEdges{haHandover: int64(1), age: 6 * time.Hour}
	if err := h.depart("replace", heldTx); err != nil {
		t.Fatal(err)
	}
	j := h.txJournal(heldTx)
	var peers any
	for _, r := range j.Rows() {
		if a, ok := r["args"].(map[string]any); ok && r["kind"] == "intent" && a["verb"] == "drain" {
			peers = a["peers"]
		}
	}
	if !sameValue(peers, []any{"adi", ref(fakePeer), "olden"}) {
		t.Fatalf("drain peers %v, want the floor's live list without the member", peers)
	}
}

// drainPeersFrom journals one floor row and builds the drain list from it,
// as a resumed transaction would.
func drainPeersFrom(t *testing.T, row map[string]any) ([]string, error) {
	t.Helper()
	h := newHeldHarness(t, 2, nil)
	e := h.journaled()
	e.header = Row{"iid": fakeIID, "identity": map[string]any{"box_ref": ref(fakeIID)}}
	if _, err := e.event("floor", row); err != nil {
		t.Fatal(err)
	}
	return e.drainPeers()
}

func markedFloor(live any, present bool) map[string]any {
	row := map[string]any{"rule": "drain", "reasons": []any{}, "population": floorPopulation,
		"ha_floor": "v0.35.0", "releases": map[string]any{}}
	if present {
		row["live"] = live
	}
	return row
}

// Astra r3 F3.2: the floor row's live list must be a present JSON array of
// valid, distinct box references. Absent, null or another type, a bad
// element and a duplicate each refuse; they never mean "no peers". The
// empty list is an actual empty array, or one holding only the member.
func TestDrainPeersNeedAStrictLiveList(t *testing.T) {
	for name, c := range map[string]struct {
		live    any
		present bool
	}{
		"absent": {nil, false}, "null": {nil, true}, "string": {"adi", true}, "bool": {true, true},
		"object": {map[string]any{"adi": true}, true}, "number": {int64(1), true},
		"bad element": {[]any{"adi", "a b"}, true}, "non-string element": {[]any{"adi", int64(1)}, true},
		"duplicate": {[]any{"adi", "adi"}, true}, "dash first": {[]any{"-adi"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			peers, err := drainPeersFrom(t, markedFloor(c.live, c.present))
			if refusalKey(err) != "floor_population" || peers != nil {
				t.Fatalf("peers %v, %v; want floor_population", peers, err)
			}
		})
	}
	for name, live := range map[string][]any{"empty": {}, "only the member": {ref(fakeIID)}} {
		if peers, err := drainPeersFrom(t, markedFloor(live, true)); err != nil || peers == nil || len(peers) != 0 {
			t.Fatalf("%s: peers %#v, %v; want an empty list", name, peers, err)
		}
	}
	peers, err := drainPeersFrom(t, markedFloor([]any{"adi", ref(fakeIID), ref(fakePeer)}, true))
	if err != nil || !slices.Equal(peers, []string{"adi", ref(fakePeer)}) {
		t.Fatalf("a marked row: %v, %v", peers, err)
	}
}

// Astra r3 F3.1: a floor row without this build's population marker was
// written by an older tool, whose live list kept only fresh files. It is
// never the drain's population: drainPeers refuses it, whatever its live
// list says.
func TestDrainPeersRefuseALegacyFloor(t *testing.T) {
	for name, pop := range map[string]any{"absent": nil, "other": "fresh-files", "number": int64(1)} {
		row := markedFloor([]any{"adi", ref(fakePeer)}, true)
		if pop == nil {
			delete(row, "population")
		} else {
			row["population"] = pop
		}
		if peers, err := drainPeersFrom(t, row); refusalKey(err) != "floor_legacy" || peers != nil {
			t.Fatalf("%s: peers %v, %v; want floor_legacy", name, peers, err)
		}
	}
}

// Astra r3 F3.1, end to end: the old verb writes its floor row (no
// population marker, and a live list that skipped adi, whose file is six
// hours old), then the process dies right after that durable row. The new
// verb resumes the transaction: it refuses before any drain request, and
// the journal holds no drain session intent.
func TestDepartResumeOfALegacyFloorRefusesBeforeTheDrain(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	h.f.fixed["adi"] = fixedEdges{haTake: int64(1), haHandover: int64(1), age: 6 * time.Hour}
	// The old Floor's row, exactly its keys: origin/main kept only files
	// at most 15 minutes old, so adi is not in live.
	h.beforeEvent = func(kind string, data map[string]any) {
		if kind == "floor" {
			delete(data, "population")
			data["live"] = []any{ref(fakeIID), ref(fakePeer)}
		}
	}
	h.afterEvent = func(kind string, _ Row) {
		if kind == "floor" {
			panic(fakeDeath{"after the floor"})
		}
	}
	if !expectDeath(t, func() { h.depart("replace", heldTx) }) {
		t.Fatal("no death after the floor row")
	}
	h.beforeEvent, h.afterEvent = nil, nil
	err := h.resume()
	if refusalKey(err) != "floor_legacy" {
		t.Fatalf("resume: %v, want floor_legacy", err)
	}
	for _, r := range h.txJournal(heldTx).Rows() {
		if a, ok := r["args"].(map[string]any); ok && r["kind"] == "intent" && a["verb"] == "drain" {
			t.Fatalf("a drain session intent: %v", r)
		}
	}
	if floor, _ := h.txJournal(heldTx).Last("floor", nil); floor["population"] != nil || containsValue(floor["live"], "adi") {
		t.Fatalf("the legacy floor row was rewritten: %v", floor)
	}
}

// RemoveTests and RemoveMinimumTests.

func removeHarness(t *testing.T, pools map[string]any) *harness {
	h := newHeldHarness(t, 3, nil)
	h.f.held.pools = pools
	return h
}

// test_remove_leaves_n_minus_one_and_names_box_count.
func TestDepartRemoveLeavesNMinusOneAndNamesBoxCount(t *testing.T) {
	third := ref(fmt.Sprintf("i-%017x", 2))
	h := removeHarness(t, map[string]any{ref(fakeIID): []any{"shop"}, ref(fakePeer): []any{"shop"}, third: []any{"blog"}})
	if err := h.depart("remove", heldTx); err != nil {
		t.Fatalf("%v\n%s", err, h.out.String())
	}
	f := h.f
	if want := []string{"minimum", "enter", "drain", "edge-stop", "terminate"}; !reflect.DeepEqual(h.verbs(), want) {
		t.Fatalf("verbs %v", h.verbs())
	}
	if f.minimum != 2 || f.desired != 2 || f.maximum != 3 || f.states[fakeIID] != "Terminated" {
		t.Fatalf("shape %d %d %d state %s", f.minimum, f.desired, f.maximum, f.states[fakeIID])
	}
	if _, ok := f.states[replacementIID]; ok {
		t.Fatal("a replacement launched")
	}
	h.mustH4()
	if !strings.Contains(h.out.String(), Text("removed", "n", "2")) {
		t.Fatalf("output %s", h.out.String())
	}
	if done, _ := h.txJournal(heldTx).Last("done", nil); done["outcome"] != "removed" {
		t.Fatalf("done %v", done)
	}
}

func mustPreflightRefused(t *testing.T, h *harness, err error, key string) {
	t.Helper()
	refusedWith(t, err, key)
	if len(h.verbs()) != 0 {
		t.Fatalf("verbs %v", h.verbs())
	}
	if done, _ := h.txJournal(heldTx).Last("done", nil); done["outcome"] != "preflight-refused" {
		t.Fatalf("done %v", done)
	}
}

// test_remove_refuses_an_unserved_pool.
func TestDepartRemoveRefusesAnUnservedPool(t *testing.T) {
	third := ref(fmt.Sprintf("i-%017x", 2))
	h := removeHarness(t, map[string]any{ref(fakeIID): []any{"shop", "blog"}, ref(fakePeer): []any{"shop"}, third: nil})
	err := h.depart("remove", heldTx)
	mustPreflightRefused(t, h, err, "remove_pools")
	if err.Error() != Text("remove_pools", "pool", "blog") {
		t.Fatalf("err %v", err)
	}
}

// test_remove_refuses_unknown_member_pools.
func TestDepartRemoveRefusesUnknownMemberPools(t *testing.T) {
	h := removeHarness(t, map[string]any{ref(fakeIID): "shop"})
	mustPreflightRefused(t, h, h.depart("remove", heldTx), "remove_pools_unknown")
}

// test_remove_needs_two_survivors.
func TestDepartRemoveNeedsTwoSurvivors(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	mustPreflightRefused(t, h, h.depart("remove", heldTx), "remove_minimum")
}

// Go-only: the begin row names the kind and the caller; a chosen
// transaction must be one the box verbs take and unused; the kind must be
// replace or remove.
func TestDepartBeginRowAndArguments(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	refusedWith(t, h.depart("roll", heldTx), "unsupported")
	for _, tx := range []string{"-x", "probe-x", "a b", strings.Repeat("x", 81)} {
		refusedWith(t, h.depart("replace", tx), "record")
	}
	if len(h.f.calls) != 0 {
		t.Fatalf("calls %v", h.f.ops())
	}
	if err := h.depart("replace", ""); err != nil {
		t.Fatal(err)
	}
	tx := h.onlyTx()
	if !regexpHex32(tx) {
		t.Fatalf("generated transaction %q", tx)
	}
	begin := h.txJournal(tx).Rows()[0]
	if !sameValue(begin["header"], map[string]any{"kind": "replace"}) || begin["caller_user_id"] != h.f.userID {
		t.Fatalf("begin %v", begin)
	}
	// A finished transaction's id is taken.
	refusedWith(t, h.depart("replace", tx), "record")
}

func regexpHex32(s string) bool {
	if len(s) != 32 {
		return false
	}
	for _, c := range s {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}

// Review Focus 3: another account's transaction has a member parked
// (min != max): replace refuses on shape before any write.
func TestDepartRefusesForeignTransactionShape(t *testing.T) {
	h := newHeldHarness(t, 3, nil)
	other := h.f.order[2]
	h.f.minimum, h.f.desired = 2, 2
	h.f.states[other], h.f.tg[other] = "Standby", "unused"
	mustPreflightRefused(t, h, h.depart("replace", heldTx), "shape")
	if len(h.f.writes) != 0 || h.activeTx() != "" {
		t.Fatalf("writes %v active %q", h.f.writes, h.activeTx())
	}
}

// DrainedRollTests: the roll drains when the floor holds.

func (h *harness) heldRoll() error { return h.runRollTx("t6-roll") }

// test_roll_drains_before_apply_and_lifts_fence_after_exit.
func TestDrainedRollDrainsBeforeApplyAndLiftsFenceAfterExit(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	var applyFence string
	var clearSeen []any
	h.f.before = func(op string, args map[string]any) error {
		if op == "session" && args["verb"] == "fence-clear" {
			clearSeen = []any{h.f.states[fakeIID], h.f.minimum, h.f.desired}
		}
		if op == "session" && args["verb"] == "apply" {
			applyFence = h.f.held.fence
		}
		return nil
	}
	if err := h.heldRoll(); err != nil {
		t.Fatalf("%v\n%s", err, h.out.String())
	}
	f := h.f
	want := []string{"prepare", "minimum", "enter", "drain", "permit", "apply", "exit", "fence-clear", "minimum", "revoke"}
	if !reflect.DeepEqual(f.writes, want) {
		t.Fatalf("writes %v", f.writes)
	}
	// apply restarted the edge behind the fence; the fence is lifted only
	// after ExitStandby, and before minimum is restored.
	if applyFence != "t6-roll" || !reflect.DeepEqual(clearSeen, []any{"InService", 1, 2}) || f.held.fence != "" {
		t.Fatalf("apply fence %q fence-clear seen %v fence %q", applyFence, clearSeen, f.held.fence)
	}
	if f.minimum != 2 || f.desired != 2 || f.boxes[fakeIID]["binary_sha256"] != newSHA || h.activeTx() != "" {
		t.Fatalf("shape %d %d binary %v", f.minimum, f.desired, f.boxes[fakeIID]["binary_sha256"])
	}
	var line string
	for _, l := range strings.Split(h.out.String(), "\n") {
		if strings.HasPrefix(l, "{") {
			line = l
			break
		}
	}
	var summary map[string]any
	if err := json.Unmarshal([]byte(line), &summary); err != nil {
		t.Fatalf("summary %q: %v", line, err)
	}
	wantSummary := map[string]any{"transaction": "t6-roll", "transaction_kind": "roll", "member": fakeIID,
		"hosts_moved": 1.0, "hosts_released": 0.0, "longest_hold_ms": 1500.0, "todays_answer": 0.0,
		"connections_closed_at_bound": 0.0}
	if !reflect.DeepEqual(summary, wantSummary) {
		t.Fatalf("summary %v", summary)
	}
	if !strings.Contains(line, `"hosts_moved": 1, `) {
		t.Fatalf("summary is not Python's json.dumps: %s", line)
	}
	j := h.txJournal("t6-roll")
	report, _ := j.Last("report", nil)
	floor, _ := j.Last("floor", nil)
	checked, _ := j.Last("pre-action-checked", nil)
	apply, _ := j.Last("intent", map[string]any{"op": "session", "args": map[string]any{"iid": fakeIID, "verb": "apply"}})
	if !sameValue(report["hosts_moved"], 1) || floor["rule"] != "drain" || apply == nil || rowSeq(checked) >= rowSeq(apply) {
		t.Fatalf("report %v floor %v checked %v apply %v", report, floor, checked, apply)
	}
	h.mustH4()
}

// test_roll_failed_drain_returns_unchanged.
func TestDrainedRollFailedDrainReturnsUnchanged(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	h.f.held.drainMode = "fail"
	refusedWith(t, h.heldRoll(), "drain_failed")
	if want := []string{"prepare", "minimum", "enter", "drain", "exit", "minimum"}; !reflect.DeepEqual(h.f.writes, want) {
		t.Fatalf("writes %v", h.f.writes)
	}
	if h.f.boxes[fakeIID]["binary_sha256"] != oldSHA {
		t.Fatal("the artifact changed")
	}
	h.mustReturned("t6-roll")
}

// test_roll_lock_after_permit_returns_and_revokes.
func TestDrainedRollLockAfterPermitReturnsAndRevokes(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	h.f.held.locks["blog"] = heldLock(ref(fakeIID), fakeIID)
	if err := h.heldRoll(); !isRefusal(err) {
		t.Fatalf("roll = %v", err)
	}
	want := []string{"prepare", "minimum", "enter", "drain", "permit", "exit", "minimum", "revoke"}
	if !reflect.DeepEqual(h.f.writes, want) {
		t.Fatalf("writes %v", h.f.writes)
	}
	if h.f.boxes[fakeIID]["binary_sha256"] != oldSHA {
		t.Fatal("the artifact changed")
	}
	h.mustReturned("t6-roll")
}

// test_roll_below_floor_uses_dr4_and_says_so.
func TestDrainedRollBelowFloorUsesDR4AndSaysSo(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	h.f.haHandover[ref(fakePeer)] = nil
	if err := h.heldRoll(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(h.f.writes, rollOrder) {
		t.Fatalf("writes %v", h.f.writes)
	}
	out := h.out.String()
	if !strings.Contains(out, Text("rule_dr4")) || !strings.Contains(out, Text("floor_box", "box", ref(fakePeer))) {
		t.Fatalf("output %s", out)
	}
}

// test_roll_to_release_below_floor_uses_dr4.
func TestDrainedRollToReleaseBelowFloorUsesDR4(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	h.f.version = "v0.34.0"
	if err := h.heldRoll(); err != nil {
		t.Fatal(err)
	}
	if countOf(h.f.writes, "drain") != 0 || !strings.Contains(h.out.String(), Text("floor_version", "release", "v0.34.0")) {
		t.Fatalf("writes %v output %s", h.f.writes, h.out.String())
	}
}

// test_drained_roll_resumes_after_every_write.
func TestDrainedRollResumesAfterEveryWrite(t *testing.T) {
	for boundary := 1; boundary <= 10; boundary++ {
		t.Run(fmt.Sprint(boundary), func(t *testing.T) {
			h := newHeldHarness(t, 2, nil)
			h.f.fault, h.f.faultAt = "death", boundary
			if !expectDeath(t, func() { h.heldRoll() }) {
				t.Fatal("no death")
			}
			if err := h.resume(); err != nil {
				t.Fatalf("resume: %v\n%s", err, h.out.String())
			}
			f := h.f
			if f.minimum != 2 || f.desired != 2 || f.states[fakeIID] != "InService" || f.held.fence != "" ||
				h.activeTx() != "" {
				t.Fatalf("shape %d %d state %s fence %q active %q", f.minimum, f.desired, f.states[fakeIID],
					f.held.fence, h.activeTx())
			}
			h.mustH4()
		})
	}
}

// test_listing_error_refuses_roll_without_dr4: once the store answers,
// resume chooses the rule and drains.
func TestDrainedRollListingErrorRefusesWithoutDR4(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	failing := func(op string, _ map[string]any, result any, err error) (any, error) {
		if op == "edges_list" {
			return nil, Uncertain{Key: "api"}
		}
		return result, err
	}
	h.f.wrap = failing
	if err := h.heldRoll(); err == nil {
		t.Fatal("roll passed an unreadable floor")
	}
	if !reflect.DeepEqual(h.f.writes, []string{"prepare"}) || strings.Contains(h.out.String(), Text("rule_dr4")) ||
		h.activeTx() != "t6-roll" {
		t.Fatalf("writes %v active %q", h.f.writes, h.activeTx())
	}
	if _, ok := h.txJournal("t6-roll").Last("floor", nil); ok {
		t.Fatal("a floor row")
	}
	h.f.wrap = nil
	if err := h.resume(); err != nil {
		t.Fatal(err)
	}
	if countOf(h.f.writes, "drain") == 0 || h.activeTx() != "" {
		t.Fatalf("writes %v", h.f.writes)
	}
}

// The drain summary is Python's json.dumps(sort_keys=True): ", " and ": "
// separators, None as null.
func TestDrainSummaryLine(t *testing.T) {
	got, err := pythonDumps(map[string]any{"b": nil, "a": []any{int64(1), "x"}, "c": json.Number("1.5")})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"a": [1, "x"], "b": null, "c": 1.5}`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
	if _, err := pythonDumps(map[string]any{"x": math.Inf(1)}); err == nil {
		t.Fatal("encoded an infinite number")
	}
}

// V10 (review fix, fail closed): replacement A is admitted while the
// departure is still pending; A goes and B comes up healthy. The watch
// fails the probe instead of finishing on A's admission.
func TestDepartChangedReplacementAfterAdmissionFails(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	h.f.held.departureDelay = 600 * time.Second
	const other = "i-0cccccccccccccccc"
	swapped := false
	h.afterEvent = func(kind string, _ Row) {
		if kind == "replacement-admitted" && !swapped {
			swapped = true
			f := h.f
			f.states[replacementIID] = "Terminated"
			delete(f.tg, replacementIID)
			f.addMember(other, "InService")
		}
	}
	err := h.depart("replace", heldTx)
	if !isStop(err, "failed-probe") || refusalKey(err) != "members" {
		t.Fatalf("depart = %v", err)
	}
	j := h.txJournal(heldTx)
	if _, ok := j.Last("done", nil); ok {
		t.Fatal("a done row")
	}
	if !blockedFlag(h) || h.activeTx() != heldTx {
		t.Fatalf("blocked %v active %q", blockedFlag(h), h.activeTx())
	}
	if n := len(rowsOf(j, "replacement-admitted")); n != 1 {
		t.Fatalf("%d admissions", n)
	}
}

// V11 (review fix, fail closed): desired and minimum were seen restored;
// an outside reduction afterwards fails the probe and is never raised
// again.
func TestDepartCapacityReducedAfterRestoreFails(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	h.afterEvent = func(kind string, _ Row) {
		if kind == "minimum-restored" {
			h.f.minimum, h.f.desired = 1, 1
		}
	}
	err := h.depart("replace", heldTx)
	if !isStop(err, "failed-probe") || refusalKey(err) != "desired_changed" {
		t.Fatalf("depart = %v", err)
	}
	if countOf(h.verbs(), "desired") != 1 || countOf(h.verbs(), "minimum") != 2 {
		t.Fatalf("verbs %v", h.verbs())
	}
	if _, ok := h.txJournal(heldTx).Last("done", nil); ok || !blockedFlag(h) {
		t.Fatalf("done or no flag (blocked %v)", blockedFlag(h))
	}
}

// V11: a restore whose answer was lost is settled by the next describe
// (recorded restored, not sent again); one that never reached the
// provider is sent again.
func TestDepartUnansweredRestoreRecovers(t *testing.T) {
	cases := []struct {
		name        string
		boundary    int
		before      bool
		fault       string
		desiredSent int
	}{
		{"desired answer lost", 6, false, "loss", 1},
		{"minimum answer lost", 7, false, "loss", 1},
		{"desired never sent", 6, true, "death", 2},
		{"minimum never sent", 7, true, "death", 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHeldHarness(t, 2, nil)
			h.f.fault, h.f.faultAt, h.f.failBefore = c.fault, c.boundary, c.before
			var err error
			died := expectDeath(t, func() { err = h.depart("replace", heldTx) })
			if !died && !isUncertain(err) {
				t.Fatalf("depart = %v", err)
			}
			if err := h.resume(); err != nil {
				t.Fatalf("resume: %v\n%s", err, h.out.String())
			}
			f := h.f
			if f.minimum != 2 || f.desired != 2 || h.activeTx() != "" || blockedFlag(h) {
				t.Fatalf("shape %d %d active %q", f.minimum, f.desired, h.activeTx())
			}
			if n := countOf(h.verbs(), "desired"); n != c.desiredSent {
				t.Fatalf("desired sent %d times: %v", n, h.verbs())
			}
			j := h.txJournal(heldTx)
			for _, k := range []string{"desired-restored", "minimum-restored"} {
				if len(rowsOf(j, k)) != 1 {
					t.Fatalf("%s rows %d", k, len(rowsOf(j, k)))
				}
			}
		})
	}
}

// Astra P1-2 (the r2 cut, departing from the script): an exit-intent row
// is written before ExitStandby is sent, so it proves nothing about the
// drain. A failed drain's return cut after that row, then resumed while
// the drain status is unknown or running, stops drain-moving and sends no
// ExitStandby.
func TestDepartReturnCutAfterExitIntentRechecksDrain(t *testing.T) {
	for _, status := range []string{"unknown", "running"} {
		t.Run(status, func(t *testing.T) {
			h := newHeldHarness(t, 2, nil)
			h.f.held.drainMode = "drop-done"
			h.f.before = func(op string, _ map[string]any) error {
				if op == "exit" {
					panic(fakeDeath{"exit"})
				}
				return nil
			}
			if !expectDeath(t, func() { h.depart("replace", heldTx) }) {
				t.Fatal("no cut at ExitStandby")
			}
			if _, ok := h.txJournal(heldTx).Last("exit-intent", nil); !ok || h.f.states[fakeIID] != "Standby" {
				t.Fatalf("exit-intent %v state %s", ok, h.f.states[fakeIID])
			}
			h.f.before = nil
			h.f.held.statusDrain = unknownDrain
			if status == "running" {
				h.f.held.statusDrain = func(map[string]any) map[string]any {
					return map[string]any{"state": "known", "incarnation": heldIncarnation,
						"transaction": heldTx, "step": "move", "result": "running"}
				}
			}
			calls := len(h.f.calls)
			if err := h.resume(); !isStop(err, "drain-moving") {
				t.Fatalf("resume = %v, want drain-moving", err)
			}
			for _, c := range h.f.calls[calls:] {
				if c.Op == "exit" {
					t.Fatal("ExitStandby sent while the drain may still move hosts")
				}
			}
			if h.f.states[fakeIID] != "Standby" || h.activeTx() != heldTx {
				t.Fatalf("state %s active %q", h.f.states[fakeIID], h.activeTx())
			}
		})
	}
}

// Astra P1-2: an ExitStandby refused before dispatch because its
// observation expired leaves an exit-intent row behind. The resumed
// attempt, with the drain status now unknown, stops drain-moving with no
// ExitStandby.
func TestDepartExpiredExitAttemptRechecksDrain(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	h.f.held.drainMode = "drop-done"
	expired := false
	h.beforeEvent = func(kind string, _ map[string]any) {
		if kind == "exit-intent" && !expired {
			expired = true
			h.f.now = h.f.now.Add(10 * time.Second)
			h.f.held.statusDrain = unknownDrain
		}
	}
	// The expired attempt stops the run as an operation error (admission).
	if err := h.depart("replace", heldTx); refusalKey(err) != "admission" || !expired {
		t.Fatalf("depart = %v (exit-intent %v), want admission", err, expired)
	}
	if err := h.resume(); !isStop(err, "drain-moving") {
		t.Fatalf("resume = %v, want drain-moving", err)
	}
	j := h.txJournal(heldTx)
	if r, _ := j.Last("error", map[string]any{"op": "exit"}); r["error"] != "ObservationExpired" || r["dispatched"] != false {
		t.Fatalf("exit error row %v", r)
	}
	if countOf(h.verbs(), "exit") != 0 || h.f.states[fakeIID] != "Standby" {
		t.Fatalf("verbs %v state %s", h.verbs(), h.f.states[fakeIID])
	}
}

// Fable P2-1 (V11): a restore AWS answered is not sent again. When the
// value is reduced outside the transaction after the answer but before a
// describe shows it at N, the watch fails the probe (desired_changed)
// instead of raising it again.
func TestDepartAnsweredRestoreReducedFails(t *testing.T) {
	for _, op := range []string{"desired", "minimum"} {
		t.Run(op, func(t *testing.T) {
			h := newHeldHarness(t, 2, nil)
			reduced := false
			h.afterEvent = func(kind string, r Row) {
				if kind != "response" || r["op"] != op || reduced {
					return
				}
				switch {
				case op == "desired" && h.f.desired == 2:
					h.f.desired, reduced = 1, true
				case op == "minimum" && h.f.minimum == 2:
					h.f.minimum, reduced = 1, true
				}
			}
			err := h.depart("replace", heldTx)
			if !reduced {
				t.Fatal("no restore was answered")
			}
			if !isStop(err, "failed-probe") || refusalKey(err) != "desired_changed" {
				t.Fatalf("depart = %v", err)
			}
			// Each restore is sent once; a desired failure stops before
			// the minimum restore.
			want := map[string]int{"desired": 1, "minimum": 2}
			if op == "desired" {
				want["minimum"] = 1
			}
			for k, n := range want {
				if countOf(h.verbs(), k) != n {
					t.Fatalf("%s sent %d times, want %d: %v", k, countOf(h.verbs(), k), n, h.verbs())
				}
			}
			if !blockedFlag(h) {
				t.Fatal("no divergence flag")
			}
		})
	}
}

// Fable P3-1: a failed drain's return closes the transaction and refuses
// drain_failed straight out of the return loop. No alert row follows the
// done row, and no AWS alert line is printed.
func TestDepartFailedDrainReturnNoAlertAfterDone(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	h.f.held.drainMode = "drop-done"
	refusedWith(t, h.depart("replace", heldTx), "drain_failed")
	rows := h.txJournal(heldTx).Rows()
	if last := rows[len(rows)-1]; last["kind"] != "done" || last["outcome"] != "drain-failed" {
		t.Fatalf("last row %v, want done drain-failed", last)
	}
	if alert := Text("line", "phase", "ALERT", "detail", Text("api")); strings.Contains(h.out.String(), alert) {
		t.Fatalf("an AWS alert after done:\n%s", h.out.String())
	}
	h.mustReturned(heldTx)
}
