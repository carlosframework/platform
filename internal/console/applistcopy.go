package console

import "strings"

type appListCopy struct {
	Starred, Deployed, Temporary, NotDeployed string
	NotDeployedHelp                           string
	Filter, FilterPlaceholder, NoMatches      string
	Star, Unstar, Expires, Extend             string
	// Analytics is the link on each row; AnalyticsLabel is its screen
	// reader name. {app} in it, Star and Unstar is the app's name.
	Analytics, AnalyticsLabel                    string
	OneDay, SevenDays, ThirtyDays, ExtensionHelp string
	// The count line above the lists. {n} is the count; CountAttentionOne
	// is the singular, with its number written in.
	Summary, CountAttentionOne, CountAttentionMany string
	CountUnknown, CountDeployed, CountNotDeployed  string
	// ExpiresOn sits after a temporary app's address; {time} is the
	// expiry, rendered as a <time> element between the two halves.
	ExpiresOn string
}

// AnalyticsFor, StarFor and UnstarFor are the screen reader names for one
// app's row: the copy with {app} replaced.
func (c appListCopy) AnalyticsFor(app string) string {
	return strings.ReplaceAll(c.AnalyticsLabel, "{app}", app)
}
func (c appListCopy) StarFor(app string) string   { return strings.ReplaceAll(c.Star, "{app}", app) }
func (c appListCopy) UnstarFor(app string) string { return strings.ReplaceAll(c.Unstar, "{app}", app) }

// ExpiresBefore and ExpiresAfter are ExpiresOn either side of {time}.
func (c appListCopy) ExpiresBefore() string { b, _, _ := strings.Cut(c.ExpiresOn, "{time}"); return b }
func (c appListCopy) ExpiresAfter() string  { _, a, _ := strings.Cut(c.ExpiresOn, "{time}"); return a }

var approvedAppListCopy = appListCopy{
	Starred:            "Starred",
	Deployed:           "Deployed",
	Temporary:          "Temporary apps",
	NotDeployed:        "Not deployed yet",
	NotDeployedHelp:    "Open one to see how to deploy it.",
	Filter:             "Filter apps",
	FilterPlaceholder:  "By name or hostname",
	NoMatches:          "No apps match your filter.",
	Star:               "Star {app}",
	Unstar:             "Unstar {app}",
	Analytics:          "Analytics",
	AnalyticsLabel:     "Analytics for {app}",
	Expires:            "Expires",
	Extend:             "Extend expiry",
	OneDay:             "1 day",
	SevenDays:          "7 days",
	ThirtyDays:         "30 days",
	ExtensionHelp:      "Adds time to the current expiry, up to 30 days from now.",
	Summary:            "App status",
	CountAttentionOne:  "1 needs attention",
	CountAttentionMany: "{n} need attention",
	CountUnknown:       "{n} not reporting",
	CountDeployed:      "{n} deployed",
	CountNotDeployed:   "{n} not deployed",
	ExpiresOn:          "expires {time}",
}
