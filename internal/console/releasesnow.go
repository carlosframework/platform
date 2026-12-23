package console

import (
	"context"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

// The Releases tab's heading and its "Running now" rows: one per step, live
// first, each with the one thing a person would do from there.

// nowRow is one step of "Running now".
type nowRow struct {
	releaseStep
	Live bool
	Line string
	// RollTo is the version Roll back returns to: "" with Rollback set when
	// the pointer does not say which.
	Rollback bool
	RollTo   string
	// To is the step this version could move to next, ToLabel its button.
	To, ToLabel string
}

// canMove is whether the viewer may point ch somewhere else: any member
// under a pipeline, whose own rules then apply; without one, only an owner
// moves live. The doors decide again for themselves.
func (p page) canMove(ch string) bool {
	if !p.CanPromote || p.Detail == nil {
		return false
	}
	rung, _ := release.Rung(ch)
	return p.Detail.Pipeline != nil || p.IsOwner() || rung != release.RungStable
}

// canMakeLive is canMove for the live channel, and never on an app whose
// deploys go straight live: nothing waits there for a person.
func (p page) canMakeLive() bool {
	return p.ShowPromoteColumn() && p.canMove(p.Detail.liveChannel())
}

// CanMove is canMove for the templates.
func (p page) CanMove(ch string) bool { return p.canMove(ch) }

// nowRows builds the rows from the path to live and the strays beside it.
// Test versions have their own fold.
func (p page) nowRows(path, beside []releaseStep, now time.Time) []nowRow {
	v := p.Detail
	var out []nowRow
	row := func(st releaseStep, i int, stray bool) nowRow {
		c := v.channel(st.Channel)
		r := nowRow{releaseStep: st, Live: !stray && i == len(path)-1}
		if c.Err == "" && c.Version != "" && !c.PromotedAt.IsZero() {
			r.Line = st.When
			if c.PromotedBy != "" {
				key := "now.promoted"
				switch {
				case r.Live:
					key = "now.live"
				case stray || i == 0:
					key = "now.sent"
				}
				r.Line = say(key, "who", p.WhoIs(c.PromotedBy), "when", onDay(c.PromotedAt, now))
				if st.Held != "" {
					r.Line += ", " + st.Held
				}
			}
		}
		if c.Err != "" {
			return r
		}
		if r.Live && c.HasHistory && p.canMove(st.Channel) {
			r.Rollback, r.RollTo = true, c.Previous
		}
		if !stray && !r.Live && c.Version != "" {
			next := path[i+1]
			if next.Err == "" && next.Version != c.Version && p.canMove(next.Channel) && v.mayPromote(v.channelsOf(c.Version), next.Channel) {
				r.To, r.ToLabel = next.Channel, say("promote.to", "step", strings.ToLower(next.Name))
				if i+1 == len(path)-1 {
					r.ToLabel = stateCopy["make.live.short"]
				}
			}
		}
		return r
	}
	for i := len(path) - 1; i >= 0; i-- {
		out = append(out, row(path[i], i, false))
	}
	for _, st := range beside {
		if !strings.HasPrefix(st.Channel, "canary/") {
			out = append(out, row(st, 0, true))
		}
	}
	return out
}

// fillReleases words the Releases tab: is something waiting to go live, and
// what each step runs now.
func (s *Server) fillReleases(p *page, acct *Account, r copyReadings) {
	v, now := p.Detail, s.now()
	tallies := tallyCopies(v, acct.Sqid, r)
	path, beside := releaseSteps(v, tallies, now)
	p.NowRows = p.nowRows(path, beside, now)
	live := v.channel(v.liveChannel())
	title, line, state := appHead(p.AppName, tallies[v.liveChannel()], live, now)
	p.LiveMark = markLive(tallies[v.liveChannel()], live, now)
	p.Adopted = map[string]bool{}
	for _, c := range v.Channels {
		t := tallies[c.Name]
		p.Adopted[c.Name] = t != nil && !c.held(now) && t.serves(c.Version)
	}
	next, step := v.nextLive(p.Versions)
	// Nothing waits only if everything that says so could be read.
	sure := !v.blind() && live.Err == "" && v.beforeLive().Err == "" && (!v.OneChannelGated() ||
		p.ReleasesListed && !slices.ContainsFunc(p.Versions, func(v VersionView) bool { return v.Err != "" }))
	// Past the first page of Versions the newest is not among them.
	unsure := p.VersionsPageNum > 1 && v.OneChannelGated() && len(p.CanaryVersions) > 0 && p.CanaryVersions[0] != live.Version
	if p.VersionsPageNum > 1 && v.OneChannelGated() {
		next = ""
	}
	report := ""
	if state == "ok" || state == "rolling" {
		report = line
		if i := strings.LastIndex(report, " "+say("checked", "ago", "")); i > 0 {
			report = report[:i]
		}
	}
	switch {
	case next != "":
		since := ""
		if c := v.channel(step); step != "" && !c.PromotedAt.IsZero() {
			since = say("ready.since", "step", step, "when", sinceDay(c.PromotedAt, now))
		}
		p.Head = pageHead{Title: say("ready", "v", next), Line: sentences(since, report)}
		if p.canMakeLive() {
			p.Head.Actions = []headAction{{Label: say("make.live", "v", next), Version: next, Channel: v.liveChannel(), Main: true}}
		} else if p.CanPromote {
			p.Head.Line = sentences(p.Head.Line, stateCopy["owner.only"])
		}
	case live.Version == "" && live.Err == "" && v.PipelineErr == "" || state == "none" && live.Err == "":
		p.Head = pageHead{Title: stateCopy["nolive"]}
	case state == "ok" && sure && !unsure:
		p.Head = pageHead{Title: stateCopy["current"], Line: report}
	default:
		p.Head = pageHead{Title: title, Line: line}
	}
}

// liveMark is the lamp beside the version the live channel points at.
type liveMark struct{ Tone, Word string }

// markLive says "Live now" only of a version visitors are known to get.
// Otherwise it is the one chosen for them, which the copies may not run yet.
func markLive(t *copyTally, live ChannelView, now time.Time) liveMark {
	switch {
	case t == nil:
		return liveMark{"off", stateCopy["live"]}
	case live.held(now):
		return liveMark{"wait", stateCopy["live"]}
	case t.serves(live.Version):
		return liveMark{"ok", stateCopy["live.now"]}
	case t.Asleep > 0 && t.Asleep == t.Total():
		return liveMark{"off", stateCopy["live"]}
	case t.known() > t.Versions[live.Version]:
		return liveMark{"wait", stateCopy["live"]}
	}
	return liveMark{"unknown", stateCopy["live"]}
}

// NowOn labels what a proposal's channel holds now: the live lamp's own word
// for live, the step's name for another.
func (p page) NowOn(ch string) string {
	if ch == p.Detail.liveChannel() && p.LiveMark.Word != "" {
		return p.LiveMark.Word
	}
	return stepName(ch)
}

// sinceDay is a past day after "since": "Friday", "2 December", "09:12 UTC".
func sinceDay(t, now time.Time) string {
	if dayNumber(now) == dayNumber(t) {
		return t.UTC().Format("15:04") + " UTC"
	}
	return strings.TrimPrefix(onDay(t, now), "on ")
}

// How long a page waits for its copies' readings, which come from caches in
// practice. Past it the page says what the registry alone knows, and the
// sweep goes on for the next page. The apps list, where people land, waits
// least.
const (
	copyReadTimeout = time.Second
	appsReadTimeout = 250 * time.Millisecond
)

// finished is a value and when it was ready.
type finished[T any] struct {
	val T
	at  time.Time
}

// onTime waits for got until expired, and returns its value only if it was
// ready by the deadline. When the caller collects it does not matter: a late
// value is refused even if it is there first, and a timely one is taken even
// if the deadline has since passed.
func onTime[T any](got <-chan finished[T], expired <-chan struct{}, deadline time.Time) (val T, ok bool) {
	var r finished[T]
	select {
	case r = <-got:
	case <-expired:
		select {
		case r = <-got:
		default:
			return val, false
		}
	}
	if r.at.After(deadline) {
		return val, false
	}
	return r.val, true
}

// readCopies starts one read of every copy of the account's apps in views:
// the sweep and the hub at once, so losing one never loses the other's
// answer. The returned func waits for them, up to wait from the start. The
// sweep outlives a wait that gives up, so the next page has it.
func (s *Server) readCopies(ctx context.Context, acct *Account, views []AppView, wait time.Duration) func() copyReadings {
	deadline := time.Now().Add(wait)
	rctx, cancel := context.WithDeadline(ctx, deadline)
	sweep := make(chan finished[[]InstanceMetrics], 1)
	hub := make(chan finished[map[string]replicas.Snapshot], 1)
	go func() {
		var out []InstanceMetrics
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("console: copies of %s: panic: %v", acct.Sqid, rec)
			}
			sweep <- finished[[]InstanceMetrics]{out, time.Now()}
		}()
		m, err := s.ownMetrics(rctx, views, acct)
		if err != nil {
			log.Printf("console: copies of %s: %v", acct.Sqid, err)
			return
		}
		if out = m; out == nil {
			out = []InstanceMetrics{}
		}
	}()
	go func() {
		var out map[string]replicas.Snapshot
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("console: replicas of %s: panic: %v", acct.Sqid, rec)
			}
			hub <- finished[map[string]replicas.Snapshot]{out, time.Now()}
		}()
		var recs []provision.Record
		for i := range views {
			r, err := s.pageRecords(rctx, acct.Sqid, views[i].App)
			if err != nil {
				// tallyCopies counts this app's replicas as unknown.
				log.Printf("console: replicas of %s/%s: %v", acct.Sqid, views[i].App, err)
				continue
			}
			recs = append(recs, r...)
		}
		out = s.replicaViewsLogged(rctx, recs)
	}()
	return func() copyReadings {
		defer cancel()
		m, _ := onTime(sweep, rctx.Done(), deadline)
		c, _ := onTime(hub, rctx.Done(), deadline)
		return readings(m, c)
	}
}

// waitingOn is the changes the viewer has not said yes to: the ones that
// need this person.
func waitingOn(pending []PendingChangeView, viewer string) []PendingChangeView {
	var out []PendingChangeView
	for _, pc := range pending {
		if !slices.Contains(pc.Confirms, viewer) {
			out = append(out, pc)
		}
	}
	return out
}

// CanReject is whether the reject door lets the viewer withdraw pc: its
// proposer may, and any owner.
func (p page) CanReject(pc PendingChangeView) bool {
	return p.IsOwner() || pc.Proposer == p.Address
}

// PromoteTo is a promote menu's button for one channel.
func (p page) PromoteTo(ch string) string {
	if ch == p.Detail.liveChannel() {
		return stateCopy["make.live.short"]
	}
	return say("promote.to", "step", ch)
}

// OtherSteps are the channels a version is on besides live, as labels.
func (p page) OtherSteps(on []string) []string {
	var out []string
	for _, ch := range on {
		if ch != p.Detail.liveChannel() {
			out = append(out, stepName(ch))
		}
	}
	return out
}

// IsLive is whether the public gets a version that is on these channels.
func (p page) IsLive(on []string) bool { return slices.Contains(on, p.Detail.liveChannel()) }

// channelsOf is every channel that points at version.
func (v AppView) channelsOf(version string) []string {
	var out []string
	for _, c := range v.Channels {
		if c.Err == "" && c.Version == version {
			out = append(out, c.Name)
		}
	}
	return out
}

// mayPromote is whether the release order lets a version on these channels
// move to ch, by the same rules the promote door applies.
func (v AppView) mayPromote(on []string, ch string) bool {
	from, best := "", -1
	for _, name := range on {
		at := -1
		if v.Pipeline != nil {
			at = v.Pipeline.Index(name)
		} else if rung, ok := release.Rung(name); ok {
			name, at = rung, release.RungIndex(rung)
		}
		if at > best {
			from, best = name, at
		}
	}
	if v.Pipeline != nil {
		return release.PipelinePromotionAllowed(v.Pipeline, from, ch) == nil
	}
	rung, ok := release.Rung(ch)
	return ok && release.PromotionAllowed(from, rung) == nil
}

// promoteMenu is one version's Promote menu: the steps it may take next.
type promoteMenu struct {
	Page    page
	Version string
	To      []string
}

func (p page) PromoteMenu(version string, on []string) promoteMenu {
	m := promoteMenu{Page: p, Version: version}
	for _, ch := range p.PromoteChannels {
		if !slices.Contains(on, ch) && p.canMove(ch) && p.Detail.mayPromote(on, ch) {
			m.To = append(m.To, ch)
		}
	}
	return m
}

// LiveName is liveChannel for the templates.
func (v AppView) LiveName() string { return v.liveChannel() }
