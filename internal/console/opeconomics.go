package console

import (
	"fmt"
	"math"
	"net/url"
)

// Economics in the operator shell (Task 12): the Overview/Accounts tabs
// both economics pages carry under their header, the accounts page's list
// bar, and the tones its status pills wear. Every link keeps the period on
// screen.

// econTabs is the seg-tabs under both economics pages' header: Overview
// (/fleet/economics) and Accounts (/fleet/economics/accounts), current
// marking the page being viewed, each carrying period. Period "mtd" is what
// an absent period already means, so it is left off, as econLinkURL does.
func econTabs(current, period string) opTabs {
	href := func(path string) string {
		if period == "" || period == "mtd" {
			return path
		}
		return path + "?" + url.Values{"period": {period}}.Encode()
	}
	return opTabs{Label: "Economics sections", Items: []opTab{
		{Label: "Overview", Href: href("/fleet/economics"), Current: current == "overview"},
		{Label: "Accounts", Href: href("/fleet/economics/accounts"), Current: current == "accounts"},
	}}
}

// econListBar is the accounts page's one list bar: the search form today's
// page had (its placeholder and its submit text kept), carrying the
// position filter and a non-default period as hidden fields, and a dropdown
// of the position links (All first) labelled with the active one.
func econListBar(q econAccountQuery, pg econAccountsPage) opListBar {
	const action = "/fleet/economics/accounts"
	var hidden [][2]string
	if q.Pos != "" {
		hidden = append(hidden, [2]string{"pos", q.Pos})
	}
	if q.Period != "" && q.Period != "mtd" {
		hidden = append(hidden, [2]string{"period", q.Period})
	}
	f := &opDropdown{Label: "All", Items: []opTab{{Label: "All", Href: pg.AllURL, Current: q.Pos == ""}}}
	word := "All"
	for _, l := range pg.Links {
		label := fmt.Sprintf("%s %d", l.Word, l.Count)
		f.Items = append(f.Items, opTab{Label: label, Href: l.Href, Current: l.Active})
		if l.Active {
			f.Label, word = label, l.Word
		}
	}
	f.Aria = fmt.Sprintf("Filter by free-tier position: %s", word)
	return opListBar{
		Action: action, Query: q.Q, Placeholder: "Filter accounts", Submit: "Filter",
		Hidden: hidden, Filter: f,
	}
}

// freeTierTone is the status pill tone of a free-tier position: "inside"
// (all usage free, no revenue) is the one worth a second look; "paying" is
// good; "partial" and "pooled" are ordinary. economics_accounts.html's
// script carries a twin of the same name for a re-priced row.
func freeTierTone(pos string) string {
	switch pos {
	case "inside":
		return "warning"
	case "paying":
		return "positive"
	}
	return "neutral"
}

// tierTone is the status pill tone of a fleet-pool tier word (tierWord):
// the individually priced tiers apart from the pooled ones, which read as
// nothing to act on.
func tierTone(word string) string {
	switch word {
	case "hosted":
		return "positive"
	case "dedicated":
		return "warning"
	}
	return "neutral"
}

// opFracMeter is op_meter's data for a 0..1 fraction: the fill rounded to
// a whole percent, text beside it, and the text's class.
func opFracMeter(frac float64, text, numClass string) opMeter {
	p := 0
	if !math.IsNaN(frac) && !math.IsInf(frac, 0) {
		p = int(math.Round(frac * 100))
	}
	return opMeter{Percent: p, Text: text, NumClass: numClass}
}
