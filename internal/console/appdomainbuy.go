package console

// The purchase card (Plan 1, account-scoped since Plan 2a Task 9) and the
// old app-scoped buy routes, which now only redirect to the account's.

import (
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/registrar"
)

type domainBuyField struct {
	ID, Name, Label, Value string
	Type, Autocomplete     string
	Required               bool
	Options                []countryOption // the country select; nil for a text input
	Choose                 string          // the select's empty option
}

// countryOption is one country in a select.
type countryOption struct {
	Code, Name string
	Selected   bool
}

// domainBuyView is the purchase card's page.
type domainBuyView struct {
	PollURL     string
	CheckoutURL string
	Back        string // the account's domains
	Point       string // the domain's page: where it points now, or Point while it points nowhere
	PointLabel  string
	Purchase    *DomainPurchase
	DomainState string
	Card        domainPurchaseCard
	// Stages and StagesNoApp are the card's script's maps; NoApp starts it
	// on the second, which it also moves to once the purchase reads no app.
	Stages, StagesNoApp map[PurchaseState]domainPurchaseStage
	NoApp               bool
	CardCopy            map[string]string
	// Transfer is the card of a transfer in; nil for a purchase.
	Transfer *transferCardView
}

type domainPurchaseStage struct {
	Kind  string
	Steps [4]string
}

var domainPurchaseStages = map[PurchaseState]domainPurchaseStage{
	PurchaseAwaitingPayment: {Kind: "awaiting"},
	PurchaseAuthorised:      {Kind: "progress", Steps: [4]string{"done", "active", "pending", "pending"}},
	PurchaseZoneReady:       {Kind: "progress", Steps: [4]string{"done", "active", "pending", "pending"}},
	PurchaseRegistering:     {Kind: "progress", Steps: [4]string{"done", "active", "pending", "pending"}},
	PurchaseRegistered:      {Kind: "progress", Steps: [4]string{"done", "done", "active", "pending"}},
	PurchaseCaptured:        {Kind: "progress", Steps: [4]string{"done", "done", "active", "pending"}},
	PurchaseDone:            {Kind: "progress", Steps: [4]string{"done", "done", "done", "active"}},
	PurchaseFailed:          {Kind: "failed"},
	PurchaseExpired:         {Kind: "expired"},
	PurchaseUnpaid:          {Kind: "unpaid"},
	"live":                  {Kind: "live", Steps: [4]string{"done", "done", "done", "done"}},
}

// domainPurchaseStagesNoApp is the card for a purchase pointed at no app:
// "Not yet", or an app that went away before it was pointed (Unpointing).
// Two steps, then "ready to point at an app"; it never says it is
// connecting the domain to an app.
var domainPurchaseStagesNoApp = map[PurchaseState]domainPurchaseStage{
	PurchaseAwaitingPayment: {Kind: "awaiting"},
	PurchaseAuthorised:      {Kind: "progressNoApp", Steps: [4]string{"done", "active"}},
	PurchaseZoneReady:       {Kind: "progressNoApp", Steps: [4]string{"done", "active"}},
	PurchaseRegistering:     {Kind: "progressNoApp", Steps: [4]string{"done", "active"}},
	PurchaseRegistered:      {Kind: "readying", Steps: [4]string{"done", "done"}},
	PurchaseCaptured:        {Kind: "readying", Steps: [4]string{"done", "done"}},
	PurchaseDone:            {Kind: "ready"},
	PurchaseFailed:          {Kind: "failed"},
	PurchaseExpired:         {Kind: "expired"},
	PurchaseUnpaid:          {Kind: "unpaid"},
	"live":                  {Kind: "ready"},
}

// purchaseCardCopy is the card's words by kind: Plan 1's approved card
// copy and the no-app kinds' drafts (accountBuyCopy).
var purchaseCardCopy = func() map[string]string {
	m := make(map[string]string, len(domainBuyCopy)+6)
	for k, v := range domainBuyCopy {
		m[k] = v
	}
	m["progressNoAppTitle"] = domainBuyCopy["progressTitle"]
	m["progressNoAppLede"] = accountBuyCopy.NoAppProgressLede
	m["readyingTitle"] = domainBuyCopy["progressTitle"]
	m["readyingLede"] = accountBuyCopy.ReadyingLede
	m["readyTitle"] = accountBuyCopy.ReadyTitle
	m["readyLede"] = accountBuyCopy.ReadyLede
	return m
}()

type domainPurchaseCard struct {
	Stage       domainPurchaseStage
	Title, Lede string
	Visit       string
	Status      string
	StepLabels  []string
}

// Stepped is a card that shows its steps: a purchase under way.
func (c domainPurchaseCard) Stepped() bool {
	return c.Stage.Kind == "progress" || c.Stage.Kind == "progressNoApp" || c.Stage.Kind == "readying"
}

// purchaseNoApp is a purchase the card draws without an app.
func purchaseNoApp(p *DomainPurchase) bool { return p.App == "" || p.Unpointing }

func purchaseCard(p *DomainPurchase, domainState string) domainPurchaseCard {
	state := p.State
	if state == PurchaseDone && domainState == StateLive {
		state = "live"
	}
	stages := domainPurchaseStages
	labels := []string{domainBuyCopy["stepPaid"], domainBuyCopy["stepRegister"], domainBuyCopy["stepDNS"], domainBuyCopy["stepHTTPS"]}
	if purchaseNoApp(p) {
		stages, labels = domainPurchaseStagesNoApp, labels[:2]
	}
	stage := stages[state]
	fill := strings.NewReplacer("{domain}", p.Domain, "{app}", p.App)
	card := domainPurchaseCard{
		Stage: stage, Title: fill.Replace(purchaseCardCopy[stage.Kind+"Title"]),
		Lede: fill.Replace(purchaseCardCopy[stage.Kind+"Lede"]), Visit: fill.Replace(domainBuyCopy["visit"]),
		StepLabels: labels,
	}
	card.Status = card.Title
	for i, step := range stage.Steps {
		if step == "active" {
			card.Status = card.StepLabels[i]
		}
	}
	return card
}

// ---- the transfer card ---------------------------------------------------------
//
// A transfer in draws its own card: four steps while it moves (Paid, Sent,
// Waiting for the current registrar, Registered here), then done, or a
// failure shown as a state (Didn't move) beside what happened to the money
// (Not charged, Refunding, Refunded). The step labels are the one source of
// a live transfer's status line, here and on its domain's card and page.

// transferStage is how the card draws a transfer at one point of its move.
type transferStage struct {
	Kind  string // its key in transferStages
	Steps [4]string
}

var transferStages = map[string]transferStage{
	"awaiting": {Kind: "awaiting"},
	"sending":  {Kind: "sending", Steps: [4]string{"done", "active", "pending", "pending"}},
	"waiting":  {Kind: "waiting", Steps: [4]string{"done", "done", "active", "pending"}},
	// The domain arrived; the capture is under way.
	"arrived": {Kind: "arrived", Steps: [4]string{"done", "done", "done", "active"}},
	// Refused or failed before anything was taken; the hold is being released.
	"releasing": {Kind: "releasing"},
	"refunding": {Kind: "refunding"},
	"done":      {Kind: "done"},
	"failed":    {Kind: "failed"},
	"expired":   {Kind: "expired"},
	"unpaid":    {Kind: "unpaid"},
}

// transferStageKey is the stage p is drawn at. An ended transfer is drawn
// by its state. A live one is drawn by what it has recorded, not its state
// alone: a definite refusal or failure stays in its state while the hold is
// released or the refund made, and an arrival while the payment is taken.
// A live state with nothing else to go on reads as sent and waiting: the
// card says nothing it does not know.
func transferStageKey(p *DomainPurchase) string {
	switch p.State {
	case PurchaseDone, PurchaseFailed, PurchaseExpired, PurchaseUnpaid:
		return string(p.State)
	case PurchaseAwaitingPayment:
		return "awaiting"
	}
	switch effectiveRegistrar(p.Facts) {
	case rFailed:
		if p.Facts.Payment == pCaptured || p.State == PurchaseTransferRefunding {
			return "refunding"
		}
		return "releasing"
	case rCompleted:
		return "arrived"
	case rNotSent:
		if p.State == PurchaseAuthorised {
			return "sending"
		}
	}
	if p.State == PurchaseTransferRefunding {
		return "refunding"
	}
	return "waiting"
}

// transferMoneyKey is what happened to a failed transfer's money, as its
// card and the status reply word it: refunded another way than to the card,
// refunded to the card (the payment was taken), else not charged (the hold
// was released).
func transferMoneyKey(p *DomainPurchase) string {
	switch {
	case p.Facts.RefundedOutside:
		return "refunded_outside"
	case p.Facts.Payment == pCaptured:
		return "refunded"
	}
	return "not_charged"
}

// transferStageOf is p's stage.
func transferStageOf(p *DomainPurchase) transferStage { return transferStages[transferStageKey(p)] }

// transferStepLabels is a stage's step labels: the second is Sending while
// it is under way and Sent once done.
func transferStepLabels(st transferStage) [4]string {
	c := transferCardCopy
	labels := [4]string{c.StepPaid, c.StepSending, c.StepWaiting, c.StepRegistered}
	if st.Steps[1] == "done" {
		labels[1] = c.StepSent
	}
	return labels
}

// transferStageStatus is a stage's one-line status: its active step's
// label, or for a live stage without steps its own line; "" for an ended
// one (the card's title says it).
func transferStageStatus(st transferStage) string {
	labels := transferStepLabels(st)
	for i, step := range st.Steps {
		if step == "active" {
			return labels[i]
		}
	}
	switch st.Kind {
	case "awaiting":
		return transferCardCopy.StatusAwaiting
	case "refunding":
		return transferCardCopy.StatusRefunding
	case "releasing":
		return transferCardCopy.StatusReleasing
	}
	return ""
}

// transferSlowAfter is how long after the send the wait reads as taking
// longer than usual: the five days a registrar has to answer.
const transferSlowAfter = 5 * 24 * time.Hour

type transferCardView struct {
	Eyebrow, Heading          string
	Stage                     string // transferStageKey, which the status poll answers too
	Title, Lede, Note, Status string
	Chips                     []transferChip
	Steps                     []transferStepView // nil when the card has none
	Done                      bool
	Primary                   *transferLink
	Ownership                 string
	// Poll is a live transfer: the card's script polls its status. Live is
	// the stages the script moves between in place; any other change
	// reloads the page, which draws it.
	Poll      bool
	Live      map[string]transferLiveStage
	PollError string
	// Stale is the notice the script shows when it stops polling (errors in
	// a row, or a lapsed session), with Reload, a link to this card.
	Stale  string
	Reload transferLink
}

type transferChip struct{ Class, Label string }

type transferStepView struct {
	State, Label  string
	When, WhenISO string // the send's day, on the done Sent step
}

type transferLink struct{ Href, Label string }

// transferLiveStage is a stepped stage as the card's script draws it.
type transferLiveStage struct {
	Title, Lede, Note, Status string
	Steps, Labels             [4]string
}

// transferLiveStages is every stepped stage, filled for domain.
func transferLiveStages(domain string) map[string]transferLiveStage {
	out := map[string]transferLiveStage{}
	for key, st := range transferStages {
		if st.Steps[0] == "" {
			continue
		}
		title, lede, note := transferMovingWords(st, false)
		fill := strings.NewReplacer("{domain}", domain)
		out[key] = transferLiveStage{Title: fill.Replace(title), Lede: fill.Replace(lede), Note: note,
			Status: transferStageStatus(st), Steps: st.Steps, Labels: transferStepLabels(st)}
	}
	return out
}

// transferMovingWords is a stepped stage's title, lede and note, unfilled.
func transferMovingWords(st transferStage, slow bool) (title, lede, note string) {
	c := transferCardCopy
	switch {
	case st.Kind == "sending":
		return c.MovingTitle, c.SendingLede, ""
	case st.Kind == "arrived":
		return c.MovingTitle, c.ArrivedLede, ""
	case slow:
		return c.MovingTitle, c.SlowLede, c.SlowNote
	}
	return c.MovingTitle, c.WaitingLede, c.WaitingNote
}

// transferSentWhen is the send's day relative to now: today, yesterday or
// some days ago, by UTC calendar day.
func transferSentWhen(sent, now time.Time) string {
	day := func(t time.Time) time.Time {
		y, m, d := t.UTC().Date()
		return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	}
	switch days := int(day(now).Sub(day(sent)).Hours() / 24); {
	case days <= 0:
		return transferCardCopy.SentToday
	case days == 1:
		return transferCardCopy.SentYesterday
	default:
		return strings.ReplaceAll(transferCardCopy.SentDaysAgo, "{n}", strconv.Itoa(days))
	}
}

// transferRefundAmount is what a refund of p returns, in minor units: the
// captured total, tax included, or the price on a record from before the
// total was kept.
func transferRefundAmount(p *DomainPurchase) int64 {
	if p.Facts.CapturedTotal > 0 {
		return p.Facts.CapturedTotal
	}
	return p.Amount
}

// transferCard is p's card at now. The failure's words come from the
// reason the transfer recorded (an unknown or empty one is the generic
// line), and the money chip from what the payment last read: captured is
// refunded (a failure after capture ends only once refunded: to the card,
// or another way, RefundedOutside, which the card never says where),
// anything else was never taken.
func transferCard(acct *Account, p *DomainPurchase, now time.Time) transferCardView {
	c := transferCardCopy
	st := transferStageOf(p)
	amount := plans.FormatMinor(p.Currency, transferRefundAmount(p))
	fill := strings.NewReplacer("{domain}", p.Domain, "{amount}", amount).Replace
	v := transferCardView{Eyebrow: domainsFill(domainsPageCopy.PageEyebrow, "{account}", acct.Name), Heading: c.Heading,
		Stage: st.Kind, PollError: c.PollError}
	tryAgain := &transferLink{Href: domainTransferURL(acct, p.Domain), Label: c.TryAgain}
	seeDomain := &transferLink{Href: domainPageURL(acct, p.Domain), Label: fill(c.SeeDomain)}
	didntMove := transferChip{Class: "chip-expired", Label: c.ChipFailed}
	notCharged := transferChip{Class: "chip-env", Label: c.ChipNotCharged}
	reason := p.Facts.RegistrarReason
	if reason == "" {
		reason = p.Reason
	}
	switch st.Kind {
	case "awaiting":
		v.Title, v.Lede = fill(c.AwaitingTitle), fill(c.AwaitingLede)
	case "sending", "waiting", "arrived":
		slow := st.Kind == "waiting" && !p.Facts.SubmittedAt.IsZero() && now.Sub(p.Facts.SubmittedAt) >= transferSlowAfter
		title, lede, note := transferMovingWords(st, slow)
		v.Title, v.Lede, v.Note = fill(title), fill(lede), note
		labels := transferStepLabels(st)
		for i, state := range st.Steps {
			step := transferStepView{State: state, Label: labels[i]}
			if i == 1 && state == "done" && !p.Facts.SubmittedAt.IsZero() {
				step.When, step.WhenISO = transferSentWhen(p.Facts.SubmittedAt, now), p.Facts.SubmittedAt.UTC().Format("2006-01-02")
			}
			v.Steps = append(v.Steps, step)
		}
	case "releasing":
		v.Title, v.Lede, v.Note = fill(c.FailedTitle), transferFailureWords(reason), c.ReleasingNote
		v.Chips = []transferChip{didntMove, notCharged}
	case "refunding":
		v.Title, v.Lede, v.Note = fill(c.FailedTitle), transferFailureWords(reason), fill(c.RefundingNote)
		v.Chips = []transferChip{didntMove, {Class: "chip-env", Label: c.ChipRefunding}}
	case "done":
		v.Done, v.Title, v.Lede = true, fill(c.DoneTitle), c.DoneLedeNoDate
		if r := p.Facts.Completed; r != nil && !r.Expires.IsZero() {
			v.Lede = domainsFill(c.DoneLede, "{date}", r.Expires.UTC().Format("2 Jan 2006"))
		}
		v.Primary, v.Ownership = seeDomain, c.Ownership
	case "failed":
		v.Title, v.Lede, v.Note = fill(c.FailedTitle), transferFailureWords(reason), c.NotChargedNote
		v.Chips = []transferChip{didntMove, notCharged}
		switch transferMoneyKey(p) {
		case "refunded_outside":
			v.Note, v.Chips[1].Label = fill(c.RefundedOutsideNote), c.ChipRefunded
		case "refunded":
			v.Note, v.Chips[1].Label = fill(c.RefundedNote), c.ChipRefunded
		}
		v.Primary = tryAgain
	case "expired":
		v.Title, v.Lede, v.Chips, v.Primary = fill(c.ExpiredTitle), fill(c.ExpiredLede), []transferChip{notCharged}, tryAgain
	case "unpaid":
		v.Title, v.Lede, v.Primary = fill(c.UnpaidTitle), c.UnpaidLede, seeDomain
	}
	v.Status = transferStageStatus(st)
	if v.Status == "" {
		v.Status = v.Title
	}
	v.Poll = purchaseLive(p.State)
	if v.Poll {
		v.Stale, v.Reload = c.StaleNote, transferLink{Href: domainPurchaseURL(acct.Sqid, p.ID), Label: c.Reload}
		v.Live = transferLiveStages(p.Domain)
	}
	return v
}

// domainPurchaseURL is a purchase's card, the page Checkout returns to.
// Checkouts prepared before Plan 2a return to the old app-scoped path,
// which redirects here (handleAppDomainPurchaseRedirect).
func domainPurchaseURL(account, id string) string {
	return "/a/" + url.PathEscape(account) + "/domains/purchases/" + url.PathEscape(id)
}

// buyContactFields is a contact's form fields. Required marks the fields
// the registrar needs; callers clear it where the fields may be hidden.
func buyContactFields(c registrar.Contact) []domainBuyField {
	fields := []domainBuyField{
		{Name: "FirstName", Value: c.FirstName, Autocomplete: "given-name"},
		{Name: "LastName", Value: c.LastName, Autocomplete: "family-name"},
		{Name: "Company", Value: c.Company, Autocomplete: "organization"},
		{Name: "Email", Value: c.Email, Type: "email", Autocomplete: "email"},
		{Name: "PhoneCountryCode", Value: c.PhoneCountryCode, Type: "tel", Autocomplete: "tel-country-code"},
		{Name: "Phone", Value: c.Phone, Type: "tel", Autocomplete: "tel-national"},
		{Name: "Street", Value: c.Street, Autocomplete: "address-line1"},
		{Name: "HouseNumber", Value: c.HouseNumber, Autocomplete: "address-line2"},
		{Name: "City", Value: c.City, Autocomplete: "address-level2"},
		{Name: "State", Value: c.State, Autocomplete: "address-level1"},
		{Name: "PostalCode", Value: c.PostalCode, Autocomplete: "postal-code"},
		{Name: "Country", Value: c.Country, Autocomplete: "country", Options: countryOptions(c.Country)},
	}
	for i := range fields {
		fields[i].Label = domainBuyCopy[fields[i].Name]
		if fields[i].Type == "" {
			fields[i].Type = "text"
		}
		fields[i].Required = fields[i].Name != "Company" && fields[i].Name != "HouseNumber" && fields[i].Name != "State"
	}
	fields[len(fields)-1].Label, fields[len(fields)-1].Choose = accountBuyCopy.Country, accountBuyCopy.Choose
	return fields
}

// contactFromForm is the contact a form posted, in buyContactFields' names.
func contactFromForm(r *http.Request) registrar.Contact {
	return registrar.Contact{FirstName: r.FormValue("FirstName"), LastName: r.FormValue("LastName"), Company: r.FormValue("Company"),
		Email: r.FormValue("Email"), PhoneCountryCode: r.FormValue("PhoneCountryCode"), Phone: r.FormValue("Phone"), Street: r.FormValue("Street"), HouseNumber: r.FormValue("HouseNumber"),
		City: r.FormValue("City"), State: r.FormValue("State"), PostalCode: r.FormValue("PostalCode"), Country: r.FormValue("Country")}
}

// renderPurchaseCard draws a purchase's card on the account's buy page, or
// a transfer's card.
func (s *Server) renderPurchaseCard(w http.ResponseWriter, r *http.Request, addr, raw string, acct *Account, v *domainBuyView) {
	p := s.accountPage(w, r, addr, raw, acct, RoleOwner)
	p.Title = domainBuyCopy["title"]
	p.ActiveNav = "domains"
	v.Back = domainsBase(acct) + "/domains"
	if purchaseKindOf(v.Purchase) == PurchaseKindTransfer {
		card := transferCard(acct, v.Purchase, time.Now())
		v.Transfer = &card
		p.Title = card.Heading
	}
	v.Point = domainPageURL(acct, v.Purchase.Domain)
	v.PointLabel = domainsFill(purchaseReadyCopy.OpenDomain, "{domain}", v.Purchase.Domain)
	v.Card = purchaseCard(v.Purchase, v.DomainState)
	v.Stages, v.StagesNoApp = domainPurchaseStages, domainPurchaseStagesNoApp
	v.NoApp = purchaseNoApp(v.Purchase)
	v.CardCopy = purchaseCardCopy
	p.DomainBuy = v
	s.render(w, http.StatusOK, "domain_buy", p)
}

// ---- the old app-scoped routes ----------------------------------------------
//
// Plan 1 bought from an app's Settings at /a/{sqid}/apps/{app}/domains/...;
// buying is the account's now. The old routes stay for open pages, stale
// forms and Checkouts prepared before the move, and only redirect. They
// check account membership (and a purchase's account), never that {app}
// still exists, so a Checkout return lands after its app was purged, or
// once its name belongs to a linked app (linkedpolicy.go: linkedAllow).

// appBuyRedirectGate is the redirects' gate: membership and CSRF on a
// POST. Nothing about the app is read.
func (s *Server) appBuyRedirectGate(w http.ResponseWriter, r *http.Request) (*Account, string, bool) {
	_, raw, acct, _, ok := s.account(w, r)
	if !ok {
		return nil, "", false
	}
	if r.Method == http.MethodPost && !csrfFormOK(r, raw) {
		s.renderMessage(w, r, http.StatusForbidden, domainBuyCopy["refused"], domainBuyCopy["csrf"])
		return nil, "", false
	}
	return acct, r.PathValue("app"), true
}

// handleAppDomainBuyRedirect answers the old buy page and its two stale
// form posts (check, buy) with the account's buy page, the app chosen.
// A post starts nothing.
func (s *Server) handleAppDomainBuyRedirect(w http.ResponseWriter, r *http.Request) {
	acct, app, ok := s.appBuyRedirectGate(w, r)
	if !ok {
		return
	}
	http.Redirect(w, r, domainBuyURL(acct.Sqid, app), http.StatusSeeOther)
}

// handleAppDomainPurchaseRedirect answers an old purchase card or status
// URL with the account's. A purchase that is not the account's is the
// same 404 as an unknown one.
func (s *Server) handleAppDomainPurchaseRedirect(w http.ResponseWriter, r *http.Request) {
	acct, _, ok := s.appBuyRedirectGate(w, r)
	if !ok {
		return
	}
	p, err := s.store.DomainPurchase(r.PathValue("id"))
	if err != nil {
		log.Printf("console: purchase redirect %s: %v", acct.Sqid, err)
		s.renderDoorRefusal(w, r, domainBuyUnavailable())
		return
	}
	if p == nil || p.AccountID != acct.ID {
		http.NotFound(w, r)
		return
	}
	to := domainPurchaseURL(acct.Sqid, p.ID)
	if strings.HasSuffix(r.Pattern, "/status") {
		to += "/status"
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, to, http.StatusSeeOther)
}
