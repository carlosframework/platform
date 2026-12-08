package console

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
)

func TestPersonConnected(t *testing.T) {
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	live := now.Add(time.Hour)
	cases := []struct {
		name string
		toks []CLIToken
		want bool
	}{
		{"none", nil, false},
		{"person live", []CLIToken{{ExpiresAt: live}}, true},
		{"person expired", []CLIToken{{ExpiresAt: now.Add(-time.Second)}}, false},
		{"person revoked", []CLIToken{{ExpiresAt: live, RevokedAt: now.Add(-time.Minute)}}, false},
		{"person zero expiry", []CLIToken{{}}, false},
		{"app live", []CLIToken{{Kind: "app", ExpiresAt: live}}, false},
		{"service live", []CLIToken{{Kind: "service", ExpiresAt: live}}, false},
	}
	for _, c := range cases {
		if got := personConnected(c.toks, now); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestAppIsLive(t *testing.T) {
	uniform := DeploymentStatus{RouteCount: 1, ReportedCount: 1, Versions: []DeploymentVersion{{"v1", 1}}}
	mixed := DeploymentStatus{RouteCount: 2, ReportedCount: 2, Versions: []DeploymentVersion{{"v1", 1}, {"v2", 1}}}
	unknown := DeploymentStatus{RouteCount: 1, UnknownCount: 1}
	static := func(acct, ch string) RouteView {
		return RouteView{Host: "s.example.com", Kind: "static", Status: "ready", Channel: ch, Account: acct}
	}
	staticIn := func(status string) RouteView {
		rv := static("a", "stable")
		rv.Status = status
		return rv
	}
	stableV1 := []ChannelView{{Name: "stable", Version: "v1"}}
	cases := []struct {
		name string
		row  appRow
		v    AppView
		want bool
	}{
		{"uniform ok", appRow{Verdict: "ok", Deployment: uniform}, AppView{}, true},
		{"mixed ok", appRow{Verdict: "ok", Deployment: mixed}, AppView{}, true},
		{"static stable v1", appRow{Verdict: "ok"}, AppView{
			Routes: []RouteView{static("a", "stable")}, Channels: []ChannelView{{Name: "stable", Version: "v1"}}}, true},
		{"unknown verdict with version", appRow{Verdict: "unknown", Deployment: uniform}, AppView{}, false},
		{"unknown instance", appRow{Verdict: "ok", Deployment: unknown}, AppView{}, false},
		{"static own channel empty, other has version", appRow{Verdict: "ok"}, AppView{
			Routes:   []RouteView{static("a", "stable")},
			Channels: []ChannelView{{Name: "stable"}, {Name: "beta", Version: "v1"}}}, false},
		{"static channel err", appRow{Verdict: "ok"}, AppView{
			Routes: []RouteView{static("a", "stable")}, Channels: []ChannelView{{Name: "stable", Version: "v1", Err: "boom"}}}, false},
		{"attention with version", appRow{Verdict: "attention", Deployment: uniform}, AppView{}, false},
		{"other account route", appRow{Verdict: "ok"}, AppView{
			Routes: []RouteView{static("b", "stable")}, Channels: []ChannelView{{Name: "stable", Version: "v1"}}}, false},
		{"platform route", appRow{Verdict: "ok"}, AppView{
			Routes:   []RouteView{{Kind: "static", Channel: "stable", Account: "a", Platform: true}},
			Channels: []ChannelView{{Name: "stable", Version: "v1"}}}, false},
		{"empty route channel", appRow{Verdict: "ok"}, AppView{
			Routes: []RouteView{static("a", "")}, Channels: []ChannelView{{Name: "", Version: "v1"}}}, false},
		// Deployment intent is not observed deployment: a static route no
		// box serves yet (remoteRoute's "pending"), one still being set up,
		// failed, held by a move, or with no status at all never ticks,
		// whatever its channel points at.
		{"static pending", appRow{Verdict: "ok"}, AppView{Routes: []RouteView{staticIn("pending")}, Channels: stableV1}, false},
		{"static creating", appRow{Verdict: "ok"}, AppView{Routes: []RouteView{staticIn("creating")}, Channels: stableV1}, false},
		{"static starting", appRow{Verdict: "ok"}, AppView{Routes: []RouteView{staticIn("starting")}, Channels: stableV1}, false},
		{"static issuing", appRow{Verdict: "ok"}, AppView{Routes: []RouteView{staticIn("issuing")}, Channels: stableV1}, false},
		{"static failed", appRow{Verdict: "ok"}, AppView{Routes: []RouteView{staticIn("failed")}, Channels: stableV1}, false},
		{"static moving", appRow{Verdict: "ok"}, AppView{Routes: []RouteView{staticIn("moving")}, Channels: stableV1}, false},
		{"static no status", appRow{Verdict: "ok"}, AppView{Routes: []RouteView{staticIn("")}, Channels: stableV1}, false},
		// A custom channel name the pipeline accepts is a channel like any
		// other.
		{"static custom channel", appRow{Verdict: "ok"}, AppView{
			Routes: []RouteView{static("a", "production")}, Channels: []ChannelView{{Name: "production", Version: "v1"}}}, true},
		{"static custom channel, other has version", appRow{Verdict: "ok"}, AppView{
			Routes:   []RouteView{static("a", "production")},
			Channels: []ChannelView{{Name: "production"}, {Name: "stable", Version: "v1"}}}, false},
	}
	for _, c := range cases {
		if got := appIsLive(c.row, c.v, "a"); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

// The pending static row the real wiring builds: a record whose route no
// box serves yet, read from a complete set of box reports, under an app
// whose own channel has a valid pointer. summarize calls it Deployed; the
// checklist must not call it live.
func TestAppIsLivePendingRemoteStatic(t *testing.T) {
	f := foldFleetReports(nil, true, time.Now())
	rv, dv := remoteRoute(provision.Record{Host: "s.example.com", App: "shop", Account: "a", Kind: "static"}, nil, factsOf(f, "a", "shop"), "a", DNSTargets{})
	if rv.Status != "pending" {
		t.Fatalf("fixture: remote static status = %q, want pending", rv.Status)
	}
	view := AppView{App: "shop", Routes: []RouteView{rv}, Domains: []DomainView{dv},
		Channels: []ChannelView{{Name: "stable", Version: "v1"}}}
	row := summarize(view, "a")
	if row.Verdict != "ok" {
		t.Fatalf("fixture: verdict = %q, want ok", row.Verdict)
	}
	if appIsLive(row, view, "a") {
		t.Fatal("a static record no box serves yet counted as live")
	}
}

func gsStates(v *gettingStartedView) string {
	var out []string
	for _, s := range v.Steps {
		out = append(out, string(s.State))
	}
	return strings.Join(out, ",")
}

func TestBuildGettingStarted(t *testing.T) {
	none := map[gsMark]bool{}
	v, done := buildGettingStarted(none, false, false, RoleOwner, "shop", "Carloku")
	if done || v == nil || gsStates(v) != "open,muted,muted,muted" {
		t.Fatalf("fresh: %v %v", v, done)
	}
	v, _ = buildGettingStarted(none, true, false, RoleOwner, "shop", "Carloku")
	if gsStates(v) != "done,open,muted,muted" {
		t.Errorf("connected: %s", gsStates(v))
	}
	v, _ = buildGettingStarted(map[gsMark]bool{gsSecretsSkip: true}, true, true, RoleOwner, "shop", "Carloku")
	if gsStates(v) != "done,done,skipped,open" {
		t.Errorf("secrets skip: %s", gsStates(v))
	}
	all := map[gsMark]bool{gsSecretsDone: true, gsDomainSkip: true}
	if v, done := buildGettingStarted(all, true, true, RoleOwner, "shop", "Carloku"); v != nil || !done {
		t.Errorf("all four: %v %v", v, done)
	}
	for _, m := range []gsMark{gsHidden, gsCompleted} {
		if v, done := buildGettingStarted(map[gsMark]bool{m: true}, false, false, RoleOwner, "", "Carloku"); v != nil || done {
			t.Errorf("%s: %v %v", m, v, done)
		}
	}
	v, _ = buildGettingStarted(none, false, false, RoleMember, "shop", "Carloku")
	if !v.CanCreate || v.IsOwner {
		t.Errorf("member: %+v", v)
	}
	v, _ = buildGettingStarted(none, false, false, RoleOwner, "", "Carloku")
	if v.DomainApp != "" || !v.CanCreate || !v.IsOwner {
		t.Errorf("no apps: %+v", v)
	}
	v, _ = buildGettingStarted(none, false, false, RoleOwner, "shop", "Carloku")
	if v.DomainApp != "shop" {
		t.Errorf("domain app %q", v.DomainApp)
	}
	all2 := strings.Join(gsCopyFields(t, v.Copy), "\n")
	for _, s := range v.Steps {
		all2 += s.Title + s.Body + s.Prompt + s.CLI
	}
	if strings.Contains(all2, "{console}") || strings.ContainsAny(all2, "—–") {
		t.Errorf("bad copy: %q", all2)
	}
	if !strings.Contains(v.Copy.ConnectPrompt, "Carloku") || v.Copy.ConnectCLI != "carlos auth login --no-wait" {
		t.Errorf("copy: %+v", v.Copy)
	}
}

func TestGettingStartedDomainAppOrder(t *testing.T) {
	apps := []appRow{{App: "b"}, {App: "a", Starred: true}, {App: "c"}, {App: "t", ExpiresAt: time.Now()}}
	for _, c := range []struct {
		live map[string]bool
		want string
	}{
		{nil, "a"},
		{map[string]bool{"c": true}, "c"},
		{map[string]bool{"c": true, "b": true}, "b"},
		{map[string]bool{"t": true}, "t"},
		{map[string]bool{"a": true, "b": true}, "a"},
	} {
		got, isLive := gsPickApp(apps, c.live)
		if got != c.want || isLive != (c.live[c.want]) {
			t.Errorf("live %v: got %q (live %v) want %q", c.live, got, isLive, c.want)
		}
	}
	if got, isLive := gsPickApp([]appRow{{App: "draft", Verdict: "notdeployed"}}, nil); got != "draft" || isLive {
		t.Errorf("only a never-deployed app: %q (live %v)", got, isLive)
	}
	if got, isLive := gsPickApp(nil, nil); got != "" || isLive {
		t.Errorf("no apps: %q", got)
	}
}

// gsCopyFields is every string field of c, failing on a field of any other
// kind so a new field cannot slip past the scans.
func gsCopyFields(t *testing.T, c gettingStartedCopy) []string {
	t.Helper()
	rv := reflect.ValueOf(c)
	var out []string
	for i := 0; i < rv.NumField(); i++ {
		f := rv.Field(i)
		if f.Kind() != reflect.String {
			t.Fatalf("copy field %s is a %s, not a string", rv.Type().Field(i).Name, f.Kind())
		}
		out = append(out, f.String())
	}
	return out
}

// {console} is filled in on every field, not only the prompts.
func TestGettingStartedCopyFillsEveryField(t *testing.T) {
	var all gettingStartedCopy
	rv := reflect.ValueOf(&all).Elem()
	for i := 0; i < rv.NumField(); i++ {
		rv.Field(i).SetString("on {console} and {console}")
	}
	for i, got := range gsCopyFields(t, gettingStartedCopyFor(all, "Example Cloud")) {
		if got != "on Example Cloud and Example Cloud" {
			t.Errorf("field %s = %q", rv.Type().Field(i).Name, got)
		}
	}
	for _, f := range gsCopyFields(t, gettingStartedCopyFor(approvedGettingStartedCopy, "Example Cloud")) {
		if strings.Contains(f, "{console}") || strings.ContainsAny(f, "—–") {
			t.Errorf("approved copy field %q", f)
		}
	}
}
