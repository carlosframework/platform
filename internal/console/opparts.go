package console

import (
	"net/url"
	"strconv"
)

// The data of the operator pages' partials (templates/opparts.html), each a
// port of one Rastrillo v0.29.0 ui/partials/<name>.html. Rastrillo's partials
// take a dict and format numbers through its localizer; the console's take
// these structs and preformatted strings (opNumber).

// opHeader is op_page_header's data: the page's <h1> and one quiet line.
type opHeader struct{ Title, Sub string }

// opPill is op_status's data. Tone is "neutral" (the default), "positive",
// "warning" or "negative"; the label is always the visible word.
type opPill struct{ Label, Tone string }

// opStat is op_stat's data: one reading in an rst-stats band. Value is
// preformatted; Delta carries its own sign; Tone colours the delta and is
// the caller's call, never derived from the sign. Href, when set, makes
// the whole cell one link there, with Link its word after the note; Flag
// is a word shown as a status after the note (the Dashboard's billing
// tile in test mode).
type opStat struct {
	Label, Value, Delta, Tone, Note string
	Lead                            bool
	Href, Link, Flag                string
	// Warn puts the value in the warning tone (.tile-warn), for a count
	// that is a problem when above zero (/fleet/backups' failed tests).
	Warn bool
}

// opEmpty is op_empty's data: an optional <h2> and one sentence. The
// operator pages' empty states have no call to action.
type opEmpty struct{ Title, Body string }

// opMeter is op_meter's data: a fill clamped to 0..100 beside its text.
// NumClass, when set, is a class on the text, for a page script that
// rewrites it in place (economics.html's js-util-pct).
type opMeter struct {
	Percent        int
	Text, NumClass string
}

// opTab is one link of a tab strip or a dropdown.
type opTab struct {
	Label, Href string
	Current     bool
}

// opTabs is op_seg_tabs's data: the nav's accessible name and its links.
type opTabs struct {
	Label string
	Items []opTab
}

// opDropdown is op_dropdown's data: the summary's text, an accessible name
// when that text alone is not one, and the links.
type opDropdown struct {
	Label, Aria string
	Items       []opTab
}

// opListBar is op_list_bar's data: a GET search form (Action, the current
// Query, the field's Placeholder, the Hidden pairs carried across) and an
// optional filter dropdown. ClearHref, when set, is where the search's clear
// link goes; otherwise Clear computes it. Submit is the visually hidden
// submit button's text, "Search" when empty.
type opListBar struct {
	Action, Query, Placeholder, ClearHref, Submit string
	Hidden                                        [][2]string
	Filter                                        *opDropdown
}

// Clear is where the search's clear link goes: ClearHref, or Action with
// every Hidden pair but q, as Rastrillo's searchClear computes it.
func (b opListBar) Clear() string {
	if b.ClearHref != "" {
		return b.ClearHref
	}
	q := url.Values{}
	for _, h := range b.Hidden {
		if h[0] != "q" {
			q.Add(h[0], h[1])
		}
	}
	if enc := q.Encode(); enc != "" {
		return b.Action + "?" + enc
	}
	return b.Action
}

// opPageItem is one control of a pager: a page link, the current page, a
// disabled step, or the gap between runs of pages.
type opPageItem struct {
	Label, Href            string
	Current, Disabled, Gap bool
}

// opPager is op_pagination's data.
type opPager struct {
	Label string
	Items []opPageItem
}

// opPages is a pager's items for page of pages: the first and last pages,
// the current page and two either side, and a gap between runs. Each link
// is path with q and page=<n>; page 1 carries no page parameter.
func opPages(path string, q url.Values, page, pages int) []opPageItem {
	if pages < 1 {
		return nil
	}
	page = min(max(page, 1), pages)
	var out []opPageItem
	last := 0
	for n := 1; n <= pages; n++ {
		if n != 1 && n != pages && (n < page-2 || n > page+2) {
			continue
		}
		if last != 0 && n > last+1 {
			out = append(out, opPageItem{Gap: true})
		}
		out = append(out, opPageItem{Label: opNumber(n), Href: opPageHref(path, q, n), Current: n == page})
		last = n
	}
	return out
}

func opPageHref(path string, q url.Values, n int) string {
	v := url.Values{}
	for k, vs := range q {
		if k != "page" {
			v[k] = append([]string(nil), vs...)
		}
	}
	if n > 1 {
		v.Set("page", strconv.Itoa(n))
	}
	if enc := v.Encode(); enc != "" {
		return path + "?" + enc
	}
	return path
}

// opNumber is n with commas between thousands: 1,214. It is the template
// func opnum, standing in for Rastrillo's locale-aware number.
func opNumber(n int) string {
	s := strconv.Itoa(n)
	sign := ""
	if n < 0 {
		sign, s = "-", s[1:]
	}
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return sign + s
}
