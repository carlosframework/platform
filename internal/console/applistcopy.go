package console

import "strings"

type appListCopy struct {
	Starred, Deployed, Temporary, NotDeployed string
	Filter, NoMatches                         string
	Star, Unstar, Expires, Extend             string
	// {app} in Star and Unstar is the app's name.
	OneDay, SevenDays, ThirtyDays, ExtensionHelp string
	// The count line under the heading. {n} is the count.
	CountUnknown, CountDeployed, CountNotDeployed string
	// Empty is an app's line before it has an address, Keep the button that
	// makes a temporary app permanent, New the button that creates one.
	Empty, Keep, New string
	// ExpiresOn sits after a temporary app's address; {time} is the
	// expiry, rendered as a <time> element between the two halves.
	ExpiresOn string
}

// StarFor and UnstarFor are the screen reader names for one app's row: the
// copy with {app} replaced.
func (c appListCopy) StarFor(app string) string   { return strings.ReplaceAll(c.Star, "{app}", app) }
func (c appListCopy) UnstarFor(app string) string { return strings.ReplaceAll(c.Unstar, "{app}", app) }

// ExpiresBefore and ExpiresAfter are ExpiresOn either side of {time}.
func (c appListCopy) ExpiresBefore() string { b, _, _ := strings.Cut(c.ExpiresOn, "{time}"); return b }
func (c appListCopy) ExpiresAfter() string  { _, a, _ := strings.Cut(c.ExpiresOn, "{time}"); return a }

var approvedAppListCopy = appListCopy{
	Starred:          "Starred",
	Deployed:         "Deployed",
	Temporary:        "Temporary apps",
	NotDeployed:      "Not deployed yet",
	Filter:           "Find an app",
	NoMatches:        "No apps match your filter.",
	Star:             "Star {app}",
	Unstar:           "Unstar {app}",
	Expires:          "Expires",
	Extend:           "Extend expiry",
	OneDay:           "1 day",
	SevenDays:        "7 days",
	ThirtyDays:       "30 days",
	ExtensionHelp:    "Adds time to the current expiry, up to 30 days from now.",
	CountUnknown:     "{n} not reporting",
	CountDeployed:    "{n} deployed",
	CountNotDeployed: "{n} not deployed yet",
	ExpiresOn:        "expires {time}",
	Empty:            "Open it to see how to deploy it",
	Keep:             "Keep it",
	New:              "New app",
}
