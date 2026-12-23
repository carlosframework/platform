package console

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/controlname"
)

// deployJourney is a projection of this request's Overview reads. No query
// parameter or stored onboarding flag can turn a release into a first one.
type deployJourney struct {
	Stage, Title, Line                      string
	Name, Suffix, URL                       string
	Open, Manual, Compact, First            bool
	Unavailable, Candidate                  string
	Login, Deploy, Static, Binary, HostHint string
	ChooseHost                              bool
}

// Only the configured origin is eligible for a command. Even a malformed
// configuration must not put shell syntax in a paste box.
var commandOrigin = regexp.MustCompile(`^https?://[a-zA-Z0-9.-]+(:[0-9]+)?$`)

func (s *Server) deploymentGuide(r *http.Request, p *page, recordsOK bool, tallies map[string]*copyTally) deployJourney {
	c := journeyCopy
	v := p.Detail
	acct := p.Account.Sqid
	j := deployJourney{Open: r.URL.Query().Get("guide") == "1", Manual: r.URL.Query().Get("manual") == "1", Name: v.App, Suffix: s.apexHost(acct, "")}
	switch {
	case s.cfg.Releases == nil:
		j.Unavailable = c["unavailable"]
	case !p.CanPromote:
		j.Unavailable = c["unsigned"]
	case !p.ReleasesListed || !recordsOK || v.PipelineErr != "" || v.AccountMismatch():
		j.Unavailable = c["unknown"]
	case !commandOrigin.MatchString(s.cfg.Origin) || !controlname.ValidApp(v.App) || !controlname.ValidAccount(acct):
		j.Unavailable = c["unknown"]
	default:
		for _, ch := range v.Channels {
			if ch.Err != "" || ch.Version == "" {
				j.Unavailable = c["unknown"]
				break
			}
		}
	}
	if j.Unavailable != "" {
		return j
	}

	var routes []RouteView
	for _, rt := range v.Routes {
		if rt.Account == acct && !rt.Platform && !rt.Replica && rt.Kind != "sidecar" {
			routes = append(routes, rt)
		}
	}
	j.Login = fmt.Sprintf(c["login"], s.cfg.Origin)
	j.Deploy = fmt.Sprintf(c["command"], s.cfg.Origin, acct, v.App)
	first := len(p.Versions) == 0 && len(v.Channels) == 0 && len(p.Pending) == 0 && p.ExpiresAt.IsZero()
	for _, rt := range routes {
		if rt.Version != "" || rt.unknown || (rt.Status != "ready" && !settingUp(rt.Status)) {
			first = false
		}
	}
	// A promoted channel without its corresponding listing, or a stale
	// serving observation, must never get the fixed version example.
	j.First = first
	if first && len(routes) <= 1 && p.AppNameURL() == "" {
		j.Stage = "ready"
		j.Compact = len(v.Routes) == 0 && p.Overview.CopiesDesired == 0 && p.Traffic != nil && !p.Traffic.HasData()
	} else if len(p.Versions) > 0 && p.Versions[0].Err == "" && len(v.Channels) == 0 {
		j.Candidate = fmt.Sprintf(c["candidate"], p.Versions[0].Version)
	}
	base := j.Deploy
	if first {
		base += " --version 1"
	}
	switch {
	case len(routes) > 1:
		j.ChooseHost = true
		j.HostHint = c["chooseHost"]
	case len(routes) == 1 && controlname.ValidHostShape(routes[0].Host) && (routes[0].Kind == "" || routes[0].Kind == "instance" || routes[0].Kind == "static"):
		// Record identity, never a public alias or the request Host.
		base += " --host " + routes[0].Host
		j.observe(p, routes[0], tallies, s.now())
	case len(routes) != 0 || j.Suffix == "" || (len(v.Channels) == 0 && v.Pipeline == nil):
		j.HostHint = c["noHost"]
	}
	if j.HostHint == "" {
		// An existing binary instance cannot serve a static artifact,
		// and a static record is not an executable instance.
		if len(routes) == 0 || routes[0].Kind == "static" {
			j.Static = base + " --kind static ./public"
		}
		if len(routes) == 0 || routes[0].Kind == "instance" || routes[0].Kind == "" {
			j.Binary = base + " --kind binary ./app-linux-arm64"
		}
	}
	return j
}

func settingUp(status string) bool {
	switch status {
	case "pending", "creating", "starting", "issuing":
		return true
	}
	return false
}

// A single recent release, a single matching promotion without history,
// and one owned address. More complicated rollouts keep the health view.
func (j *deployJourney) observe(p *page, rt RouteView, tallies map[string]*copyTally, now time.Time) {
	v := p.Detail
	if len(p.Versions) != 1 || len(v.Channels) != 1 || len(p.Pending) > 0 || !p.ExpiresAt.IsZero() || rt.unknown || rt.Moving != "" {
		return
	}
	version, ch := p.Versions[0], v.Channels[0]
	if version.Err != "" || ch.HasHistory || ch.Version != version.Version || rt.Channel != ch.Name || rt.Version != "" && rt.Version != ch.Version {
		return
	}
	age := now.Sub(ch.PromotedAt)
	if age < 0 || age >= 24*time.Hour {
		return
	}
	c := journeyCopy
	if (rt.Kind == "static") != (version.Kind == "static") {
		return
	}
	if settingUp(rt.Status) && rt.Version == "" && age < 15*time.Minute && p.Overview.DomainAttention == 0 && p.Overview.CopiesDesired == 0 {
		j.Compact = p.Traffic != nil && !p.Traffic.HasData()
		j.Stage, j.Title, j.Line = "rising", c["rising"], fmt.Sprintf(c["waiting"], ch.Version)
		return
	}
	if rt.Status != "ready" || p.Overview.Verdict != "ok" || !appIsLive(summarize(*v, p.Account.Sqid), *v, p.Account.Sqid) {
		return
	}
	// A static site's only version is what its address serves, if anything.
	// Asleep on the first version ever is as good as awake: there is no
	// other to wake on.
	if t := tallies[ch.Name]; rt.Kind != "static" && (t == nil || !t.serves(ch.Version) && t.restsOn() != ch.Version) {
		return
	}
	j.Stage, j.Title, j.Line = "live", c["live"], fmt.Sprintf(c["version"], ch.Version)
	if p.StoredRegion.Known && len(p.StoredElsewhere) == 0 {
		j.Line = fmt.Sprintf(c["running"], ch.Version, p.StoredRegion.Text())
	}
	host := shownHost(rt.Host, rt.PublicHost)
	j.URL = "https://" + host
	j.Name, j.Suffix = host, ""
	if suffix, ok := strings.CutPrefix(host, v.App+"."); ok {
		j.Name, j.Suffix = v.App, "."+suffix
	}
}

type guideCommand struct{ ID, Text, Copy, Copied string }

func (page) GuideCommand(id, text string) guideCommand {
	return guideCommand{id, text, journeyCopy["copy"], journeyCopy["copied"]}
}
