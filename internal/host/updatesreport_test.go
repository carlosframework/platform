package host

import (
	"errors"
	"testing"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

func TestTheReportCarriesRootsDecision(t *testing.T) {
	b, _, reg := testBuildStates(t)
	if err := release.WriteConsumed(b.optDir, release.Consumed{Schema: 1, Host: "a.example.com", Desired: "v1", Reason: "major", Detail: "v1", Completed: 2, Baking: "v4"}); err != nil {
		t.Fatal(err)
	}
	two := 2
	if err := reg.SetUpdateSettings("a.example.com", release.UpdateSettings{Updates: release.UpdatesAuto, Channel: "stable", Major: &two, InstallRequest: 3}.Column()); err != nil {
		t.Fatal(err)
	}
	got := updatesReport(reg, b.optDir)["a.example.com"]
	if got.Desired != "v1" || got.Reason != "major" || got.Detail != "v1" || got.Pending != 3 || got.Completed != 2 ||
		got.Baking != "v4" || got.Major == nil || *got.Major != 2 {
		t.Fatalf("report = %+v; want root's decision, the baking head beside it, and the effective major", got)
	}
	rep, err := updatesReader(reg, b.optDir)("a.example.com")
	if err != nil || rep.Desired != "v1" || rep.Reason != "major" || rep.Settings.Major == nil {
		t.Fatalf("socket report = %+v, %v", rep, err)
	}
}

func TestEveryBoxOfThisBinaryReportsTheProtocol(t *testing.T) {
	if m := boxSettingsMetrics(); m != status.UpdateSettingsProtocol {
		t.Fatalf("this binary reports %d", m)
	}
	// Astra I3 #1: a box whose build-state service failed does not claim to
	// enforce settings, so the console keeps refusing them.
	buildStatesFailed.Store(true)
	t.Cleanup(func() { buildStatesFailed.Store(false) })
	if m := boxSettingsMetrics(); m != 0 {
		t.Fatalf("a box with no build-state service reports %d", m)
	}
}

// The agent's note of a failed build-state service is what the report reads:
// a box with no replica bucket (nil, nil) has nothing to enforce and reports
// the protocol; one whose store failed to start reports 0.
func TestTheProtocolFollowsTheBuildStateService(t *testing.T) {
	t.Cleanup(func() { buildStatesFailed.Store(false) })
	noteBuildStatesInit(nil)
	if m := boxSettingsMetrics(); m != status.UpdateSettingsProtocol {
		t.Fatalf("a box with no replica bucket reports %d, want the protocol", m)
	}
	noteBuildStatesInit(errors.New("no regions"))
	if m := boxSettingsMetrics(); m != 0 {
		t.Fatalf("a box whose build-state store failed reports %d, want 0", m)
	}
	noteBuildStatesInit(nil)
	if m := boxSettingsMetrics(); m != status.UpdateSettingsProtocol {
		t.Fatalf("a recovered start reports %d, want the protocol", m)
	}
}

func TestTheStatusProbesCarryTheProtocolAndTheDecisions(t *testing.T) {
	b, _, reg := testBuildStates(t)
	if err := release.WriteConsumed(b.optDir, release.Consumed{Schema: 1, Host: "a.example.com", Desired: "v1", Reason: "manual"}); err != nil {
		t.Fatal(err)
	}
	var p status.Probes
	fillUpdateProbes(&p, reg, b.optDir)
	if p.UpdateSettings != status.UpdateSettingsProtocol || p.Updates["a.example.com"].Reason != "manual" {
		t.Fatalf("probes = %d, %+v", p.UpdateSettings, p.Updates)
	}
}

// A newer console may add a Control name this binary does not know; the
// report must still be made, with the hold it carries (R-SETTINGS-UNREADABLE).
func TestTheReportSurvivesAnUnknownControlName(t *testing.T) {
	b, _, reg := testBuildStates(t)
	if err := release.WriteConsumed(b.optDir, release.Consumed{Schema: 1, Host: "a.example.com", Desired: "v1", Reason: "manual"}); err != nil {
		t.Fatal(err)
	}
	col := `{"updates":"manual","channel":"stable","control":["updates","from-the-future"]}`
	if err := reg.SetUpdateSettings("a.example.com", col); err != nil {
		t.Fatal(err)
	}
	if got := updatesReport(reg, b.optDir)["a.example.com"]; got.Reason != "manual" {
		t.Fatalf("report = %+v; want the decision despite the unknown control name", got)
	}
	rep, err := updatesReader(reg, b.optDir)("a.example.com")
	if err != nil || rep.Reason != "manual" || rep.Settings.Updates != release.UpdatesManual || rep.Settings.Channel != "stable" {
		t.Fatalf("socket report = %+v, %v", rep, err)
	}
	if len(rep.MayChange) != 1 || rep.MayChange[0] != release.ControlUpdates {
		t.Fatalf("may change = %v; want only the known name", rep.MayChange)
	}
}

// A route with the default settings and no decision has nothing to say; the
// serving build is added to the socket report; the channel fallback stays.
func TestTheReaderKeepsTheChannelFallbackAndAddsTheServingBuild(t *testing.T) {
	b, _, reg := testBuildStates(t)
	if got := updatesReport(reg, b.optDir); got != nil {
		t.Fatalf("report = %+v; want none for a default instance root has not decided", got)
	}
	rt, _ := reg.Get("a.example.com")
	rt.Channel = "beta"
	if err := reg.Upsert(*rt); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetServingVersion("a.example.com", "v7"); err != nil {
		t.Fatal(err)
	}
	rep, err := updatesReader(reg, b.optDir)("a.example.com")
	if err != nil || rep.Settings.Channel != "beta" || rep.Serving != "v7" {
		t.Fatalf("socket report = %+v, %v; want the route's channel and its serving build", rep, err)
	}
}

// Consumed.Detail for reason unknown can be a raw parse error; it must not
// reach a member. A build version is the one detail that may.
func TestAnUnknownReasonReportsNoRawDetail(t *testing.T) {
	b, _, reg := testBuildStates(t)
	raw := `update settings: invalid character 'x' looking for beginning of value`
	for _, c := range []struct{ detail, want string }{{raw, ""}, {"v3", "v3"}} {
		if err := release.WriteConsumed(b.optDir, release.Consumed{Schema: 1, Host: "a.example.com", Reason: "unknown", Detail: c.detail}); err != nil {
			t.Fatal(err)
		}
		got := updatesReport(reg, b.optDir)["a.example.com"]
		if got.Reason != "unknown" || got.Detail != c.want {
			t.Fatalf("detail %q: report = %+v, want detail %q", c.detail, got, c.want)
		}
	}
	if err := release.WriteConsumed(b.optDir, release.Consumed{Schema: 1, Host: "a.example.com", Reason: "major", Detail: "not a version!"}); err != nil {
		t.Fatal(err)
	}
	if got := updatesReport(reg, b.optDir)["a.example.com"]; got.Detail != "not a version!" {
		t.Fatalf("a reason other than unknown keeps root's detail, got %+v", got)
	}
}

// The watermark joins the consumed file and the build state only when the
// build-state copy has been read. Unread, the report is the consumed file's
// alone, and a request is pending only above that.
func TestAnUnreadBuildStateReportsTheConsumedFileAlone(t *testing.T) {
	b, _, reg := testBuildStates(t)
	if err := release.WriteConsumed(b.optDir, release.Consumed{Schema: 1, Host: "a.example.com", Reason: "request", Completed: 2}); err != nil {
		t.Fatal(err)
	}
	set := func(req uint64) {
		t.Helper()
		if err := reg.SetUpdateSettings("a.example.com", release.UpdateSettings{Updates: release.UpdatesAuto, InstallRequest: req}.Column()); err != nil {
			t.Fatal(err)
		}
	}
	setCopy := func(c release.BuildStateCopy) {
		t.Helper()
		if err := reg.SetBuildState("a.example.com", c.Column()); err != nil {
			t.Fatal(err)
		}
	}
	// Unread copy that nevertheless holds a higher completed id: not used.
	setCopy(release.BuildStateCopy{Known: false, State: &release.BuildState{Schema: 1, Host: "a.example.com", Completed: 9, CompletedFailed: true}})
	set(5)
	got := updatesReport(reg, b.optDir)["a.example.com"]
	if got.Completed != 2 || got.Pending != 5 || got.CompletedFailed {
		t.Fatalf("unread: report = %+v; want completed 2 from the consumed file, pending 5", got)
	}
	set(2)
	if got := updatesReport(reg, b.optDir)["a.example.com"]; got.Pending != 0 || got.Completed != 2 {
		t.Fatalf("unread, request at the watermark: report = %+v; want nothing pending", got)
	}
	// Read: the build state's higher completed id counts.
	setCopy(release.BuildStateCopy{Known: true, State: &release.BuildState{Schema: 1, Host: "a.example.com", Completed: 9, CompletedFailed: true}})
	set(5)
	got = updatesReport(reg, b.optDir)["a.example.com"]
	if got.Completed != 9 || got.Pending != 0 || !got.CompletedFailed {
		t.Fatalf("read: report = %+v; want completed 9, failed, nothing pending", got)
	}
}
