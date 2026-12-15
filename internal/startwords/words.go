// Package startwords holds what an owner reads when an instance that was
// tied or moved to a box is refused a start for want of its database
// (#1969), and what they can do about it. One home, so the instances list
// and the instance page say the same thing.
//
// A leaf: it imports nothing of this repo's.
package startwords

import (
	"fmt"
	"strings"
)

// The reasons of a refused start. The first three are the box's
// (activator.StartRefusal); NotListed is the console's, for an instance
// whose box refuses more instances than its report holds.
const (
	NoSavedCopy  = "no_saved_copy"
	SetAside     = "set_aside"
	UnusableCopy = "unusable_copy"
	NotListed    = "not_listed"
)

// Facts is what the advice is made of, as the console knows it. Version is
// the channel's current release, "" when it could not be read.
type Facts struct {
	App     string `json:"app"`
	Host    string `json:"host"` // the one commands take
	Shown   string `json:"-"`    // the address the reader knows it by, "" for Host
	Channel string `json:"channel"`
	Version string `json:"version,omitempty"`
	// Stateless: that release already says it keeps no database.
	Stateless bool `json:"stateless,omitempty"`
	// Path is the channels a release is promoted through to reach Channel,
	// Channel last.
	Path []string `json:"path,omitempty"`
	// Pin is the version the instance is pinned to; Held says it does not
	// take its channel's next release by itself.
	Pin  string `json:"pin,omitempty"`
	Held bool   `json:"held,omitempty"`
	// Untied is the app's instances that no box is named for on a fleet with
	// two or more boxes: the console takes no release without a database
	// while there is one.
	Untied []string `json:"untied,omitempty"`
}

// Short is the one-line reason, or "" for a word this build does not know.
func Short(reason string) string {
	switch reason {
	case NoSavedCopy:
		return "won't start: no saved copy of its database"
	case SetAside:
		return "won't start: no saved copy of its database. an older copy is set aside on its box"
	case UnusableCopy:
		return "won't start: the saved copy of its database can't be restored"
	case NotListed:
		return "may not be starting: its box is refusing more instances than it can list"
	}
	return ""
}

// Step is one thing to do, and the commands that do it.
type Step struct {
	Text     string
	Commands []string
}

// Advice is why an instance does not start and what its owner can do.
type Advice struct {
	Heading string // on the instance's page
	Why     string
	Choice  string
	Steps   []Step
	Support string
}

const (
	headingRefused   = "This instance won't start"
	headingNotListed = "This instance may not be starting"

	whyNoSavedCopy  = "%s was tied or moved to a box, and there is no saved copy of its database to start it from. The platform won't start it with an empty database, because it can't tell whether the app had data."
	whySetAside     = "%s was tied or moved to a box, and there is no saved copy of its database to start it from. An older copy is set aside on its box. It may hold data or be empty."
	whyUnusableCopy = "%s was tied or moved to a box, and the saved copy of its database can't be restored."
	whyNotListed    = "The box that runs %s is refusing to start more instances than it can list, and this may be one of them. Open its address to see whether it starts."

	choiceStateless = "If the app keeps nothing on its box, no database and no files, ship its current release again with --stateless. Nothing is rebuilt. Every instance of the app on %s gets this release, so do this only if none of them keeps anything."
	choiceReady     = "The current release on %s is already marked as keeping no database, so the instance starts the next time someone opens it."
	choiceReadyOnce = "The current release on %s is already marked as keeping no database. Once this instance takes it, it starts the next time someone opens it."

	support = "If the app keeps a database, or you are not sure, change nothing and contact support. If your own organization runs this platform, ask the people who run it."
)

// For is the advice for reason, about the instance f describes. ok is false
// for a reason this build does not know.
func For(reason string, f Facts) (a Advice, ok bool) {
	why := map[string]string{NoSavedCopy: whyNoSavedCopy, SetAside: whySetAside, UnusableCopy: whyUnusableCopy, NotListed: whyNotListed}[reason]
	if why == "" {
		return Advice{}, false
	}
	shown := f.Shown
	if shown == "" {
		shown = f.Host
	}
	a.Why = fmt.Sprintf(why, shown)
	if reason == NotListed {
		a.Heading = headingNotListed
		return a, true
	}
	a.Heading = headingRefused
	a.Support = support
	if f.Stateless {
		a.Choice = fmt.Sprintf(choiceReady, f.Channel)
		if a.Steps = f.follow(f.Version); len(a.Steps) > 0 {
			a.Choice = fmt.Sprintf(choiceReadyOnce, f.Channel)
		}
		return a, true
	}
	path := f.Path
	if len(path) == 0 {
		path = []string{f.Channel}
	}
	a.Choice = fmt.Sprintf(choiceStateless, strings.Join(path, ", "))
	if f.Version == "" {
		return a, true
	}
	if len(f.Untied) > 0 {
		s := Step{Text: "Tie the app's other instances to the boxes that run them. Run each command to see the box, then again with --box to tie the instance."}
		for _, h := range f.Untied {
			s.Commands = append(s.Commands, "carlos instances label --app "+f.App+" "+h)
		}
		a.Steps = append(a.Steps, s)
	}
	next := f.Version + "-stateless"
	a.Steps = append(a.Steps, Step{Text: "Ship the release again as one that keeps no database.", Commands: []string{
		"carlos releases pull " + f.Version + " --app " + f.App + " --out " + f.Version,
		"carlos ship --from-release " + f.Version + " --app " + f.App + " --version " + next + " --stateless",
	}})
	up := Step{Text: "Promote it."}
	if len(path) > 1 {
		up.Text = "Promote it through " + strings.Join(path, ", ") + ", in that order."
	}
	for _, c := range path {
		up.Commands = append(up.Commands, "carlos promote --app "+f.App+" "+next+" "+c)
	}
	a.Steps = append(a.Steps, up)
	a.Steps = append(a.Steps, f.follow(next)...)
	return a, true
}

// follow is what a pinned or held instance needs before it takes version.
func (f Facts) follow(version string) []Step {
	switch {
	case f.Pin != "" && f.Pin != version:
		return []Step{{Text: "This instance is pinned to " + f.Pin + ". Pin it to the new version.",
			Commands: []string{"carlos instances set " + f.Host + " --app " + f.App + " --pin " + version}}}
	case f.Pin == "" && f.Held:
		return []Step{{Text: "This instance does not update by itself. Update it.",
			Commands: []string{"carlos instances update " + f.Host + " --app " + f.App}}}
	}
	return nil
}
