//go:build linux || darwin

package grouproll

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

// journaled is an engine holding the lock with an open log, as preflight
// and readiness run inside a verb's journal.
func (h *harness) journaled() *Engine {
	h.t.Helper()
	unlock, err := h.state.Lock()
	if err != nil {
		h.t.Fatal(err)
	}
	j, err := h.state.CreatePlanLog()
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := j.Add("begin", map[string]any{"config": h.c.Map()}); err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { j.Close(); unlock() })
	e := h.engine()
	e.j = j
	return e
}

// edgesRace rewrites the edges answer for the member, or acts at it, as
// test_stale_and_racing_readiness's racing request does.
func edgesRace(h *harness, race string) {
	h.f.wrap = func(op string, args map[string]any, r any, err error) (any, error) {
		if op != "edges" || err != nil || args["box_ref"] != h.f.boxes[fakeIID]["box_ref"] {
			return r, err
		}
		e := r.(map[string]any)
		switch race {
		case "generation":
			e["generation"] = h.f.edge(fakeIID)["started_at"]
		case "slow":
			h.f.sleep(61 * time.Second)
		case "restart":
			h.f.edge(fakeIID)["identity"] = h.f.edge(fakeIID)["identity"].(string) + "-restarted"
		}
		return e, nil
	}
}

// test_stale_and_racing_readiness: a generation not after the start, a
// read older than 60 s, or an edge restart between the two status reads
// is not admission, and nothing is written.
func TestReadinessStaleAndRacing(t *testing.T) {
	for _, race := range []string{"generation", "slow", "restart"} {
		t.Run(race, func(t *testing.T) {
			h := newHarness(t, 2)
			edgesRace(h, race)
			_, _, err := h.journaled().preflight(context.Background(), fakeIID, newSHA)
			if refusalKey(err) != "admission" || len(h.f.writes) != 0 {
				t.Fatalf("preflight = %v, writes %v", err, h.f.writes)
			}

			h = newHarness(t, 2)
			edgesRace(h, race)
			if ok, err := h.plan(fakeIID, newSHA); ok || err != nil ||
				!hasRefusal(refusalsOf(t, h.planLog()), "admission") || len(h.f.writes) != 0 {
				t.Fatalf("plan = %v, %v: %v", ok, err, refusalsOf(t, h.planLog()))
			}
		})
	}
}

// test_publication_lag_and_two_second_margin, the readiness half: the
// generation must be at least two seconds after the edge started. (The
// roll's wait for a late publication is Task 7's.)
func TestReadinessPublicationMargin(t *testing.T) {
	for _, tc := range []struct {
		lag time.Duration
		ok  bool
	}{{0, false}, {time.Second, false}, {1999 * time.Millisecond, false}, {2 * time.Second, true}, {20 * time.Second, true}} {
		t.Run(tc.lag.String(), func(t *testing.T) {
			h := newHarness(t, 2)
			h.f.publicationLag = tc.lag
			_, err := h.journaled().readiness(context.Background(), fakeIID)
			if tc.ok != (err == nil) || (err != nil && refusalKey(err) != "admission") {
				t.Fatalf("readiness = %v", err)
			}
		})
	}
}

// test_readiness_clock_starts_at_first_response_and_peers_get_sixty:
// session startup before the first response is not observation age.
func TestReadinessClockStartsAtFirstResponse(t *testing.T) {
	h := newHarness(t, 2)
	h.f.before = func(op string, args map[string]any) error {
		if op == "session" && args["verb"] == "status" {
			if args["iid"] == fakePeer {
				h.f.sleep(20 * time.Second)
			} else {
				h.f.sleep(3 * time.Second)
			}
		}
		return nil
	}
	if ok, err := h.plan(fakeIID, newSHA); !ok || err != nil {
		t.Fatalf("plan = %v, %v: %v", ok, err, refusalsOf(t, h.planLog()))
	}
	// 59 s between the first answer and the check passes; 61 s does not.
	for _, tc := range []struct {
		wait time.Duration
		ok   bool
	}{{59 * time.Second, true}, {61 * time.Second, false}} {
		h := newHarness(t, 2)
		h.f.before = func(op string, args map[string]any) error {
			if op == "edges" {
				h.f.sleep(tc.wait)
			}
			return nil
		}
		_, err := h.journaled().readiness(context.Background(), fakePeer)
		if tc.ok != (err == nil) {
			t.Fatalf("wait %v: readiness = %v", tc.wait, err)
		}
	}
}

// test_observation_age_includes_first_response_journal_flush: observed is
// when the first answer arrived, before its response row was written.
func TestReadinessObservedBeforeJournalFlush(t *testing.T) {
	h := newHarness(t, 2)
	e := h.journaled()
	responses := 0
	e.afterEvent = func(kind string, row Row) {
		if kind == "response" && row["op"] == "session" {
			responses++
			if responses == 1 {
				h.f.sleep(10 * time.Second)
			}
		}
	}
	start := h.f.now
	ready, err := e.readiness(context.Background(), fakeIID)
	if err != nil {
		t.Fatal(err)
	}
	if !ready.Observed.Equal(start) {
		t.Fatalf("observed = %v, want %v", ready.Observed, start)
	}
	row, _ := e.j.Last("readiness", nil)
	if row["observed"] != start.UnixMilli() || row["iid"] != fakeIID || row["generation"] != ready.Generation {
		t.Fatalf("readiness row = %v", row)
	}
}

// test_live_edges_and_root_frame, the readiness half: the captured status
// and edges file are a ready member.
func TestReadinessLiveFrame(t *testing.T) {
	status := liveStatus(t)
	edges := liveEdges(t, fakeBox)
	h := newHarness(t, 2)
	h.f.c.Account = "123456789012"
	h.c.Account = "123456789012"
	h.f.boxes[fakeIID] = status
	h.f.wrap = func(op string, _ map[string]any, r any, err error) (any, error) {
		if op == "edges" {
			return copyArgs(edges), nil
		}
		return r, err
	}
	e := h.journaled()
	e.c.Account = "123456789012"
	ready, err := e.readiness(context.Background(), fakeIID)
	if err != nil {
		t.Fatal(err)
	}
	if !sameValue(ready.Status, status) || !sameValue(ready.Edges, edges) {
		t.Fatalf("readiness = %v", ready)
	}
}

// Review Focus 1: the local clock is three minutes behind the box. The
// edge's start is in this machine's future, so the published generation
// cannot be two seconds after it, and readiness refuses rather than passes.
func TestSkewedClockRefuses(t *testing.T) {
	skew := func(h *harness) {
		h.f.edge(fakeIID)["started_at"] = stamp(h.f.now.Add(3 * time.Minute))
	}
	h := newHarness(t, 2)
	skew(h)
	if _, _, err := h.journaled().preflight(context.Background(), fakeIID, newSHA); refusalKey(err) != "admission" {
		t.Fatalf("preflight = %v", err)
	}
	h = newHarness(t, 2)
	skew(h)
	if ok, err := h.plan(fakeIID, newSHA); ok || err != nil || !hasRefusal(refusalsOf(t, h.planLog()), "admission") {
		t.Fatalf("plan = %v, %v", ok, err)
	}
	// The other way round, a box three minutes behind publishes a
	// generation the local clock reads as three minutes old: the read
	// itself is fresh, so readiness is the box's to prove, and it does.
	h = newHarness(t, 2)
	h.f.edge(fakeIID)["started_at"] = stamp(h.f.now.Add(-3 * time.Minute))
	if _, err := h.journaled().readiness(context.Background(), fakeIID); err != nil {
		t.Fatalf("readiness behind = %v", err)
	}
}

// Review Focus 3: another account's transaction has parked a member of a
// three-member group (minimum = desired = N-1). Preflight refuses on shape
// before any write. (Tasks 7 and 10 run the same group through roll,
// replace and remove and check the journal closes preflight-refused.)
func TestPreflightRefusesForeignTransactionShape(t *testing.T) {
	foreign := func(h *harness) {
		h.f.minimum, h.f.desired = 2, 2
		h.f.states[fakePeer] = "Standby"
		h.f.tg[fakePeer] = "unused"
	}
	h := newHarness(t, 3)
	foreign(h)
	_, _, err := h.journaled().preflight(context.Background(), fakeIID, newSHA)
	if refusalKey(err) != "shape" || len(h.f.writes) != 0 {
		t.Fatalf("preflight = %v, writes %v", err, h.f.writes)
	}
	for _, op := range h.f.ops() {
		if isWrite(op, map[string]any{"verb": "status"}) {
			t.Fatalf("preflight wrote: %v", h.f.ops())
		}
	}
	h = newHarness(t, 3)
	foreign(h)
	if ok, err := h.plan(fakeIID, newSHA); ok || err != nil || !hasRefusal(refusalsOf(t, h.planLog()), "shape") {
		t.Fatalf("plan = %v, %v", ok, err)
	}
}

func TestPreflight(t *testing.T) {
	h := newHarness(t, 3)
	e := h.journaled()
	snap, s, err := e.preflight(context.Background(), fakeIID, newSHA)
	if err != nil {
		t.Fatal(err)
	}
	if snap.View.Desired != 3 || len(snap.Targets) != 2 || s["binary_sha256"] != oldSHA {
		t.Fatalf("preflight = %+v %v", snap, s)
	}
	if len(e.memberEdges) != 3 {
		t.Fatalf("member edges = %v", e.memberEdges)
	}
	if len(h.f.writes) != 0 {
		t.Fatalf("writes = %v", h.f.writes)
	}

	for _, tc := range []struct {
		name  string
		iid   string
		sha   string
		setup func(h *harness)
		want  string
	}{
		{"bad iid", "i-1", newSHA, nil, "config_invalid"},
		{"bad sha", fakeIID, "B", nil, "config_invalid"},
		{"no digest", fakeIID, "", nil, ""},
		{"blocked", fakeIID, newSHA, func(h *harness) {
			h.withLock(func() { must(t, h.state.Write(h.state.DivergencePath(), map[string]any{})) })
		}, "blocked"},
		{"two members is the floor", fakeIID, newSHA, func(h *harness) {
			h.f.minimum, h.f.desired, h.f.maximum = 1, 1, 1
			delete(h.f.states, fakePeer)
		}, "shape"},
		{"max above", fakeIID, newSHA, func(h *harness) { h.f.maximum = 4 }, "shape"},
		{"min below", fakeIID, newSHA, func(h *harness) { h.f.minimum = 1 }, "shape"},
		{"desired below", fakeIID, newSHA, func(h *harness) { h.f.desired = 1 }, "shape"},
		{"hook", fakeIID, newSHA, func(h *harness) { h.f.hookTimeout = 60 }, "hook"},
		{"no observation", fakeIID, newSHA, func(h *harness) { must(t, os.Remove(h.state.ObservationPath())) }, "observation"},
		{"offline", fakeIID, newSHA, func(h *harness) { h.f.online = false }, "offline"},
		{"peer draining", fakeIID, newSHA, func(h *harness) { h.f.tg[fakePeer] = "draining" }, "peer"},
		{"peer unhealthy", fakeIID, newSHA, func(h *harness) {
			h.f.wrap = func(op string, _ map[string]any, r any, err error) (any, error) {
				if op == "group" {
					g := r.(GroupView)
					m := g.Members[fakePeer]
					m.Healthy = false
					g.Members[fakePeer] = m
					return g, err
				}
				return r, err
			}
		}, "peer"},
		{"permit", fakeIID, newSHA, func(h *harness) { h.f.presentPermit(fakeIID, "other", "apply") }, "permit"},
		{"process", fakeIID, oldSHA, nil, "process"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, 2)
			if tc.setup != nil {
				tc.setup(h)
			}
			_, _, err := h.journaled().preflight(context.Background(), tc.iid, tc.sha)
			if got := refusalKey(err); got != tc.want {
				t.Fatalf("preflight = %v (%s), want %q", err, got, tc.want)
			}
			if len(h.f.writes) != 0 {
				t.Fatalf("writes = %v", h.f.writes)
			}
		})
	}
}

// identity(): the box must name this member, account, region and group, a
// boot, and well-formed digests; within a transaction, its recorded
// identity.
func TestIdentity(t *testing.T) {
	h := newHarness(t, 2)
	e := h.journaled()
	good := func() map[string]any { return copyArgs(h.f.box(fakeIID)) }
	if err := e.identity(good(), fakeIID); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		key string
		v   any
	}{
		{"v", int64(2)}, {"v", "1"}, {"iid", fakePeer}, {"account", "111111111111"}, {"region", "us-east-1"},
		{"group", "other"}, {"boot_id", ""}, {"boot_id", int64(1)}, {"config_digest", "C"},
		{"binary_sha256", strings.Repeat("A", 64)}, {"binary_sha256", nil},
	} {
		s := good()
		s[tc.key] = tc.v
		if err := e.identity(s, fakeIID); refusalKey(err) != "identity" {
			t.Errorf("%s = %v: identity = %v", tc.key, tc.v, err)
		}
	}
	// Python ==: True == 1.
	s := good()
	s["v"] = true
	if err := e.identity(s, fakeIID); err != nil {
		t.Errorf("v = true: %v", err)
	}
	// A transaction's recorded identity binds the member, not its peers.
	e.header = Row{"iid": fakeIID, "identity": map[string]any{"boot_id": "boot-" + fakeIID}}
	s = good()
	s["boot_id"] = "rebooted"
	if err := e.identity(s, fakeIID); refusalKey(err) != "identity" {
		t.Errorf("rebooted member: %v", err)
	}
	p := copyArgs(h.f.box(fakePeer))
	if err := e.identity(p, fakePeer); err != nil {
		t.Errorf("peer: %v", err)
	}
}

// snapshot(): the described group must be the configured one, with a
// numbered template version.
func TestSnapshotScope(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(g *GroupView)
	}{
		{"name", func(g *GroupView) { g.Name = "x" }},
		{"arn", func(g *GroupView) { g.ARN = "x" }},
		{"deployment", func(g *GroupView) { g.Deployment = "x" }},
		{"region", func(g *GroupView) { g.Region = "x" }},
		{"target groups", func(g *GroupView) { g.TargetGroups = g.TargetGroups[:1] }},
		{"no template", func(g *GroupView) { g.Template = nil }},
		{"latest", func(g *GroupView) { g.Template["Version"] = "$Latest" }},
		{"zero", func(g *GroupView) { g.Template["Version"] = "0" }},
		{"version not a string", func(g *GroupView) { g.Template["Version"] = int64(1) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, 2)
			h.f.wrap = func(op string, _ map[string]any, r any, err error) (any, error) {
				if op == "group" {
					g := r.(GroupView)
					tc.edit(&g)
					return g, err
				}
				return r, err
			}
			if _, err := h.journaled().snapshot(context.Background()); refusalKey(err) != "scope" {
				t.Fatalf("snapshot = %v", err)
			}
		})
	}
	// Target groups compare as sets, as the script compares them.
	h := newHarness(t, 2)
	h.f.wrap = func(op string, _ map[string]any, r any, err error) (any, error) {
		if op == "group" {
			g := r.(GroupView)
			g.TargetGroups = []string{g.TargetGroups[1], g.TargetGroups[0], g.TargetGroups[1]}
			return g, err
		}
		return r, err
	}
	if _, err := h.journaled().snapshot(context.Background()); err != nil {
		t.Fatalf("reordered target groups: %v", err)
	}
}

// A failed call journals an error row with the script's evidence.
func TestCallJournalsErrors(t *testing.T) {
	h := newHarness(t, 2)
	h.f.outage = true
	e := h.journaled()
	if _, err := e.edges(context.Background(), "g-0123456789abcdef0"); !errors.As(err, new(Uncertain)) {
		t.Fatalf("edges = %v", err)
	}
	row, ok := e.j.Last("error", nil)
	if !ok {
		t.Fatal("no error row")
	}
	intent, _ := e.j.Last("intent", nil)
	want := map[string]any{"op": "edges", "error": "Uncertain", "reason": Text("api"), "dispatched": true,
		"intent": intent["seq"], "details": map[string]any{}, "session_id": nil}
	for k, v := range want {
		if !sameValue(row[k], v) {
			t.Errorf("error %s = %v, want %v", k, row[k], v)
		}
	}
	if !sameValue(intent["args"], map[string]any{"box_ref": "g-0123456789abcdef0"}) {
		t.Errorf("intent args = %v", intent["args"])
	}
	// A box_ref the edges key cannot take is refused before any read.
	before := len(h.f.calls)
	if _, err := e.edges(context.Background(), "../x"); refusalKey(err) != "identity" || len(h.f.calls) != before {
		t.Fatalf("bad box_ref = %v", err)
	}
	// An unreadable, empty, non-object or oversized edges body.
	for _, tc := range []struct {
		body []byte
		want string
	}{{[]byte("{"), "record"}, {[]byte("[1]"), "record"}, {[]byte(" \n"), ""}, {make([]byte, 4<<20+1), "api"}} {
		h := newHarness(t, 2)
		h.f.wrap = func(op string, _ map[string]any, r any, err error) (any, error) {
			if op == "edges" {
				return tc.body, nil
			}
			return r, err
		}
		got, err := h.journaled().edges(context.Background(), "g-0123456789abcdef0")
		if refusalKey(err) != tc.want {
			t.Errorf("body %.10q: %v", tc.body, err)
		}
		if tc.want == "" && len(got) != 0 {
			t.Errorf("empty body = %v, want {}", got)
		}
	}
}

// A timed-out session is terminated by id, journaled as its own call; a
// failed cleanup is an ALERT and the original error stands.
func TestCallTerminatesTimedOutSession(t *testing.T) {
	for _, cleanup := range []error{nil, Uncertain{Key: "api"}} {
		h := newHarness(t, 2)
		h.f.sessions = func(iid, verb string) []string { return []string{"s-1"} }
		h.f.wrap = func(op string, _ map[string]any, r any, err error) (any, error) {
			if op == "session" {
				return nil, Uncertain{Key: "remote", Timeout: true}
			}
			return r, err
		}
		h.f.cancelSession = func(string) error { return cleanup }
		e := h.journaled()
		_, err := e.box(context.Background(), fakeIID, "status", BoxArgs{})
		var u Uncertain
		if !errors.As(err, &u) || !u.Timeout {
			t.Fatalf("box = %v", err)
		}
		if got := h.f.ops(); !reflect.DeepEqual(got, []string{"session", "terminate_session"}) {
			t.Fatalf("ops = %v", got)
		}
		opened, _ := e.j.Last("session-opened", nil)
		intent, _ := e.j.Last("intent", map[string]any{"op": "session"})
		if opened["session_id"] != "s-1" || opened["intent"] != intent["seq"] {
			t.Fatalf("session-opened = %v", opened)
		}
		er, _ := e.j.Last("error", map[string]any{"op": "session"})
		if er["session_id"] != "s-1" || !sameValue(er["details"], map[string]any{"timeout": true}) {
			t.Fatalf("error row = %v", er)
		}
		if _, ok := e.j.Last("intent", map[string]any{"op": "terminate_session",
			"args": map[string]any{"session_id": "s-1"}}); !ok {
			t.Fatal("no terminate_session intent")
		}
		alert := Text("line", "phase", "ALERT", "detail", Text("session_cleanup"))
		if (cleanup != nil) != strings.Contains(h.out.String(), alert) {
			t.Fatalf("cleanup %v, output:\n%s", cleanup, h.out.String())
		}
	}
}

// H4 in call: only this transaction's member may park, with decrement.
func TestCallH4(t *testing.T) {
	h := newHarness(t, 2)
	e := h.journaled()
	if _, err := e.park(context.Background(), fakeIID); refusalKey(err) != "h4" {
		t.Fatalf("park without a header = %v", err)
	}
	e.header = Row{"iid": fakeIID}
	if _, err := e.park(context.Background(), fakePeer); refusalKey(err) != "h4" {
		t.Fatalf("park of a peer = %v", err)
	}
	if len(h.f.calls) != 0 {
		t.Fatalf("calls = %v", h.f.ops())
	}
}

// Astra P1-1: a session-opened row whose fsync fails ends the run. The
// journal's failure is sticky, the session is cancelled at once (with no
// row: none can be written), the roll returns record, no other provider
// request follows, and the saved journal still loads: the failed row
// reached the file, nothing came after it, so the chain is whole.
func TestSessionJournalFailureCancelsAndStops(t *testing.T) {
	h := newHarness(t, 2)
	h.f.sessions = func(iid, verb string) []string { return []string{"s-" + verb} }
	armed, failed := false, false
	h.beforeEvent = func(kind string, _ map[string]any) {
		if kind == "session-opened" && !failed {
			armed = true
		}
	}
	h.state.fsync = func(*os.File) error {
		if armed {
			armed, failed = false, true
			return os.ErrInvalid
		}
		return nil
	}
	mark := -1
	h.f.before = func(op string, _ map[string]any) error {
		if failed && mark < 0 {
			mark = len(h.f.calls) - 1
		}
		return nil
	}
	err := h.runRoll()
	if refusalKey(err) != "record" {
		t.Fatalf("roll = %v, want record", err)
	}
	if !failed {
		t.Fatal("no session-opened row failed")
	}
	if mark < 0 {
		t.Fatalf("no request after the failed row; the session was not cancelled: %v", h.f.ops())
	}
	after := h.f.calls[mark:]
	if len(after) != 1 || after[0].Op != "terminate_session" || after[0].Args["session_id"] != "s-status" {
		t.Fatalf("calls after the failed row = %v, want one terminate_session of s-status", after)
	}
	tx := h.onlyTx()
	j, lerr := h.state.Load(tx, true)
	if lerr != nil {
		t.Fatalf("the saved journal does not load: %v", lerr)
	}
	defer j.Close()
	if last := j.Rows()[len(j.Rows())-1]; last["kind"] != "session-opened" {
		t.Fatalf("last saved row = %v, want the unsynced session-opened", last)
	}
}
