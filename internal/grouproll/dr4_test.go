//go:build linux || darwin

package grouproll

import (
	"reflect"
	"strings"
	"testing"
)

// A roll under DR-4 (spec V13; dev W2 2026-11-10, agent manager 8a3d302
// P1): the member's edge restarts with no drain, so the roll must refuse
// a member a lock names. The sweep runs up front, before any group write,
// and again immediately before the permit's action.

// mustClosedWithoutGroupWrite: the only write was prepare, the
// transaction is closed with outcome, and the output said floor_refused.
func (h *harness) mustClosedWithoutGroupWrite(outcome string) {
	h.t.Helper()
	f := h.f
	if !reflect.DeepEqual(f.writes, []string{"prepare"}) {
		h.t.Fatalf("writes %v, want only prepare", f.writes)
	}
	if f.minimum != 2 || f.desired != 2 || f.maximum != 2 || f.states[fakeIID] != "InService" {
		h.t.Fatalf("group %d %d %d, member %s", f.minimum, f.desired, f.maximum, f.states[fakeIID])
	}
	if f.boxes[fakeIID]["binary_sha256"] != oldSHA {
		h.t.Fatalf("binary %v", f.boxes[fakeIID]["binary_sha256"])
	}
	if h.activeTx() != "" {
		h.t.Fatalf("transaction %s still open", h.activeTx())
	}
	if done, _ := h.txJournal(h.onlyTx()).Last("done", nil); done["outcome"] != outcome {
		h.t.Fatalf("done %v, want outcome %s", done, outcome)
	}
	if !strings.Contains(h.out.String(), Text("floor_refused")) {
		h.t.Fatalf("output lacks the floor refusal: %s", h.out.String())
	}
	mustRetain(h.t, h)
}

func TestRollDR4RefusesLeaseHolder(t *testing.T) {
	for name, owner := range map[string]map[string]any{
		"ref and iid": heldLock(ref(fakeIID), fakeIID),
		"another form": {"generation": int64(2), "expires_at": "2030-01-01T00:00:00Z",
			"owner": "legacy:" + fakeIID},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, 2)
			h.f.locks["shop"] = owner
			h.f.locks["idle"] = nil
			err := h.runRoll()
			refusedWith(t, err, "lock_held")
			if !strings.Contains(err.Error(), "shop") || strings.Contains(err.Error(), "blog") {
				t.Fatalf("refusal %q, want the member's host only", err)
			}
			h.mustClosedWithoutGroupWrite("floor-refused")
			if floor, _ := h.txJournal(h.onlyTx()).Last("floor", nil); floor["rule"] != "dr4" {
				t.Fatalf("floor %v", floor)
			}
		})
	}
}

func TestRollDR4LockFreeProceeds(t *testing.T) {
	h := newHarness(t, 2)
	// A release marker naming the member and another box's lock both pass.
	h.f.locks["shop"] = heldMarker(ref(fakeIID))
	if err := scenarioStandbyRollOrder(h); err != nil {
		t.Fatal(err)
	}
	if countOf(h.f.ops(), "lock_hosts") != 2 {
		t.Fatalf("lock sweeps %d, want 2 (up front and before apply): %v", countOf(h.f.ops(), "lock_hosts"), h.f.ops())
	}
	for _, v := range []string{"drain", "edge-stop", "fence-clear"} {
		if countOf(h.f.writes, v) != 0 {
			t.Fatalf("%s under DR-4: %v", v, h.f.writes)
		}
	}
	j := h.txJournal(h.onlyTx())
	if floor, _ := j.Last("floor", nil); floor["rule"] != "dr4" {
		t.Fatalf("floor %v", floor)
	}
	if done, _ := j.Last("done", nil); done["outcome"] != "returned" {
		t.Fatalf("done %v", done)
	}
}

func TestRollDR4MissingDataConfigRefuses(t *testing.T) {
	for _, key := range []string{"data_bucket", "data_prefix"} {
		t.Run(key, func(t *testing.T) {
			h := newHarnessWith(t, stateRoot(t), 2, func(c *Config) {
				if key == "data_bucket" {
					c.DataBucket = nil
				} else {
					c.DataPrefix = nil
				}
			})
			refusedWith(t, h.runRoll(), "floor_config")
			if countOf(h.f.ops(), "lock_hosts") != 0 {
				t.Fatalf("swept without the config: %v", h.f.ops())
			}
			h.mustClosedWithoutGroupWrite("floor-refused")
		})
	}
}

func TestRollDR4SweepErrorRefuses(t *testing.T) {
	cases := map[string]struct {
		op   string
		fail error
	}{
		"listing uncertain": {"lock_hosts", Uncertain{Key: "api"}},
		"lock read refused": {"lock_get", Refusal{Key: "api"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, 2)
			h.f.before = func(op string, _ map[string]any) error {
				if op == c.op {
					return c.fail
				}
				return nil
			}
			err := h.runRoll()
			if !refusalOrUncertain(err) {
				t.Fatalf("err = %v, want the sweep's refusal", err)
			}
			h.mustClosedWithoutGroupWrite("floor-refused")
		})
	}
	t.Run("member names another data bucket", func(t *testing.T) {
		h := newHarness(t, 2)
		other := "other-bucket"
		h.c.DataBucket = &other
		h.f.c.DataBucket = &other
		refusedWith(t, h.runRoll(), "data_bucket_mismatch")
		h.mustClosedWithoutGroupWrite("floor-refused")
	})
}

// A lease taken between the up-front sweep and the action: the second
// sweep, after Standby and the permit, finds it. The member returns
// unchanged (no apply), the permit is revoked, the shape is restored and
// the transaction closes refusing with lock_held.
func TestRollDR4LeaseAppearsBeforeApply(t *testing.T) {
	h := newHarness(t, 2)
	f := h.f
	f.after = func(name string) {
		if name == "enter" {
			f.locks["shop"] = heldLock(ref(fakeIID), fakeIID)
		}
	}
	err := h.runRoll()
	refusedWith(t, err, "lock_held")
	if !strings.Contains(err.Error(), "shop") {
		t.Fatalf("refusal %q lacks the host", err)
	}
	want := []string{"prepare", "minimum", "enter", "permit", "exit", "minimum", "revoke"}
	if !reflect.DeepEqual(f.writes, want) {
		t.Fatalf("writes %v, want %v", f.writes, want)
	}
	if f.boxes[fakeIID]["binary_sha256"] != oldSHA || f.states[fakeIID] != "InService" {
		t.Fatalf("member %v %s", f.boxes[fakeIID]["binary_sha256"], f.states[fakeIID])
	}
	if f.minimum != 2 || f.desired != 2 || f.maximum != 2 {
		t.Fatalf("shape %d %d %d", f.minimum, f.desired, f.maximum)
	}
	if f.permit(fakeIID)["state"] != "absent" {
		t.Fatalf("permit %v", f.permit(fakeIID))
	}
	if h.activeTx() != "" {
		t.Fatalf("transaction %s still open", h.activeTx())
	}
	j := h.txJournal(h.onlyTx())
	if done, _ := j.Last("done", nil); done["outcome"] != "lock-refused" {
		t.Fatalf("done %v", done)
	}
	if _, ok := j.Last("lock-refused", nil); !ok {
		t.Fatal("no lock-refused row")
	}
	if strings.Contains(h.out.String(), "cancel-drain") {
		t.Fatalf("a DR-4 refusal printed the drain's instruction: %s", h.out.String())
	}
	mustRetain(t, h)
	if _, ok := j.Last("drain-failed", nil); ok {
		t.Fatal("a DR-4 lock refusal journaled a failed drain")
	}
}

// A sweep that fails at the second check fails closed: no apply, the
// member returns unchanged.
func TestRollDR4SecondSweepErrorReturnsUnchanged(t *testing.T) {
	h := newHarness(t, 2)
	f := h.f
	entered := false
	f.after = func(name string) { entered = entered || name == "enter" }
	f.before = func(op string, _ map[string]any) error {
		if entered && op == "lock_hosts" {
			return Uncertain{Key: "api"}
		}
		return nil
	}
	refusedWith(t, h.runRoll(), "floor_refused")
	want := []string{"prepare", "minimum", "enter", "permit", "exit", "minimum", "revoke"}
	if !reflect.DeepEqual(f.writes, want) {
		t.Fatalf("writes %v, want %v", f.writes, want)
	}
	if f.boxes[fakeIID]["binary_sha256"] != oldSHA || h.activeTx() != "" {
		t.Fatalf("binary %v, active %q", f.boxes[fakeIID]["binary_sha256"], h.activeTx())
	}
	if done, _ := h.txJournal(h.onlyTx()).Last("done", nil); done["outcome"] != "lock-refused" {
		t.Fatalf("done %v", done)
	}
	mustRetain(t, h)
}

// A cut after the floor row and before the first group write: resume
// sweeps before it lowers the minimum.
func TestRollDR4ResumeSweepsBeforeFirstGroupWrite(t *testing.T) {
	h := newHarness(t, 2)
	f := h.f
	f.before = func(op string, _ map[string]any) error {
		if op == "lock_hosts" {
			panic(fakeDeath{op})
		}
		return nil
	}
	if !expectDeath(t, func() { h.runRoll() }) {
		t.Fatal("roll did not die at the sweep")
	}
	f.before = nil
	f.locks["shop"] = heldLock(ref(fakeIID), fakeIID)
	refusedWith(t, h.resume(), "lock_held")
	h.mustClosedWithoutGroupWrite("floor-refused")
}

// A cut after the permit: resume sweeps again before the action.
func TestRollDR4ResumeAfterPermitSweepsAgain(t *testing.T) {
	h := newHarness(t, 2)
	f := h.f
	f.after = func(name string) {
		if name == "enter" {
			f.locks["shop"] = heldLock(ref(fakeIID), fakeIID)
		}
		if name == "permit" {
			panic(fakeDeath{name})
		}
	}
	if !expectDeath(t, func() { h.runRoll() }) {
		t.Fatal("roll did not die at the permit")
	}
	f.after = nil
	refusedWith(t, h.resume(), "lock_held")
	if countOf(f.writes, "apply") != 0 {
		t.Fatalf("applied: %v", f.writes)
	}
}

// Astra R1 P2: a minimum intent is journaled before dispatch, so it alone
// must not exempt the up-front sweep. Die after the intent row and before
// the write is sent, let the member take a lease, resume: no group write
// is sent and the roll refuses lock_held.
func TestRollDR4ResumeAfterUnsentMinimumIntentSweeps(t *testing.T) {
	h := newHarness(t, 2)
	f := h.f
	f.before = func(op string, _ map[string]any) error {
		if op == "minimum" {
			panic(fakeDeath{op})
		}
		return nil
	}
	if !expectDeath(t, func() { h.runRoll() }) {
		t.Fatal("roll did not die before the minimum write")
	}
	tx := h.activeTx()
	if _, ok := h.txJournal(tx).Last("intent", map[string]any{"op": "minimum"}); !ok {
		t.Fatal("no minimum intent row")
	}
	f.before = nil
	f.locks["shop"] = heldLock(ref(fakeIID), fakeIID)
	err := h.resume()
	refusedWith(t, err, "lock_held")
	if !reflect.DeepEqual(f.writes, []string{"prepare"}) {
		t.Fatalf("writes %v, want only prepare", f.writes)
	}
	if f.minimum != 2 || f.desired != 2 || f.states[fakeIID] != "InService" || h.activeTx() != "" {
		t.Fatalf("group %d %d %s, active %q", f.minimum, f.desired, f.states[fakeIID], h.activeTx())
	}
	if done, _ := h.txJournal(tx).Last("done", nil); done["outcome"] != "lock-refused" {
		t.Fatalf("done %v", done)
	}
	mustRetain(t, h)
}

// The minimum write landed before the death: resume sweeps before
// EnterStandby, refuses, and restores the minimum it lowered (the one
// write it sends).
func TestRollDR4ResumeAfterLoweredMinimumRestores(t *testing.T) {
	h := newHarness(t, 2)
	f := h.f
	f.after = func(name string) {
		if name == "minimum" {
			panic(fakeDeath{name})
		}
	}
	if !expectDeath(t, func() { h.runRoll() }) {
		t.Fatal("roll did not die after the minimum write")
	}
	f.after = nil
	f.locks["shop"] = heldLock(ref(fakeIID), fakeIID)
	tx := h.activeTx()
	refusedWith(t, h.resume(), "lock_held")
	if want := []string{"prepare", "minimum", "minimum"}; !reflect.DeepEqual(f.writes, want) {
		t.Fatalf("writes %v, want %v", f.writes, want)
	}
	if f.minimum != 2 || f.desired != 2 || f.maximum != 2 || f.states[fakeIID] != "InService" {
		t.Fatalf("group %d %d %d %s", f.minimum, f.desired, f.maximum, f.states[fakeIID])
	}
	if h.activeTx() != "" {
		t.Fatalf("transaction %s still open", h.activeTx())
	}
	if done, _ := h.txJournal(tx).Last("done", nil); done["outcome"] != "lock-refused" {
		t.Fatalf("done %v", done)
	}
	mustRetain(t, h)
}
