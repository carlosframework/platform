//go:build linux || darwin

package grouproll

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

// The Standby observation probe against the fake: ports of
// scripts/region_group_probe_test.py (ProbeArgvTests, ProbeCloseLostArgvTests,
// ProbeTests, ProbeMutationTests). The argv tests run at the engine; the
// CLI's own refusals are in system_group_test.go. Scenarios the probe
// mutations rerun return an error instead of failing the test.

// newProbeHarness is ProbeTests.setUp: two members, targets healthy at
// once after ExitStandby, and no provider observation (the probe never
// reads or writes one; the controller places it by hand).
func newProbeHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t, 2)
	h.f.targetWarmup = 0
	must(t, os.Remove(h.state.ObservationPath()))
	return h
}

func (h *harness) runProbe() error {
	return h.locked(func(e *Engine) error { return e.Probe(bg, fakeIID) })
}

// probeResume resumes the open probe transaction.
func (h *harness) probeResume() error {
	return h.locked(func(e *Engine) error {
		tx, err := h.state.ActiveID()
		if err != nil {
			return err
		}
		return e.ProbeResume(bg, tx)
	})
}

// probeTx is the one probe journal in the state directory.
func (h *harness) probeTx() string {
	h.t.Helper()
	paths, _ := filepath.Glob(filepath.Join(h.state.Directory(), "probe-*"+journalSuffix))
	if len(paths) != 1 {
		h.t.Fatalf("probe journals = %v, want one", paths)
	}
	return strings.TrimSuffix(filepath.Base(paths[0]), journalSuffix)
}

// probeRows are the probe journal's rows, read from disk.
func (h *harness) probeRows() []Row {
	h.t.Helper()
	j, err := h.state.Load(h.probeTx(), true)
	if err != nil {
		h.t.Fatal(err)
	}
	defer j.Close()
	return j.Rows()
}

func kindRows(rows []Row, kind string) []Row {
	var out []Row
	for _, r := range rows {
		if r["kind"] == kind {
			out = append(out, r)
		}
	}
	return out
}

func hasKind(rows []Row, kind string) bool { return len(kindRows(rows, kind)) > 0 }

// providerOps are the recorded operations after the caller identity call,
// which the Go verbs make first (spec V9) and the script did not.
func (h *harness) providerOps() []string {
	var out []string
	for _, op := range h.f.ops() {
		if op != "caller" {
			out = append(out, op)
		}
	}
	return out
}

// probeSafe is assert_no_forbidden_calls: no lifecycle completion, desired
// write or terminate, only status sessions, no protocol breach, and no
// provider observation written.
func (h *harness) probeSafe() error {
	for _, c := range h.f.calls {
		switch c.Op {
		case "complete", "complete_lifecycle_action", "ABANDON", "desired", "terminate":
			return fmt.Errorf("forbidden call %s %v", c.Op, c.Args)
		case "session":
			if c.Args["verb"] != "status" {
				return fmt.Errorf("session verb %v", c.Args["verb"])
			}
		}
	}
	if len(h.f.violations) > 0 {
		return fmt.Errorf("protocol breaches: %v", h.f.violations)
	}
	if _, err := os.Lstat(h.state.ObservationPath()); err == nil {
		return fmt.Errorf("the probe wrote %s", h.state.ObservationPath())
	}
	return nil
}

func mustProbeSafe(t *testing.T, h *harness) {
	t.Helper()
	if err := h.probeSafe(); err != nil {
		t.Fatal(err)
	}
}

// interruptProbe is ProbeTests.interrupted: the probe dies at the Nth
// write (before it is sent when before is set) and stays open.
func (h *harness) interruptProbe(number int, before bool) {
	h.t.Helper()
	h.f.fault, h.f.faultAt, h.f.failBefore = "death", number, before
	if !expectDeath(h.t, func() { h.runProbe() }) {
		h.t.Fatalf("probe did not die at write %d", number)
	}
	if h.activeTx() != h.probeTx() {
		h.t.Fatalf("active %q, want %q", h.activeTx(), h.probeTx())
	}
}

// createProbe opens a probe journal under the held lock and an engine in
// probe mode on it, as the script tests' store.create(kind="probe") and
// Probe(..., journal=j) do.
func (h *harness) createProbe(e *Engine, tx string) error {
	j, err := h.state.Create(Header{Kind: "probe", Transaction: tx, IID: fakeIID, AttendedBy: "test operator"})
	if err != nil {
		return err
	}
	e.probe = true
	e.open(j)
	return nil
}

// seedProbe is CLIHarness.seed(kind="probe"): a probe journal, validated
// with new equal to old when validated is set.
func (h *harness) seedProbe(validated bool) string {
	h.t.Helper()
	tx := "probe-argv-test"
	h.withLock(func() {
		j, err := h.state.Create(Header{Kind: "probe", Transaction: tx, IID: fakeIID, AttendedBy: "argv operator"})
		must(h.t, err)
		defer j.Close()
		if validated {
			s := h.f.boxes[fakeIID]
			identity := map[string]any{}
			for _, k := range []string{"iid", "boot_id", "account", "region", "group", "config_digest", "box_ref"} {
				identity[k] = s[k]
			}
			_, err := j.Add("validated", map[string]any{"old": oldSHA, "new": oldSHA, "n": 2,
				"members": []any{fakeIID, fakePeer}, "template": copyArgs(fakeTemplate),
				"original_process": h.f.edge(fakeIID)["identity"], "identity": identity})
			must(h.t, err)
		}
	})
	return tx
}

func probeEngine(h *harness, fn func(e *Engine) error) error {
	return h.locked(func(e *Engine) error { return fn(e) })
}

func expectedRecord(h *harness) map[string]any {
	return map[string]any{"v": 1, "group_arn": h.c.GroupARN, "hook": h.c.Hook,
		"template": copyArgs(fakeTemplate), "documented_no_hook": true}
}

// printedRecords are the output lines that are JSON objects.
func printedRecords(out string) []any {
	var recs []any
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "{") {
			v, err := decodeStrict([]byte(line))
			if err != nil {
				recs = append(recs, line)
				continue
			}
			recs = append(recs, v)
		}
	}
	return recs
}

// test_probe_pass_order.
func scenarioProbePassOrder(h *harness) error {
	if err := h.runProbe(); err != nil {
		return err
	}
	f := h.f
	if want := []string{"minimum", "enter", "exit", "minimum"}; !reflect.DeepEqual(f.writes, want) {
		return fmt.Errorf("writes %v, want %v", f.writes, want)
	}
	if f.minimum != 2 || f.desired != 2 {
		return fmt.Errorf("shape %d %d", f.minimum, f.desired)
	}
	if h.activeTx() != "" {
		return fmt.Errorf("transaction still open")
	}
	tx := h.probeTx()
	if !regexp.MustCompile(`^probe-[0-9a-f]{32}$`).MatchString(tx) {
		return fmt.Errorf("transaction %q", tx)
	}
	path := h.state.journalPath(tx)
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o600 {
		return fmt.Errorf("journal mode %v %v", st, err)
	}
	rows := h.probeRows()
	if hdr, _ := rows[0]["header"].(map[string]any); hdr["kind"] != "probe" {
		return fmt.Errorf("header %v", rows[0])
	}
	if rows[0]["caller_user_id"] != h.f.userID {
		return fmt.Errorf("caller_user_id %v", rows[0]["caller_user_id"])
	}
	passed := kindRows(rows, "probe-pass")
	if len(passed) != 1 || !pyEqual(passed[0]["record"], expectedRecord(h)) ||
		!pyEqual(passed[0]["return_completions"], 0) || passed[0]["return_hook_observed"] != false {
		return fmt.Errorf("probe-pass %v", passed)
	}
	if done := kindRows(rows, "done"); len(done) != 1 || done[0]["outcome"] != "probe-pass" {
		return fmt.Errorf("done %v", done)
	}
	if recs := printedRecords(h.out.String()); len(recs) != 1 || !pyEqual(recs[0], expectedRecord(h)) {
		return fmt.Errorf("printed %v", recs)
	}
	if !strings.Contains(h.out.String(), path) {
		return fmt.Errorf("journal path not said: %q", h.out.String())
	}
	var states []string
	for _, r := range rows {
		if r["kind"] == "response" && r["op"] == "instance" {
			list, _ := r["result"].([]any)
			if len(list) != 1 {
				return fmt.Errorf("instance response %v", r["result"])
			}
			states = append(states, list[0].(map[string]any)["state"].(string))
		}
	}
	if len(states) == 0 || states[0] != "InService" || states[len(states)-1] != "InService" ||
		countOf(states, "Standby") == 0 {
		return fmt.Errorf("instance states %v", states)
	}
	exitIntent := kindRows(rows, "exit-intent")
	var exitCall, exitResp Row
	for _, r := range rows {
		if r["op"] == "exit" && r["kind"] == "intent" && exitCall == nil {
			exitCall = r
		}
		if r["op"] == "exit" && r["kind"] == "response" && exitResp == nil {
			exitResp = r
		}
	}
	if len(exitIntent) != 1 || exitCall == nil || rowSeq(exitIntent[0]) >= rowSeq(exitCall) {
		return fmt.Errorf("exit intent order")
	}
	if age := pyNumber(exitResp["exit_observation_age"]); age == nil || *age > 5000 || *age < 0 {
		return fmt.Errorf("exit observation age %v", exitResp["exit_observation_age"])
	}
	ops := h.providerOps()
	if len(ops) < 2 || ops[0] != "group" || ops[1] != "instance" {
		return fmt.Errorf("first calls %v", ops)
	}
	for _, c := range f.calls {
		if c.Op == "enter" && c.Args["decrement"] != true {
			return fmt.Errorf("enter without decrement: %v", c.Args)
		}
	}
	// The same indices over every call, caller included.
	all := f.ops()
	enter, exit := indexOf(all, "enter", 0), indexOf(all, "exit", 0)
	if exit < 3 || !reflect.DeepEqual(all[exit-3:exit], []string{"session", "edges", "session"}) {
		return fmt.Errorf("before exit %v", all[max(0, exit-3):exit])
	}
	for _, c := range []fakeCall{f.calls[exit-3], f.calls[exit-1]} {
		if !reflect.DeepEqual(c.Args, map[string]any{"iid": fakeIID, "verb": "status"}) {
			return fmt.Errorf("readiness session %v", c.Args)
		}
	}
	if !reflect.DeepEqual(all[enter+1:enter+3], []string{"group", "instance"}) ||
		!reflect.DeepEqual(all[exit+1:exit+3], []string{"group", "instance"}) {
		return fmt.Errorf("after the writes %v %v", all[enter+1:enter+3], all[exit+1:exit+3])
	}
	for _, m := range []string{fakeIID, fakePeer} {
		found := false
		for _, c := range f.calls[:enter] {
			if c.Op == "online" && c.Args["iid"] == m {
				found = true
			}
		}
		if !found {
			return fmt.Errorf("%s not checked online before enter", m)
		}
	}
	var drained []Row
	for _, r := range kindRows(rows, "snapshot") {
		g := r["group"].(map[string]any)
		if g["members"].(map[string]any)[fakeIID] == "Standby" && rowSeq(r) < rowSeq(exitIntent[0]) {
			drained = append(drained, r)
		}
	}
	if len(drained) == 0 {
		return fmt.Errorf("no Standby snapshot before the exit intent")
	}
	for _, tg := range drained[len(drained)-1]["group"].(map[string]any)["targets"].([]any) {
		if s, ok := tg.(map[string]any)[fakeIID]; ok && s != "unused" {
			return fmt.Errorf("not deregistered: %v", tg)
		}
	}
	valid := kindRows(rows, "validated")
	if len(valid) != 1 || valid[0]["old"] != oldSHA || valid[0]["new"] != oldSHA {
		return fmt.Errorf("validated %v", valid)
	}
	return h.probeSafe()
}

func TestProbePassOrder(t *testing.T) {
	h := newProbeHarness(t)
	if err := scenarioProbePassOrder(h); err != nil {
		t.Fatal(err)
	}
}

// ProbeArgvTests (test_probe, test_resume, test_status, test_abandon), at
// the engine: the minimum write is refused api.
func TestProbeArgv(t *testing.T) {
	refuseMinimum := func(h *harness) {
		h.f.before = func(op string, _ map[string]any) error {
			if op == "minimum" {
				return Refusal{Key: "api"}
			}
			return nil
		}
	}
	minimumRefused := func(t *testing.T, h *harness, tx string, err error) {
		t.Helper()
		if refusalKey(err) != "api" {
			t.Fatalf("err = %v", err)
		}
		if ops := h.providerOps(); ops[0] != "group" || ops[len(ops)-1] != "minimum" {
			t.Fatalf("ops %v", ops)
		}
		j := h.txJournal(tx)
		rows := j.Rows()
		if hdr, _ := rows[0]["header"].(map[string]any); rows[0]["iid"] != fakeIID || hdr["kind"] != "probe" {
			t.Fatalf("begin %v", rows[0])
		}
		intent, _ := j.Last("intent", nil)
		if !pyEqual(intent["args"], map[string]any{"value": 1}) {
			t.Fatalf("last intent %v", intent)
		}
		if v, _ := j.Last("validated", nil); v["old"] != oldSHA {
			t.Fatalf("validated %v", v)
		}
	}
	t.Run("probe", func(t *testing.T) {
		h := newProbeHarness(t)
		refuseMinimum(h)
		err := h.runProbe()
		tx := h.activeTx()
		if !regexp.MustCompile(`^probe-[0-9a-f]{32}$`).MatchString(tx) {
			t.Fatalf("tx %q", tx)
		}
		minimumRefused(t, h, tx, err)
		if a := h.txJournal(tx).Rows()[0]["attended_by"]; a != "test operator" {
			t.Fatalf("attended_by %v", a)
		}
	})
	t.Run("resume", func(t *testing.T) {
		h := newProbeHarness(t)
		tx := h.seedProbe(true)
		refuseMinimum(h)
		minimumRefused(t, h, tx, h.probeResume())
	})
	t.Run("status", func(t *testing.T) {
		h := newProbeHarness(t)
		tx := h.seedProbe(true)
		before := snapshotFiles(t, h.state.Directory())
		var out bytes.Buffer
		h.withLock(func() { must(t, ProbeStatus(h.root, h.c, tx, &out)) })
		if len(h.f.calls) != 0 {
			t.Fatalf("calls %v", h.f.ops())
		}
		v, err := decodeStrict(out.Bytes())
		must(t, err)
		s := v.(map[string]any)
		if s["transaction"] != tx || s["iid"] != fakeIID || s["new_sha256"] != oldSHA {
			t.Fatalf("status %v", s)
		}
		if !reflect.DeepEqual(before, snapshotFiles(t, h.state.Directory())) {
			t.Fatal("status changed the state directory")
		}
	})
	t.Run("abandon", func(t *testing.T) {
		h := newProbeHarness(t)
		tx := h.seedProbe(false)
		must(t, h.locked(func(e *Engine) error { return e.ProbeAbandon(bg, tx) }))
		if len(h.f.calls) != 0 || h.activeTx() != "" {
			t.Fatalf("calls %v active %q", h.f.ops(), h.activeTx())
		}
		j := h.txJournal(tx)
		done, _ := j.Last("done", nil)
		abandoned, _ := j.Last("abandoned", nil)
		if done["outcome"] != "abandoned" || abandoned["attended_by"] != "test operator" {
			t.Fatalf("done %v abandoned %v", done, abandoned)
		}
		if !strings.Contains(h.out.String(), Text("abandoned")) {
			t.Fatal("not said")
		}
	})
}

// ProbeCloseLostArgvTests: CloseLostArgvChecks on a probe journal. Closure
// reads the group's own member list, never the probe's reconciled one: its
// calls are exactly the group and EC2 reads.
func TestProbeCloseLost(t *testing.T) {
	seedLost := func(h *harness) string {
		tx := h.seedProbe(true)
		h.f.states[fakeIID], h.f.ec2State = "Terminated", "terminated"
		h.appendRow(tx, "intent", map[string]any{"op": "exit", "args": map[string]any{"iid": fakeIID}})
		return tx
	}
	closeLost := func(h *harness, tx string) error {
		return h.locked(func(e *Engine) error { return e.ProbeCloseLost(bg, tx) })
	}
	checkClosed := func(t *testing.T, h *harness, tx string) {
		t.Helper()
		must(t, closeLost(h, tx))
		if h.activeTx() != "" || !reflect.DeepEqual(h.f.ops(), []string{"group", "ec2_instance", "edges_list"}) {
			t.Fatalf("calls %v", h.f.ops())
		}
		j := h.txJournal(tx)
		rows := j.Rows()
		var kinds []string
		for _, r := range rows[len(rows)-8:] {
			kinds = append(kinds, r["kind"].(string))
		}
		if !reflect.DeepEqual(kinds, []string{"intent", "response", "intent", "response", "intent", "response", "lost-member-closed", "done"}) {
			t.Fatalf("rows %v", kinds)
		}
		closed, _ := j.Last("lost-member-closed", nil)
		resp, _ := j.Last("response", map[string]any{"op": "ec2_instance"})
		if closed["iid"] != fakeIID || !sameValue(closed["describe"], resp["result"]) {
			t.Fatalf("closed %v", closed)
		}
		if done, _ := j.Last("done", nil); done["outcome"] != "failed-member-lost" {
			t.Fatalf("done %v", done)
		}
		if !strings.Contains(h.out.String(), Text("lost_closed")) {
			t.Fatal("not said")
		}
	}
	t.Run("terminated preserves flags and status", func(t *testing.T) {
		h := newProbeHarness(t)
		tx := seedLost(h)
		h.withLock(func() {
			must(t, h.state.Write(h.state.DivergencePath(), map[string]any{"transaction": tx, "phase": "Pending:Wait"}))
			must(t, h.state.Write(h.state.ObservationPath(), map[string]any{"evidence": "preserve exactly"}))
		})
		before := snapshotFiles(t, h.state.Directory())
		checkClosed(t, h, tx)
		after := snapshotFiles(t, h.state.Directory())
		for _, name := range []string{divergenceFile, observationFile} {
			if before[name] != after[name] {
				t.Fatalf("%s changed", name)
			}
		}
		if !strings.Contains(h.out.String(), h.state.DivergencePath()) {
			t.Fatal("retained flag not named")
		}
		var status bytes.Buffer
		must(t, ProbeStatus(h.root, h.c, tx, &status))
		if !strings.Contains(status.String(), `"outcome": "failed-member-lost"`) {
			t.Fatalf("status %s", status.String())
		}
		h.f.calls = nil
		if err := closeLost(h, tx); err == nil || len(h.f.calls) != 0 {
			t.Fatalf("second close-lost = %v, calls %v", err, h.f.ops())
		}
	})
	t.Run("not found", func(t *testing.T) {
		h := newProbeHarness(t)
		tx := seedLost(h)
		h.f.ec2State = ""
		checkClosed(t, h, tx)
	})
	t.Run("present group states", func(t *testing.T) {
		for _, state := range []string{"Standby", "InService", "Pending", "Pending:Wait", "Terminating", "Terminated"} {
			h := newProbeHarness(t)
			tx := seedLost(h)
			h.f.wrap = func(op string, args map[string]any, r any, err error) (any, error) {
				if op == "group" && err == nil {
					g := r.(GroupView)
					g.Members[fakeIID] = Member{Phase: fakePhase(state), Raw: state}
					return g, nil
				}
				return r, err
			}
			if err := closeLost(h, tx); refusalKey(err) != "close_lost_refused" {
				t.Fatalf("%s: close-lost = %v", state, err)
			}
			h.stillActive(t, tx)
		}
	})
	t.Run("nonterminal EC2 states", func(t *testing.T) {
		for _, state := range []string{"pending", "running", "shutting-down", "stopping", "stopped", "unknown"} {
			h := newProbeHarness(t)
			tx := seedLost(h)
			h.f.ec2State = state
			if err := closeLost(h, tx); refusalKey(err) != "close_lost_refused" {
				t.Fatalf("%s: close-lost = %v", state, err)
			}
			h.stillActive(t, tx)
		}
	})
	t.Run("read errors", func(t *testing.T) {
		for _, op := range []string{"group", "ec2_instance"} {
			h := newProbeHarness(t)
			tx := seedLost(h)
			h.f.before = func(called string, _ map[string]any) error {
				if called == op {
					return Uncertain{Key: "api"}
				}
				return nil
			}
			if err := closeLost(h, tx); !isUncertain(err) {
				t.Fatalf("%s: close-lost = %v", op, err)
			}
			h.stillActive(t, tx)
		}
	})
	t.Run("wrong group identity", func(t *testing.T) {
		h := newProbeHarness(t)
		tx := seedLost(h)
		h.f.wrap = func(op string, args map[string]any, r any, err error) (any, error) {
			if op == "group" && err == nil {
				g := r.(GroupView)
				g.ARN += "-recreated"
				return g, nil
			}
			return r, err
		}
		if err := closeLost(h, tx); refusalKey(err) != "scope" {
			t.Fatalf("close-lost = %v", err)
		}
		h.stillActive(t, tx)
	})
	t.Run("no journal", func(t *testing.T) {
		h := newProbeHarness(t)
		if err := closeLost(h, "missing"); refusalKey(err) != "record" || len(h.f.calls) != 0 {
			t.Fatalf("close-lost = %v", err)
		}
	})
	t.Run("finished", func(t *testing.T) {
		h := newProbeHarness(t)
		tx := seedLost(h)
		h.appendRow(tx, "done", map[string]any{"outcome": "failed-member-lost"})
		if err := closeLost(h, tx); refusalKey(err) != "record" || len(h.f.calls) != 0 || h.activeTx() != tx {
			t.Fatalf("close-lost = %v", err)
		}
	})
	t.Run("wrong kind", func(t *testing.T) {
		h := newProbeHarness(t)
		tx := h.seed(true)
		if err := closeLost(h, tx); refusalKey(err) != "journal_kind" || len(h.f.calls) != 0 {
			t.Fatalf("close-lost = %v", err)
		}
		h.stillActive(t, tx)
	})
	t.Run("no active pointer", func(t *testing.T) {
		h := newProbeHarness(t)
		tx := seedLost(h)
		must(t, os.Remove(filepath.Join(h.state.Directory(), activeFile)))
		if err := closeLost(h, tx); refusalKey(err) != "record" || len(h.f.calls) != 0 {
			t.Fatalf("close-lost = %v", err)
		}
	})
	t.Run("lock", func(t *testing.T) {
		h := newProbeHarness(t)
		tx := seedLost(h)
		other, err := OpenState(h.root, h.c, false)
		must(t, err)
		unlock, err := other.Lock()
		must(t, err)
		defer unlock()
		if err := closeLost(h, tx); refusalKey(err) != "busy" || len(h.f.calls) != 0 {
			t.Fatalf("close-lost = %v", err)
		}
	})
}

// test_instance_health_casing_preflight: the member's own row decides its
// health (the adapter reads DescribeAutoScalingInstances' HEALTHY;
// TestMembership in grouprollaws pins the casing).
func TestProbeInstanceHealthCasing(t *testing.T) {
	for _, healthy := range []bool{true, false} {
		h := newProbeHarness(t)
		h.f.wrap = func(op string, args map[string]any, r any, err error) (any, error) {
			if op == "instance" && err == nil {
				row := r.(MemberRow)
				row.Healthy = healthy
				return row, nil
			}
			return r, err
		}
		must(t, probeEngine(h, func(e *Engine) error {
			must(t, h.createProbe(e, "probe-"+strings.Repeat("d", 32)))
			defer e.close()
			err := e.probePreflight(bg, fakeIID)
			_, validated := e.last("validated", nil)
			if healthy && (err != nil || !validated) {
				t.Errorf("healthy: %v", err)
			}
			if !healthy && (refusalKey(err) != "peer" || validated) {
				t.Errorf("unhealthy: %v", err)
			}
			if len(h.f.writes) != 0 {
				t.Errorf("writes %v", h.f.writes)
			}
			return nil
		}))
	}
}

// test_probe_lost_exit_response.
func TestProbeLostExitResponse(t *testing.T) {
	h := newProbeHarness(t)
	h.f.fault, h.f.faultAt = "uncertain", 3
	lost := false
	h.f.after = func(name string) {
		if name == "exit" {
			lost = true
		}
	}
	h.f.before = func(op string, _ map[string]any) error {
		if lost {
			lost = false
			if op != "group" {
				t.Errorf("the call after the lost exit is %s", op)
			}
			return Uncertain{Key: "api"}
		}
		return nil
	}
	if err := h.runProbe(); !isUncertain(err) {
		t.Fatalf("probe = %v", err)
	}
	if h.f.exits != 1 {
		t.Fatalf("exits %d", h.f.exits)
	}
	start := len(h.f.calls)
	must(t, h.probeResume())
	if ops := h.f.ops()[start:]; ops[0] != "group" || ops[1] != "instance" {
		t.Fatalf("resume ops %v", ops)
	}
	rows := h.probeRows()
	exitError := false
	for _, r := range kindRows(rows, "error") {
		exitError = exitError || r["op"] == "exit"
	}
	if h.f.exits != 1 || !exitError || !hasKind(rows, "probe-pass") {
		t.Fatalf("exits %d exit error %v", h.f.exits, exitError)
	}
	mustProbeSafe(t, h)
}

// test_probe_pending_wait: a return hook blocks the probe; a resume reads
// the group and refuses again without a write.
func TestProbePendingWait(t *testing.T) {
	h := newProbeHarness(t)
	h.f.hook = true
	if err := h.runProbe(); refusalKey(err) != "return_hook" {
		t.Fatalf("probe = %v", err)
	}
	if !blockedFlag(h) || !strings.Contains(h.out.String(), "ALERT") {
		t.Fatal("not blocked or not alerted")
	}
	hooks := kindRows(h.probeRows(), "return-hook")
	if len(hooks) != 1 || hooks[0]["iid"] != fakeIID || hooks[0]["hook"] != h.c.Hook ||
		!pyEqual(hooks[0]["deadline"], h.f.deadline.UnixMilli()) {
		t.Fatalf("return-hook %v (deadline %d)", hooks, h.f.deadline.UnixMilli())
	}
	before := append([]string{}, h.f.writes...)
	start := len(h.f.calls)
	if err := h.probeResume(); err == nil {
		t.Fatal("resume passed")
	}
	if !reflect.DeepEqual(h.f.writes, before) {
		t.Fatalf("writes %v", h.f.writes)
	}
	if ops := h.f.ops()[start:]; ops[0] != "group" || ops[1] != "instance" {
		t.Fatalf("resume ops %v", ops)
	}
	if hasKind(h.probeRows(), "probe-pass") {
		t.Fatal("passed")
	}
	mustProbeSafe(t, h)
}

// test_probe_provider_inservice_after_hook.
func scenarioProbeInServiceAfterHook(h *harness) error {
	h.f.hook = true
	if err := h.runProbe(); err == nil {
		return fmt.Errorf("probe passed with a hook")
	}
	h.f.states[fakeIID], h.f.tg[fakeIID] = "InService", "healthy"
	if err := h.probeResume(); !isStop(err, "divergence-held") {
		return fmt.Errorf("resume = %v", err)
	}
	if want := []string{"minimum", "enter", "exit", "enter"}; !reflect.DeepEqual(h.f.writes, want) {
		return fmt.Errorf("writes %v", h.f.writes)
	}
	if h.f.minimum != 1 || h.f.desired != 1 || h.f.states[fakeIID] != "Standby" || h.f.tg[fakeIID] != "unused" {
		return fmt.Errorf("not held: %d %d %s %s", h.f.minimum, h.f.desired, h.f.states[fakeIID], h.f.tg[fakeIID])
	}
	if !hasKind(h.probeRows(), "divergence-held") {
		return fmt.Errorf("no divergence-held row")
	}
	before := append([]string{}, h.f.writes...)
	if err := h.probeResume(); !isStop(err, "divergence-held") {
		return fmt.Errorf("second resume = %v", err)
	}
	if !reflect.DeepEqual(h.f.writes, before) {
		return fmt.Errorf("second resume wrote %v", h.f.writes)
	}
	return h.probeSafe()
}

func TestProbeProviderInServiceAfterHook(t *testing.T) {
	if err := scenarioProbeInServiceAfterHook(newProbeHarness(t)); err != nil {
		t.Fatal(err)
	}
}

// test_probe_default_abandon_fail: the provider's ABANDON default
// terminates the held member; every resume is a failed probe.
func TestProbeDefaultAbandonFail(t *testing.T) {
	h := newProbeHarness(t)
	h.f.hook = true
	if err := h.runProbe(); err == nil {
		t.Fatal("probe passed with a hook")
	}
	h.f.sleep(901 * time.Second)
	before := append([]string{}, h.f.writes...)
	for i := 0; i < 2; i++ {
		if err := h.probeResume(); !isStop(err, "failed-probe") {
			t.Fatalf("resume %d = %v", i, err)
		}
	}
	if h.f.abandons != 1 || h.f.launches != 1 || !reflect.DeepEqual(h.f.writes, before) {
		t.Fatalf("abandons %d launches %d writes %v", h.f.abandons, h.f.launches, h.f.writes)
	}
	if !blockedFlag(h) || !strings.Contains(h.out.String(), "FAIL") {
		t.Fatal("not failed")
	}
	if n := len(kindRows(h.probeRows(), "failed-probe")); n != 2 {
		t.Fatalf("failed-probe rows %d", n)
	}
	mustProbeSafe(t, h)
}

// test_probe_stale_observation.
func scenarioProbeStaleObservation(h *harness) error {
	h.afterEvent = func(kind string, row Row) {
		if kind == "intent" && row["op"] == "exit" {
			h.f.now = h.f.now.Add(6 * time.Second)
		}
	}
	if err := h.runProbe(); refusalKey(err) != "admission" {
		return fmt.Errorf("probe = %v", err)
	}
	h.afterEvent = nil
	if h.f.exits != 0 || h.f.states[fakeIID] != "Standby" {
		return fmt.Errorf("exits %d state %s", h.f.exits, h.f.states[fakeIID])
	}
	var exitErr Row
	for _, r := range kindRows(h.probeRows(), "error") {
		if r["op"] == "exit" {
			exitErr = r
		}
	}
	age := pyNumber(exitErr["exit_observation_age"])
	if exitErr == nil || exitErr["dispatched"] != false || exitErr["error"] != "ObservationExpired" || age == nil || *age <= 5000 {
		return fmt.Errorf("exit error %v", exitErr)
	}
	if err := h.probeResume(); err != nil {
		return err
	}
	if h.f.exits != 1 {
		return fmt.Errorf("exits %d after resume", h.f.exits)
	}
	return h.probeSafe()
}

func TestProbeStaleObservation(t *testing.T) {
	if err := scenarioProbeStaleObservation(newProbeHarness(t)); err != nil {
		t.Fatal(err)
	}
}

// test_probe_lock_and_active.
func TestProbeLockAndActive(t *testing.T) {
	h := newProbeHarness(t)
	if err := h.engine().Probe(bg, fakeIID); refusalKey(err) != "busy" {
		t.Fatalf("unlocked probe = %v", err)
	}
	if len(h.f.calls) != 0 || h.activeTx() != "" {
		t.Fatalf("calls %v", h.f.ops())
	}
	other, err := OpenState(h.root, h.c, false)
	must(t, err)
	unlock, err := other.Lock()
	must(t, err)
	if err := h.runProbe(); refusalKey(err) != "busy" {
		t.Fatalf("probe beside another lock = %v", err)
	}
	unlock()
	if len(h.f.calls) != 0 {
		t.Fatalf("calls %v", h.f.ops())
	}
	h.withLock(func() {
		j, err := h.state.Create(Header{Transaction: "roll-active", IID: fakeIID, New: newSHA})
		must(t, err)
		j.Close()
	})
	if err := h.runProbe(); refusalKey(err) != "active" {
		t.Fatalf("probe beside a roll = %v", err)
	}
	if len(h.f.calls) != 0 {
		t.Fatalf("calls %v", h.f.ops())
	}
	h.appendRow("roll-active", "done", map[string]any{"outcome": "test"})
	h.withLock(func() { must(t, h.state.Finish()) })
	h.interruptProbe(2, false)
	before := append([]string{}, h.f.writes...)
	ok, err := h.plan(fakeIID, newSHA)
	if ok || err != nil {
		t.Fatalf("plan = %v %v", ok, err)
	}
	done, _ := h.planLog().Last("done", nil)
	found := false
	for _, r := range done["refusals"].([]any) {
		found = found || r == Text("active")
	}
	if !found {
		t.Fatalf("plan refusals %v", done["refusals"])
	}
	if err := h.runRoll(); refusalKey(err) != "active" {
		t.Fatalf("roll = %v", err)
	}
	if !reflect.DeepEqual(h.f.writes, before) {
		t.Fatalf("writes %v", h.f.writes)
	}
}

// test_probe_abandon_before_group_write.
func TestProbeAbandonBeforeGroupWrite(t *testing.T) {
	h := newProbeHarness(t)
	tx := "probe-" + strings.Repeat("a", 32)
	must(t, probeEngine(h, func(e *Engine) error {
		must(t, h.createProbe(e, tx))
		defer e.close()
		must(t, e.probePreflight(bg, fakeIID))
		h.f.tg[fakePeer] = "unhealthy"
		if err := e.probeResume(bg); err == nil {
			t.Fatal("resume passed with an unhealthy peer")
		}
		if e.has("done", nil) {
			t.Fatal("done recorded")
		}
		return nil
	}))
	if len(h.f.writes) != 0 {
		t.Fatalf("writes %v", h.f.writes)
	}
	calls := len(h.f.calls)
	must(t, h.locked(func(e *Engine) error { return e.ProbeAbandon(bg, tx) }))
	if len(h.f.calls) != calls || h.activeTx() != "" {
		t.Fatalf("abandon called %v", h.f.ops()[calls:])
	}
	rows := h.probeRows()
	last := rows[len(rows)-2:]
	if last[0]["kind"] != "abandoned" || last[1]["kind"] != "done" || last[1]["outcome"] != "abandoned" ||
		last[0]["attended_by"] != "test operator" {
		t.Fatalf("rows %v", last)
	}
	h.f.tg[fakePeer] = "healthy"
	if err := h.runProbe(); err != nil {
		t.Fatalf("probe after abandon = %v", err)
	}
}

// test_probe_abandon_refuses_group_intent.
func TestProbeAbandonRefusesGroupIntent(t *testing.T) {
	for _, intent := range []string{"minimum", "enter", "exit", "exit-intent"} {
		h := newProbeHarness(t)
		tx := "probe-" + strings.Repeat("b", 32)
		h.withLock(func() {
			j, err := h.state.Create(Header{Kind: "probe", Transaction: tx, IID: fakeIID})
			must(t, err)
			defer j.Close()
			if intent == "exit-intent" {
				_, err = j.Add(intent, map[string]any{})
			} else {
				_, err = j.Add("intent", map[string]any{"op": intent, "args": map[string]any{}})
			}
			must(t, err)
		})
		before, _ := os.ReadFile(h.state.journalPath(tx))
		if err := h.locked(func(e *Engine) error { return e.ProbeAbandon(bg, tx) }); refusalKey(err) != "abandon_refused" {
			t.Fatalf("%s: abandon = %v", intent, err)
		}
		after, _ := os.ReadFile(h.state.journalPath(tx))
		if h.activeTx() != tx || !bytes.Equal(before, after) || len(h.f.calls) != 0 {
			t.Fatalf("%s: journal or calls changed", intent)
		}
	}
}

// test_probe_pass_refuses_journal_evidence: any return hook evidence or
// lifecycle completion intent in the journal refuses the pass record.
func TestProbePassRefusesJournalEvidence(t *testing.T) {
	for _, evidence := range []string{"group", "instance", "return-hook", "complete", "complete_lifecycle_action", "abandon"} {
		t.Run(evidence, func(t *testing.T) {
			h := newProbeHarness(t)
			must(t, probeEngine(h, func(e *Engine) error {
				tx := "probe-" + strings.Repeat("c", 32)
				must(t, h.createProbe(e, tx))
				defer e.close()
				must(t, e.probePreflight(bg, fakeIID))
				ready, err := e.readiness(bg, fakeIID)
				must(t, err)
				switch evidence {
				case "group":
					g := h.f.view()
					g.Members[fakeIID] = Member{Phase: ReturnHeld, Raw: "Pending:Wait", Healthy: true}
					_, err = e.j.Add("response", map[string]any{"op": "group", "result": groupMap(g)})
				case "instance":
					_, err = e.j.Add("response", map[string]any{"op": "instance", "result": memberRows(MemberRow{
						IID: fakeIID, Group: h.c.Group, Template: copyArgs(fakeTemplate), Raw: "Pending:Wait",
						Phase: ReturnHeld, Healthy: true}, true)})
				case "return-hook":
					_, err = e.j.Add("return-hook", map[string]any{"iid": fakeIID})
				default:
					_, err = e.j.Add("intent", map[string]any{"op": evidence, "args": map[string]any{}})
				}
				must(t, err)
				f, err := e.decisionFacts("return", nil, false, observed{})
				must(t, err)
				if want := evidence == "group" || evidence == "instance" || evidence == "return-hook"; f.Hook != want {
					t.Fatalf("hook = %v, want %v", f.Hook, want)
				}
				if blockedFlag(h) {
					t.Fatal("blocked before the pass")
				}
				calls := len(h.f.calls)
				if err := e.probeFinish(&ready); err == nil {
					t.Fatal("pass recorded")
				}
				if len(h.f.calls) != calls || e.has("probe-pass", nil) || e.has("done", nil) || h.activeTx() != tx {
					t.Fatalf("calls %v", h.f.ops()[calls:])
				}
				if recs := printedRecords(h.out.String()); len(recs) != 0 {
					t.Fatalf("printed %v", recs)
				}
				return nil
			}))
		})
	}
}

// test_probe_journal_isolation and the brief's kind isolation: each probe
// leaf refuses a roll or depart journal, and each roll leaf refuses a
// probe journal, with journal_kind and no provider call. The roll status
// reads any journal, as the script's did.
func scenarioProbeJournalIsolation(h *harness) error {
	h.interruptProbe(2, false)
	tx := h.probeTx()
	h.f.calls = nil
	roll := map[string]func(e *Engine) error{
		"resume":       func(e *Engine) error { return e.Resume(bg, tx) },
		"return":       func(e *Engine) error { return e.Return(bg, tx) },
		"rollback":     func(e *Engine) error { return e.Rollback(bg, fakeIID, tx) },
		"abandon":      func(e *Engine) error { return e.Abandon(bg, tx) },
		"close-lost":   func(e *Engine) error { return e.CloseLost(bg, tx) },
		"cancel-drain": func(e *Engine) error { return e.CancelDrain(bg, fakeIID, tx) },
	}
	for name, fn := range roll {
		want := "journal_kind"
		if name == "cancel-drain" {
			want = "cancel_refused"
		}
		if err := h.locked(fn); refusalKey(err) != want {
			return fmt.Errorf("roll %s on a probe journal = %v", name, err)
		}
	}
	var out bytes.Buffer
	if err := Status(h.root, h.c, tx, &out); err != nil {
		return fmt.Errorf("roll status of a probe journal = %v", err)
	}
	if len(h.f.calls) != 0 {
		return fmt.Errorf("roll leaves called %v", h.f.ops())
	}

	for _, kind := range []string{"", "replace"} {
		other := newHarness(h.t, 2)
		other.seams, other.classify = h.seams, h.classify
		otx := "argv-test"
		other.withLock(func() {
			j, err := other.state.Create(Header{Kind: kind, Transaction: otx, IID: fakeIID, New: newSHA})
			must(h.t, err)
			j.Close()
		})
		probe := map[string]func(e *Engine) error{
			"resume":     func(e *Engine) error { return e.ProbeResume(bg, otx) },
			"abandon":    func(e *Engine) error { return e.ProbeAbandon(bg, otx) },
			"close-lost": func(e *Engine) error { return e.ProbeCloseLost(bg, otx) },
		}
		for name, fn := range probe {
			if err := other.locked(fn); refusalKey(err) != "journal_kind" {
				return fmt.Errorf("probe %s on a %q journal = %v", name, kind, err)
			}
		}
		if err := ProbeStatus(other.root, other.c, otx, &out); refusalKey(err) != "journal_kind" {
			return fmt.Errorf("probe status on a %q journal = %v", kind, err)
		}
		if len(other.f.calls) != 0 {
			return fmt.Errorf("probe leaves called %v", other.f.ops())
		}
	}
	return nil
}

func TestProbeLeavesKindIsolation(t *testing.T) {
	if err := scenarioProbeJournalIsolation(newProbeHarness(t)); err != nil {
		t.Fatal(err)
	}
}

// test_probe_death_at_every_write: a death before or after each of the
// four writes resumes to the same pass, reading the group first.
func TestProbeDeathAtEveryWrite(t *testing.T) {
	for _, before := range []bool{true, false} {
		for boundary := 1; boundary <= 4; boundary++ {
			t.Run(fmt.Sprintf("before=%v/%d", before, boundary), func(t *testing.T) {
				h := newProbeHarness(t)
				h.interruptProbe(boundary, before)
				start := len(h.f.calls)
				must(t, h.probeResume())
				if ops := h.f.ops()[start:]; ops[0] != "group" || ops[1] != "instance" {
					t.Fatalf("resume ops %v", ops)
				}
				if want := []string{"minimum", "enter", "exit", "minimum"}; h.f.exits != 1 || !reflect.DeepEqual(h.f.writes, want) {
					t.Fatalf("exits %d writes %v", h.f.exits, h.f.writes)
				}
				if h.f.minimum != 2 || h.f.desired != 2 || !hasKind(h.probeRows(), "probe-pass") {
					t.Fatal("not passed")
				}
				mustProbeSafe(t, h)
			})
		}
	}
}

// test_probe_changed_process: a changed binary or edge process after
// either write refuses the pass, keeping the member.
func TestProbeChangedProcess(t *testing.T) {
	for _, changed := range []string{"identity", "binary"} {
		for _, boundary := range []string{"enter", "exit"} {
			t.Run(changed+"/"+boundary, func(t *testing.T) {
				h := newProbeHarness(t)
				h.f.after = func(name string) {
					if name != boundary {
						return
					}
					if changed == "identity" {
						h.f.edge(fakeIID)["identity"] = "changed"
					} else {
						h.f.boxes[fakeIID]["binary_sha256"] = newSHA
					}
				}
				var r Refusal
				if err := h.runProbe(); err == nil || !errors.As(err, &r) {
					t.Fatalf("probe = %v", err)
				}
				exits, state := 0, "Standby"
				if boundary == "exit" {
					exits, state = 1, "InService"
				}
				if h.f.minimum != 1 || h.f.exits != exits || h.f.states[fakeIID] != state {
					t.Fatalf("minimum %d exits %d state %s", h.f.minimum, h.f.exits, h.f.states[fakeIID])
				}
				rows := h.probeRows()
				if !hasKind(rows, "alert") || hasKind(rows, "probe-pass") {
					t.Fatal("no alert, or passed")
				}
				mustProbeSafe(t, h)
			})
		}
	}
}

// test_probe_waits_for_both_deregistrations.
func scenarioProbeWaitsForDeregistration(h *harness) error {
	h.f.wrap = func(op string, args map[string]any, r any, err error) (any, error) {
		if op == "targets" && err == nil && h.f.states[fakeIID] == "Standby" && args["arn"] == h.c.TargetGroups[1] {
			t := map[string]string{}
			for k, v := range r.(map[string]string) {
				t[k] = v
			}
			t[fakeIID] = "draining"
			return t, nil
		}
		return r, err
	}
	if err := h.runProbe(); err == nil {
		return fmt.Errorf("probe passed while draining")
	}
	if want := []string{"minimum", "enter"}; h.f.exits != 0 || !reflect.DeepEqual(h.f.writes, want) {
		return fmt.Errorf("exits %d writes %v", h.f.exits, h.f.writes)
	}
	if !hasKind(h.probeRows(), "alert") {
		return fmt.Errorf("no alert")
	}
	h.f.wrap = nil
	if err := h.probeResume(); err != nil {
		return err
	}
	if h.f.exits != 1 {
		return fmt.Errorf("exits %d after resume", h.f.exits)
	}
	return nil
}

func TestProbeWaitsForBothDeregistrations(t *testing.T) {
	if err := scenarioProbeWaitsForDeregistration(newProbeHarness(t)); err != nil {
		t.Fatal(err)
	}
}

// test_probe_instance_hook_survives_target_error: the member's own row
// showing a return hook is journaled before a target read fails, and
// blocks.
func TestProbeInstanceHookSurvivesTargetError(t *testing.T) {
	h := newProbeHarness(t)
	h.f.wrap = func(op string, args map[string]any, r any, err error) (any, error) {
		if h.f.exits > 0 && op == "instance" && err == nil {
			row := r.(MemberRow)
			row.Raw, row.Phase = "Pending:Wait", ReturnHeld
			return row, nil
		}
		if h.f.exits > 0 && op == "targets" {
			return nil, Uncertain{Key: "api"}
		}
		return r, err
	}
	if err := h.runProbe(); err == nil {
		t.Fatal("probe passed")
	}
	if !blockedFlag(h) || !hasKind(h.probeRows(), "return-hook") || h.f.minimum != 1 {
		t.Fatalf("blocked %v minimum %d", blockedFlag(h), h.f.minimum)
	}
	mustProbeSafe(t, h)
}

// test_probe_no_revoke_when_permit_appears.
func TestProbeNoRevokeWhenPermitAppears(t *testing.T) {
	h := newProbeHarness(t)
	h.f.after = func(name string) {
		if name == "exit" {
			tx, _ := h.state.ActiveID()
			h.f.presentPermit(fakeIID, tx, "apply")
		}
	}
	if err := h.runProbe(); err == nil {
		t.Fatal("probe passed")
	}
	if h.f.minimum != 1 || hasKind(h.probeRows(), "probe-pass") {
		t.Fatalf("minimum %d", h.f.minimum)
	}
	mustProbeSafe(t, h)
}

// test_probe_preflight_refusals.
func TestProbePreflightRefusals(t *testing.T) {
	for change, key := range map[string]string{"offline": "offline", "hook": "hook", "template": "scope",
		"permit": "permit", "health": "peer", "blocked": "blocked", "shape": "shape"} {
		t.Run(change, func(t *testing.T) {
			h := newProbeHarness(t)
			switch change {
			case "offline":
				h.f.online = false
			case "permit":
				h.f.presentPermit(fakeIID, "other", "apply")
			case "health":
				h.f.tg[fakePeer] = "unhealthy"
			case "blocked":
				h.withLock(func() { must(t, h.state.Write(h.state.DivergencePath(), map[string]any{"reason": "test"})) })
			case "shape":
				h.f.minimum = 1
			}
			h.f.wrap = func(op string, args map[string]any, r any, err error) (any, error) {
				if err != nil {
					return r, err
				}
				switch {
				case change == "hook" && op == "hooks":
					hk := r.(Hook)
					hk.Timeout = 901
					return hk, nil
				case change == "template" && op == "group":
					g := r.(GroupView)
					g.Template["Version"] = "$Latest"
					return g, nil
				case change == "template" && op == "instance":
					row := r.(MemberRow)
					row.Template["Version"] = "$Latest"
					return row, nil
				}
				return r, err
			}
			if err := h.runProbe(); refusalKey(err) != key {
				t.Fatalf("probe = %v, want %s", err, key)
			}
			rows := h.probeRows()
			if len(h.f.writes) != 0 || h.activeTx() != "" || rows[len(rows)-1]["outcome"] != "preflight-refused" {
				t.Fatalf("writes %v last %v", h.f.writes, rows[len(rows)-1])
			}
		})
	}
}

// test_probe_cli_and_status, at the engine: a probe stopped by a return
// hook; both status verbs read it; every roll verb refuses it without a
// call; the probe resume refuses again.
func TestProbeCLIAndStatus(t *testing.T) {
	h := newProbeHarness(t)
	h.f.hook = true
	if err := h.runProbe(); err == nil {
		t.Fatal("probe passed with a hook")
	}
	tx := h.activeTx()
	before := len(h.f.calls)
	var out bytes.Buffer
	must(t, ProbeStatus(h.root, h.c, tx, &out))
	must(t, Status(h.root, h.c, tx, &out))
	for name, fn := range map[string]func(e *Engine) error{
		"resume":   func(e *Engine) error { return e.Resume(bg, tx) },
		"return":   func(e *Engine) error { return e.Return(bg, tx) },
		"rollback": func(e *Engine) error { return e.Rollback(bg, fakeIID, tx) },
		"abandon":  func(e *Engine) error { return e.Abandon(bg, tx) },
	} {
		if err := h.locked(fn); err == nil {
			t.Fatalf("roll %s passed", name)
		}
	}
	if len(h.f.calls) != before {
		t.Fatalf("calls %v", h.f.ops()[before:])
	}
	if err := h.probeResume(); err == nil {
		t.Fatal("probe resume passed")
	}
}

// test_probe_actual_member_transitions: the group view alone says
// InService; the member's own row does not, and the probe waits for it.
func TestProbeActualMemberTransitions(t *testing.T) {
	h := newProbeHarness(t)
	phases := []string{"Pending", "PreInService", "InService"}
	type seen struct {
		phase   string
		minimum int
	}
	var got []seen
	h.f.wrap = func(op string, args map[string]any, r any, err error) (any, error) {
		if op == "instance" && err == nil && h.f.exits > 0 {
			phase := "InService"
			if len(phases) > 0 {
				phase, phases = phases[0], phases[1:]
			}
			row := r.(MemberRow)
			row.Raw, row.Phase = phase, fakePhase(phase)
			got = append(got, seen{phase, h.f.minimum})
			return row, nil
		}
		return r, err
	}
	must(t, h.runProbe())
	if want := []seen{{"Pending", 1}, {"PreInService", 1}, {"InService", 1}}; len(got) < 3 || !reflect.DeepEqual(got[:3], want) {
		t.Fatalf("seen %v", got)
	}
	var states []string
	for _, r := range kindRows(h.probeRows(), "response") {
		if r["op"] == "instance" {
			states = append(states, r["result"].([]any)[0].(map[string]any)["state"].(string))
		}
	}
	if h.f.exits != 1 || countOf(states, "Pending") == 0 || countOf(states, "PreInService") == 0 {
		t.Fatalf("exits %d states %v", h.f.exits, states)
	}
	mustProbeSafe(t, h)
}

// test_probe_lost_hold_response: the hold's EnterStandby answer is lost;
// the next step reads the group, and the hold is recognised.
func TestProbeLostHoldResponse(t *testing.T) {
	h := newProbeHarness(t)
	h.f.hook = true
	if err := h.runProbe(); err == nil {
		t.Fatal("probe passed with a hook")
	}
	h.f.states[fakeIID], h.f.tg[fakeIID] = "InService", "healthy"
	h.f.fault, h.f.faultAt = "uncertain", 4
	if err := h.probeResume(); !isStop(err, "divergence-held") {
		t.Fatalf("resume = %v", err)
	}
	if want := []string{"minimum", "enter", "exit", "enter"}; h.f.minimum != 1 || h.f.desired != 1 || !reflect.DeepEqual(h.f.writes, want) {
		t.Fatalf("shape %d %d writes %v", h.f.minimum, h.f.desired, h.f.writes)
	}
	rows := h.probeRows()
	var errRow Row
	for _, r := range kindRows(rows, "error") {
		if r["op"] == "enter" {
			errRow = r
		}
	}
	if errRow == nil {
		t.Fatal("no enter error row")
	}
	for _, r := range rows {
		if rowSeq(r) > rowSeq(errRow) && r["kind"] == "intent" {
			if r["op"] != "group" {
				t.Fatalf("next intent %v", r["op"])
			}
			break
		}
	}
	mustProbeSafe(t, h)
}

// The probe's box sessions are status only: any other verb is refused
// before it is journaled or sent (the script's Probe.box and Probe.call).
func TestProbeReadOnlySessions(t *testing.T) {
	h := newProbeHarness(t)
	must(t, probeEngine(h, func(e *Engine) error {
		must(t, h.createProbe(e, "probe-"+strings.Repeat("e", 32)))
		defer e.close()
		for _, verb := range []string{"prepare", "permit", "revoke", "apply", "rollback", "drain", "edge-stop",
			"fence-clear", "drain-cancel"} {
			if _, err := e.box(bg, fakeIID, verb, BoxArgs{}); refusalKey(err) != "probe_read_only" {
				t.Errorf("%s = %v", verb, err)
			}
		}
		if len(h.f.calls) != 0 || e.has("intent", nil) {
			t.Fatalf("calls %v", h.f.ops())
		}
		if _, err := e.box(bg, fakeIID, "status", BoxArgs{}); err != nil {
			t.Fatalf("status = %v", err)
		}
		return nil
	}))
}

// The member's own membership row reconciles the group read: its state and
// health replace the group's, a missing row removes the member, and a row
// for another group or template refuses.
func TestProbeMembershipReconciles(t *testing.T) {
	cases := map[string]struct {
		edit func(row *MemberRow) (found bool)
		key  string
	}{
		"missing":        {func(*MemberRow) bool { return false }, "shape"},
		"other group":    {func(r *MemberRow) bool { r.Group = "other"; return true }, "scope"},
		"other instance": {func(r *MemberRow) bool { r.IID = fakePeer; return true }, "scope"},
		"other template": {func(r *MemberRow) bool { r.Template["Version"] = "2"; return true }, "members"},
		"not serving":    {func(r *MemberRow) bool { r.Raw, r.Phase = "Standby", Parked; return true }, "peer"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			h := newProbeHarness(t)
			h.f.wrap = func(op string, args map[string]any, r any, err error) (any, error) {
				if op == "instance" && err == nil {
					row := r.(MemberRow)
					if !c.edit(&row) {
						return MemberRow{}, nil
					}
					return row, nil
				}
				return r, err
			}
			// The fake reports found from its own state; a missing row is
			// modelled by Membership's answer below.
			if name == "missing" {
				h.f.wrap = nil
				h.f.before = func(op string, _ map[string]any) error {
					if op == "instance" {
						h.f.states[fakeIID] = "Terminated"
					}
					return nil
				}
				h.f.wrap = func(op string, args map[string]any, r any, err error) (any, error) {
					if op == "instance" {
						h.f.states[fakeIID] = "InService"
					}
					return r, err
				}
			}
			if err := h.runProbe(); refusalKey(err) != c.key {
				t.Fatalf("probe = %v, want %s", err, c.key)
			}
			if len(h.f.writes) != 0 {
				t.Fatalf("writes %v", h.f.writes)
			}
			// The group response row is the provider's own; the snapshot
			// row is the reconciled view.
			rows := h.probeRows()
			resp := kindRows(rows, "response")[0]
			if resp["op"] != "group" || resp["result"].(map[string]any)["members"].(map[string]any)[fakeIID] != "InService" {
				t.Fatalf("group response %v", resp)
			}
		})
	}
}

// test_five_probe_mutations: each mutant, as an executor seam or an
// injected decider, fails the probe scenario the script names.
func TestProbeMutations(t *testing.T) {
	cases := []struct {
		name     string
		mutate   func(h *harness)
		scenario func(h *harness) error
	}{
		{"drop decrement", func(h *harness) { h.seams.noDecrement = true }, scenarioProbePassOrder},
		{"skip freshness", func(h *harness) { h.seams.skipFreshness = true }, scenarioProbeStaleObservation},
		{"skip deregistration", func(h *harness) {
			h.classify = func(f Facts) Decision {
				f.Deregistered = true
				return Classify(f)
			}
		}, scenarioProbeWaitsForDeregistration},
		{"restore minimum in hold", func(h *harness) {
			// The script's mutant disables classify's hold branch
			// (`if False and context == "return" and (hook or
			// hold_started)`): the same decider with neither fact set
			// there, where the other branches that read hook agree.
			h.classify = func(f Facts) Decision {
				sent := f.ExitState != "" && f.ExitState != "none"
				if (f.Context == "" || f.Context == "return") && (!f.Hook || (f.DivergenceRecorded && sent)) {
					f.Hook, f.HoldStarted = false, false
				}
				return Classify(f)
			}
		}, scenarioProbeInServiceAfterHook},
		{"allow roll resume of probe", func(h *harness) { h.seams.anyJournalKind = true }, scenarioProbeJournalIsolation},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			clean := newProbeHarness(t)
			clean.f.collect = true
			if err := c.scenario(clean); err != nil {
				t.Fatalf("scenario fails without the mutation: %v", err)
			}
			h := newProbeHarness(t)
			h.f.collect = true
			c.mutate(h)
			err := func() (err error) {
				defer func() {
					if r := recover(); r != nil {
						err = fmt.Errorf("panicked: %v", r)
					}
				}()
				return c.scenario(h)
			}()
			if err == nil {
				t.Fatalf("%s survived", c.name)
			}
			t.Logf("probe mutation caught: %s: %v", c.name, err)
		})
	}
}

// The probe's group writes are minimum, enter and exit only: any other
// group write (raise desired, terminate) is refused probe_read_only at
// call, before its intent row or the provider sees it.
func TestProbeGroupWritesAreMinimumEnterExit(t *testing.T) {
	h := newProbeHarness(t)
	must(t, probeEngine(h, func(e *Engine) error {
		must(t, h.createProbe(e, "probe-"+strings.Repeat("f", 32)))
		defer e.close()
		if err := e.raiseDesired(bg, 2); refusalKey(err) != "probe_read_only" {
			t.Errorf("desired = %v", err)
		}
		if _, err := e.terminate(bg, fakeIID); refusalKey(err) != "probe_read_only" {
			t.Errorf("terminate = %v", err)
		}
		if len(h.f.calls) != 0 || e.has("intent", nil) {
			t.Fatalf("calls %v", h.f.ops())
		}
		return nil
	}))

	// An unknown write op is refused too, with no intent row.
	h = newProbeHarness(t)
	must(t, probeEngine(h, func(e *Engine) error {
		must(t, h.createProbe(e, "probe-"+strings.Repeat("e", 32)))
		defer e.close()
		_, err := e.call(bg, "set_capacity", map[string]any{"value": 3}, time.Time{},
			func(context.Context, func(string)) (any, error) { return nil, nil })
		if refusalKey(err) != "probe_read_only" {
			t.Errorf("unknown write op = %v", err)
		}
		if len(h.f.calls) != 0 || e.has("intent", map[string]any{"op": "set_capacity"}) {
			t.Fatalf("calls %v", h.f.ops())
		}
		return nil
	}))

	// A whole probe pass writes only minimum, enter and exit.
	h = newProbeHarness(t)
	must(t, h.runProbe())
	allowed := map[string]bool{"minimum": true, "enter": true, "exit": true}
	for _, c := range h.f.calls {
		if isWrite(c.Op, c.Args) && c.Op != "session" && !allowed[c.Op] {
			t.Errorf("probe group write %s %v", c.Op, c.Args)
		}
	}
	for _, w := range h.f.writes {
		if !allowed[w] {
			t.Errorf("probe write %s", w)
		}
	}
	if len(h.f.writes) == 0 {
		t.Fatal("the probe made no write")
	}
}
