package console

import (
	"cmp"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/geoip"
	"github.com/carlosframework/platform/internal/plans"
)

// The billing page (plans 6b, Task 8) and the /upgrade entry the public
// pricing page links to (Call 1). The page is decided from neutral billing
// facts the console already stores: a view makes no provider request. Its
// buttons post to the doors Tasks 9 to 12 build.

// problemSeatsUnpaid: a team account with more members than paid seats
// (Call 11). Declared here (pre-flight Ruling R3); the seat doors open and
// close it.
const problemSeatsUnpaid = "seats_unpaid"

// The page's buttons, as decideBillingPage offers them.
const (
	offerBuy        = "buy"
	offerChange     = "change"
	offerStop       = "stop"
	offerResume     = "resume"
	offerPortal     = "portal"
	offerCard       = "card"
	offerConfirm    = "confirm"
	offerContinue   = "continue"
	offerStartOver  = "start_over"
	offerMatchSeats = "match_seats"
)

// billingPageInput is everything the page decides from.
type billingPageInput struct {
	Row                    *AccountPlanRow
	Billing                *billingAccount
	Intent                 *checkoutIntent
	Op                     *billingOp // the outstanding operation, nil for none
	Problems               []string   // open problem reasons
	Retiring, Ready, Owner bool
	CanBuyDomains          bool
	// Exempt is the ops account, which has no plan (planExempt).
	Exempt bool
	Now    time.Time
	// Caps is the plan-limits pass's rows for the account (plan_cap_state),
	// the usage the page shows (billingusage.go).
	Caps []capState
}

// billingPageState is the page's decision: a billingCopy notice key ("" for
// none) and the buttons offered, in display order. OwnersOnly is a
// member's note that an owner would have something to do here.
type billingPageState struct {
	Notice     string
	Offered    []string
	OwnersOnly bool
}

// decideBillingPage is the decision table, first match. Members get the
// owner's notice and, where an owner would act, notice.owners_only.
func decideBillingPage(in billingPageInput) billingPageState {
	notice, offered := decideBillingOwner(in)
	if !in.CanBuyDomains {
		offered = slices.DeleteFunc(offered, func(key string) bool { return key == offerCard })
	}
	if in.Owner {
		return billingPageState{Notice: notice, Offered: offered}
	}
	return billingPageState{Notice: notice, OwnersOnly: len(offered) > 0}
}

func decideBillingOwner(in billingPageInput) (string, []string) {
	b := in.Billing
	bound := b != nil && b.Customer != ""
	live := b != nil && b.Live
	ifBound := func(keys ...string) []string {
		if bound {
			keys = append(keys, offerPortal)
		}
		return keys
	}
	intent := in.Intent
	if intent != nil && intentTerminal(intent) {
		intent = nil
	}
	op := in.Op
	if op != nil && !opOutstanding(op.State) {
		op = nil
	}
	switch {
	case in.Exempt:
		return "notice.exempt", nil
	case !in.Ready:
		return "notice.not_ready", nil
	case in.Retiring:
		return "notice.retiring", nil
	case slices.Contains(in.Problems, problemSeatsUnpaid):
		return "notice.seats_unpaid", []string{offerPortal}
	case slices.Contains(in.Problems, problemOperationUnresolved):
		return "notice.unresolved", []string{offerPortal}
	case len(in.Problems) > 0:
		return "notice.problem", ifBound()
	case in.Row != nil && (in.Row.Source == PlanSourceOperator || in.Row.Source == PlanSourceSponsored):
		if bound {
			return "notice.operator_plan", []string{offerPortal}
		}
		return "notice.operator_plan", []string{offerCard}
	// A sending row under no hold is one a crash left behind: Confirm now
	// adopts it as unresolved and finishes it.
	case op != nil && (op.State == opUnresolved || op.State == opSending):
		return "notice.confirming", []string{offerConfirm, offerPortal}
	case (op != nil && op.State == opPending) || (b != nil && b.PendingUpdate):
		return "notice.pending_payment", []string{offerPortal}
	case intent != nil && intent.State == intentOpen && !live:
		return "notice.checkout_open", ifBound(offerContinue, offerStartOver)
	case intent != nil && intent.State == intentCreating && !live:
		return "notice.settling", []string{offerConfirm}
	case !live:
		if bound {
			return "", []string{offerBuy, offerPortal}
		}
		return "", []string{offerBuy, offerCard}
	case b.State == billing.StatePending:
		return "notice.settling", nil
	case b.Collecting:
		return "notice.collecting", []string{offerPortal}
	case b.CancelAtPeriodEnd:
		return "notice.ending", []string{offerResume, offerPortal}
	case !b.SeatDriftAt.IsZero():
		return "notice.seat_drift", []string{offerMatchSeats, offerChange, offerStop, offerPortal}
	default:
		return "", []string{offerChange, offerStop, offerPortal}
	}
}

// OpenBillingProblemReasons is the reasons of the account's open billing
// problems, each once, sorted.
func (s *Store) OpenBillingProblemReasons(accountID int64) ([]string, error) {
	rows, err := s.db.Query(`SELECT DISTINCT reason FROM billing_problems WHERE account_id = ? AND closed_at = 0 ORDER BY reason`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// requestCountry is the ISO 3166-1 alpha-2 country of the request's client
// address from the console's GeoIP database, "" for none. It only
// preselects a currency; the buyer can change it.
func (s *Server) requestCountry(r *http.Request) string {
	if s.cfg.GeoIPReader == nil {
		return ""
	}
	ip := net.ParseIP(s.clientIP(r))
	if ip == nil {
		return ""
	}
	a := geoip.FromSnapshot(s.cfg.GeoIPReader.Lookup(ip))
	if a.State != geoip.StateHit {
		return ""
	}
	return a.Country
}

// currencyShown is a refused currency value safe to echo back.
var currencyShown = regexp.MustCompile(`^[a-z0-9]{1,8}$`)

// currencyQuery reads an explicit currency (Call 2). Empty is no choice. A
// code the book sells, exactly as written, is code. Anything else is
// refused, never defaulted: shown is the value folded to lower case when
// that is safe to show, else "".
func currencyQuery(raw string, book *plans.PriceBook) (code string, refused bool, shown string) {
	if raw == "" {
		return "", false, ""
	}
	if book != nil {
		if c, err := book.ChooseCurrency(raw, ""); err == nil {
			return c, false, ""
		}
	}
	if f := strings.ToLower(raw); currencyShown.MatchString(f) {
		return "", true, f
	}
	return "", true, ""
}

// ---- the view -------------------------------------------------------------

// billingView is the billing page's body.
type billingView struct {
	Eyebrow                            string
	Notice, OwnersOnly, CurrencyNotice string
	// Actions is decideBillingPage's Offered: the template renders each
	// offered action in this order.
	Actions []string
	// The summary: the current plan's label, its facts (packs held,
	// members on a team plan, currency, renewal) and a few of the limits
	// it gives the account today.
	Plan     string
	Facts    []string
	Includes []billingInclude
	limits   *plans.Limits // the limits Includes lists, nil for none
	Offers   billingOffers
	// Usage is the account's use as the plan-limits pass last measured it,
	// nil when it has measured nothing this period (addUsage).
	Usage *billingUsageView
	// Success is the screen that replaces the page after a completed
	// purchase, nil for none (billingSuccessFor).
	Success   *billingSuccess
	Buy       *billingBuyView
	Change    *billingChangeView
	StartOver []billingField // the open intent's own request, for Start over
}

// billingOffers is decideBillingPage's Offered as flags, for the parts of
// the page that only ask whether an action is offered.
type billingOffers struct {
	Buy, Change, Stop, Resume, Portal, Confirm, Continue, StartOver, MatchSeats bool
}

type billingField struct{ Name, Value string }

// The success markers a completed purchase redirects to the billing page
// with (?done=): a Checkout, an upgrade, a pack raise.
const (
	doneCheckout = "checkout"
	doneUpgrade  = "upgrade"
	donePacks    = "packs"
)

// billingSuccess is the success screen: the heading and line for the
// purchase the marker names, the room the plan gives ("" when the screen
// names none), and its links. PacksURL and UpgradeURL go to the billing
// page's own sections, "" when the page has none to land on.
type billingSuccess struct {
	Title, Lede, Room             string
	PacksURL, UpgradeURL, AppsURL string
}

// billingBuyView is the first purchase: the paid plans, a quantity per
// offered pack, and the currency, all in one form. Every currency the form
// can submit has its prices on the page: with radios, each plan, team
// total and pack carries one price per sold currency (Currencies), and
// CSS shows only the checked one's (nothing is hidden while none is
// checked); a fixed currency (Call 3) is text and a hidden field, with
// prices in it alone.
type billingBuyView struct {
	Plans         []billingPlanOption
	Packs         []billingPackInput
	Currencies    []billingCurrencyOption
	FixedCurrency string
	FixedLabel    string // FixedCurrency as a person reads it: "EUR"
}

// billingPrice is one price as the page shows it, in one currency.
type billingPrice struct{ Code, Text string }

type billingPlanOption struct {
	Name, Label string
	Checked     bool
	// Prices and, on a team plan, Totals: one per currency the form can
	// submit.
	Prices, Totals []billingPrice
	// Includes is a few of the plan's limits for this account today
	// (planIncludes).
	Includes []billingInclude
}

// billingInclude is one limit a plan card or the summary lists, and on a
// plan card's apps and instances the account's use beside it (addUsage).
type billingInclude struct {
	Text    string
	Use     *billingUse
	running bool // the apps and instances line
}

type billingPackInput struct {
	Name, Price string         // Price: the change form's, in the subscription's currency
	Label, Adds string         // the pack as the page names it, and what one adds
	Prices      []billingPrice // the purchase form's, one per currency it can submit
	Max, Value  int
	Use         *billingUse // the account's use of the limit the pack raises (addUsage)
}

type billingCurrencyOption struct {
	Code, Label string // Label: the code as a person reads it, "USD"
	Checked     bool
}

// billingChangeView is a paid account's changes: one form per pack, and an
// upgrade per higher plan (Call 4).
type billingChangeView struct {
	Packs    []billingPackInput
	Upgrades []billingPlanOption
}

// billingPageInputFor reads the stored facts the page decides from.
func (s *Server) billingPageInputFor(acct *Account, role string, now time.Time) (billingPageInput, error) {
	in := billingPageInput{Owner: role == RoleOwner, Ready: s.billing.ready.Load(), Exempt: s.store.planExempt(acct.ID), Now: now}
	if in.Exempt {
		return in, nil // nothing else decides its page
	}
	in.CanBuyDomains = s.domainBuyReady() && s.checkCustomDomains(acct) == nil
	var err error
	if in.Row, err = s.store.AccountPlan(acct.ID); err != nil {
		return in, err
	}
	if in.Billing, err = s.store.BillingAccount(acct.ID); err != nil {
		return in, err
	}
	if in.Intent, err = s.store.CheckoutIntent(acct.ID); err != nil {
		return in, err
	}
	if in.Billing != nil && in.Billing.Subscription != "" {
		if in.Op, err = s.store.OutstandingOp(in.Billing.Subscription); err != nil {
			return in, err
		}
	}
	if in.Problems, err = s.store.OpenBillingProblemReasons(acct.ID); err != nil {
		return in, err
	}
	if in.Retiring, err = s.store.BillingRetiring(acct.ID, now); err != nil {
		return in, err
	}
	if in.Caps, err = s.store.CapStates(acct.ID); err != nil {
		return in, err
	}
	return in, nil
}

// handleBilling is GET /a/{sqid}/billing. Billing off answers the unrouted
// 404; the account gate answers a non-member with the same 404. Members
// see the facts and notices, owners also the forms. An owner back from a
// completed purchase (?done=) gets the success screen in its place
// (billingSuccessFor).
func (s *Server) handleBilling(w http.ResponseWriter, r *http.Request) {
	if s.billing == nil {
		http.NotFound(w, r)
		return
	}
	addr, raw, acct, role, ok := s.account(w, r)
	if !ok {
		return
	}
	// The page reads only what the console stores (the request budget's
	// 0), so it needs no clock recorder: the forms' handlers install
	// their own (s.billingClock) when they act.
	now := time.Now()
	in, err := s.billingPageInputFor(acct, role, now)
	if err != nil {
		log.Printf("console: billing page %s: %v", acct.Sqid, err)
		s.renderMessage(w, r, http.StatusInternalServerError, billingCopy["error.title"], billingCopy["page.read_failed"])
		return
	}
	members, err := s.store.MemberCount(acct.ID)
	if err != nil {
		log.Printf("console: billing page %s: members: %v", acct.Sqid, err)
		s.renderMessage(w, r, http.StatusInternalServerError, billingCopy["error.title"], billingCopy["page.read_failed"])
		return
	}
	st := decideBillingPage(in)
	view := s.billingViewFor(r, in, st, members)
	if view.Success = billingSuccessFor(r.URL.Query().Get("done"), acct, in, st, view); view.Success != nil {
		s.renderBillingSuccess(w, r, view)
		return
	}
	view.Eyebrow = fmt.Sprintf(billingCopy["page.eyebrow"], acct.Name)
	p := s.accountPage(w, r, addr, raw, acct, role)
	p.Title = billingCopy["page.title"]
	p.ActiveNav = "billing"
	p.Billing = view
	s.render(w, http.StatusOK, "billing", p)
}

func (s *Server) billingViewFor(r *http.Request, in billingPageInput, st billingPageState, members int) *billingView {
	cat, book := s.cfg.PlanCatalog, s.billing.cfg.Book
	b := in.Billing
	v := &billingView{Actions: st.Offered}
	switch st.Notice {
	case "":
	case "notice.ending":
		v.Notice = fmt.Sprintf(billingCopy[st.Notice], billingDate(b.PeriodEnd))
	case "notice.seat_drift":
		v.Notice = fmt.Sprintf(billingCopy[st.Notice], b.Seats, b.SeatDriftMembers)
	default:
		v.Notice = billingCopy[st.Notice]
	}
	if st.OwnersOnly {
		v.OwnersOnly = billingCopy["notice.owners_only"]
	}
	if in.Exempt {
		return v // no plan, so no facts about one
	}
	for _, k := range st.Offered {
		switch k {
		case offerBuy:
			v.Offers.Buy = true
		case offerChange:
			v.Offers.Change = true
		case offerStop:
			v.Offers.Stop = true
		case offerResume:
			v.Offers.Resume = true
		case offerPortal:
			v.Offers.Portal = true
		case offerConfirm:
			v.Offers.Confirm = true
		case offerContinue:
			v.Offers.Continue = true
		case offerStartOver:
			v.Offers.StartOver = true
		case offerMatchSeats:
			v.Offers.MatchSeats = true
		}
	}

	// The summary.
	plan, packs := cat.DefaultPlan, map[string]int(nil)
	var sponsored *plans.Limits
	seats := 0
	if in.Row != nil {
		plan, packs, sponsored, seats = in.Row.Plan, in.Row.Packs, in.Row.Sponsored, in.Row.Seats
	}
	v.Plan = planLabel(plan)
	if p, ok := cat.Plans[plan]; ok {
		held := map[string]int{}
		for _, name := range heldPacks(packs) {
			held[name] = packs[name]
		}
		// The limits the account has now: a team plan's at its paid seats
		// when billing wrote some, as enforcement counts them (teamMembers).
		limitedAt, _ := teamMembers(cat, plan, seats, func() (int, error) { return members, nil })
		if l, err := cat.Effective(plan, held, sponsored, limitedAt); err == nil {
			maxMembers := p.MaxMembers
			if in.Row != nil && planRowSponsored(in.Row) {
				maxMembers = 0 // checkMemberCap passes a sponsored row
			}
			v.Includes = planIncludes(l, maxMembers)
			v.limits = &l
		}
	}
	// A line per pack held: "4 Apps packs".
	for _, name := range heldPacks(packs) {
		key := "fact.pack_many"
		if packs[name] == 1 {
			key = "fact.pack_one"
		}
		v.Facts = append(v.Facts, fmt.Sprintf(billingCopy[key], packs[name], planLabel(name)))
	}
	if p, ok := cat.Plans[plan]; ok && p.Team != nil && b != nil {
		key := "team.members_many"
		if members == 1 {
			key = "team.members_one"
		}
		v.Facts = append(v.Facts, fmt.Sprintf(billingCopy[key], members, b.PaidSeats))
	}
	if b != nil && b.Currency != "" {
		v.Facts = append(v.Facts, fmt.Sprintf(billingCopy["fact.currency"], strings.ToUpper(b.Currency)))
	}
	if b != nil && b.Live && !b.PeriodEnd.IsZero() {
		switch {
		case !b.CancelAtPeriodEnd:
			v.Facts = append(v.Facts, fmt.Sprintf(billingCopy["renews"], billingDate(b.PeriodEnd)))
		case st.Notice != "notice.ending":
			v.Facts = append(v.Facts, fmt.Sprintf(billingCopy["notice.ending"], billingDate(b.PeriodEnd)))
		}
	}

	if v.Offers.Buy {
		v.Buy = s.billingBuy(r, book, b, members, &v.CurrencyNotice)
	}
	if v.Offers.Change && b != nil {
		v.Change = billingChange(cat, book, plan, packs, b.Currency)
	}
	addUsage(v, cat, in.Caps, members, in.Now)
	if v.Offers.StartOver && in.Intent != nil {
		ci := in.Intent
		v.StartOver = []billingField{{"plan", ci.Plan}, {"currency", ci.Currency}}
		for _, name := range heldPacks(ci.Packs) {
			v.StartOver = append(v.StartOver, billingField{"pack_" + name, fmt.Sprint(ci.Packs[name])})
		}
		v.StartOver = append(v.StartOver, billingField{"start_over", "1"})
	}
	return v
}

// billingSuccessFor is the success screen for a page load carrying a
// completed purchase's marker (?done=checkout, upgrade or packs), or nil.
// The marker proves nothing on its own, so a stale, unknown or hand-typed
// one shows the billing page: the screen needs an owner whose account, on
// this load, holds a live, paid subscription the billing doors manage with
// nothing for the page to say about it (no notice, so not settling,
// collecting, waiting for payment or ending), which is when the page
// offers the change forms the screen's links go back to.
func billingSuccessFor(marker string, acct *Account, in billingPageInput, st billingPageState, v *billingView) *billingSuccess {
	if marker != doneCheckout && marker != doneUpgrade && marker != donePacks {
		return nil
	}
	b := in.Billing
	if !in.Owner || st.Notice != "" || v.Change == nil || b == nil || !b.Live || b.State != billing.StatePaid ||
		in.Row == nil || in.Row.Source != PlanSourceBilling {
		return nil
	}
	page := billingPagePath(acct.Sqid)
	ok := &billingSuccess{AppsURL: "/a/" + url.PathEscape(acct.Sqid) + "/"}
	switch marker {
	case doneCheckout:
		ok.Title, ok.Lede = billingCopy["welcome.title"], fmt.Sprintf(billingCopy["welcome.lede"], acct.Name, v.Plan)
	case doneUpgrade:
		ok.Title, ok.Lede = fmt.Sprintf(billingCopy["done.upgrade.title"], v.Plan), fmt.Sprintf(billingCopy["done.upgrade.lede"], acct.Name)
	case donePacks:
		ok.Title, ok.Lede = billingCopy["done.packs.title"], fmt.Sprintf(billingCopy["done.packs.lede"], acct.Name)
	}
	if len(v.Change.Packs) > 0 {
		ok.PacksURL = page + "#packs-title"
	}
	if len(v.Change.Upgrades) > 0 {
		ok.UpgradeURL = page + "#upgrade"
	}
	if l := v.limits; l != nil && l.RunningThings > 0 && l.DiskBytes > 0 {
		key := "welcome.room"
		if l.CustomDomains {
			key = "welcome.room_domains"
		}
		running := fmt.Sprintf(billingCopy["limit.running"], billingCount(int64(l.RunningThings)))
		ok.Room = fmt.Sprintf(billingCopy[key], running, billingBytes(l.DiskBytes))
	}
	return ok
}

// renderBillingSuccess answers the success screen in place of the billing
// page: the message and its links, and none of the page's sections or the
// account's chrome (no nav, switcher or plan banners), only the console's
// name linking home. The flash the purchase left is taken unshown: the
// screen says what it said, and more.
func (s *Server) renderBillingSuccess(w http.ResponseWriter, r *http.Request, view *billingView) {
	s.takeFlash(w, r)
	s.render(w, http.StatusOK, "billing_done", page{Title: view.Success.Title, Billing: view})
}

// billingBuy is the purchase form. The currency: an account's fixed one
// (Call 3) as text; else radios for the book's currencies, preselecting an
// explicit sold code, else the visitor's country's, else the book's
// default. An explicit code not sold is refused with nothing preselected
// (Call 2), and the required radios make the owner choose one.
func (s *Server) billingBuy(r *http.Request, book *plans.PriceBook, b *billingAccount, members int, notice *string) *billingBuyView {
	cat := s.cfg.PlanCatalog
	buy := &billingBuyView{}
	raw := r.URL.Query().Get("currency")
	codes, order := book.Currencies, book.DefaultCurrency
	if b != nil && b.Currency != "" {
		buy.FixedCurrency, buy.FixedLabel = b.Currency, strings.ToUpper(b.Currency)
		codes, order = []string{b.Currency}, b.Currency
		if raw != "" && raw != b.Currency {
			*notice = fmt.Sprintf(billingCopy["currency.fixed"], buy.FixedLabel)
		}
	} else {
		chosen := ""
		code, refused, shown := currencyQuery(raw, book)
		switch {
		case refused && shown != "":
			*notice = fmt.Sprintf(billingCopy["currency.refused"], shown)
		case refused:
			*notice = billingCopy["currency.refused_unshown"]
		case code != "":
			chosen = code
		default:
			if c, err := book.ChooseCurrency("", s.requestCountry(r)); err == nil {
				chosen = c
			}
		}
		for _, c := range book.Currencies {
			buy.Currencies = append(buy.Currencies, billingCurrencyOption{Code: c, Label: strings.ToUpper(c), Checked: c == chosen})
		}
	}

	// The plans in the order of their lowest yearly total in one currency
	// (the book prices every paid plan in every sold currency), so the
	// order doesn't move with the radios.
	want := r.URL.Query().Get("plan")
	seen := map[string]bool{}
	for _, name := range paidPlansByTotal(cat, book, order) {
		p := cat.Plans[name]
		opt := billingPlanOption{Name: name, Label: planLabel(name), Checked: name == want}
		if l, err := cat.Effective(name, nil, nil, members); err == nil {
			opt.Includes = planIncludes(l, p.MaxMembers)
		}
		for _, c := range codes {
			price, ok := book.PlanPrice(name, c)
			if !ok {
				continue
			}
			if p.Team != nil {
				opt.Prices = append(opt.Prices, billingPrice{c, fmt.Sprintf(billingCopy["team.price"], plans.FormatMinor(c, price), p.Team.MinMembers)})
				opt.Totals = append(opt.Totals, billingPrice{c, fmt.Sprintf(billingCopy["team.total"], plans.FormatMinor(c, price*int64(p.Team.Billed(members))))})
			} else {
				opt.Prices = append(opt.Prices, billingPrice{c, fmt.Sprintf(billingCopy["plan.price"], plans.FormatMinor(c, price))})
			}
		}
		buy.Plans = append(buy.Plans, opt)
		for _, pk := range p.Packs {
			if seen[pk] {
				continue
			}
			seen[pk] = true
			in := billingPackInput{Name: pk, Label: planLabel(pk), Adds: packAdds(cat.Packs[pk].Adds), Max: cat.Packs[pk].MaxQuantity}
			for _, c := range codes {
				if price, ok := book.PackPrice(pk, c); ok {
					in.Prices = append(in.Prices, billingPrice{c, fmt.Sprintf(billingCopy["pack.price"], plans.FormatMinor(c, price))})
				}
			}
			buy.Packs = append(buy.Packs, in)
		}
	}
	return buy
}

// billingChange is the paid account's pack forms and its upgrades: a plan
// is offered when its lowest yearly total in the configured book, in the
// subscription's currency, is higher than the current plan's and it offers
// every pack held (Call 4). Task 10's door decides again.
func billingChange(cat *plans.Catalog, book *plans.PriceBook, plan string, packs map[string]int, currency string) *billingChangeView {
	ch := &billingChangeView{}
	cur, ok := cat.Plans[plan]
	if !ok {
		return ch
	}
	if currency == "" {
		currency = book.DefaultCurrency
	}
	for _, pk := range cur.Packs {
		ch.Packs = append(ch.Packs, packInput(cat, book, pk, currency, packs[pk]))
	}
	floor, ok := lowestTotal(cat, book, plan, currency)
	if !ok {
		return ch
	}
	for _, name := range paidPlansByTotal(cat, book, currency) {
		total, _ := lowestTotal(cat, book, name, currency)
		if total <= floor || !offersAll(cat.Plans[name], heldPacks(packs)) {
			continue
		}
		ch.Upgrades = append(ch.Upgrades, billingPlanOption{Name: name, Label: fmt.Sprintf(billingCopy["button.upgrade"], planLabel(name))})
	}
	return ch
}

func packInput(cat *plans.Catalog, book *plans.PriceBook, name, currency string, value int) billingPackInput {
	in := billingPackInput{Name: name, Label: planLabel(name), Adds: packAdds(cat.Packs[name].Adds), Max: cat.Packs[name].MaxQuantity, Value: value}
	if price, ok := book.PackPrice(name, currency); ok {
		in.Price = fmt.Sprintf(billingCopy["pack.price"], plans.FormatMinor(currency, price))
	}
	return in
}

// lowestTotal is a paid plan's lowest yearly total in currency: its price,
// times its minimum members on a team plan.
func lowestTotal(cat *plans.Catalog, book *plans.PriceBook, plan, currency string) (int64, bool) {
	p, ok := cat.Plans[plan]
	if !ok || !p.Paid {
		return 0, false
	}
	price, ok := book.PlanPrice(plan, currency)
	if !ok {
		return 0, false
	}
	if p.Team != nil {
		price *= int64(p.Team.MinMembers)
	}
	return price, true
}

// paidPlansByTotal is the catalog's paid plans priced in currency, lowest
// yearly total first, then by name.
func paidPlansByTotal(cat *plans.Catalog, book *plans.PriceBook, currency string) []string {
	type priced struct {
		name  string
		total int64
	}
	var ps []priced
	for name := range cat.Plans {
		if total, ok := lowestTotal(cat, book, name, currency); ok {
			ps = append(ps, priced{name, total})
		}
	}
	slices.SortFunc(ps, func(a, b priced) int { return cmp.Or(cmp.Compare(a.total, b.total), cmp.Compare(a.name, b.name)) })
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.name
	}
	return out
}

func offersAll(p plans.Plan, held []string) bool {
	for _, pk := range held {
		if !slices.Contains(p.Packs, pk) {
			return false
		}
	}
	return true
}

// heldPacks is the packs with a quantity above 0, sorted.
func heldPacks(packs map[string]int) []string {
	var out []string
	for name, q := range packs {
		if q > 0 {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// planLabel is a plan name as the page shows it: "community" is
// "Community".
func planLabel(name string) string {
	if name == "" {
		return ""
	}
	return strings.ToUpper(name[:1]) + name[1:]
}

func billingDate(t time.Time) string { return t.UTC().Format("2 January 2006") }

// planIncludes is a few of l's limits as a plan card lists them, in the
// words `carlos accounts plan` uses: apps and instances, sleeps after,
// disk per app, custom domains, and the member cap of a plan that has one
// (maxMembers, 0 for none). A limit of 0 is left out, and so is an idle
// window at the launch sponsorship's figure: the plan then sets none, and
// apps sleep when the deployment's own idle window says. A count or size
// at that figure reads "Unlimited" (billingCount, billingBytes).
func planIncludes(l plans.Limits, maxMembers int) []billingInclude {
	var out []billingInclude
	add := func(text string) { out = append(out, billingInclude{Text: text}) }
	if l.RunningThings > 0 {
		out = append(out, billingInclude{Text: fmt.Sprintf(billingCopy["limit.running"], billingCount(int64(l.RunningThings))), running: true})
	}
	if l.IdleSeconds > 0 && l.IdleSeconds != sponsorUnlimitedIdle {
		add(fmt.Sprintf(billingCopy["limit.idle"], billingDuration(l.IdleSeconds)))
	}
	if l.DiskBytes > 0 {
		add(fmt.Sprintf(billingCopy["limit.disk"], billingBytes(l.DiskBytes)))
	}
	if l.PDFRendersMonth > 0 {
		add(fmt.Sprintf(billingCopy["limit.pdf"], billingCount(int64(l.PDFRendersMonth))))
	}
	if l.CustomDomains {
		add(billingCopy["limit.domains"])
	}
	if maxMembers > 0 {
		add(fmt.Sprintf(billingCopy["limit.members"], maxMembers))
	}
	return out
}

// packAdds is what one unit of a pack adds, as its row says it; "" when
// it adds nothing the page names.
func packAdds(a plans.Limits) string {
	var parts []string
	if a.RunningThings > 0 {
		parts = append(parts, fmt.Sprintf(billingCopy["limit.running"], billingCount(int64(a.RunningThings))))
	}
	if a.DiskBytes > 0 {
		parts = append(parts, fmt.Sprintf(billingCopy["limit.disk"], billingBytes(a.DiskBytes)))
	}
	if a.StorageBytes > 0 {
		parts = append(parts, fmt.Sprintf(billingCopy["limit.storage"], billingBytes(a.StorageBytes)))
	}
	if a.EmailPerDay > 0 {
		parts = append(parts, fmt.Sprintf(billingCopy["limit.email"], billingCount(int64(a.EmailPerDay))))
	}
	if a.BandwidthBytesMonth > 0 {
		parts = append(parts, fmt.Sprintf(billingCopy["limit.bandwidth"], billingBytes(a.BandwidthBytesMonth)))
	}
	if len(parts) == 0 {
		return ""
	}
	return fmt.Sprintf(billingCopy["pack.adds"], strings.Join(parts, ", "))
}

// billingBytes is a size in GB, or MB below one GB, in the binary units
// the catalog's numbers are written in (as accounts_plan.go's planBytes).
func billingBytes(b int64) string {
	const mb, gb = 1 << 20, 1 << 30
	if b == sponsorMost {
		return billingCopy["limit.unlimited"]
	}
	if b >= gb {
		if b%gb == 0 {
			return billingCount(b/gb) + " GB"
		}
		return strconv.FormatFloat(float64(b)/gb, 'f', 1, 64) + " GB"
	}
	return billingCount(b/mb) + " MB"
}

// billingCount is n with its thousands grouped: 1000 is "1,000".
func billingCount(n int64) string {
	if n == sponsorMost {
		return billingCopy["limit.unlimited"]
	}
	if n < 0 {
		return "-" + billingCount(-n)
	}
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// billingDuration is seconds in the largest whole unit: 900 is "15
// minutes", 90 is "90 seconds".
func billingDuration(s int) string {
	unit := func(n int, one, many string) string {
		if n == 1 {
			return fmt.Sprintf(billingCopy[one], n)
		}
		return fmt.Sprintf(billingCopy[many], n)
	}
	switch {
	case s%3600 == 0:
		return unit(s/3600, "duration.hour", "duration.hours")
	case s%60 == 0:
		return unit(s/60, "duration.minute", "duration.minutes")
	default:
		return unit(s, "duration.second", "duration.seconds")
	}
}

// ---- /upgrade -------------------------------------------------------------

// upgradeCurrency is a currency value /upgrade keeps as given.
var upgradeCurrency = regexp.MustCompile(`^[A-Za-z0-9]{1,8}$`)

// upgradeQuery is what /upgrade keeps of its query (Call 1): plan when it is
// a paid catalog plan; currency as given when it is short and alphanumeric,
// else "invalid", which the billing page then refuses. Nothing else is
// carried, so no caller-chosen value reaches a redirect.
func (s *Server) upgradeQuery(r *http.Request) url.Values {
	q, kept := r.URL.Query(), url.Values{}
	if p := q.Get("plan"); p != "" {
		if pl, ok := s.cfg.PlanCatalog.Plans[p]; ok && pl.Paid {
			kept.Set("plan", p)
		}
	}
	if c := q.Get("currency"); c != "" {
		if upgradeCurrency.MatchString(c) {
			kept.Set("currency", c)
		} else {
			kept.Set("currency", "invalid")
		}
	}
	return kept
}

// withQuery is path, plus "?" and the encoded values when there are any.
func withQuery(path string, v url.Values) string {
	if len(v) == 0 {
		return path
	}
	return path + "?" + v.Encode()
}

// handleUpgrade is GET /upgrade?plan=&currency=, the entry the pricing page
// links to. Billing off: 404. Signed out: the front door, which signs in
// or up and returns here through safeNext. Signed in: the billing page of
// the one account the viewer owns, a picker when they own several (the
// most recent first), and a note when they own none.
func (s *Server) handleUpgrade(w http.ResponseWriter, r *http.Request) {
	if s.billing == nil {
		http.NotFound(w, r)
		return
	}
	kept := s.upgradeQuery(r)
	addr, _, ok := s.session(r)
	if !ok {
		http.Redirect(w, r, "/?next="+url.QueryEscape(withQuery("/upgrade", kept)), http.StatusSeeOther)
		return
	}
	accts, err := s.store.AccountsFor(addr)
	if err != nil {
		log.Printf("console: upgrade for %s: %v", addr, err)
		s.renderMessage(w, r, http.StatusInternalServerError, billingCopy["error.title"], billingCopy["upgrade.read_failed"])
		return
	}
	var owned []Account
	for _, a := range accts {
		// The exempt account has nothing to buy (planExempt).
		if a.Role == RoleOwner && !s.store.planExempt(a.ID) {
			owned = append(owned, a)
		}
	}
	switch len(owned) {
	case 0:
		// renderMessage's page, plus Call 1's link to create an account.
		p := s.basePage(r)
		p.Title, p.Msg = billingCopy["upgrade.not_owner_title"], billingCopy["upgrade.not_owner"]
		p.MsgLink, p.MsgLinkText = "/accounts/new", billingCopy["upgrade.new_account"]
		s.render(w, http.StatusOK, "message", p)
	case 1:
		http.Redirect(w, r, withQuery("/a/"+url.PathEscape(owned[0].Sqid)+"/billing", kept), http.StatusSeeOther)
	default:
		slices.SortStableFunc(owned, func(a, b Account) int {
			return cmp.Or(b.CreatedAt.Compare(a.CreatedAt), cmp.Compare(b.ID, a.ID))
		})
		p := s.basePage(r)
		p.Title = billingCopy["pick.title"]
		p.BillingPick = owned
		p.BillingPickQuery = withQuery("", kept)
		s.render(w, http.StatusOK, "billing_pick", p)
	}
}
