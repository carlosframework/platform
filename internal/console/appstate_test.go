package console

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/regionlabel"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

var stateNow = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC) // a Wednesday

// stateApp is an app of acct "bab" on the ladder with the given copies.
func stateApp(routes ...RouteView) *AppView {
	v := &AppView{App: "kass", Channels: []ChannelView{
		{Name: "edge", Version: "v4", PromotedAt: stateNow.Add(-3 * time.Hour)},
		{Name: "beta", Version: "v3", PromotedAt: stateNow.AddDate(0, 0, -5)},
		{Name: "stable", Version: "v2", PromotedAt: stateNow.AddDate(0, 0, -21), HasHistory: true, Previous: "v1", PromotedBy: "ann@example.com"},
	}}
	for _, r := range routes {
		if r.Account == "" {
			r.Account = "bab"
		}
		if r.Kind == "" {
			r.Kind = "instance"
		}
		if r.Channel == "" {
			r.Channel = "stable"
		}
		if r.Status == "" {
			r.Status = "ready"
		}
		v.Routes = append(v.Routes, r)
		v.Domains = append(v.Domains, DomainView{Domain: r.Host, TLS: "ready"})
	}
	return v
}

func reporting(hosts ...string) []InstanceMetrics {
	out := []InstanceMetrics{}
	for _, h := range hosts {
		out = append(out, InstanceMetrics{Host: h, Box: "box-1", ObservedAt: stateNow.Add(-time.Minute)})
	}
	return out
}

func up(host, version string) RouteView {
	return RouteView{Host: host, Version: version, serving: version, Provisioned: true}
}

// installed is a copy with version installed and another build serving, ""
// when nobody says which.
func installed(host, version, serving string) RouteView {
	return RouteView{Host: host, Version: version, serving: serving, Provisioned: true}
}

// several is the hub's reading of host: a healthy copy per version given
// ("" names none), then unknown ones up to desired.
func several(host string, desired int, versions ...string) map[string]replicas.Snapshot {
	v := replicas.Snapshot{Host: host, Desired: desired}
	for i := range desired {
		c := replicas.Copy{Box: "box-" + strconv.Itoa(i), State: copyStateUnknown}
		if i < len(versions) {
			c.State, c.Healthy, c.Version = copyStateRunning, true, versions[i]
		}
		v.Copies = append(v.Copies, c)
	}
	return map[string]replicas.Snapshot{host: v}
}

// byHand is a copy no sweep was told how to find.
func byHand(host, version string) RouteView { return RouteView{Host: host, Version: version} }

// The heading says what the live copies report, never what somebody chose
// for them, and never that all is well when nobody could look.
func TestAppHeadSaysWhatCopiesReport(t *testing.T) {
	asleep := func(host, version string) RouteView {
		r := up(host, version)
		r.Hibernate = true
		return r
	}
	slept := installed("b", "v2", "v1")
	slept.Hibernate = true
	unlisted := func(v *AppView) *AppView { v.partial = true; return v }
	starting := RouteView{Host: "a", Status: "starting"}
	failed := up("b", "v2")
	failed.Status, failed.remote, failed.box = "failed", true, "box-2"
	unvouched := RouteView{Host: "c", remote: true, unknown: true}
	const cantTell, noReport = "We can't tell how kass is doing", "We haven't had a recent report from it. Open it to check for yourself."
	for _, c := range []struct {
		name        string
		view        *AppView
		metrics     []InstanceMetrics
		title, line string
		state       string
		copies      map[string]replicas.Snapshot
	}{
		{"all up", stateApp(up("a", "v2"), up("b", "v2"), up("c", "v2")), reporting("a", "b", "c"),
			"kass is running v2", "All 3 live copies report v2. Checked 1 minute ago.", "ok", nil},
		{"one copy", stateApp(up("a", "v2")), reporting("a"), "kass is running v2", "Its one live copy reports v2. Checked 1 minute ago.", "ok", nil},
		{"one asleep", stateApp(up("a", "v2"), asleep("b", "v2")), reporting("a"),
			"kass is running v2", "1 of 2 live copies report v2. 1 asleep. Checked 1 minute ago.", "ok", nil},
		{"all asleep", stateApp(asleep("a", "v2"), asleep("b", "v2")), reporting(), "kass is asleep on v2", "It wakes when somebody visits.", "asleep", nil},
		{"asleep, one with a build installed since", stateApp(asleep("a", "v2"), slept), reporting(), "kass is asleep", "It wakes when somebody visits.", "asleep", nil},
		{"up, a copy may be missing", unlisted(stateApp(up("a", "v2"))), reporting("a"), "kass is running", "Checked 1 minute ago.", "running", nil},
		{"asleep, a copy may be missing", unlisted(stateApp(asleep("a", "v2"))), reporting(), cantTell, noReport, "unknown", nil},
		{"nothing listed, a copy may be missing", unlisted(stateApp()), reporting(), cantTell, noReport, "unknown", nil},
		{"down, a copy may be missing", unlisted(stateApp(up("a", "v2"))), reporting(), "1 of 1 copies of kass isn't responding", "", "bad", nil},
		{"some down", stateApp(up("a", "v2"), up("b", "v2"), up("c", "v2")), reporting("a"),
			"2 of 3 copies of kass aren't responding", "a still is. Checked 1 minute ago.", "bad", nil},
		{"a failed start is down", stateApp(up("a", "v2"), failed), reporting("a"),
			"1 of 2 copies of kass isn't responding", "a still is. Checked 1 minute ago.", "bad", nil},
		{"all down", stateApp(up("a", "v2"), up("b", "v2")), reporting(), "kass isn't responding", "None of its live copies are reporting.", "bad", nil},
		{"behind the target", stateApp(up("a", "v2"), up("b", "v1"), up("c", "v1")), reporting("a", "b", "c"),
			"v2 is on its way to live", "1 of 3 live copies report v2. The rest still report v1.", "rolling", nil},
		{"nobody could look", stateApp(up("a", "v2")), nil, cantTell, noReport, "unknown", nil},
		{"no report vouches", stateApp(unvouched), reporting(), cantTell, noReport, "unknown", nil},
		{"nobody was told how to look", stateApp(byHand("a", "v2")), reporting(), cantTell, noReport, "unknown", nil},
		{"partly known", stateApp(up("a", "v2"), up("b", "v2"), unvouched), reporting("a", "b"),
			"kass is running v2", "2 of 3 live copies report v2. Checked 1 minute ago.", "partial", nil},
		{"starting long after the promotion", stateApp(starting), reporting(), cantTell, noReport, "unknown", nil},
		{"a static site", stateApp(RouteView{Host: "a", Kind: "static"}), reporting(), "kass is running", "Static site", "running", nil},
		{"a static site not set up yet", stateApp(RouteView{Host: "a", Kind: "static", Status: "issuing"}), reporting(), cantTell, noReport, "unknown", nil},
		{"a service nobody asks", stateApp(RouteView{Host: "a", Kind: "service"}), reporting(), cantTell, noReport, "unknown", nil},
		// Installed is not serving: the old build still answers.
		{"installed, the old one serving", stateApp(installed("a", "v2", "v1"), installed("b", "v2", "v1")), reporting("a", "b"),
			"v2 is on its way to live", "0 of 2 live copies report v2. The rest still report v1.", "rolling", nil},
		{"up on a build nobody names", stateApp(installed("a", "v2", "")), reporting("a"), "kass is running", "Checked 1 minute ago.", "running", nil},
		{"one of two names its build", stateApp(up("a", "v2"), installed("b", "v2", "")), reporting("a", "b"),
			"kass is running v2", "1 of 2 live copies report v2. Checked 1 minute ago.", "partial", nil},
		{"behind, one unknown", stateApp(up("a", "v2"), up("b", "v1"), unvouched), reporting("a", "b"),
			"v2 is on its way to live", "1 of 3 live copies report v2.", "rolling", nil},
		{"down, one unknown", stateApp(up("a", "v2"), up("b", "v2"), up("d", "v2"), unvouched), reporting("a", "b"),
			"1 of 4 copies of kass isn't responding", "Checked 1 minute ago.", "bad", nil},
		{"replicas on two builds", stateApp(up("a", "v2")), reporting("a"), "v2 is on its way to live",
			"1 of 2 live copies report v2. The rest still report v1.", "rolling", several("a", 2, "v1", "v2")},
		{"a replica names no build", stateApp(up("a", "v2")), reporting("a"), "kass is running v2",
			"1 of 2 live copies report v2.", "partial", several("a", 2, "v2", "")},
		{"nothing on live", stateApp(RouteView{Host: "a", Version: "v3", Channel: "beta"}), reporting("a"), "Nothing is live yet", "", "none", nil},
		{"another account's app of the same name", stateApp(up("a", "v2"), RouteView{Host: "x", Account: "zzz", Provisioned: true}), reporting("a"),
			"kass is running v2", "Its one live copy reports v2. Checked 1 minute ago.", "ok", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			tl := tallyCopies(c.view, "bab", readings(c.metrics, c.copies))
			title, line, state := appHead("kass", tl["stable"], c.view.channel("stable"), stateNow)
			if title != c.title || line != c.line || state != c.state {
				t.Errorf("\n got %q / %q / %s\nwant %q / %q / %s", title, line, state, c.title, c.line, c.state)
			}
		})
	}
	v := stateApp(starting)
	v.Channels[2].PromotedAt = stateNow.Add(-time.Minute)
	title, _, state := appHead("kass", tallyCopies(v, "bab", readings(reporting(), nil))["stable"], v.channel("stable"), stateNow)
	if title != "v2 is on its way to live" || state != "rolling" {
		t.Errorf("just promoted: %q %s", title, state)
	}
}

// A host with several copies counts each of them, from the hub's reading.
func TestTallyCountsReplicas(t *testing.T) {
	v := stateApp(up("a", "v2"))
	copies := map[string]replicas.Snapshot{"a": {Host: "a", Desired: 3, Copies: []replicas.Copy{
		{Box: "b1", State: copyStateRunning, Healthy: true}, {Box: "b2", State: copyStateUnknown}, {State: copyStateMissing}}}}
	got := tallyCopies(v, "bab", readings(reporting("a"), copies))["stable"]
	if got.Up != 1 || got.Unknown != 1 || got.Down != 1 || got.Total() != 3 || strings.Join(got.DownHosts, ",") != "a" {
		t.Fatalf("tally = %+v", got)
	}
	if got.Unversioned != 1 || len(got.Versions) != 0 {
		t.Errorf("a copy that names no version counted as %v", got.Versions)
	}
	// Without the hub, no box's word stands in for it.
	awake := up("a", "v2")
	awake.desired, awake.remote, awake.boxAwake = 3, true, true
	for _, r := range []copyReadings{readings(reporting("a"), nil), readings(nil, nil)} {
		if l := tallyCopies(stateApp(awake), "bab", r)["stable"]; l.Unknown != 3 || l.Total() != 3 {
			t.Errorf("no hub: %+v, want three unknown copies", l)
		}
	}
	if !got.Checked.IsZero() {
		t.Error("the hub's reading has no time of its own, yet the page would say when it was checked")
	}
}

func TestAppProblemsNameWhatNeedsSomebody(t *testing.T) {
	ireland := regionlabel.Label{Text: "Ireland"}
	a, b, beta := up("a.example.com", "v2"), up("b.example.com", "v2"), up("beta.example.com", "v3")
	a.Region, b.Region, beta.Channel = ireland, ireland, "beta"
	v := stateApp(a, b, up("c.example.com", "v2"), beta)
	v.Domains[2] = DomainView{Domain: "c.example.com", TLS: "failed: no answer", Guidance: "point it here"}
	// The same thing wrong with two names is one job.
	for _, h := range []string{"d.example.com", "e.example.com"} {
		v.Routes = append(v.Routes, RouteView{Host: h, Account: "bab", Kind: "static", Channel: "stable", Status: "ready"})
		v.Domains = append(v.Domains, DomainView{Domain: h, DNS: "wrong", Guidance: "point it here"})
	}
	pending := []PendingChangeView{{ID: "p1", Promote: true, Version: "v4", Channel: "beta", Proposer: "ann@example.com",
		Confirmed: 1, Needed: 2, ExpiresAt: stateNow.AddDate(0, 0, 2)}}
	problems := appProblems(v, "bab", tallyCopies(v, "bab", readings(reporting("c.example.com"), nil)), pending)

	var got []string
	for _, n := range pageNeeds("/a/x/apps/kass", "stable", "me@example.com", problems, stateNow) {
		got = append(got, strings.Join([]string{n.Tone, n.Lead, n.Line, n.Label, n.Href}, "|"))
	}
	want := []string{
		"bad|Not responding|a.example.com and b.example.com, in Ireland|Open Running|/a/x/apps/kass/instances",
		"bad|Not responding|beta.example.com|Open Running|/a/x/apps/kass/instances",
		"bad|Certificate failed|c.example.com can't get one until its DNS is fixed|Fix the DNS|/a/x/apps/kass/settings/domains",
		"bad|DNS needs fixing|d.example.com and e.example.com|Fix the DNS|/a/x/apps/kass/settings/domains",
		"wait|Approval wanted|ann@example.com asked to put v4 on beta. It needs one more yes, by Friday.|Review it|/a/x/apps/kass/releases#pending-p1",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("page:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	got = nil
	for _, n := range listNeeds("kass", "/a/x/apps/kass", "stable", "ann@example.com", problems, stateNow) {
		got = append(got, n.Lead+"|"+n.Line+"|"+n.Label)
	}
	want = []string{
		"kass|2 of 3 live copies aren't responding|Open kass",
		"kass|Its one copy on beta isn't responding|Open kass",
		"kass|Certificate failed: c.example.com can't get one until its DNS is fixed|Open kass",
		"kass|DNS needs fixing: d.example.com and e.example.com|Open kass",
		"kass|You asked to put v4 on beta. It needs one more yes, by Friday.|Review it",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("list:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A local row's "failed" can be its certificate: with the process reporting
// it is not called down.
func TestALocalFailedCertificateIsNotADownCopy(t *testing.T) {
	r := up("shop.example.com", "v2")
	r.Status = "failed"
	v := stateApp(r)
	v.Domains[0].TLS = "failed: rate limited"
	kinds := func(m []InstanceMetrics) string {
		var out []string
		for _, p := range appProblems(v, "bab", tallyCopies(v, "bab", readings(m, nil)), nil) {
			out = append(out, p.Kind)
		}
		return strings.Join(out, ",")
	}
	if got := kinds(reporting("shop.example.com")); got != problemDomain {
		t.Errorf("reporting: %s", got)
	}
	if got := kinds(reporting()); got != problemFailed {
		t.Errorf("silent: %s", got)
	}
}

// The list never says an app needs somebody, or is fine, on a reading that
// did not arrive; it keeps what the routes alone say.
func TestJudgeWithoutReadings(t *testing.T) {
	v := stateApp(up("a", "v2"))
	for _, c := range []struct {
		name    string
		metrics []InstanceMetrics
		verdict string
		needs   int
	}{
		{"no answer in time", nil, "ok", 0},
		{"silent", reporting(), "attention", 1},
		{"reporting", reporting("a"), "ok", 0},
	} {
		row := summarize(*v, "bab")
		listStates{copyReadings: readings(c.metrics, nil)}.judge(&row, v, "bab", "/a/x/apps/kass", "me@example.com", stateNow)
		if row.Verdict != c.verdict || len(row.Needs) != c.needs {
			t.Errorf("%s: %s with %d needs, want %s with %d", c.name, row.Verdict, len(row.Needs), c.verdict, c.needs)
		}
	}
	// What the hub says is down is down, whether or not the sweep came.
	row := summarize(*v, "bab")
	down := map[string]replicas.Snapshot{"a": {Host: "a", Desired: 2, Copies: []replicas.Copy{{State: copyStateMissing}, {State: copyStateMissing}}}}
	listStates{copyReadings: readings(nil, down)}.judge(&row, v, "bab", "/a/x/apps/kass", "me@example.com", stateNow)
	if row.Verdict != "attention" || len(row.Needs) != 1 {
		t.Errorf("the hub's failures without a sweep: %s with %d needs", row.Verdict, len(row.Needs))
	}
	slept := installed("b", "v2", "v1")
	slept.Hibernate = true
	unlisted := func(v *AppView) *AppView { v.partial = true; return v }
	// "Everything looks good" needs a word on every copy, version and domain.
	remote := up("b", "v2")
	remote.remote, remote.box, remote.boxAwake = true, "box-2", true
	for _, c := range []struct {
		name    string
		view    *AppView
		verdict string
		fine    bool
	}{
		{"all known", stateApp(up("a", "v2")), "ok", true},
		{"still starting", stateApp(RouteView{Host: "a", Provisioned: true, Status: "starting"}), "unknown", false},
		{"one of two starting", stateApp(up("a", "v2"), RouteView{Host: "b", Version: "v2", Status: "starting"}), "ok", false},
		{"no version", stateApp(installed("a", "v2", "")), "ok", false},
		{"asleep on nobody knows what", stateApp(slept), "ok", false},
		{"a copy may be missing", unlisted(stateApp(up("a", "v2"))), "ok", false},
		{"nothing listed, a copy may be missing", unlisted(&AppView{App: "kass"}), "unknown", false},
		{"a domain nobody reads", func() *AppView {
			v := stateApp(up("a", "v2"), remote)
			v.Domains[1] = DomainView{Domain: "b"}
			return v
		}(), "ok", false},
	} {
		row := summarize(*c.view, "bab")
		listStates{copyReadings: readings(reporting("a"), nil)}.judge(&row, c.view, "bab", "/a/x/apps/kass", "me@example.com", stateNow)
		_, h := appsHead([]appRow{row}, true)
		if row.Verdict != c.verdict || (h.Title == stateCopy["list.fine"]) != c.fine {
			t.Errorf("%s: %s, heading %q", c.name, row.Verdict, h.Title)
		}
	}
	// Somebody who said yes already is not asked again.
	l := listStates{copyReadings: readings(reporting("a"), nil), pending: map[string][]PendingChangeView{"kass": {{ID: "p", Needed: 2, Confirmed: 1, Confirms: []string{"ann@example.com"}}}}}
	for viewer, needs := range map[string]int{"ann@example.com": 0, "me@example.com": 1} {
		row := summarize(*v, "bab")
		l.judge(&row, v, "bab", "/a/x/apps/kass", viewer, stateNow)
		if len(row.Needs) != needs || row.State() != "Approval wanted" || row.Verdict != "ok" {
			t.Errorf("%s: %d needs, %q", viewer, len(row.Needs), row.State())
		}
	}
}

func TestReleaseStepsAndRows(t *testing.T) {
	beta := up("b", "v3")
	beta.Channel = "beta"
	v := stateApp(up("a", "v2"), beta)
	v.Channels = append(v.Channels, ChannelView{Name: "canary/rc-1", Version: "v9"})
	path, beside := releaseSteps(v, tallyCopies(v, "bab", readings(reporting("a", "b"), nil)), stateNow)
	var got []string
	for _, s := range append(path, beside...) {
		got = append(got, strings.Join([]string{s.Name, s.Version, s.Tone, s.Copies, s.When}, "|"))
	}
	want := []string{
		"Edge|v4|off|No copies|Sent today, 09:00 UTC",
		"Beta|v3|ok|1 of 1 copy|Promoted Friday",
		"Live|v2|ok|1 of 1 copy|Promoted 2 Dec",
		"Test version rc-1|v9|off|No copies|",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("steps:\n%s", strings.Join(got, "\n"))
	}
	rows := func(p page) string {
		var out []string
		for _, r := range p.nowRows(path, beside, stateNow) {
			act := ""
			if r.Rollback {
				act = "back to " + r.RollTo
			} else if r.To != "" {
				act = r.ToLabel + " (" + r.To + ")"
			}
			out = append(out, r.Name+"|"+r.Line+"|"+act)
		}
		return strings.Join(out, "\n")
	}
	owner := page{Detail: v, CanPromote: true, Role: RoleOwner, Address: "me@example.com"}
	if got, want := rows(owner), "Live|ann@example.com put it live on 2 December|back to v1\nBeta|Promoted Friday|Make live (stable)\nEdge|Sent today, 09:00 UTC|Promote to beta (beta)"; got != want {
		t.Errorf("owner:\n%s", got)
	}
	// Without a pipeline only an owner moves live.
	member := owner
	member.Role = RoleMember
	if got, want := rows(member), "Live|ann@example.com put it live on 2 December|\nBeta|Promoted Friday|\nEdge|Sent today, 09:00 UTC|Promote to beta (beta)"; got != want {
		t.Errorf("member:\n%s", got)
	}
	v.Pipeline = &release.Pipeline{Channels: []release.PipelineChannel{{Name: "edge"}, {Name: "beta"}, {Name: "stable"}}}
	if got := rows(member); !strings.Contains(got, "Make live (stable)") || !strings.Contains(got, "back to v1") {
		t.Errorf("a pipeline's member:\n%s", got)
	}
}

// "Live now" is said of a version visitors are known to get, not of one
// that was only chosen for them.
func TestLiveMark(t *testing.T) {
	asleep := up("a", "v2")
	asleep.Hibernate = true
	slept := installed("a", "v2", "v1")
	slept.Hibernate = true
	unlisted := func(v *AppView) *AppView { v.partial = true; return v }
	held := func(v *AppView) *AppView { v.Channels[2].BakedUntil = stateNow.Add(time.Hour); return v }
	for _, c := range []struct {
		name string
		view *AppView
		seen []InstanceMetrics
		want liveMark
	}{
		{"serving", stateApp(up("a", "v2")), reporting("a"), liveMark{"ok", "Live now"}},
		{"asleep on it", stateApp(asleep), reporting(), liveMark{"off", "Live"}},
		{"one awake, one asleep on it", stateApp(up("b", "v2"), asleep), reporting("b"), liveMark{"ok", "Live now"}},
		{"one awake, one asleep on nobody knows what", stateApp(up("b", "v2"), slept), reporting("b"), liveMark{"unknown", "Live"}},
		{"a copy may be missing", unlisted(stateApp(up("a", "v2"))), reporting("a"), liveMark{"unknown", "Live"}},
		{"static", stateApp(RouteView{Host: "a", Kind: "static"}), reporting(), liveMark{"unknown", "Live"}},
		{"asleep, a newer build installed since", stateApp(slept), reporting(), liveMark{"off", "Live"}},
		{"asleep, no sweep", stateApp(asleep), nil, liveMark{"unknown", "Live"}},
		{"held", held(stateApp(up("a", "v1"))), reporting("a"), liveMark{"wait", "Live"}},
		{"installed only", stateApp(installed("a", "v2", "v1")), reporting("a"), liveMark{"wait", "Live"}},
		{"no sweep", stateApp(up("a", "v2")), nil, liveMark{"unknown", "Live"}},
		{"no copies", stateApp(), reporting(), liveMark{"off", "Live"}},
	} {
		if got := markLive(tallyCopies(c.view, "bab", readings(c.seen, nil))["stable"], c.view.channel("stable"), stateNow); got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
	// The delay stays on the line that says who promoted it.
	v := held(stateApp(up("a", "v1")))
	path, beside := releaseSteps(v, tallyCopies(v, "bab", readings(reporting("a"), nil)), stateNow)
	if got := (page{Detail: v}).nowRows(path, beside, stateNow)[0].Line; !strings.HasSuffix(got, "put it live on 2 December, goes live in 1 hour") {
		t.Errorf("held line = %q", got)
	}
}

// "Live is up to date" needs every read behind it.
func TestLiveIsUpToDateNeedsItsReads(t *testing.T) {
	one := func() *AppView {
		v := stateApp(up("a", "v2"))
		v.Channels = v.Channels[2:]
		v.Pipeline = &release.Pipeline{Channels: []release.PipelineChannel{{Name: "stable", Rules: release.ChannelRules{PromoteApprovals: 2}}}}
		return v
	}
	noPipe, missing := one(), one()
	noPipe.Pipeline, noPipe.PipelineErr = nil, "unavailable"
	missing.partial = true
	unlisted := one()
	unlisted.Channels = []ChannelView{{Name: allChannels, Err: "unavailable"}}
	for _, c := range []struct {
		name     string
		view     *AppView
		versions []VersionView
		listed   bool
		want     bool
	}{
		{"all read", one(), []VersionView{{Version: "v2"}}, true, true},
		{"a version unread", one(), []VersionView{{Version: "v2"}, {Version: "v3", Err: "unavailable"}}, true, false},
		{"versions unlisted", one(), nil, false, false},
		{"the pipeline unread", noPipe, []VersionView{{Version: "v2"}}, true, false},
		{"a copy unread", missing, []VersionView{{Version: "v2"}}, true, false},
		{"channels unlisted", unlisted, []VersionView{{Version: "v2"}}, true, false},
	} {
		p := page{Detail: c.view, AppName: "kass", Versions: c.versions, ReleasesListed: c.listed, VersionsPageNum: 1}
		(&Server{}).fillReleases(&p, &Account{Sqid: "bab"}, readings(reporting("a"), nil))
		if got := p.Head.Title == stateCopy["current"]; got != c.want {
			t.Errorf("%s: %q", c.name, p.Head.Title)
		}
	}
}

// Workers have no address: they are listed only when nothing else is, and
// never as one.
func TestLiveCopiesLeavesWorkersOut(t *testing.T) {
	worker := RouteView{Host: "bot.kass.bab.sidecar.internal", Kind: "sidecar", Provisioned: true}
	hosts := func(v *AppView) string {
		out, _ := liveCopies(assembleInstanceRows(v, &Account{Sqid: "bab"}, reporting("a.example.com")), "stable", nil)
		var got []string
		for _, c := range out {
			got = append(got, c.Host+" "+c.Version+" "+strconv.FormatBool(c.Worker))
		}
		return strings.Join(got, ",")
	}
	if got := hosts(stateApp(worker, installed("a.example.com", "v2", "v1"))); got != "a.example.com v1 false" {
		t.Errorf("mixed: %s", got)
	}
	only := stateApp(worker)
	if got := hosts(only); got != "bot.kass.bab.sidecar.internal  true" {
		t.Errorf("only workers: %s", got)
	}
	if u := summarize(*only, "bab").URL; u != "" {
		t.Errorf("a worker's name became the app's address %q", u)
	}
}

// The menus offer only what the promote door accepts.
func TestMayPromoteFollowsTheOrder(t *testing.T) {
	pipe := &release.Pipeline{Channels: []release.PipelineChannel{{Name: "test"}, {Name: "live"}}}
	for _, c := range []struct {
		pipe *release.Pipeline
		on   string
		want string
	}{
		{nil, "", "edge canary/x"},
		{nil, "edge", "beta canary/x"},
		{nil, "beta", "stable canary/x"},
		{nil, "edge beta", "stable canary/x"},
		{nil, "canary/x", "canary/x"},
		{pipe, "", "test canary/x"},
		{pipe, "test", "live canary/x"},
		{pipe, "live", "canary/x"},
	} {
		v := AppView{Pipeline: c.pipe}
		var got []string
		for _, ch := range []string{"edge", "beta", "stable", "test", "live", "fix", "canary/x"} {
			if v.mayPromote(strings.Fields(c.on), ch) {
				got = append(got, ch)
			}
		}
		if strings.Join(got, " ") != c.want {
			t.Errorf("on %q: %q, want %q", c.on, got, c.want)
		}
	}
}

// A reading counts by when it was ready, whenever the page collects it.
func TestOnTime(t *testing.T) {
	deadline := time.Now()
	expired := make(chan struct{})
	close(expired)
	for range 50 { // select picks at random when both are ready
		for _, c := range []struct {
			name string
			at   time.Time
			want bool
		}{{"ready in time, collected late", deadline.Add(-time.Millisecond), true}, {"ready late", deadline.Add(time.Millisecond), false}} {
			got := make(chan finished[int], 1)
			got <- finished[int]{7, c.at}
			if v, ok := onTime(got, expired, deadline); ok != c.want || ok && v != 7 {
				t.Fatalf("%s: %d %v", c.name, v, ok)
			}
		}
	}
	if _, ok := onTime(make(chan finished[int]), expired, deadline); ok {
		t.Error("a reading that never came was taken")
	}
}

func TestStateDates(t *testing.T) {
	for _, c := range []struct {
		at               time.Time
		ago, on, already string
	}{
		{stateNow.Add(-3 * time.Hour), "today, 09:00 UTC", "today at 09:00 UTC", "09:00 UTC"},
		{stateNow.Add(-13 * time.Hour), "yesterday", "yesterday", "yesterday"},
		{stateNow.AddDate(0, 0, -5), "Friday", "on Friday", "Friday"},
		{stateNow.AddDate(0, 0, -21), "2 Dec", "on 2 December", "2 December"},
		{stateNow.AddDate(-1, 0, 0), "23 Dec 2025", "on 23 December 2025", "23 December 2025"},
	} {
		if a, o, s := dayAgo(c.at, stateNow), onDay(c.at, stateNow), sinceDay(c.at, stateNow); a != c.ago || o != c.on || s != c.already {
			t.Errorf("%v: %q %q %q", c.at, a, o, s)
		}
	}
	for days, want := range map[int]string{0: "today", 1: "tomorrow", 2: "Friday", 7: "30 December"} {
		if got := dayAhead(stateNow.AddDate(0, 0, days), stateNow); got != want {
			t.Errorf("in %d days: %q, want %q", days, got, want)
		}
	}
}
