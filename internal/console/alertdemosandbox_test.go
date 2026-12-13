package console

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/status"
)

func demoSandboxBox(label string, at time.Time, sandbox *status.ExecSandbox) status.Box {
	return status.Box{Label: label, GeneratedAt: at, Metrics: &status.BoxMetrics{Layout: &status.LayoutReport{Mode: "nested", ExecSandbox: sandbox}}}
}

func demoSandboxSignal(sig *alertSignals, subject string) (alertSignal, bool) {
	for _, sg := range sig.list {
		if sg.Key == (alertKey{alertScopeFleet, "demo_sandbox", subject}) {
			return sg, true
		}
	}
	return alertSignal{}, false
}

// TestDemoSandboxRuleRegistered: demo_sandbox is a console rule at
// incident level, with its words and a place on the rules page.
func TestDemoSandboxRuleRegistered(t *testing.T) {
	if !alertConsoleRules["demo_sandbox"] || alertRuleLevel("demo_sandbox") != alerting.LevelIncident || !slices.Contains(alertRuleOrder, "demo_sandbox") {
		t.Fatalf("demo_sandbox: console %v level %q ordered %v", alertConsoleRules["demo_sandbox"], alertRuleLevel("demo_sandbox"), slices.Contains(alertRuleOrder, "demo_sandbox"))
	}
	for _, key := range []string{"title", "what", "what.none", "how_long", "what_to_do"} {
		if alertCopy["rule.demo_sandbox."+key] == "" {
			t.Errorf("no rule.demo_sandbox.%s", key)
		}
	}
	if alertPageCopy["rules.when.demo_sandbox"] == "" {
		t.Error("no rules.when.demo_sandbox")
	}
}

// TestDemoSandboxSignals (gVisor flagship plan, slice 2.3): each
// registered, attached demo box is judged against the intent. It fires
// when its effective sandbox differs, when gVisor is blocked, when its mode
// is unset, and whenever the box cannot be confirmed: no report, a stale
// one, one with no sandbox report, or one that could not be read.
// Detached boxes say nothing. A failed intent or
// registry read fires for the fleet itself and keeps the boxes' state.
func TestDemoSandboxSignals(t *testing.T) {
	now := alertT0
	fresh, stale := now.Add(-time.Minute), now.Add(-16*time.Minute)
	systemd := &status.ExecSandbox{Configured: "systemd", Effective: "systemd", Ready: true}
	gvisor := &status.ExecSandbox{Configured: "gvisor", Effective: "gvisor", Ready: true}
	blocked := &status.ExecSandbox{Configured: "gvisor", Effective: "gvisor", Blocked: "EXEC-SANDBOX-RUNSC"}
	unset := &status.ExecSandbox{Configured: "unset", Effective: "systemd", Blocked: "EXEC-SANDBOX-UNSET"}
	auto := &status.ExecSandbox{Configured: "auto", Effective: "systemd", Ready: true}
	for _, tc := range []struct {
		name, intent string
		report       *status.Box
		unread       bool
		firing       bool
	}{
		{"systemd as intended", "systemd", &status.Box{}, false, false},
		{"gvisor as intended", "gvisor", ptr(demoSandboxBox("box-1", fresh, gvisor)), false, false},
		{"systemd where gvisor is intended", "gvisor", &status.Box{}, false, true},
		{"gvisor where systemd is intended", "systemd", ptr(demoSandboxBox("box-1", fresh, gvisor)), false, true},
		{"gvisor blocked", "gvisor", ptr(demoSandboxBox("box-1", fresh, blocked)), false, true},
		{"unset", "systemd", ptr(demoSandboxBox("box-1", fresh, unset)), false, true},
		{"auto from an older release", "systemd", ptr(demoSandboxBox("box-1", fresh, auto)), false, true},
		{"no sandbox report", "systemd", ptr(demoSandboxBox("box-1", fresh, nil)), false, true},
		{"stale", "systemd", ptr(demoSandboxBox("box-1", stale, systemd)), false, true},
		{"no report", "systemd", nil, false, true},
		{"unreadable", "systemd", nil, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := demoSandboxInputs{fleet: "demo", intent: tc.intent,
				expected: []registry.FleetBox{{Fleet: "demo", Label: "box-1", Status: "active"}, {Fleet: "demo", Label: "box-2", Status: "detached"}},
				reports:  map[string]status.Box{"box-2": demoSandboxBox("box-2", fresh, gvisor)}, unread: map[string]bool{}}
			if tc.report != nil {
				b := *tc.report
				if b.Metrics == nil {
					b = demoSandboxBox("box-1", fresh, systemd)
				}
				in.reports["box-1"] = b
			}
			in.unread["box-1"] = tc.unread
			sig := newAlertSignals()
			demoSandboxSignals(in, now, sig)
			sg, ok := demoSandboxSignal(sig, "fleets/demo/box-1")
			if !ok || sg.Firing != tc.firing || sg.Level != alerting.LevelIncident {
				t.Fatalf("box-1: %+v (added %v); want firing %v", sg, ok, tc.firing)
			}
			if sg, ok := demoSandboxSignal(sig, "fleets/demo/box-2"); ok {
				t.Fatalf("detached box-2 signalled %+v", sg)
			}
			if sg, ok := demoSandboxSignal(sig, "fleets/demo"); !ok || sg.Firing {
				t.Fatalf("fleet: %+v (added %v); want clear", sg, ok)
			}
			if _, covered := sig.covered["demo_sandbox"]; !covered || sig.keepMissing["demo_sandbox"] {
				t.Fatalf("covered %v keepMissing %v", sig.covered, sig.keepMissing)
			}
		})
	}
	t.Run("intent or registry unreadable", func(t *testing.T) {
		sig := newAlertSignals()
		demoSandboxSignals(demoSandboxInputs{fleet: "demo", unknown: true}, now, sig)
		if sg, ok := demoSandboxSignal(sig, "fleets/demo"); !ok || !sg.Firing {
			t.Fatalf("fleet: %+v (added %v); want firing", sg, ok)
		}
		if !sig.keepMissing["demo_sandbox"] {
			t.Fatal("open box members would go gone on an unreadable registry")
		}
	})
}

// TestEnginePassDemoSandbox: through the engine, the demo fleet's box
// opens an incident and mails the operator when its sandbox differs from
// the intent, the incident resolves with a clear once the box reports the
// intended sandbox, and it opens again, as unknown, when the box's report
// is deleted. The detached box is never named. A registry that cannot be
// read fires for the fleet.
func TestEnginePassDemoSandbox(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.srv.cfg.Demo = demoTestConfig(t)
	ef.operator(t, opA)
	ctx := context.Background()
	reg := openTestReg(t, ef.consoleFixture)
	if _, err := reg.CreateFleet(registry.Fleet{Name: "demo", Account: opsSqid, Bucket: "demo-bucket"}); err != nil {
		t.Fatal(err)
	}
	for _, label := range []string{"box-1", "box-2"} {
		if err := reg.AddFleetBox(registry.FleetBox{Fleet: "demo", Label: label, TokenHash: strings.Repeat("a", 63) + label[len(label)-1:], Status: "active", AddedAt: alertT0.UnixNano()}); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.SetFleetBoxStatus("demo", "box-2", "detached"); err != nil {
		t.Fatal(err)
	}
	beat := func(label string, at time.Time, sandbox *status.ExecSandbox) {
		body, err := json.Marshal(demoSandboxBox(label, at, sandbox))
		if err != nil {
			t.Fatal(err)
		}
		putAlertBody(t, ef.rel, "fleets/demo/status/boxes/"+label+".json", body)
	}
	systemd := &status.ExecSandbox{Configured: "systemd", Effective: "systemd", Ready: true}
	gvisor := &status.ExecSandbox{Configured: "gvisor", Effective: "gvisor", Ready: true}
	open := func() int {
		return ef.count(t, `SELECT COUNT(*) FROM alert_incidents WHERE closed_at IS NULL AND rule = 'demo_sandbox'`)
	}

	// The intent is systemd and the box says systemd: quiet.
	beat("box-1", alertT0, systemd)
	beat("box-2", alertT0, nil)
	ef.passAt(t, 0)
	if n := open(); n != 0 {
		t.Fatalf("%d demo_sandbox incidents open with the box as intended", n)
	}

	// gVisor is intended; the box still runs systemd.
	if err := ef.st.SetDemoSandboxIntent(ctx, "gvisor", "owner@example.com", alertT0); err != nil {
		t.Fatal(err)
	}
	beat("box-1", alertT0.Add(4*time.Minute), systemd)
	ef.passesTo(t, time.Minute, 10*time.Minute)
	fire := ef.mailsTo(opA)
	if n := open(); n != 1 || len(fire) != 1 || !strings.Contains(fire[0], "fleets/demo/box-1") || strings.Contains(fire[0], "box-2") {
		t.Fatalf("%d open, mails %v; want one demo_sandbox fire naming fleets/demo/box-1 only", n, fire)
	}

	// The box reports gVisor, ready: the incident resolves, with a clear.
	beat("box-1", alertT0.Add(14*time.Minute), gvisor)
	ef.passesTo(t, 11*time.Minute, 15*time.Minute)
	mails := ef.mailsTo(opA)
	if n := open(); n != 0 || len(mails) != 2 || !strings.Contains(mails[1], "Demo sandbox mismatch has cleared on fleets/demo/box-1") {
		t.Fatalf("%d open, mails %v; want the incident closed with a clear", n, mails)
	}

	// The report gone: unknown is not quiet.
	if err := ef.rel.Delete(ctx, "fleets/demo/status/boxes/box-1.json"); err != nil {
		t.Fatal(err)
	}
	ef.passesTo(t, 16*time.Minute, 20*time.Minute)
	if n := open(); n != 1 {
		t.Fatalf("%d open with box-1's report deleted, want 1", n)
	}

	// The registry gone: the fleet itself is unknown, and box-1 keeps its
	// state.
	if err := os.Rename(ef.regPath, ef.regPath+".gone"); err != nil {
		t.Fatal(err)
	}
	ef.passesTo(t, 21*time.Minute, 25*time.Minute)
	var members string
	if err := ef.st.db.QueryRow(`SELECT members FROM alert_incidents WHERE closed_at IS NULL AND rule = 'demo_sandbox'`).Scan(&members); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(members, "fleets/demo/box-1") || !strings.Contains(members, `"fleets/demo"`) {
		t.Fatalf("members %s; want box-1 kept and the fleet unknown", members)
	}
}

// demoSandboxWire records the S3 requests the console makes for the demo
// fleet's reports, as the fake bucket receives them: each GET of an object
// under fleets/demo/ (with whether it was conditional) and each listing of
// a prefix under fleets/. fail, when it names a key, fails that GET;
// failList, when it names a prefix, fails its listing.
type demoSandboxWire struct {
	mu          sync.Mutex
	gets        map[string]int
	conditional map[string]int
	lists       []string
	fail        string
	failList    string
}

func (w *demoSandboxWire) hook(r *http.Request) (int, <-chan struct{}) {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	q := r.URL.Query()
	if r.Method == http.MethodGet && key == "" && q.Get("list-type") == "2" && w.failList != "" && q.Get("prefix") == w.failList {
		return http.StatusForbidden, nil
	}
	switch {
	case r.Method == http.MethodGet && key == "" && q.Get("list-type") == "2" && strings.HasPrefix(q.Get("prefix"), "fleets/"):
		w.lists = append(w.lists, q.Get("prefix"))
	case r.Method == http.MethodGet && strings.HasPrefix(key, "fleets/demo/"):
		w.gets[key]++
		if r.Header.Get("If-None-Match") != "" {
			w.conditional[key]++
		}
		if key == w.fail {
			return http.StatusForbidden, nil
		}
	}
	return 0, nil
}

func (w *demoSandboxWire) reset() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.gets, w.conditional, w.lists = map[string]int{}, map[string]int{}, nil
}

// demoSandboxEngine is an engine fixture on the S3 fake with the demo
// fleet registered: the given labels attached and box-3 detached.
func demoSandboxEngine(t *testing.T, attached ...string) (*engineFixture, *demoSandboxWire) {
	t.Helper()
	ef := newEngineFixture(t, nil)
	ef.srv.cfg.Demo = demoTestConfig(t)
	ef.operator(t, opA)
	reg := openTestReg(t, ef.consoleFixture)
	if _, err := reg.CreateFleet(registry.Fleet{Name: "demo", Account: opsSqid, Bucket: "demo-bucket"}); err != nil {
		t.Fatal(err)
	}
	for _, label := range append(slices.Clone(attached), "box-3") {
		if err := reg.AddFleetBox(registry.FleetBox{Fleet: "demo", Label: label, TokenHash: strings.Repeat("a", 63) + label[len(label)-1:], Status: "active", AddedAt: alertT0.UnixNano()}); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.SetFleetBoxStatus("demo", "box-3", "detached"); err != nil {
		t.Fatal(err)
	}
	wire := &demoSandboxWire{}
	wire.reset()
	ef.lat.Fake().OnRequest(wire.hook)
	t.Cleanup(func() { ef.lat.Fake().OnRequest(nil) })
	return ef, wire
}

// TestEnginePassDemoSandboxRequests (round 1, S3 reads): demo_sandbox
// reads each attached box's report by the key the registry's label names,
// with no listing, and keeps what it read across passes: in steady state a
// heartbeat pass costs one conditional GET per attached box (answered
// unchanged), none for a detached box, and no LIST, whatever the mailer
// pass forgets of fleets/. A GET that fails is the box unknown, firing.
func TestEnginePassDemoSandboxRequests(t *testing.T) {
	ef, wire := demoSandboxEngine(t, "box-1", "box-2")
	systemd := &status.ExecSandbox{Configured: "systemd", Effective: "systemd", Ready: true}
	for _, label := range []string{"box-1", "box-2", "box-3"} {
		body, err := json.Marshal(demoSandboxBox(label, alertT0, systemd))
		if err != nil {
			t.Fatal(err)
		}
		putAlertBody(t, ef.rel, "fleets/demo/status/boxes/"+label+".json", body)
	}
	open := func() int {
		return ef.count(t, `SELECT COUNT(*) FROM alert_incidents WHERE closed_at IS NULL AND rule = 'demo_sandbox'`)
	}

	ef.passesTo(t, 0, 4*time.Minute) // one heartbeat pass, the first: reads in full
	wire.reset()
	ef.passesTo(t, 5*time.Minute, 9*time.Minute) // one heartbeat pass, steady
	wire.mu.Lock()
	gets, conditional, lists := wire.gets, wire.conditional, wire.lists
	wire.mu.Unlock()
	want := map[string]int{"fleets/demo/status/boxes/box-1.json": 1, "fleets/demo/status/boxes/box-2.json": 1}
	if !maps.Equal(gets, want) || !maps.Equal(conditional, want) || len(lists) != 0 {
		t.Fatalf("steady heartbeat pass: GETs %v, conditional %v, LISTs %v; want one conditional GET per attached box and no LIST", gets, conditional, lists)
	}
	if n := open(); n != 0 {
		t.Fatalf("%d demo_sandbox incidents open with every box as intended", n)
	}

	// box-1's report cannot be read: unknown, so it fires.
	wire.mu.Lock()
	wire.fail = "fleets/demo/status/boxes/box-1.json"
	wire.mu.Unlock()
	ef.passesTo(t, 10*time.Minute, 14*time.Minute)
	var members string
	if err := ef.st.db.QueryRow(`SELECT members FROM alert_incidents WHERE closed_at IS NULL AND rule = 'demo_sandbox'`).Scan(&members); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(members, "fleets/demo/box-1") || strings.Contains(members, "box-2") || strings.Contains(members, "box-3") {
		t.Fatalf("members %s; want box-1 alone", members)
	}
}

// TestEnginePassDemoSandboxEmptyFleet (round 1, unknown fleet): with no
// attached box, the fleet subject still fires when the registry cannot be
// read, and a detached box is quiet whether or not it can be.
func TestEnginePassDemoSandboxEmptyFleet(t *testing.T) {
	ef, wire := demoSandboxEngine(t)
	gvisor := &status.ExecSandbox{Configured: "gvisor", Effective: "gvisor", Ready: true}
	body, err := json.Marshal(demoSandboxBox("box-3", alertT0, gvisor))
	if err != nil {
		t.Fatal(err)
	}
	putAlertBody(t, ef.rel, "fleets/demo/status/boxes/box-3.json", body)
	ef.passAt(t, 0)
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_incidents WHERE closed_at IS NULL AND rule = 'demo_sandbox'`); n != 0 {
		t.Fatalf("%d demo_sandbox incidents open for a fleet whose one box is detached", n)
	}
	wire.mu.Lock()
	if len(wire.gets) != 0 {
		t.Errorf("detached box read: %v", wire.gets)
	}
	wire.mu.Unlock()
	if err := os.Rename(ef.regPath, ef.regPath+".gone"); err != nil {
		t.Fatal(err)
	}
	ef.passesTo(t, time.Minute, 5*time.Minute)
	var members string
	if err := ef.st.db.QueryRow(`SELECT members FROM alert_incidents WHERE closed_at IS NULL AND rule = 'demo_sandbox'`).Scan(&members); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(members, `"fleets/demo"`) || strings.Contains(members, "box-3") {
		t.Fatalf("members %s; want the fleet alone", members)
	}
}

// demoSandboxSwitchApp switches the demo fleet's account's app shop to
// mail submission, its route shop.example.com, so the mailer pass reads
// the demo fleet's reports too.
func demoSandboxSwitchApp(t *testing.T, ef *engineFixture) {
	t.Helper()
	if _, err := ef.st.CreateApp("shop", "test", alertT0); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(mailwire.SenderView{ID: mailwire.SenderAppID, Submission: &mailwire.Submission{On: true, At: alertT0}})
	if err != nil {
		t.Fatal(err)
	}
	putAlertBody(t, ef.rel, mailwire.SenderKey(opsSqid, "shop", mailwire.SenderAppID), b)
	if err := provision.CreateRecord(context.Background(), ef.rel, provision.Record{Schema: 1, Host: "shop.example.com", Slug: "shop",
		App: "shop", Account: opsSqid, Channel: "stable", CreatedAt: alertT0}); err != nil {
		t.Fatal(err)
	}
}

// TestEnginePassDemoSandboxSharedReads (round 2, shared reads): with a
// switched app on the demo fleet's account, the mailer pass lists and
// reads the demo fleet's reports, and demo_sandbox takes that pass's
// reads rather than read them again. A steady heartbeat pass costs one
// LIST of the fleet and one conditional GET per report, and both rules
// judge from it: mailer_unarmed fires for the attached unarmed boxes and
// demo_sandbox is quiet. A GET that fails is read once a run, which every
// pass makes again until it reads, and is unknown to both: demo_sandbox fires for the box and mailer_unarmed keeps it.
func TestEnginePassDemoSandboxSharedReads(t *testing.T) {
	ef, wire := demoSandboxEngine(t, "box-1", "box-2")
	demoSandboxSwitchApp(t, ef)
	systemd := &status.ExecSandbox{Configured: "systemd", Effective: "systemd", Ready: true}
	beat := func(at time.Time) {
		for _, label := range []string{"box-1", "box-2", "box-3"} {
			b := demoSandboxBox(label, at, systemd)
			b.Metrics.RouteServing = map[string]string{"shop.example.com": "v1"}
			body, err := json.Marshal(b)
			if err != nil {
				t.Fatal(err)
			}
			putAlertBody(t, ef.rel, "fleets/demo/status/boxes/"+label+".json", body)
		}
	}
	members := func(rule string) string {
		var m string
		if err := ef.st.db.QueryRow(`SELECT members FROM alert_incidents WHERE closed_at IS NULL AND rule = ?`, rule).Scan(&m); err != nil {
			t.Fatalf("%s: %v", rule, err)
		}
		return m
	}

	beat(alertT0)
	ef.passesTo(t, 0, 4*time.Minute) // one heartbeat pass, the first: reads in full
	beat(alertT0.Add(4 * time.Minute))
	wire.reset()
	ef.passesTo(t, 5*time.Minute, 9*time.Minute) // one heartbeat pass, steady
	wire.mu.Lock()
	gets, conditional, lists := wire.gets, wire.conditional, wire.lists
	wire.mu.Unlock()
	want := map[string]int{"fleets/demo/status/boxes/box-1.json": 1, "fleets/demo/status/boxes/box-2.json": 1,
		"fleets/demo/status/boxes/box-3.json": 1}
	if !maps.Equal(gets, want) || !maps.Equal(conditional, want) || !slices.Equal(lists, []string{"fleets/demo/status/boxes/"}) {
		t.Fatalf("steady heartbeat pass: GETs %v, conditional %v, LISTs %v; want one LIST of the fleet and one conditional GET per report", gets, conditional, lists)
	}
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_incidents WHERE closed_at IS NULL AND rule = 'demo_sandbox'`); n != 0 {
		t.Fatalf("%d demo_sandbox incidents open with every box as intended", n)
	}
	if m := members("mailer_unarmed"); !strings.Contains(m, "fleets/demo/box-1") || !strings.Contains(m, "fleets/demo/box-2") || strings.Contains(m, "box-3") {
		t.Fatalf("mailer_unarmed members %s; want the attached unarmed boxes", m)
	}

	// box-1's report cannot be read: one GET a heartbeat pass, and both
	// rules have it unknown.
	wire.mu.Lock()
	wire.fail = "fleets/demo/status/boxes/box-1.json"
	wire.mu.Unlock()
	beat(alertT0.Add(9 * time.Minute))
	wire.reset()
	ef.passesTo(t, 10*time.Minute, 10*time.Minute) // the heartbeat pass alone
	wire.mu.Lock()
	gets = maps.Clone(wire.gets)
	wire.mu.Unlock()
	if !maps.Equal(gets, want) {
		t.Fatalf("heartbeat pass with box-1 failing: GETs %v; want one GET per report", gets)
	}
	// The run is owed until every report reads: the next passes make it
	// again, one GET per report each, for both rules.
	ef.passesTo(t, 11*time.Minute, 14*time.Minute)
	wire.mu.Lock()
	gets = maps.Clone(wire.gets)
	wire.mu.Unlock()
	for key, n := range gets {
		if n != 5 {
			t.Fatalf("5 passes with box-1 failing: %d GETs of %s; want one a pass", n, key)
		}
	}
	if m := members("demo_sandbox"); !strings.Contains(m, "fleets/demo/box-1") || strings.Contains(m, "box-2") || strings.Contains(m, "box-3") {
		t.Fatalf("demo_sandbox members %s; want box-1 alone", m)
	}
	if m := members("mailer_unarmed"); !strings.Contains(m, "fleets/demo/box-1") || !strings.Contains(m, "fleets/demo/box-2") {
		t.Fatalf("mailer_unarmed members %s; want box-1 kept, unknown, beside box-2", m)
	}
}

// TestEnginePassDemoSandboxEvictsUnderFailedListing (round 2, bounded
// cache): the platform's status/boxes/ listing failing, so that the mailer
// pass reads nothing, does not keep the demo fleet's cached reports past
// the registry: box A cached, then replaced by box B, is forgotten, and B,
// with no report, fires.
func TestEnginePassDemoSandboxEvictsUnderFailedListing(t *testing.T) {
	ef, wire := demoSandboxEngine(t, "box-1")
	systemd := &status.ExecSandbox{Configured: "systemd", Effective: "systemd", Ready: true}
	body, err := json.Marshal(demoSandboxBox("box-1", alertT0, systemd))
	if err != nil {
		t.Fatal(err)
	}
	keyA := "fleets/demo/status/boxes/box-1.json"
	putAlertBody(t, ef.rel, keyA, body)
	ef.passAt(t, 0)
	if _, ok := ef.srv.alertEngine.reads.cache[keyA]; !ok {
		t.Fatalf("box-1's report not cached after a heartbeat pass")
	}

	wire.mu.Lock()
	wire.failList = alertStatusBoxesPrefix
	wire.mu.Unlock()
	reg := openTestReg(t, ef.consoleFixture)
	if err := reg.SetFleetBoxStatus("demo", "box-1", "detached"); err != nil {
		t.Fatal(err)
	}
	if err := reg.AddFleetBox(registry.FleetBox{Fleet: "demo", Label: "box-2", TokenHash: strings.Repeat("b", 64), Status: "active", AddedAt: alertT0.UnixNano()}); err != nil {
		t.Fatal(err)
	}
	ef.passesTo(t, time.Minute, 5*time.Minute)
	if _, ok := ef.srv.alertEngine.reads.cache[keyA]; ok {
		t.Errorf("box-1's report still cached after it left the fleet, with the platform listing failing")
	}
	var members string
	if err := ef.st.db.QueryRow(`SELECT members FROM alert_incidents WHERE closed_at IS NULL AND rule = 'demo_sandbox'`).Scan(&members); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(members, "fleets/demo/box-2") || strings.Contains(members, "box-1") {
		t.Fatalf("members %s; want box-2, with no report, alone", members)
	}
}
