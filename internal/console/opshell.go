package console

import "net/http"

// The operator pages' shell (spec 2026-10-25, Part 3): Rastrillo's console
// layout, a bar across the top and a rail down the side, ported by hand into
// templates/opshell.html as op_top and op_bottom. The customer console keeps
// its own layout (layout.html); nothing here reaches it.
//
// Rastrillo's layout takes a page's view, rail item and way back as blocks a
// page redefines. One shared template set cannot redefine a block per page,
// so they are opShell's fields instead.

// opShell is what the shell needs to know about the page it frames. Rail is
// the current rail item's key ("" on the index); View is "page" or "index";
// Up is the back control's target on a phone. Billing is whether this
// console has billing on.
type opShell struct {
	Rail, View, Up string
	StoreOperator  bool
	Billing        bool
}

// opPageData is the operator pages' views, one per page that has its own
// view type, embedded in page so templates keep reading .Dash, .People and
// the rest. A page sets only its own field; the others stay nil.
type opPageData struct {
	// Dash is the dashboard's data (/fleet, opdashboard.go).
	Dash *dashView

	// People is People and accounts' data (/fleet/people, oppeople.go).
	People *peopleView

	// Legal is the legal page's data (/fleet/legal, oplegal.go).
	Legal *legalView

	// Feed is Activity's data (/fleet/activity, opactivity.go).
	Feed *feedView

	// Person is one person's page data (/fleet/people/{address},
	// opperson.go).
	Person *personView

	// OpAccounts is Accounts' data (/fleet/accounts, opaccounts.go).
	OpAccounts *opAccountsView

	// OpApps is Apps' data (/fleet/apps, opapps.go).
	OpApps *opAppsView
}

// opRailItem is one link in the rail. StoreOnly items show only to a store
// operator (Config.StoreOperators), since their page refuses everyone else.
// BillingOnly items show only on a console with billing on: without it
// their pages answer as a missing route does (opbilling.go).
type opRailItem struct {
	Key, Href, Label string
	StoreOnly        bool
	BillingOnly      bool
}

// opRail is the rail, top to bottom. Each label is also its page's <h1>.
var opRail = []opRailItem{
	{Key: "dashboard", Href: "/fleet", Label: "Dashboard"},
	{Key: "billing", Href: "/fleet/billing", Label: billCopyRail, BillingOnly: true},
	{Key: "accounts", Href: "/fleet/accounts", Label: "Accounts"},
	{Key: "apps", Href: "/fleet/apps", Label: "Apps"},
	{Key: "people", Href: "/fleet/people", Label: "People and accounts"},
	{Key: "activity", Href: "/fleet/activity", Label: "Activity"},
	{Key: "boxes", Href: "/fleet/boxes", Label: "Boxes"},
	{Key: "metrics", Href: "/fleet/metrics", Label: "Metrics"},
	{Key: "alerts", Href: "/fleet/alerts", Label: "Alerts"},
	{Key: "backups", Href: "/fleet/backups", Label: fbCopy.Rail},
	{Key: "legal", Href: "/fleet/legal", Label: "Legal"},
	{Key: "store", Href: "/fleet/store", Label: "Storage requests", StoreOnly: true},
	{Key: "economics", Href: "/fleet/economics", Label: "Economics"},
	{Key: "protection", Href: "/fleet/protection", Label: "Protection"},
	{Key: "architecture", Href: "/fleet/architecture", Label: "Architecture"},
}

// opIndexTitle is the index's title, and the rail's accessible name.
const opIndexTitle = "Operator pages"

// opRailFor is the rail op's viewer sees: StoreOnly items only for a store
// operator, BillingOnly items only with billing on. It is the template func
// opRail.
func opRailFor(op *opShell) []opRailItem {
	out := make([]opRailItem, 0, len(opRail))
	for _, it := range opRail {
		if it.StoreOnly && (op == nil || !op.StoreOperator) {
			continue
		}
		if it.BillingOnly && (op == nil || !op.Billing) {
			continue
		}
		out = append(out, it)
	}
	return out
}

// opRailLabel is the rail label of key, or opIndexTitle for "" (the index).
func opRailLabel(key string) string {
	for _, it := range opRail {
		if it.Key == key {
			return it.Label
		}
	}
	return opIndexTitle
}

// opPage is the page an operator page renders with: titled by its rail
// item, framed by the shell. The caller has already passed operatorOnly.
func (s *Server) opPage(addr, raw, rail string) page {
	return page{
		Title:   opRailLabel(rail),
		Address: addr,
		CSRF:    csrfToken(raw),
		Op: &opShell{
			Rail:          rail,
			View:          "page",
			Up:            "/fleet/index#nav-" + rail,
			StoreOperator: s.storeOperator(addr),
			Billing:       s.billing != nil,
		},
	}
}

// handleOpIndex is the phone's list of operator pages. On a phone the rail
// is the whole page; at width the rail sits beside a line asking for a
// choice. It reads only the session and the operator bit.
func (s *Server) handleOpIndex(w http.ResponseWriter, r *http.Request) {
	addr, raw, ok := s.operatorOnly(w, r)
	if !ok {
		return
	}
	p := s.opPage(addr, raw, "")
	p.Op.View = "index"
	p.Op.Up = "/fleet"
	s.render(w, http.StatusOK, "ops_index", p)
}
