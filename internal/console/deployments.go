package console

import (
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

type deploymentTarget struct {
	Channel    string
	Target     string
	TargetErr  string
	HasHistory bool
	// Previous, PromotedAt and Actor come from the channel's pointer
	// (ChannelView): the build before this one, which Roll back lands on,
	// and when and by whom Target went live. Actor is ChannelView.PromotedBy,
	// "" when the pointer does not record who made that write (a rollback).
	Previous   string
	PromotedAt time.Time
	Actor      string
	Total      int
	Unknown    int
	Versions   []deploymentObservedVersion
	// Regions counts the target's instances by region label (RC-20).
	Regions []regionCount
}
type deploymentObservedVersion struct {
	Version string
	Count   int
}
type deploymentsCopyStrings struct{ Title, NoTarget, Target, Observed, NoChannels string }

var deploymentsCopy = deploymentsCopyStrings{
	Title:      "Releases",
	NoTarget:   "Nothing published yet",
	Target:     "Live",
	Observed:   "Running",
	NoChannels: "Nothing is live yet. Ship your first version with the commands under Versions.",
}

func (p page) DeploymentsCopy() deploymentsCopyStrings { return deploymentsCopy }

func assembleDeploymentTargets(view *AppView, account string) []deploymentTarget {
	groups := map[string]*deploymentTarget{}
	for _, ch := range view.Channels {
		groups[ch.Name] = &deploymentTarget{Channel: ch.Name, Target: ch.Version, TargetErr: ch.Err, HasHistory: ch.HasHistory,
			Previous: ch.Previous, PromotedAt: ch.PromotedAt, Actor: ch.PromotedBy}
	}
	versions := map[string]map[string]int{}
	regions := map[string]map[string]int{}
	for _, rt := range view.Routes {
		if rt.Account != account || rt.Platform {
			continue
		}
		ch := rt.Channel
		if ch == "" {
			ch = "stable"
		}
		if groups[ch] == nil {
			groups[ch] = &deploymentTarget{Channel: ch}
		}
		group := groups[ch]
		group.Total++
		if rt.Region.Text != "" {
			if regions[ch] == nil {
				regions[ch] = map[string]int{}
			}
			regions[ch][rt.Region.Text]++
		}
		if (rt.Kind != "" && rt.Kind != "instance") || rt.Version == "" {
			group.Unknown++
			continue
		}
		if versions[ch] == nil {
			versions[ch] = map[string]int{}
		}
		versions[ch][rt.Version]++
	}
	var names []string
	for name := range groups {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]deploymentTarget, 0, len(names))
	for _, name := range names {
		group := groups[name]
		var vs []string
		for v := range versions[name] {
			vs = append(vs, v)
		}
		sort.Strings(vs)
		for _, v := range vs {
			group.Versions = append(group.Versions, deploymentObservedVersion{Version: v, Count: versions[name][v]})
		}
		group.Regions = sortedCounts(regions[name])
		out = append(out, *group)
	}
	return out
}

// RegionsText is RC-20: "3 in Dublin (IE)", joined with ", ", "" with none.
func (d deploymentTarget) RegionsText() string {
	parts := make([]string, 0, len(d.Regions))
	for _, c := range d.Regions {
		parts = append(parts, c.InLine())
	}
	return strings.Join(parts, regionLabelCopy.CountJoin)
}

// liveNowTargets is the Releases page's Live now rows. A one-channel app
// shows only the channel its pipeline declares: canary/* has its own fold,
// and the page names no other channel.
func liveNowTargets(view *AppView, targets []deploymentTarget) []deploymentTarget {
	if !view.OneChannelPipeline() {
		return targets
	}
	declared := make(map[string]bool, len(view.Pipeline.Channels))
	for _, c := range view.Pipeline.Channels {
		declared[c.Name] = true
	}
	var out []deploymentTarget
	for _, t := range targets {
		if declared[t.Channel] {
			out = append(out, t)
		}
	}
	return out
}

// maxVersionsPage bounds ?page= on the Releases tab.
const maxVersionsPage = 1000

// versionsPageParam is the Releases tab's ?page=: an integer in [1,
// maxVersionsPage], and 1 for anything else.
func versionsPageParam(r *http.Request) int {
	n, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil || n < 1 || n > maxVersionsPage {
		return 1
	}
	return n
}

// VersionsNewerPage and VersionsOlderPage are the Versions pager's targets
// on either side of the page shown.
func (p page) VersionsNewerPage() int { return p.VersionsPageNum - 1 }
func (p page) VersionsOlderPage() int { return p.VersionsPageNum + 1 }

// VersionsOlderLink reports whether the pager links an older page: there is
// one, and ?page= accepts it (versionsPageParam reads a page past
// maxVersionsPage as page 1).
func (p page) VersionsOlderLink() bool {
	return p.VersionsMore && p.VersionsPageNum < maxVersionsPage
}

// releaseBackTab is where a release mutation's redirect lands: the Releases
// tab, or "" for the Overview. "deployments" is the retired tab's value, kept
// so a form rendered before the redirect landed still comes back here.
func releaseBackTab(r *http.Request) string {
	switch r.FormValue("back") {
	case "releases", "deployments":
		return "releases"
	}
	return ""
}
