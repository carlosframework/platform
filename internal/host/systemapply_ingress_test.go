package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/moves"
)

// ingressAsk is a fake agent behind the verbs' ingress drain call (spec
// §5.3). Every ask is recorded in the fixture's calls, naming the binary on
// disk at that moment, so a test can place it against the quiesce and the
// swap.
type ingressAsk struct {
	asks   int
	answer func() (drainCallResult, error)
	logs   []string
}

const ingressAskCall = "ingress drain asked"

func (f *applyFixture) ingressAgent(answer func() (drainCallResult, error)) *ingressAsk {
	a := &ingressAsk{answer: answer}
	f.a.askIngressDrain = func(ctx context.Context) (drainCallResult, error) {
		if _, ok := ctx.Deadline(); !ok {
			f.t.Error("the verb asked for the ingress drain with no bound")
		}
		a.asks++
		bin, _ := os.ReadFile(systemBinaryPath(f.a.optDir))
		f.calls = append(f.calls, ingressAskCall+" on "+strings.TrimSpace(strings.TrimPrefix(string(bin), "#!/bin/sh\necho ")))
		return a.answer()
	}
	logf := f.a.ops.logf
	f.a.ops.logf = func(format string, args ...any) {
		a.logs = append(a.logs, fmt.Sprintf(format, args...))
		logf(format, args...)
	}
	return a
}

func (a *ingressAsk) logged(sub string) int {
	n := 0
	for _, l := range a.logs {
		if strings.Contains(l, sub) {
			n++
		}
	}
	return n
}

func withdrawnAnswer() (drainCallResult, error) {
	return drainCallResult{V: 1, Ingress: &ingressReport{V: 1, Result: "done", Verdict: ingressWithdrawn}}, nil
}

// callIndex is the position of the first call at or after from that
// starts with prefix, or -1.
func (f *applyFixture) callIndex(prefix string, from int) int {
	for i := from; i < len(f.calls); i++ {
		if strings.HasPrefix(f.calls[i], prefix) {
			return i
		}
	}
	return -1
}

const quiesceCall = "systemctl stop carlos-adopt.timer"

// apply asks for the drain after its last refusal (carlos.prev's
// bootstrap) and before the quiesce, the swap and the restart, once, and
// logs the report.
func TestApplyAsksForTheIngressDrainBeforeTheQuiesce(t *testing.T) {
	f, req := applyHappy(t)
	agent := f.ingressAgent(withdrawnAnswer)
	if err := f.a.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if r := f.result(); r == nil || r.Outcome != systemOutcomeApplied || !r.matches("stable", "v2", req.PromotedAt) {
		t.Fatalf("result = %+v", r)
	}
	if agent.asks != 1 {
		t.Fatalf("asked %d times", agent.asks)
	}
	prevBoot := f.callIndex("run carlos.prev bootstrap", 0)
	ask := f.callIndex(ingressAskCall, 0)
	quiesce := f.callIndex(quiesceCall, 0)
	restart := f.callIndex("systemctl restart carlos-edge", 0)
	if !(prevBoot >= 0 && prevBoot < ask && ask < quiesce && quiesce < restart) {
		t.Fatalf("order: prev bootstrap %d, ask %d, quiesce %d, restart %d:\n%s", prevBoot, ask, quiesce, restart, strings.Join(f.calls, "\n"))
	}
	if f.calls[ask] != ingressAskCall+" on carlos v1" {
		t.Fatalf("asked after the swap: %s", f.calls[ask])
	}
	if agent.logged("ingress drain: result done, verdict withdrawn") != 1 {
		t.Fatalf("report not logged once: %q", agent.logs)
	}
}

// A run that will not restart the edge asks nothing: a no-op request, the
// release already installed, a refusal before install, and the last
// refusal in install, carlos.prev's bootstrap. Recovery (not a verb, spec
// §5.3) asks nothing either.
func TestApplyAsksNoIngressDrainWhenItWillNotRestartTheEdge(t *testing.T) {
	cases := map[string]func(t *testing.T) *applyFixture{
		"no-op request": func(t *testing.T) *applyFixture {
			f := newApplyFixture(t, "stable", "v2")
			f.promote("v2", []byte("x"), true)
			return f
		},
		"same release": func(t *testing.T) *applyFixture {
			f := newApplyFixture(t, "stable", "v2")
			f.promote("v2", []byte("#!/bin/sh\necho carlos v2\n"), false)
			return f
		},
		"request is not the pointer": func(t *testing.T) *applyFixture {
			f := newApplyFixture(t, "stable", "v1")
			old := f.promote("v2", []byte("x"), false)
			time.Sleep(1100 * time.Millisecond)
			f.promote("v3", []byte("y"), false)
			writeJSONDurable(systemRequestPath(f.a.dataDir), old, 0o644)
			return f
		},
		"carlos.prev bootstrap refused": func(t *testing.T) *applyFixture {
			f, _ := applyHappy(t)
			delete(f.answer, "plan:"+systemPrevPath(f.a.optDir))
			return f
		},
		// An armed box whose activation guard refuses at the rename (a
		// floor armed during staging): the dry check before the ask
		// refuses first, so no drain precedes the refusal (W6 final
		// review F3).
		"activation guard refuses on an armed box": func(t *testing.T) *applyFixture {
			f, _ := floorFixture(t, "v0.31.0", "v0.32.0")
			f.a.ingressArmed = func() bool { return true }
			f.duringStaging(func() {
				if err := writeLocalFloor(f.a.dataDir, moves.Floor{Min: 1, MinRelease: "v0.33.0"}); err != nil {
					t.Error(err)
				}
			})
			return f
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			agent := f.ingressAgent(withdrawnAnswer)
			_ = f.a.Run(context.Background(), false)
			if agent.asks != 0 {
				t.Fatalf("asked %d times:\n%s", agent.asks, strings.Join(f.calls, "\n"))
			}
			if f.called("systemctl restart carlos-edge") {
				t.Fatal("the edge was restarted")
			}
			if r := f.result(); r == nil || r.Outcome == systemOutcomeApplied {
				t.Fatalf("result = %+v", r)
			}
		})
	}
	t.Run("recovery", func(t *testing.T) {
		f, _ := applyHappy(t)
		os.WriteFile(systemPrevPath(f.a.optDir), []byte("#!/bin/sh\necho carlos v1\n"), 0o755)
		writeJSONDurable(filepath.Join(systemRootDir(f.a.optDir), "journal.json"),
			systemJournal{Phase: systemPhaseUnits, Target: "v2", PrevBuild: "v1", StartedAt: f.now}, 0o600)
		agent := f.ingressAgent(withdrawnAnswer)
		if err := f.a.Run(context.Background(), true); err != nil {
			t.Fatal(err)
		}
		if agent.asks != 0 {
			t.Fatalf("recovery asked %d times", agent.asks)
		}
	})
}

// An agent that cannot drain never stops the verb: an older agent (404),
// no socket, an error answer, a refusal, a call that failed. Each is one
// log line and the apply goes on.
func TestApplyGoesOnWhenTheAgentCannotDrain(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer func() (drainCallResult, error)
		line   string
	}{
		{"old agent", func() (drainCallResult, error) { return drainCallResult{V: 1, NoRoute: true}, nil }, "no ingress drain"},
		{"no socket", func() (drainCallResult, error) { return drainCallResult{V: 1, AgentDown: true, Error: "x"}, nil }, "not answering"},
		{"error answer", func() (drainCallResult, error) { return drainCallResult{V: 1, Error: "the agent broke"}, nil }, "the agent broke"},
		{"refused", func() (drainCallResult, error) {
			return drainCallResult{V: 1, Ingress: &ingressReport{V: 1, Result: "refused", Reason: "a region HA drain is running"}}, nil
		}, "result refused (a region HA drain is running)"},
		{"call failed", func() (drainCallResult, error) { return drainCallResult{}, errors.New("the drain call failed: exit 1") }, "the drain call failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := applyHappy(t)
			agent := f.ingressAgent(tc.answer)
			if err := f.a.Run(context.Background(), false); err != nil {
				t.Fatal(err)
			}
			if r := f.result(); r == nil || r.Outcome != systemOutcomeApplied {
				t.Fatalf("result = %+v", r)
			}
			if agent.asks != 1 || agent.logged("ingress drain: ") != 1 || agent.logged(tc.line) != 1 {
				t.Fatalf("asks %d, logs %q", agent.asks, agent.logs)
			}
			// Only an answer that is a report carries a report line.
			if want := map[bool]int{true: 1, false: 0}[tc.name == "refused"]; agent.logged("ingress drain report: ") != want {
				t.Fatalf("report lines: logs %q", agent.logs)
			}
		})
	}
}

// apply's own rollback asks again before its restore's quiesce: the agent
// then running is the failed build's. The rollback's refusals (the floor
// and the hold rule in restoreFiles) come first.
func TestApplyRollbackAsksBeforeItsQuiesce(t *testing.T) {
	f, _ := applyHappy(t)
	f.edgeUp = false
	orig := f.a.ops.systemctl
	f.a.ops.systemctl = func(args ...string) (string, error) {
		if args[0] == "restart" {
			if b, _ := os.ReadFile(systemBinaryPath(f.a.optDir)); strings.Contains(string(b), "carlos v1") {
				f.edgeUp = true
			}
		}
		return orig(args...)
	}
	agent := f.ingressAgent(withdrawnAnswer)
	if err := f.a.Run(context.Background(), false); err == nil {
		t.Fatal("a failed gate must exit non-zero")
	}
	if r := f.result(); r == nil || r.Outcome != systemOutcomeRolledBack {
		t.Fatalf("result = %+v", r)
	}
	if agent.asks != 2 {
		t.Fatalf("asked %d times", agent.asks)
	}
	first := f.callIndex("systemctl restart carlos-edge", 0)
	ask := f.callIndex(ingressAskCall, first)
	quiesce := f.callIndex(quiesceCall, first)
	restart := f.callIndex("systemctl restart carlos-edge", first+1)
	if !(first >= 0 && first < ask && ask < quiesce && quiesce < restart) {
		t.Fatalf("rollback order: first restart %d, ask %d, quiesce %d, restart %d:\n%s", first, ask, quiesce, restart, strings.Join(f.calls, "\n"))
	}
	if f.calls[ask] != ingressAskCall+" on carlos v2" {
		t.Fatalf("rollback asked after its swap: %s", f.calls[ask])
	}
}

// The first roll onto W6 (spec §5.3, "Not drained"): the verb is the
// pre-W6 binary, which cannot ask (no caller: askIngressDrain nil), and the
// candidate ships the drain unit. Its gate fails; the rollback restores
// the old binary, removes the drain unit after the binary is back (so its
// stop, if it runs, runs the old binary, whose failure the unit's "-"
// ignores) and restarts the edge, which serves. Nothing was drained.
func TestApplyPreW6ToW6GateFailureRollsBackUndrainedAndServes(t *testing.T) {
	f, req := applyHappy(t)
	const drainUnit = "carlos-edge-drain.service"
	staged := filepath.Join(f.a.stagingDir(), "carlos")
	f.answer["units:"+staged] += " " + drainUnit
	f.answer["plan:"+staged] = strings.Replace(f.answer["plan:"+staged], `"carlos-new-only.path"`, `"carlos-new-only.path","`+drainUnit+`"`, 1)
	f.a.askIngressDrain = nil // the pre-W6 verb
	f.edgeUp = false
	var drainUnitGoneOn string
	orig := f.a.ops.systemctl
	f.a.ops.systemctl = func(args ...string) (string, error) {
		bin, _ := os.ReadFile(systemBinaryPath(f.a.optDir))
		if args[0] == "restart" && strings.Contains(string(bin), "carlos v1") {
			f.edgeUp = true
		}
		if args[0] == "disable" && strings.Contains(strings.Join(args, " "), drainUnit) {
			drainUnitGoneOn = strings.TrimSpace(strings.TrimPrefix(string(bin), "#!/bin/sh\necho "))
		}
		return orig(args...)
	}
	if err := f.a.Run(context.Background(), false); err == nil {
		t.Fatal("a failed gate must exit non-zero")
	}
	if r := f.result(); r == nil || r.Outcome != systemOutcomeRolledBack || !r.matches("stable", "v2", req.PromotedAt) || !strings.Contains(r.Reason, "gate") {
		t.Fatalf("result = %+v", r)
	}
	if f.called(ingressAskCall) {
		t.Fatal("the first roll onto W6 drained")
	}
	if drainUnitGoneOn != "carlos v1" {
		t.Fatalf("the drain unit was removed with %q on disk, want the restored carlos v1", drainUnitGoneOn)
	}
	if _, err := os.Stat(filepath.Join(f.a.etcDir, "systemd", "system", drainUnit)); err == nil {
		t.Fatal("the drain unit survived the rollback")
	}
	joined := strings.Join(f.calls, "\n")
	if d := strings.LastIndex(joined, "systemctl disable --now "+drainUnit); d < 0 || d > strings.LastIndex(joined, "systemctl restart carlos-edge") {
		t.Fatalf("the edge restarted before the drain unit was removed:\n%s", joined)
	}
	// Serving: the restored edge is up, steady and answers its probe.
	if !f.edgeUp || f.a.gateOnce(context.Background(), "v1") != nil {
		t.Fatal("the box is not serving after the rollback")
	}
}

// fullIngressReport is a report with every field populated: target-state
// history, step times, counters and a close error, as the §10 witness
// reads it from the journal.
func fullIngressReport() *ingressReport {
	at := func(s int) *time.Time { t := time.Date(2026, 11, 10, 12, 0, s, 0, time.UTC); return &t }
	return &ingressReport{
		V: 1, Incarnation: "inc-1", Result: "done", Verdict: ingressUnverified,
		Reasons:      []string{"no other healthy target", "tg-a: healthy"},
		TargetGroups: []string{"tg-a", "tg-b"},
		StartedAt:    at(0), HealthFailedAt: at(1), WaitEndedAt: at(91), ListenersClosedAt: at(121), FinishedAt: at(121),
		Reads: 46,
		Polls: []ingressPoll{
			{At: *at(1), Groups: []ingressPollGroup{{TargetGroup: "tg-a", Self: []ingressPollTarget{{Port: 443, State: "healthy"}}, OtherHealthy: 0}}},
			{At: *at(31), Error: "tg-b: throttled"},
		},
		HeldClosed: 2, Finished: 7, Closed: 1, CloseError: ":80 shutdown: context deadline exceeded",
	}
}

// assertReportLine checks line is the whole report as one compact JSON
// line after its prefix.
func assertReportLine(t *testing.T, line string, want *ingressReport) {
	t.Helper()
	body, ok := strings.CutPrefix(line, "ingress drain report: ")
	if !ok || strings.Contains(body, "\n") {
		t.Fatalf("not a report line: %q", line)
	}
	var got ingressReport
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("report line does not parse: %v: %q", err, body)
	}
	g, _ := json.Marshal(got)
	w, _ := json.Marshal(want)
	if string(g) != string(w) || body != string(w) {
		t.Fatalf("report line\n got %s\nwant %s", body, w)
	}
}

// The verbs journal the whole report too, not only its summary.
func TestApplyLogsTheWholeIngressReport(t *testing.T) {
	f, _ := applyHappy(t)
	full := fullIngressReport()
	agent := f.ingressAgent(func() (drainCallResult, error) { return drainCallResult{V: 1, Ingress: full}, nil })
	if err := f.a.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	var summary, report []string
	for _, l := range agent.logs {
		if r, ok := strings.CutPrefix(l, "system apply: "); ok {
			switch {
			case strings.HasPrefix(r, "ingress drain report: "):
				report = append(report, r)
			case strings.HasPrefix(r, "ingress drain: "):
				summary = append(summary, r)
			}
		}
	}
	if len(summary) != 1 || !strings.Contains(summary[0], "verdict unverified: no other healthy target; tg-a: healthy") || len(report) != 1 {
		t.Fatalf("logs %q", agent.logs)
	}
	assertReportLine(t, report[0], full)
}
