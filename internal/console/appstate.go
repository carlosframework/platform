package console

import (
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

// How an app is doing, worked out once from what its copies report and read
// by both the account's app list and the app's own page, so the two never
// disagree about whether an app needs somebody.

// copyTally counts one channel's copies by what the platform knows of them.
// Every copy is in exactly one of the counts. A copy nobody can vouch for is
// Unknown or Unsampled, never Down.
type copyTally struct {
	Up, Asleep, Down, Failed, Unknown, Starting int
	// Unsampled are copies nothing reports from: ones no sweep was told how
	// to find (expectsReadings), and addresses passed to a service.
	Unsampled int
	// Served are static addresses the platform answers itself: nothing runs.
	Served int
	// Versions counts the awake copies by the version each serves, and
	// Unversioned the awake ones whose version nobody knows: a build that is
	// only installed is not one that serves. Resting counts the sleeping
	// ones that wake on the version they last served; one with a build
	// installed since, never yet run, is only Asleep.
	Versions, Resting map[string]int
	Unversioned       int
	// Blind is set when there may be copies nobody listed, or the channel may
	// not be the one it is taken for (AppView.blind). What is counted stands;
	// nothing may then be said of all of them.
	Blind bool
	// UpHosts and DownHosts are the addresses with every copy up, and with
	// any copy down.
	UpHosts, DownHosts []string
	// Checked is the oldest reading behind Up, zero when any has no time.
	Checked   time.Time
	untimed   bool
	DownPlace string // the one region every DownHosts entry is in, else ""
	places    map[string]bool
}

// Total is the copies there should be.
func (t copyTally) Total() int {
	return t.Up + t.Asleep + t.Down + t.Failed + t.Unknown + t.Starting + t.Unsampled
}

// Broken is the copies that should answer and do not.
func (t copyTally) Broken() int { return t.Down + t.Failed }

// known is how many awake copies name the version they serve.
func (t copyTally) known() int { return sum(t.Versions) }

// serves is whether visitors are known to get version now: a copy is awake
// on it, and none that is awake, or would wake, is on anything else. It is
// the one rule for a page saying a version is live. Sleeping copies alone
// never pass: a box can refuse a wake, and says so to nobody here. Nor does
// a static address: the edge keeps answering from the tree it has when a
// newer one cannot be fetched, and tells nobody.
func (t copyTally) serves(version string) bool {
	return !t.Blind && version != "" && t.Versions[version] > 0 &&
		t.Versions[version]+t.Resting[version]+t.Broken() == t.Total()
}

// restsOn is the version every copy sleeps on, "" when one is awake or their
// versions differ or are not all known.
func (t copyTally) restsOn() string {
	if v := names(t.Resting); !t.Blind && len(v) == 1 && t.Resting[v[0]] == t.Total() {
		return v[0]
	}
	return ""
}

// copyReadings is what the shared sweep and the hub say of some apps'
// copies.
type copyReadings struct {
	// seen is when each reporting host was last sampled. swept is false when
	// the sweep could not be read in time, and then seen is empty.
	seen  map[string]time.Time
	swept bool
	// copies is the hub's live reading of hosts with more than one copy.
	copies map[string]replicas.Snapshot
}

// readings indexes a sweep's rows (nil: no sweep) once for every app that
// asks about them.
func readings(metrics []InstanceMetrics, copies map[string]replicas.Snapshot) copyReadings {
	r := copyReadings{seen: make(map[string]time.Time, len(metrics)), swept: metrics != nil, copies: copies}
	for _, m := range metrics {
		if m.Reporting() {
			r.seen[m.Host] = m.ObservedAt
		}
	}
	return r
}

// tallyCopies counts the account's own copies by channel. Routes of another
// account with a same-named app are not counted: view.Routes is grouped by
// name alone.
func tallyCopies(view *AppView, acct string, r copyReadings) map[string]*copyTally {
	out := map[string]*copyTally{}
	count := func(workers bool) {
		for _, rt := range view.Routes {
			if rt.Account != acct || rt.Platform || (rt.Kind == "sidecar") != workers {
				continue
			}
			ch := rt.Channel
			if ch == "" {
				ch = release.RungStable
			}
			t := out[ch]
			if t == nil {
				t = &copyTally{Versions: map[string]int{}, Resting: map[string]int{}, places: map[string]bool{}}
				out[ch] = t
			}
			t.add(rt, r)
		}
	}
	count(false)
	if len(out) == 0 {
		// An app that is only workers has no address to answer for it.
		count(true)
	}
	if view.blind() {
		// A channel with no copy listed may have one all the same.
		for _, ch := range append(view.releasePath(), channelNames(view.Channels)...) {
			if out[ch] == nil && ch != allChannels {
				out[ch] = &copyTally{}
			}
		}
	}
	for _, t := range out {
		t.Blind = view.blind()
		if t.untimed {
			t.Checked = time.Time{}
		}
		if len(t.places) == 1 {
			for p := range t.places {
				t.DownPlace = p
			}
		}
	}
	return out
}

func (t *copyTally) add(rt RouteView, r copyReadings) {
	at, sampled := r.seen[rt.Host]
	host := shownHost(rt.Host, rt.PublicHost)
	down := func() {
		t.DownHosts = append(t.DownHosts, host)
		t.places[rt.Region.Text] = true
	}
	runs := func(version string) {
		t.Up++
		if version == "" {
			t.Unversioned++
		} else {
			t.Versions[version]++
		}
	}
	v, ok := r.copies[rt.Host]
	if !ok && rt.desired > 0 {
		// Only the hub can speak for a host with several copies: a box's
		// word that it is awake says nothing of the others.
		t.Unknown += rt.desired
		return
	}
	if ok {
		versions, unknown := copyVersions(v), copiesUnknown(v)
		up := len(versions)
		for _, version := range versions {
			runs(version)
		}
		t.Unknown += unknown
		t.untimed = true
		if missing := max(0, v.Desired-up-unknown); missing > 0 {
			t.Down += missing
			down()
		} else if unknown == 0 {
			t.UpHosts = append(t.UpHosts, host)
		}
		return
	}
	switch {
	case rt.unknown || (rt.remote && rt.Kind == "instance" && rt.box == "" && !settingUp(rt.Status)):
		t.Unknown++
	case settingUp(rt.Status):
		t.Starting++
	case rt.Kind == "static" && rt.Status == "failed":
		// Its certificate, which its domain row names. Nothing here runs.
		t.Unknown++
	case rt.Kind == "static":
		t.Served++
	case rt.Kind != "" && rt.Kind != "instance" && rt.Kind != "sidecar":
		t.Unsampled++
	case rt.Status == "failed" && !rt.remote && !r.swept:
		// Its process or its certificate: only the sweep could say which.
		t.Unknown++
	case rt.Status == "failed" && (rt.remote || !sampled):
		// A remote row's "failed" is its box holding it down. A local row's
		// can also be its certificate, which leaves the process reporting.
		t.Failed++
		down()
	case sampled || rt.boxAwake:
		runs(rt.serving)
		t.UpHosts = append(t.UpHosts, host)
		if !sampled {
			t.untimed = true
		} else if t.Checked.IsZero() || at.Before(t.Checked) {
			t.Checked = at
		}
	case !r.swept && !rt.remote:
		// Silent, or only not asked: not asleep and not down.
		t.Unknown++
	case rt.Hibernate:
		t.Asleep++
		if rt.Version != "" && rt.serving == rt.Version {
			t.Resting[rt.Version]++
		}
	case !expectsReadings(rt.Provisioned, rt.Unit, rt.Backing):
		t.Unsampled++
	default:
		t.Down++
		down()
	}
}

// names are the keys of a version count, sorted.
func names(m map[string]int) []string {
	out := make([]string, 0, len(m))
	for v := range m {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

// releasePath is the channels a version passes through, first to last. The
// last is the one the public gets.
func (v AppView) releasePath() []string {
	if v.Pipeline == nil || len(v.Pipeline.Channels) == 0 {
		return []string{release.RungEdge, release.RungBeta, release.RungStable}
	}
	out := make([]string, len(v.Pipeline.Channels))
	for i, c := range v.Pipeline.Channels {
		out[i] = c.Name
	}
	return out
}

// blind is whether some of what decides the live version did not read: a
// copy's record, or the pipeline that names the live channel.
func (v AppView) blind() bool { return v.partial || v.PipelineErr != "" }

func channelNames(channels []ChannelView) []string {
	out := make([]string, len(channels))
	for i, c := range channels {
		out[i] = c.Name
	}
	return out
}

// liveChannel is the channel the public gets.
func (v AppView) liveChannel() string {
	path := v.releasePath()
	return path[len(path)-1]
}

// channel is one channel's pointer, zero when it has none.
func (v AppView) channel(name string) ChannelView {
	for _, c := range v.Channels {
		if c.Name == name {
			return c
		}
		if c.Name == allChannels {
			return ChannelView{Name: name, Err: c.Err}
		}
	}
	return ChannelView{}
}

// beforeLive is the channel a version waits on before live, zero when there
// is none.
func (v AppView) beforeLive() ChannelView {
	path := v.releasePath()
	if len(path) < 2 {
		return ChannelView{}
	}
	return v.channel(path[len(path)-2])
}

// nextForLive is the version waiting on the step before live: the one a
// person would put live next, or "".
func (v AppView) nextForLive() string {
	path := v.releasePath()
	if len(path) < 2 {
		return ""
	}
	from, live := v.channel(path[len(path)-2]), v.channel(path[len(path)-1])
	if from.Err != "" || live.Err != "" || from.Version == live.Version {
		return ""
	}
	return from.Version
}

// The kinds of thing that need somebody, most pressing first.
const (
	problemFailed   = "failed"
	problemCopies   = "copies"
	problemDomain   = "domain"
	problemApproval = "approval"
)

// appProblem is one thing about an app that needs somebody.
type appProblem struct {
	Kind string
	// Channel, Live, Broken, Total, Hosts and Place describe copies that
	// failed to start or do not respond. Which version failed is not known
	// here: the box may still be holding down one from before the channel's.
	Channel, Place string
	Live           bool
	Broken, Total  int
	Hosts          []string
	// CertFailed and FixDNS say whether Hosts need their certificate or
	// their DNS looked at.
	CertFailed, FixDNS bool
	Pending            *PendingChangeView
}

// appProblems lists what needs somebody, the public's channel first.
func appProblems(view *AppView, acct string, tallies map[string]*copyTally, pending []PendingChangeView) []appProblem {
	live := view.liveChannel()
	channels := make([]string, 0, len(tallies))
	for ch := range tallies {
		channels = append(channels, ch)
	}
	sort.Slice(channels, func(a, b int) bool {
		if (channels[a] == live) != (channels[b] == live) {
			return channels[a] == live
		}
		return channels[a] < channels[b]
	})
	var out []appProblem
	held := map[string]bool{}
	for _, ch := range channels {
		t := tallies[ch]
		if t.Broken() == 0 {
			continue
		}
		for _, h := range t.DownHosts {
			held[h] = true
		}
		p := appProblem{Kind: problemCopies, Channel: ch, Live: ch == live, Broken: t.Broken(), Total: t.Total(), Hosts: t.DownHosts, Place: t.DownPlace}
		if t.Down == 0 {
			p.Kind = problemFailed
		}
		out = append(out, p)
	}
	if len(view.Domains) == len(view.Routes) {
		for i, rt := range view.Routes {
			d := view.Domains[i]
			if rt.Account != acct || rt.Platform || !domainNeedsAttention(d) {
				continue
			}
			host := shownHost(rt.Host, rt.PublicHost)
			certFailed := strings.HasPrefix(d.TLS, "failed")
			if certFailed && d.Guidance == "" && held[host] {
				// The row's one status word already named the process.
				continue
			}
			p := appProblem{Kind: problemDomain, Hosts: []string{host}, CertFailed: certFailed, FixDNS: d.Guidance != ""}
			// The same thing wrong with several names is one job. A
			// certificate held up by DNS is said a name at a time.
			if i := slices.IndexFunc(out, func(o appProblem) bool {
				return o.Kind == p.Kind && o.CertFailed == p.CertFailed && o.FixDNS == p.FixDNS && !(p.CertFailed && p.FixDNS)
			}); i >= 0 {
				out[i].Hosts = append(out[i].Hosts, host)
				continue
			}
			out = append(out, p)
		}
	}
	for i := range pending {
		out = append(out, appProblem{Kind: problemApproval, Pending: &pending[i]})
	}
	return out
}

// nextLive is the version a person would put live next, and the step it
// waits on, "" when nothing waits. An app with one gated
// channel has one when its newest version was built after live last changed.
func (v AppView) nextLive(versions []VersionView) (version, step string) {
	if v.PipelineErr != "" {
		return "", "" // which steps lead to live is not known
	}
	if path := v.releasePath(); len(path) > 1 {
		return v.nextForLive(), path[len(path)-2]
	}
	live := v.channel(v.liveChannel())
	if !v.OneChannelGated() || len(versions) == 0 || live.Err != "" || versions[0].Err != "" || versions[0].Version == live.Version {
		return "", ""
	}
	if built, err := time.Parse(time.RFC3339, versions[0].BuiltAt); err != nil || !built.After(live.PromotedAt) {
		return "", ""
	}
	return versions[0].Version, ""
}

// releaseStep is one channel a version passes through, or one beside them.
type releaseStep struct {
	Name, Channel, Version, Err string
	When                        string
	// Held is the time left of the version's safety delay, in words.
	Held         string
	At           time.Time
	Tone, Copies string
}

// releaseSteps is the app's path to live, every step of it, and the other
// channels its copies or pointers name: test versions and strays.
func releaseSteps(v *AppView, tallies map[string]*copyTally, now time.Time) (path, beside []releaseStep) {
	step := func(name, ch string, first bool) releaseStep {
		c := v.channel(ch)
		st := releaseStep{Name: name, Channel: ch, Version: c.Version, Err: c.Err, At: c.PromotedAt}
		if c.Err == "" && c.Version != "" && !c.PromotedAt.IsZero() {
			key := "promoted"
			if first {
				key = "sent"
			}
			st.When = say(key, "when", dayAgo(c.PromotedAt, now))
			if c.held(now) {
				st.Held = say("held", "when", inWords(c.BakedUntil, now))
				st.When += ", " + st.Held
			}
		}
		st.Tone, st.Copies = copyState(tallies[ch], c.Version)
		return st
	}
	seen := map[string]bool{allChannels: true}
	names := v.releasePath()
	for i, ch := range names {
		seen[ch] = true
		name := stepName(ch)
		if i == len(names)-1 {
			name = stateCopy["live"]
		}
		path = append(path, step(name, ch, i == 0))
	}
	var others []string
	for _, c := range v.Channels {
		if !seen[c.Name] {
			seen[c.Name] = true
			others = append(others, c.Name)
		}
	}
	for ch := range tallies {
		if !seen[ch] {
			seen[ch] = true
			others = append(others, ch)
		}
	}
	sort.Strings(others)
	for _, ch := range others {
		beside = append(beside, step(stepName(ch), ch, true))
	}
	return path, beside
}

// stepName is a channel's name as a label.
func stepName(ch string) string {
	if ch == "" {
		return ""
	}
	if test, ok := strings.CutPrefix(ch, "canary/"); ok {
		return say("test.version", "name", test)
	}
	return strings.ToUpper(ch[:1]) + ch[1:]
}

// held is whether the version's safety delay still runs.
func (c ChannelView) held(now time.Time) bool { return now.Before(c.BakedUntil) && !c.FastTrack }

// copyState is a channel's copies in a few words: how many run the version
// it points at.
func copyState(t *copyTally, goal string) (tone, text string) {
	switch {
	case t != nil && t.Blind && t.Broken() > 0:
		return "bad", stateCopy["lead.copies"]
	case t != nil && t.Blind:
		return "unknown", healthUnknown
	case t == nil || t.Total()+t.Served == 0:
		return "off", stateCopy["copies.none"]
	case t.Total() == 0:
		return "ok", stateCopy["static"]
	case t.Asleep == t.Total():
		return "off", say("copies.asleep", "n", strconv.Itoa(t.Asleep))
	case t.Up+t.Asleep+t.Broken() == 0:
		return "unknown", stateCopy["copies.quiet"]
	case t.Unversioned > 0 && t.known() == 0 && t.Broken() > 0:
		return "bad", stateCopy["lead.copies"]
	case t.Unversioned > 0 && t.known() == 0:
		return "unknown", healthUnknown
	}
	// A sleeping copy that wakes on the version is as ready as an awake one.
	on := t.Versions[goal] + t.Resting[goal]
	text = say("copies.of", "n", strconv.Itoa(on), "total", strconv.Itoa(t.Total()))
	if t.Total() == 1 {
		text = say("copies.of.one", "n", strconv.Itoa(on), "total", "1")
	}
	if t.Asleep > 0 {
		text += ", " + say("copies.asleep", "n", strconv.Itoa(t.Asleep))
	}
	switch {
	case t.Broken() > 0:
		return "bad", text
	case on < t.Total() && t.known()+sum(t.Resting) == on:
		return "unknown", text
	case on < t.Total():
		return "wait", text
	}
	return "ok", text
}

// liveCopy is one address on the overview's list of what runs.
type liveCopy struct {
	Host, Version, Tone, Word string
	// Worker is a process with no address of its own: Host only names it.
	Worker bool
}

// maxLiveCopies is how many the overview lists; Running has them all.
const maxLiveCopies = 5

// liveCopies lists the live channel's addresses, the ones in trouble first.
// With nothing live it lists what runs elsewhere, and live is false. Workers
// are listed only for an app with nothing else, as tallyCopies counts them.
func liveCopies(rows []InstanceRow, liveChannel string, views map[string]replicas.Snapshot) (out []liveCopy, live bool) {
	workers := !slices.ContainsFunc(rows, func(r InstanceRow) bool { return !r.Worker() })
	pick := func(only bool) {
		for _, r := range rows {
			if r.Worker() != workers {
				continue
			}
			ch := r.Channel
			if ch == "" {
				ch = release.RungStable
			}
			if only && ch != liveChannel {
				continue
			}
			c := liveCopy{Host: r.ShownHost(), Tone: healthLamp(r.HealthWord), Word: r.HealthWord, Worker: workers}
			switch r.HealthWord {
			case "Running":
				c.Version = r.Serving
			case "Asleep":
				if r.Serving == r.Version {
					c.Version = r.Version
				}
			case "Serving":
				if r.Kind != "static" {
					// A service behind an address: nothing asks it.
					c.Tone, c.Word = "unknown", healthUnknown
				}
			}
			if v, ok := views[r.Host]; ok {
				on := map[string]int{}
				for _, version := range copyVersions(v) {
					on[version]++
				}
				c.Version = ""
				if on[""] == 0 {
					c.Version = hostList(names(on))
				}
				t := copyTally{Up: copiesRunning(v), Unknown: copiesUnknown(v), Versions: map[string]int{"": copiesRunning(v)}}
				t.Down = max(0, v.Desired-t.Up-t.Unknown)
				c.Tone, c.Word = copyState(&t, "")
			}
			out = append(out, c)
		}
	}
	pick(true)
	live = len(out) > 0
	if !live {
		pick(false)
	}
	rank := map[string]int{"bad": 0, "wait": 1, "unknown": 2}
	order := func(c liveCopy) int {
		if n, ok := rank[c.Tone]; ok {
			return n
		}
		return 3
	}
	sort.SliceStable(out, func(a, b int) bool { return order(out[a]) < order(out[b]) })
	if len(out) > maxLiveCopies {
		out = out[:maxLiveCopies]
	}
	return out, live
}

// healthLamp is healthWord's word as a lamp. A word it was never taught is
// missing information, and reads as neither fine nor broken.
func healthLamp(word string) string {
	switch word {
	case "Running", "Serving":
		return "ok"
	case "Setting up", "Waking":
		return "wait"
	case "Not responding", "Failed", "Crashed":
		return "bad"
	case "Asleep":
		return "off"
	}
	return "unknown"
}

// fact is one number on the overview.
type fact struct {
	Title, Value, Detail, Href string
	Bad                        bool
}

// overviewFacts are the overview's small numbers. A number nobody has is a
// dash, never a zero.
func overviewFacts(st OverviewStats, tallies map[string]*copyTally, base string) []fact {
	var up, asleep, total, blind int
	unlisted := false // there may be copies nobody counted
	for _, t := range tallies {
		up, asleep, total = up+t.Up, asleep+t.Asleep, total+t.Total()
		blind += t.Unknown + t.Unsampled + t.Starting
		unlisted = unlisted || t.Blind
	}
	domains := fact{Title: stateCopy["fact.domains"], Value: strconv.Itoa(st.DomainTotal), Detail: stateCopy["fact.domains.ready"], Href: base + "/settings/domains"}
	switch {
	case st.DomainAttention > 0:
		domains.Value, domains.Detail, domains.Bad = strconv.Itoa(st.DomainAttention), sayN("fact.domains.bad", st.DomainAttention), true
	case st.DomainUnknown > 0:
		domains.Value, domains.Detail = "—", stateCopy["fact.none"]
	case st.DomainTotal == 0:
		domains.Detail = ""
	}
	if total == 0 {
		return []fact{domains}
	}
	copies := fact{Title: stateCopy["fact.copies"], Value: strconv.Itoa(up), Detail: say("fact.copies.of", "total", strconv.Itoa(total)), Href: base + "/instances"}
	switch {
	case blind == total || unlisted:
		copies.Value, copies.Detail = "—", stateCopy["fact.none"]
	case blind > 0:
		// Without this the copies nobody can see would read as stopped.
		copies.Detail += ", " + strings.ReplaceAll(approvedAppListCopy.CountUnknown, "{n}", strconv.Itoa(blind))
	}
	memory := fact{Title: stateCopy["fact.memory"], Value: "—", Detail: stateCopy["fact.none"], Href: base + "/instances"}
	if st.MemSum != nil {
		memory.Value, memory.Detail = bytesOrDash(st.MemSum), sayN("fact.memory.copies", st.InstanceReporting)
	}
	db := fact{Title: stateCopy["fact.db"], Value: "—", Detail: stateCopy["fact.none"], Href: base + "/instances"}
	if st.DBSizeSum != nil {
		db.Value, db.Detail = bytesOrDash(st.DBSizeSum), stateCopy["fact.db.disk"]
	}
	return []fact{copies, domains, memory, db}
}
