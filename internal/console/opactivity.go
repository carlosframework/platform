package console

import (
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Activity (/fleet/activity, spec 2026-10-25 Part 3): every audit row on the
// platform, newest first, filtered by kind, by account and by person (who),
// fifty to a page
// with Newest and Older links keyed on the row id. SQLite only: no bucket
// read, no remote call.

// feedPageSize is the rows on one page of the feed.
const feedPageSize = 50

// feedKind is one choice of the kind filter: its query value, its label,
// and the actions it keeps (or, when Exclude, the actions it drops).
type feedKind struct {
	Key, Label string
	Actions    []string
	Exclude    bool
}

// feedKinds is every kind, in the dropdown's order. The first is the
// default; "other" is every action the named kinds hold.
var feedKinds = []feedKind{
	{Key: "all", Label: "Everything"},
	{Key: "deploys", Label: "Deploys", Actions: deployActions},
	{Key: "signins", Label: "Sign-ins", Actions: []string{auditSignin, auditFirstSignin}},
	{Key: "accounts", Label: "Accounts and invites", Actions: []string{
		auditInviteSent, auditInviteAccepted, auditAccountCreated, auditAccountDeleted}},
	{Key: "other", Label: "Other changes", Actions: feedNamedActions(), Exclude: true},
}

// feedNamedActions is every action the deploys, sign-ins and accounts kinds
// keep: what "other" leaves out.
func feedNamedActions() []string {
	out := append([]string(nil), deployActions...)
	return append(out, accountAuditActions...)
}

// feedKindOf is the kind with that key, or the first (everything).
func feedKindOf(key string) feedKind {
	for _, k := range feedKinds {
		if k.Key == key {
			return k
		}
	}
	return feedKinds[0]
}

// filter is the store filter for kind k, every account.
func (k feedKind) filter() ActivityFilter {
	if k.Exclude {
		return ActivityFilter{Exclude: k.Actions}
	}
	return ActivityFilter{Actions: k.Actions}
}

// feedQuery is the page's parameters, parsed and clamped. Account is the
// sqid as given and Who the address as given; the handler resolves each.
type feedQuery struct {
	Kind, Account, Who string
	Before             int64
}

// parseFeedQuery reads kind, account, who and before: an unknown kind is
// "all"; before is a positive integer, else 0; account and who are kept as
// text, who trimmed.
func parseFeedQuery(v url.Values) feedQuery {
	q := feedQuery{Kind: feedKindOf(v.Get("kind")).Key, Account: v.Get("account"), Who: strings.TrimSpace(v.Get("who"))}
	if n, err := strconv.ParseInt(v.Get("before"), 10, 64); err == nil && n > 0 {
		q.Before = n
	}
	return q
}

// href is the feed's URL with q's kind (unless it is the default, or ""),
// account and who (each when set), and before when it is positive.
func (q feedQuery) href() string {
	v := url.Values{}
	if q.Kind != "" && q.Kind != feedKinds[0].Key {
		v.Set("kind", q.Kind)
	}
	if q.Account != "" {
		v.Set("account", q.Account)
	}
	if q.Who != "" {
		v.Set("who", q.Who)
	}
	if q.Before > 0 {
		v.Set("before", strconv.FormatInt(q.Before, 10))
	}
	if enc := v.Encode(); enc != "" {
		return "/fleet/activity?" + enc
	}
	return "/fleet/activity"
}

// AccountHref is the feed of one account, keeping the kind and the person:
// where a row's account name links.
func (q feedQuery) AccountHref(sqid string) string {
	return feedQuery{Kind: q.Kind, Account: sqid, Who: q.Who}.href()
}

// ClearAccountHref is the feed without the account filter, keeping the kind
// and the person.
func (q feedQuery) ClearAccountHref() string {
	return feedQuery{Kind: q.Kind, Who: q.Who}.href()
}

// ClearWhoHref is the feed without the person filter, keeping the kind and
// the account.
func (q feedQuery) ClearWhoHref() string {
	return feedQuery{Kind: q.Kind, Account: q.Account}.href()
}

// first is q on its first page: before dropped.
func (q feedQuery) first() feedQuery {
	q.Before = 0
	return q
}

// feedView is the page's data (page.Feed). AccountName is the filter line's
// name when an account filter is on: the account's name, or the sqid as
// given when no account has it. AccountDeleted marks a deleted account.
// Who is the person line's address when a person filter is on: the
// person's stored address, or the address as given, lower-cased, when no
// one has it; WhoHref is their page, "" when no one has it.
type feedView struct {
	Query          feedQuery
	Kind           opDropdown
	AccountName    string
	AccountDeleted bool
	Who, WhoHref   string
	// Entries is the page's rows as lines: ship and promote merged, then
	// bursts folded (opactivity_group.go), in the rows' order.
	Entries []activityEntry
	Pager   opPager
}

// feedDropdown is the kind filter: the current kind as its label, each
// kind's link keeping the account and the person and dropping before.
func feedDropdown(q feedQuery) opDropdown {
	cur := feedKindOf(q.Kind)
	d := opDropdown{Label: cur.Label, Aria: fmt.Sprintf("Filter by kind: %s", cur.Label)}
	for _, k := range feedKinds {
		d.Items = append(d.Items, opTab{Label: k.Label, Href: feedQuery{Kind: k.Key, Account: q.Account, Who: q.Who}.href(), Current: k.Key == cur.Key})
	}
	return d
}

// handleActivity serves Activity, for signed-in operators only, behind
// operatorOnly's 404-to-everyone gate. It reads one row past the page to
// know whether Older exists. The filters narrow the rows read; the page's
// rows are then merged and folded for display (opactivity_group.go). The account filter is resolved whatever the
// account's deleted_at (OperatorAccountBySqid), so a deleted account's
// history stays reachable from its links; a sqid with no row shows nothing.
// The person filter is resolved as the person page resolves its address
// (operatorPersonNamed); an address no one has is matched lower-cased, and
// finds whatever rows that address made. A failed read is a 500, since an
// empty feed would say nothing happened.
func (s *Server) handleActivity(w http.ResponseWriter, r *http.Request) {
	addr, raw, ok := s.operatorOnly(w, r)
	if !ok {
		return
	}
	q := parseFeedQuery(r.URL.Query())
	p := s.opPage(addr, raw, "activity")

	// The person first: every link the page builds carries the address as
	// resolved, whatever case it was typed in.
	var actor, whoHref string
	if q.Who != "" {
		person, err := s.operatorPersonNamed(q.Who)
		if err != nil {
			log.Printf("console: activity person %q: %v", q.Who, err)
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}
		actor = opCanonicalAddress(q.Who)
		if person != nil {
			actor, whoHref = person.Address, opPersonPath(person.Address)
		}
		q.Who = actor
	}
	v := &feedView{Query: q, Kind: feedDropdown(q), Who: actor, WhoHref: whoHref}

	f := feedKindOf(q.Kind).filter()
	f.Actor = actor
	if q.Account != "" {
		a, err := s.store.OperatorAccountBySqid(q.Account)
		if err != nil {
			log.Printf("console: activity account %q: %v", q.Account, err)
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}
		if a == nil {
			f.AccountID, v.AccountName = -1, q.Account
		} else {
			f.AccountID, v.AccountName, v.AccountDeleted = a.ID, a.Name, a.Deleted
		}
	}

	rows, err := s.store.ActivityFeed(f, q.Before, feedPageSize+1)
	if err != nil {
		log.Printf("console: activity feed (%s): %v", q.Kind, err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	older := len(rows) > feedPageSize
	if older {
		rows = rows[:feedPageSize]
	}
	// Merging and folding work within the page; the cursor below is the
	// last stored row read, so paging is the same whatever they fold.
	v.Entries = foldBursts(mergeShipPromote(rows))
	if q.Before > 0 {
		v.Pager.Items = append(v.Pager.Items, opPageItem{Label: "Newest", Href: q.first().href()})
	}
	if older {
		next := q.first()
		next.Before = rows[len(rows)-1].ID
		v.Pager.Items = append(v.Pager.Items, opPageItem{Label: "Older", Href: next.href()})
	}
	p.Feed = v
	s.render(w, http.StatusOK, "ops_activity", p)
}
