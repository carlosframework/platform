package console

import (
	"net/url"
	"strconv"
	"strings"
	"time"
)

// The words for how an app is doing (appstate.go). Each template is approved
// copy with its names filled in; {app}, {v}, {n} and {total} are the app, a
// version and counts.

var stateCopy = map[string]string{
	"list.fine":      "Everything looks good",
	"list.need":      "{n} of {total} apps need you",
	"list.need.one":  "1 of {total} apps needs you",
	"list.need.only": "{app} needs you",
	"list.plain":     "Apps",

	"need.many": "{n} things need you",
	"need.one":  "One thing needs you",

	"copies.live":      "{n} of {total} live copies aren't responding",
	"copies.live.one":  "{n} of {total} live copies isn't responding",
	"copies.live.only": "Its one live copy isn't responding",
	"copies.step.only": "Its one copy on {channel} isn't responding",
	"copies.step":      "{n} of {total} copies on {channel} aren't responding",
	"copies.step.one":  "{n} of {total} copies on {channel} isn't responding",
	"failed":           "It failed to start",
	"open":             "Open {app}",
	"review":           "Review it",

	"lead.copies":    "Not responding",
	"lead.failed":    "Failed to start",
	"lead.cert":      "Certificate failed",
	"lead.dns":       "DNS needs fixing",
	"lead.approval":  "Approval wanted",
	"line.cert.dns":  "{host} can't get one until its DNS is fixed",
	"line.place":     "{hosts}, in {place}",
	"open.running":   "Open Running",
	"open.domains":   "Open Domains",
	"fix.dns":        "Fix the DNS",
	"approval.put":   "{who} asked to put {v} on {channel}.",
	"approval.live":  "{who} asked to put {v} live.",
	"approval.other": "{who} asked to {what}.",
	"approval.one":   "It needs one more yes, by {when}.",
	"approval.many":  "It needs {n} more yeses, by {when}.",

	"running":                "{app} is running {v}",
	"running.any":            "{app} is running",
	"report.all":             "All {total} live copies report {v}.",
	"report.one":             "Its one live copy reports {v}.",
	"report.some":            "{n} of {total} live copies report {v}.",
	"asleep.some":            "{n} asleep.",
	"checked":                "Checked {ago}.",
	"static":                 "Static site",
	"rolling":                "{v} is on its way to live",
	"rolling.rest":           "The rest still report {v}.",
	"down":                   "{n} of {total} copies of {app} aren't responding",
	"down.one":               "{n} of {total} copies of {app} isn't responding",
	"down.host":              "{host} still is.",
	"down.others":            "The others still are.",
	"alldown":                "{app} isn't responding",
	"alldown.line":           "None of its live copies are reporting.",
	"asleep":                 "{app} is asleep on {v}",
	"asleep.any":             "{app} is asleep",
	"asleep.line":            "It wakes when somebody visits.",
	"unknown":                "We can't tell how {app} is doing",
	"unknown.line":           "We haven't had a recent report from it. Open it to check for yourself.",
	"new":                    "{app} has nothing running yet",
	"new.line":               "Send it a first version and it gets its address.",
	"nolive":                 "Nothing is live yet",
	"make.live":              "Make {v} live",
	"watch":                  "Watch the release",
	"logs":                   "See logs",
	"availability":           "See availability",
	"ready":                  "{v} is ready to go live",
	"ready.since":            "On {step} since {when}.",
	"current":                "Live is up to date",
	"settings":               "{app} settings",
	"owner.only":             "Only an account owner can make it live.",
	"now.live":               "{who} put it live {when}",
	"now.promoted":           "{who} promoted it {when}",
	"now.sent":               "{who} sent it {when}",
	"promote.to":             "Promote to {step}",
	"make.live.short":        "Make live",
	"promote":                "Promote",
	"rollback":               "Roll back to {v}",
	"live.now":               "Live now",
	"versions":               "Versions",
	"versions.order":         "Newest first",
	"more":                   "More",
	"steps":                  "Release steps",
	"steps.line":             "The stages a version passes through before it goes live.",
	"tests":                  "Test versions",
	"tests.line":             "Separate copies that run a version you choose, at their own address.",
	"tags":                   "Tags",
	"tags.line":              "Named releases and their notes.",
	"promoted":               "Promoted {when}",
	"sent":                   "Sent {when}",
	"held":                   "goes live in {when}",
	"copies.of":              "{n} of {total} copies",
	"copies.of.one":          "{n} of {total} copy",
	"copies.none":            "No copies",
	"copies.asleep":          "{n} asleep",
	"copies.quiet":           "Not reporting",
	"step.empty":             "Nothing yet",
	"live":                   "Live",
	"test.version":           "Test version {name}",
	"releases":               "Releases",
	"releases.all":           "All releases",
	"live.title":             "Running live",
	"now.title":              "Running now",
	"live.all":               "All copies",
	"lately":                 "Lately",
	"lately.all":             "All activity",
	"views":                  "{n} page views in 7 days",
	"views.one":              "{n} page view in 7 days",
	"views.link":             "Analytics",
	"views.today":            "{n} so far today",
	"views.off":              "We're not counting visits to {app}. Turn on analytics to start.",
	"fact.copies":            "Copies running",
	"fact.copies.of":         "of {total}",
	"fact.domains":           "Domains",
	"fact.domains.ready":     "ready",
	"fact.domains.bad":       "need attention",
	"fact.domains.bad.one":   "needs attention",
	"fact.memory":            "Memory in use",
	"fact.memory.copies":     "{n} copies",
	"fact.memory.copies.one": "{n} copy",
	"fact.db":                "Database",
	"fact.db.disk":           "on disk",
	"fact.none":              "no data right now",
	"batch.line":             "Copies of {app} that change over together on each server.",
	"about":                  "About {app}",
	"region.line":            "Where new copies of {app} start.",
	"icon":                   "Icon",
	"icon.line":              "Shown beside {app} in the console.",
	"icon.auto":              "We use the icon from your site unless you upload one.",
	"icon.found":             "Found on your site {when}",
	"icon.refresh":           "Check again",
	"icon.looking":           "Looking for {app}'s icon. It shows here once we find it.",
	"icon.none":              "No icon yet",
	"icon.set":               "Uploaded {when}",
	"icon.upload":            "Upload",
	"icon.remove":            "Remove",
	"icon.formats":           "PNG, JPEG, GIF, WebP or ICO, up to 512 KB. Square works best.",
	"icon.formats.svg":       "PNG, SVG, JPEG, GIF, WebP or ICO, up to 512 KB. Square works best.",
	"icon.saved":             "Icon saved.",
	"icon.removed":           "Icon removed.",
	"icon.nofile":            "Choose a picture first.",
	"icon.big":               "That file is over 512 KB. Choose a smaller one.",
	"icon.wide":              "That picture is more than 2,048 pixels wide or tall. Choose a smaller one.",
	"icon.unreadable":        "We couldn't read that as a picture. Try a PNG.",
	"icon.nosvg":             "This console can't draw SVG files. Upload a PNG instead.",
	"icon.draw":              "We couldn't draw that SVG just now. Try again, or upload a PNG.",
	"icon.failed":            "The icon wasn't changed. Try again.",
	"icon.audit.set":         "set the icon for {app} ({via})",
	"icon.audit.removed":     "removed the icon for {app} ({via})",
	"account":                "Belongs to",
	"account.line":           "People in this account can see and release {app}.",
	"you":                    "You",
}

// say fills one template. pairs are names and values, "v", "v2".
func say(key string, pairs ...string) string {
	for i := 0; i+1 < len(pairs); i += 2 {
		pairs[i] = "{" + pairs[i] + "}"
	}
	return strings.NewReplacer(pairs...).Replace(stateCopy[key])
}

// sayN picks the template's ".one" form when n is one.
func sayN(key string, n int, pairs ...string) string {
	if n == 1 {
		key += ".one"
	}
	return say(key, append(pairs, "n", strconv.Itoa(n))...)
}

// headAction is a button beside a page's heading: a link, or a promote form
// when Version is set.
type headAction struct {
	Label, Href      string
	Out, Main        bool
	Version, Channel string
}

// pageHead is a page's heading: what is true now, and what to do about it.
type pageHead struct {
	Title, Line string
	Actions     []headAction
}

// needItem is one line of the "needs you" panel. Lead is the app's name on
// the account's list and the kind of problem on the app's own page.
type needItem struct {
	Lead, Line, Label, Href string
	Tone                    string // "bad" or "wait"
	Main                    bool
}

// Say gives a template the words for key, with {app} filled in.
func (p page) Say(key string) string { return say(key, "app", p.AppName) }

// NeedTitle heads the panel.
func (p page) NeedTitle() string { return sayN("need", len(p.Needs)) }

func init() {
	stateCopy["need"] = stateCopy["need.many"]
}

// approvalLine is a proposed release in one or two sentences.
func approvalLine(pc *PendingChangeView, live, viewer string, now time.Time) string {
	who := pc.Proposer
	if who == viewer {
		who = stateCopy["you"]
	}
	var s string
	switch {
	case !pc.Promote || pc.Hotfix:
		s = say("approval.other", "who", who, "what", pc.Summary)
	case pc.Channel == live:
		s = say("approval.live", "who", who, "v", pc.Version)
	default:
		s = say("approval.put", "who", who, "v", pc.Version, "channel", pc.Channel)
	}
	if left := pc.Needed - pc.Confirmed; left == 1 {
		s += " " + say("approval.one", "when", dayAhead(pc.ExpiresAt, now))
	} else if left > 1 {
		s += " " + say("approval.many", "n", strconv.Itoa(left), "when", dayAhead(pc.ExpiresAt, now))
	}
	return s
}

// listNeeds words an app's problems for the account's list.
func listNeeds(app, base, live, viewer string, problems []appProblem, now time.Time) []needItem {
	out := make([]needItem, 0, len(problems))
	for _, p := range problems {
		it := needItem{Lead: app, Tone: "bad", Label: say("open", "app", app), Href: base}
		switch p.Kind {
		case problemApproval:
			it.Tone, it.Main = "wait", true
			it.Line = approvalLine(p.Pending, live, viewer, now)
			it.Label, it.Href = stateCopy["review"], base+"/releases#pending-"+url.PathEscape(p.Pending.ID)
		case problemDomain:
			lead, line := domainWords(p)
			it.Line = lead + ": " + line
		case problemFailed:
			it.Line = stateCopy["failed"]
		default:
			key := "copies.step"
			if p.Live {
				key = "copies.live"
			}
			it.Line = sayN(key, p.Broken, "total", strconv.Itoa(p.Total), "channel", p.Channel)
			if p.Total == 1 {
				it.Line = say(key+".only", "channel", p.Channel)
			}
		}
		out = append(out, it)
	}
	return out
}

// pageNeeds words them for the app's own page, where its name is the heading.
func pageNeeds(base, live, viewer string, problems []appProblem, now time.Time) []needItem {
	out := make([]needItem, 0, len(problems))
	for _, p := range problems {
		it := needItem{Tone: "bad"}
		switch p.Kind {
		case problemApproval:
			it.Tone, it.Main = "wait", true
			it.Lead, it.Line = stateCopy["lead.approval"], approvalLine(p.Pending, live, viewer, now)
			it.Label, it.Href = stateCopy["review"], base+"/releases#pending-"+url.PathEscape(p.Pending.ID)
		case problemDomain:
			it.Lead, it.Line = domainWords(p)
			it.Label, it.Href = stateCopy["open.domains"], base+"/settings/domains"
			if p.FixDNS {
				it.Label = stateCopy["fix.dns"]
			}
		default:
			it.Lead, it.Line = stateCopy["lead.copies"], hostList(p.Hosts)
			if p.Kind == problemFailed {
				it.Lead = stateCopy["lead.failed"]
			}
			if p.Place != "" {
				it.Line = say("line.place", "hosts", it.Line, "place", p.Place)
			}
			it.Label, it.Href = stateCopy["open.running"], base+"/instances"
		}
		out = append(out, it)
	}
	return out
}

func domainWords(p appProblem) (lead, line string) {
	switch {
	case p.CertFailed && p.FixDNS:
		return stateCopy["lead.cert"], say("line.cert.dns", "host", hostList(p.Hosts))
	case p.FixDNS:
		return stateCopy["lead.dns"], hostList(p.Hosts)
	default:
		return stateCopy["lead.cert"], hostList(p.Hosts)
	}
}

// hostList names up to two addresses and counts the rest.
func hostList(hosts []string) string {
	switch n := len(hosts); {
	case n == 0:
		return ""
	case n == 1:
		return hosts[0]
	case n == 2:
		return hosts[0] + " and " + hosts[1]
	default:
		return hosts[0] + ", " + hosts[1] + " and " + strconv.Itoa(n-2) + " more"
	}
}

// appHead is the heading of an app's own page: what its live copies report,
// never what somebody chose for them. state is "ok" only when every copy is
// accounted for; "partial" and "running" are up with copies, or their
// version, unknown.
func appHead(app string, t *copyTally, target ChannelView, now time.Time) (title, line string, state string) {
	if t == nil || !t.Blind && t.Total()+t.Served == 0 {
		return stateCopy["nolive"], "", "none"
	}
	total := t.Total()
	checked := ""
	if !t.Checked.IsZero() {
		checked = say("checked", "ago", agoWords(t.Checked, now))
	}
	versions := names(t.Versions)
	goal := target.Version
	if target.Err != "" {
		goal = ""
	}
	switch {
	case t.Broken() > 0 && t.Broken() == total && !t.Blind:
		return say("alldown", "app", app), stateCopy["alldown.line"], "bad"
	case t.Broken() > 0:
		var still string
		switch {
		case t.Up == 1 && len(t.UpHosts) == 1:
			still = say("down.host", "host", t.UpHosts[0])
		case t.Up > 1 && t.Up+t.Broken() == total && !t.Blind:
			still = stateCopy["down.others"]
		}
		return sayN("down", t.Broken(), "app", app, "total", strconv.Itoa(total)), sentences(still, checked), "bad"
	case total > 0 && t.Asleep == total && !t.Blind:
		title = say("asleep.any", "app", app)
		if v := t.restsOn(); v != "" {
			title = say("asleep", "app", app, "v", v)
		}
		return title, stateCopy["asleep.line"], "asleep"
	case t.Served > 0 && total == 0:
		// Served by the platform: nothing runs, so nothing names a version.
		return say("running.any", "app", app), stateCopy["static"], "running"
	case t.Starting > 0 && t.Up == 0 && goal != "" && now.Sub(target.PromotedAt) < 15*time.Minute:
		return say("rolling", "v", goal), strings.Replace(journeyCopy["waiting"], "%s", goal, 1), "rolling"
	case t.Up == 0:
		return say("unknown", "app", app), stateCopy["unknown.line"], "unknown"
	case len(versions) == 0:
		return say("running.any", "app", app), checked, "running"
	}
	if goal != "" && t.Versions[goal] < t.known() {
		if t.Blind {
			return say("rolling", "v", goal), checked, "rolling"
		}
		line = reportLine(t.Versions[goal], total, goal)
		// The rest are named only when all of them are known.
		if t.known() == total && (len(versions) == 1 || len(versions) == 2 && t.Versions[goal] > 0) {
			for _, v := range versions {
				if v != goal {
					line += " " + say("rolling.rest", "v", v)
				}
			}
		}
		return say("rolling", "v", goal), line, "rolling"
	}
	if t.Blind {
		// A copy nobody listed may run another version.
		return say("running.any", "app", app), checked, "running"
	}
	v := versions[0]
	if len(versions) > 1 {
		return say("running", "app", app, "v", hostList(versions)), checked, "partial"
	}
	state = "ok"
	if t.known()+t.Resting[v] < total {
		state = "partial"
	}
	line = reportLine(t.Versions[v], total, v)
	if t.Asleep > 0 {
		line += " " + say("asleep.some", "n", strconv.Itoa(t.Asleep))
	}
	return say("running", "app", app, "v", v), sentences(line, checked), state
}

func reportLine(n, total int, v string) string {
	switch {
	case n == 1 && total == 1:
		return say("report.one", "v", v)
	case n == total:
		return say("report.all", "total", strconv.Itoa(total), "v", v)
	default:
		return say("report.some", "n", strconv.Itoa(n), "total", strconv.Itoa(total), "v", v)
	}
}

func sum(m map[string]int) int {
	n := 0
	for _, k := range m {
		n += k
	}
	return n
}

// sentences joins the ones that are not empty.
func sentences(s ...string) string {
	var out []string
	for _, x := range s {
		if x != "" {
			out = append(out, x)
		}
	}
	return strings.Join(out, " ")
}

// dayAgo is a past instant as a short label: "today, 09:12 UTC",
// "yesterday", "Friday" within the week, then "2 Dec".
func dayAgo(t, now time.Time) string {
	switch days := dayNumber(now) - dayNumber(t); {
	case t.IsZero():
		return ""
	case days <= 0:
		return "today, " + t.UTC().Format("15:04") + " UTC"
	case days == 1:
		return "yesterday"
	case days < 7:
		return t.UTC().Format("Monday")
	case t.UTC().Year() == now.UTC().Year():
		return t.UTC().Format("2 Jan")
	}
	return t.UTC().Format("2 Jan 2006")
}

// onDay is dayAgo inside a sentence: "today at 09:12 UTC", "on Friday".
func onDay(t, now time.Time) string {
	switch days := dayNumber(now) - dayNumber(t); {
	case t.IsZero():
		return ""
	case days <= 0:
		return "today at " + t.UTC().Format("15:04") + " UTC"
	case days == 1:
		return "yesterday"
	case days < 7:
		return "on " + t.UTC().Format("Monday")
	case t.UTC().Year() == now.UTC().Year():
		return "on " + t.UTC().Format("2 January")
	}
	return "on " + t.UTC().Format("2 January 2006")
}

// dayAhead is a deadline: "today", "tomorrow", a weekday, then the date.
func dayAhead(t, now time.Time) string {
	switch days := dayNumber(t) - dayNumber(now); {
	case days <= 0:
		return "today"
	case days == 1:
		return "tomorrow"
	case days < 7:
		return t.UTC().Format("Monday")
	}
	return t.UTC().Format("2 January")
}

func dayNumber(t time.Time) int64 { return t.Unix() / 86400 }

// ViewsTitle, TodayText and FirstDay are the overview's page-view card: the
// week's count, the part of it from today, and the day the chart starts.
func (l analyticsLive) ViewsTitle() string {
	n := l.Win.Sum.PV
	if n == 1 {
		return say("views.one", "n", "1")
	}
	return say("views", "n", opNumber(int(n)))
}

func (l analyticsLive) TodayText() string {
	if l.Win.Chart == nil {
		return ""
	}
	for _, c := range l.Win.Chart.Cols {
		if c.Partial {
			return say("views.today", "n", opNumber(int(c.Value)))
		}
	}
	return ""
}

func (l analyticsLive) FirstDay() string {
	if l.Win.Chart == nil || len(l.Win.Chart.Cols) == 0 {
		return ""
	}
	t, err := time.Parse("2006-01-02", l.Win.Chart.Cols[0].Date)
	if err != nil {
		return ""
	}
	return t.Format("2 Jan")
}

// Say is page.Say for the card, which the live door also renders alone.
func (l analyticsLive) Say(key string) string { return say(key, "app", l.AppName) }

// DayAgo and WhoIs are an activity line's day and person.
func (page) DayAgo(t time.Time) string { return dayAgo(t, time.Now()) }
func (p page) WhoIs(addr string) string {
	if addr == p.Address {
		return stateCopy["you"]
	}
	return addr
}
