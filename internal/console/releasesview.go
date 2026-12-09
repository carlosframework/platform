package console

import (
	"strings"
	"time"
)

// releasesview.go marks the Releases tab's Versions rows with what they are
// to the app right now (#1776): which build each channel serves, which one it
// served before (the build Roll back lands on), and which one a pending
// proposal would make live. Display only: every door the row's buttons post
// to re-reads the pointer and decides for itself.

// decorateVersions sets LiveOn, Live, Previous, Proposed, LabelRepeats and
// Built on each row, and reports whether the page holds more than one release
// kind (the Kind column shows only then).
//
// oneChannel is a one-channel app's declared channel (AppView.OneChannelName),
// "" on an app with several. On a one-channel app only that channel marks a
// row: its Make live posts to that channel and nowhere else, so a canary/*
// serving another build must neither mark that row Live (which drops its
// Make live) nor lend it a Before (liveNowTargets filters the same way).
//
// Previous is marked only on a one-channel app: with several channels "the
// build before" is per channel, and the Live now table already shows it
// beside each channel's Roll back.
func decorateVersions(rows []VersionView, channels []ChannelView, oneChannel string, pending []PendingChangeView) (showKind bool) {
	live := map[string][]string{}
	previous := map[string]bool{}
	for _, ch := range channels {
		if ch.Err != "" || ch.Version == "" || (oneChannel != "" && ch.Name != oneChannel) {
			continue
		}
		live[ch.Version] = append(live[ch.Version], ch.Name)
		if oneChannel != "" && ch.Previous != "" {
			previous[ch.Previous] = true
		}
	}
	proposed := map[string]bool{}
	for _, pc := range pending {
		if pc.Promote && pc.Version != "" && (oneChannel == "" || pc.Channel == oneChannel) {
			proposed[pc.Version] = true
		}
	}
	kinds := map[string]bool{}
	for i := range rows {
		v := &rows[i]
		v.LiveOn = live[v.Version]
		v.Live = len(v.LiveOn) > 0
		v.Previous = !v.Live && previous[v.Version]
		v.Proposed = !v.Live && proposed[v.Version]
		v.LabelRepeats = labelRepeatsVersion(v.Label, v.Version)
		if t, err := time.Parse(time.RFC3339, v.BuiltAt); err == nil {
			v.Built = t
		}
		if v.Err == "" && v.Kind != "" {
			kinds[v.Kind] = true
		}
	}
	return len(kinds) > 1
}

// labelRepeatsVersion is whether a release's label says nothing the version
// does not: "commit dc6cbf47" beside dc6cbf47-jit, or the version itself.
// The commit hash must be at least seven characters, so a short label such
// as "v" or "fix" is never taken for a repeat.
func labelRepeatsVersion(label, version string) bool {
	// No case folding (identity_foldguard_test.go): a commit hash is lower
	// case as git prints it, and a label in other case is not a repeat.
	l := strings.TrimSpace(label)
	for _, prefix := range []string{"commit ", "Commit "} {
		l = strings.TrimPrefix(l, prefix)
	}
	l = strings.TrimSpace(l)
	v := version
	if l == "" {
		return false
	}
	if l == v {
		return true
	}
	return len(l) >= 7 && strings.HasPrefix(v, l)
}

// AgoWords and InWords are the Releases tab's times in words for the
// templates, "3 hours ago" and "7 days", called as {{$.AgoWords .Built}}
// (methods rather than template funcs keep them beside their helpers).
func (page) AgoWords(t time.Time) string { return agoWords(t, time.Now()) }
func (page) InWords(t time.Time) string  { return inWords(t, time.Now()) }

// agoWords is a past instant the way the Releases tab reads it (#1776):
// "just now", "20 minutes ago", "3 hours ago", "yesterday", then the date
// ("4 Dec", with the year once it is not this year's). The exact UTC time
// goes in the element's title beside it. A zero time is unknown: "—".
func agoWords(t, now time.Time) string {
	if t.IsZero() {
		return "—"
	}
	d := now.Sub(t)
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return span(d/time.Minute, "minute") + " ago"
	case d < 24*time.Hour:
		return span(d/time.Hour, "hour") + " ago"
	}
	tu, nu := t.UTC(), now.UTC()
	if y := nu.AddDate(0, 0, -1); tu.Year() == y.Year() && tu.YearDay() == y.YearDay() {
		return "yesterday"
	}
	if tu.Year() == nu.Year() {
		return tu.Format("2 Jan")
	}
	return tu.Format("2 Jan 2006")
}

// inWords is a future instant as a span from now: "45 minutes", "30 hours",
// "7 days" (whole days from two days out, rounded to the nearest). Past or
// zero is "less than a minute": the moment is here, and the door that acts
// on it decides what that means.
func inWords(t, now time.Time) string {
	d := t.Sub(now)
	switch {
	case t.IsZero() || d < time.Minute:
		return "less than a minute"
	case d < time.Hour:
		return span(d/time.Minute, "minute")
	case d < 48*time.Hour:
		return span(d/time.Hour, "hour")
	}
	return span((d+12*time.Hour)/(24*time.Hour), "day")
}

// span is n units in words ("1 hour", "3 hours"), through analytics' plural.
func span(n time.Duration, unit string) string { return plural(int64(n), unit, unit+"s") }
