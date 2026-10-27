package console

import (
	"log"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"
)

// People and accounts (/fleet/people, spec 2026-10-25 Part 3): everyone who
// has signed in and every live account, searchable and paged, with how many
// people were active today, this week and this month. SQLite only: no
// bucket read, no remote call.

// peoplePageSize is the rows on one page of either list.
const peoplePageSize = 50

// searchMax is the longest search the page runs, in characters; a longer
// q is cut to it.
const searchMax = 100

// peopleShows is every view of the page, by its show value. The first is
// the default.
var peopleShows = []string{"people", "accounts"}

// peopleQuery is the page's parameters, parsed and clamped.
type peopleQuery struct {
	Show, Q string
	Page    int
}

// parsePeopleQuery reads show, q and page: Show is "people" unless show is
// exactly "accounts"; Q is trimmed and cut at searchMax characters; Page is
// a positive integer, else 1.
func parsePeopleQuery(v url.Values) peopleQuery {
	q := peopleQuery{Show: peopleShows[0], Page: 1}
	if v.Get("show") == "accounts" {
		q.Show = "accounts"
	}
	q.Q = strings.TrimSpace(v.Get("q"))
	if utf8.RuneCountInString(q.Q) > searchMax {
		q.Q = string([]rune(q.Q)[:searchMax])
	}
	if n, err := strconv.Atoi(v.Get("page")); err == nil && n > 0 {
		q.Page = n
	}
	return q
}

// values is the query a link keeps: show when it is not the default, and q
// when there is one. Never page.
func (q peopleQuery) values() url.Values {
	v := url.Values{}
	if q.Show != peopleShows[0] {
		v.Set("show", q.Show)
	}
	if q.Q != "" {
		v.Set("q", q.Q)
	}
	return v
}

// peopleView is the page's data (page.People).
type peopleView struct {
	Query    peopleQuery
	Tabs     opTabs
	Bar      opListBar
	Pager    opPager
	People   []PersonRow
	Accounts []AccountRow
	Total    int
	// Active is the band: today, 7 days, 30 days. A zero Label means the
	// counts could not be read, and the band is left out.
	Active [3]opStat
}

// peopleTabs is the view switch: People and Accounts, the current one
// marked.
func peopleTabs(show string) opTabs {
	return opTabs{Label: "Show", Items: []opTab{
		{Label: "People", Href: "/fleet/people", Current: show == "people"},
		{Label: "Accounts", Href: "/fleet/people?show=accounts", Current: show == "accounts"},
	}}
}

// peopleBar is the search over the current view. It carries show across,
// and its clear link drops q and page.
func peopleBar(q peopleQuery) opListBar {
	b := opListBar{Action: "/fleet/people", Query: q.Q, Placeholder: "Search people by address", ClearHref: "/fleet/people"}
	if q.Show == "accounts" {
		b.Placeholder = "Search accounts by name or ID"
		b.Hidden = [][2]string{{"show", "accounts"}}
		b.ClearHref = "/fleet/people?show=accounts"
	}
	return b
}

// peopleList fills v's list for page and returns the matching total.
func (s *Server) peopleList(v *peopleView, page int) (int, error) {
	offset := (page - 1) * peoplePageSize
	if v.Query.Show == "accounts" {
		rows, total, err := s.store.AccountsPage(v.Query.Q, offset, peoplePageSize)
		v.Accounts = rows
		return total, err
	}
	rows, total, err := s.store.PeoplePage(v.Query.Q, offset, peoplePageSize)
	v.People = rows
	return total, err
}

// handlePeople serves People and accounts, for signed-in operators only,
// behind operatorOnly's 404-to-everyone gate. A page past the last shows
// the last. A failed count leaves the band out; a failed list read is a
// 500, since an empty list would say there is no one.
func (s *Server) handlePeople(w http.ResponseWriter, r *http.Request) {
	addr, raw, ok := s.operatorOnly(w, r)
	if !ok {
		return
	}
	q := parsePeopleQuery(r.URL.Query())
	p := s.opPage(addr, raw, "people")
	v := &peopleView{Query: q, Tabs: peopleTabs(q.Show), Bar: peopleBar(q)}

	if c, err := s.store.OperatorCounts(s.now()); err != nil {
		log.Printf("console: people counts: %v", err)
	} else {
		v.Active = [3]opStat{
			{Label: "Active today", Value: opNumber(c.ActiveToday)},
			{Label: "Active in the last 7 days", Value: opNumber(c.Active7)},
			{Label: "Active in the last 30 days", Value: opNumber(c.Active30)},
		}
	}

	// A page number so large its offset would overflow is past the last
	// page anyway.
	page := min(q.Page, math.MaxInt32)
	total, err := s.peopleList(v, page)
	pages := (total + peoplePageSize - 1) / peoplePageSize
	if err == nil && page > 1 && page > pages {
		page = max(pages, 1)
		total, err = s.peopleList(v, page)
		pages = (total + peoplePageSize - 1) / peoplePageSize
	}
	if err != nil {
		log.Printf("console: people list (%s): %v", q.Show, err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	v.Query.Page, v.Total = page, total
	if pages > 1 {
		v.Pager = opPager{Items: opPages("/fleet/people", q.values(), page, pages)}
	}
	p.People = v
	s.render(w, http.StatusOK, "ops_people", p)
}
