package console

// The account's Domains page and a domain's own page (Plan 2a Task 8).
//
// Approved by delegation (Luna), 2026-11-19:
// docs/superpowers/specs/LUNA-COPY-RESULT-DOMAINS-2A.md, with the
// controller's rulings on its flags (InDayOne, InDaysToday, MoveHint; no
// Change card link until renewals exist). No registrar or DNS host is
// named, and nothing says a domain renews (renewals are Plan 3).
// {placeholders} are filled by the page. Apply later edits through a copy
// pass.
var domainsPageCopy = struct {
	Title, Eyebrow, PageEyebrow                        string
	TileLive, TileLiveValue, TileNotLive               string
	TileNextExpiry                                     string
	CountOne, CountMany                                string
	Buy, AddOwn, Add, Close                            string
	AddHost, AddHostPlaceholder, AttachTo, AttachToApp string
	NoApps                                             string
	EmptyTitle, EmptyLede, EmptyLedeAdd                string
	BoughtHere, Elsewhere, Buying, NotPointed          string
	ExpiresLine, NextYearLine, FollowPurchase          string
	PointAtApp, PointTo, PointToApp, PointNote         string
	InTrash                                            string
	Contacts, ContactsNote, ContactsEmpty              string
	Unread, NotFound                                   string
	Addresses, Detach, DetachLabel, DetachPlaceholder  string
	TileExpires, TileExpired, TilePrice                string
	InDays, InDayOne, InDaysToday, InWeeks             string
	MoveHint                                           string
	RegisteredTo, Name, Email, Country                 string
	DNS, DNSManaged                                    string
	RecordsToSet, RecordsNote, Or                      string
	RecordName, RecordType, RecordValue                string
	AllDomains                                         string
}{
	Title:              "Domains",
	Eyebrow:            "Account · {account}",
	PageEyebrow:        "Domains · {account}",
	TileLive:           "Addresses live",
	TileLiveValue:      "{live} of {total}",
	TileNotLive:        "{n} not live yet",
	TileNextExpiry:     "Next expiry",
	CountOne:           "1 domain",
	CountMany:          "{n} domains",
	Buy:                "Buy a domain",
	AddOwn:             "Add a domain you own",
	Add:                "Add",
	Close:              "Close",
	AddHost:            "Domain",
	AddHostPlaceholder: "www.example.com",
	AttachTo:           "Attach to",
	AttachToApp:        "Attach to {app}",
	NoApps:             "Create an app first.",
	EmptyTitle:         "No domains yet",
	EmptyLede:          "Buy one here, or add one you already own.",
	EmptyLedeAdd:       "Add one you already own.",
	BoughtHere:         "Bought here",
	Elsewhere:          "Registered elsewhere",
	Buying:             "Being bought",
	NotPointed:         "Not pointed at an app",
	ExpiresLine:        "Expires",
	NextYearLine:       "for another year",
	FollowPurchase:     "See the purchase",
	PointAtApp:         "Point at an app",
	PointTo:            "Point it at",
	PointToApp:         "Point at {app}",
	PointNote:          "The app answers at {domain} and www.{domain}.",
	InTrash:            "In Trash",
	Contacts:           "Saved contacts",
	ContactsNote:       "Changes apply to future purchases only.",
	ContactsEmpty:      "No saved contacts yet.",
	Unread:             "Could not read your domains. Try again.",
	NotFound:           "This account doesn’t use that domain.",
	Addresses:          "Addresses",
	Detach:             "Detach",
	DetachLabel:        "Type {host} to confirm detaching it",
	DetachPlaceholder:  "type {host} to confirm",
	TileExpires:        "Expires",
	TileExpired:        "expired",
	TilePrice:          "Price for another year",
	InDays:             "in {n} days",
	InDayOne:           "in 1 day",
	InDaysToday:        "today",
	InWeeks:            "in {n} weeks",
	RegisteredTo:       "Registered to",
	Name:               "Name",
	Email:              "Email",
	Country:            "Country",
	DNS:                "DNS",
	DNSManaged:         "The records for these addresses are managed for you.",
	RecordsToSet:       "DNS records to set",
	RecordsNote:        "Add these where {domain} is registered. Checks run every few minutes.",
	Or:                 "or",
	RecordName:         "Name",
	RecordType:         "Type",
	RecordValue:        "Value",
	AllDomains:         "All domains",
	MoveHint:           "To move this domain to another app, detach it first, then point it at the new app.",
}

// domainStateChips is an address's attach state as a chip: its words and
// its class. An empty state (the state read failed) is "checking", never
// blank. Approved by delegation (Luna), 2026-11-19, as above.
var domainStateChips = map[string][2]string{
	StateLive:        {"Live", "chip-health-ok"},
	StatePendingDNS:  {"Waiting for DNS", "chip-stale"},
	StateMisdirected: {"DNS points elsewhere", "chip-stale"},
	StateUnverified:  {"Waiting for proof", "chip-stale"},
	StateUnknown:     {"Could not check", "chip-stale"},
	StateFailed:      {"Not working", "chip-health-attention"},
	StateIssuingCert: {"Getting a certificate", "chip-env"},
	StateRegional:    {"Per region", "chip-env"},
	StateChecking:    {"Checking", "chip-env"},
}

// accountBuyCopy is the account's three-step buy, its saved-contact forms
// and the purchase card's words for a domain bought with no app (Plan 2a
// Task 9). Approved by delegation (Luna), 2026-11-19:
// docs/superpowers/specs/LUNA-COPY-RESULT-DOMAINS-2A.md, with the
// controller's ruling adding ReadyingLede (the no-app card between
// registration and payment, when the domain cannot be pointed yet).
// {domain} and {price} are filled by the page.
var accountBuyCopy = struct {
	Steps, StepName, StepApp, StepPay          string
	Country, Choose, PerYear                   string
	PointAt, NotYet, NotYetNote, ChooseApp     string
	Back, Next                                 string
	TilePrice, PriceDetail                     string
	TilePointsAt, PointsAtDetail, NotYetDetail string
	Order, OrderNotYet                         string
	RegisteredNote, FindContact, AddContact    string
	SavedForNext, Pay                          string
	Edit, Save, Remove, SaveContact            string
	ContactSaved, ContactAdded, ContactRemoved string
	ContactFailed                              string
	NoAppProgressLede, ReadyTitle, ReadyLede   string
	ReadyingLede                               string
}{
	Steps:          "Steps",
	StepName:       "Name",
	StepApp:        "App",
	StepPay:        "Details and pay",
	Country:        "Country",
	Choose:         "Choose",
	PerYear:        "{price} a year",
	PointAt:        "Point it at",
	NotYet:         "Not yet",
	NotYetNote:     "Point it at an app later.",
	ChooseApp:      "Choose an app, or Not yet.",
	Back:           "Back",
	Next:           "Next",
	TilePrice:      "Price",
	PriceDetail:    "{domain} for one year",
	TilePointsAt:   "Points at",
	PointsAtDetail: "{domain} and www",
	NotYetDetail:   "not pointed at an app yet",
	Order:          "Your order",
	OrderNotYet:    "Your order, not pointed at an app",
	RegisteredNote: "The domain will be registered to you.",
	FindContact:    "Find a contact",
	AddContact:     "Add a new contact",
	SavedForNext:   "Saved for future purchases.",
	Pay:            "Continue to payment",
	Edit:           "Edit",
	Save:           "Save",
	Remove:         "Remove",
	SaveContact:    "Save contact",
	ContactSaved:   "Contact saved.",
	ContactAdded:   "Contact added.",
	ContactRemoved: "Contact removed.",
	ContactFailed:  "Could not load or save your contacts. Try again.",

	NoAppProgressLede: "Payment received. We’re registering your domain. It usually takes a minute or two. You can leave this page.",
	ReadyTitle:        "{domain} is yours",
	ReadyLede:         "It’s registered and ready to point at an app.",
	ReadyingLede:      "Your domain is registered. We’re taking payment now. You can point it at an app when payment is complete.",
}

// domainAPICopy is the account domain API doors' own words (Plan 2a Task
// 10): the purchase door's refusal, and Unread, the CLI/API twin of
// domainsPageCopy.Unread (controller ruling: the browser's sentence-case
// text stays on pages). Approved by delegation (Luna), 2026-11-19:
// docs/superpowers/specs/LUNA-COPY-RESULT-DOMAINS-2A.md and its -FLAGS
// file.
var domainAPICopy = struct{ ChooseApp, Unread string }{
	ChooseApp: "choose an app to point the domain at, or choose not yet",
	Unread:    "could not read your domains. try again",
}

// domainPointRetryCopy is a bought domain's page when pointing it at an app
// is not finished: only one of the apex and www attached, or one still
// waiting for its proof. The owner points again at the same app.
// Approved by delegation (Luna), 2026-11-19:
// docs/superpowers/specs/LUNA-COPY-RESULT-DOMAINS-2A-FINAL.md.
// {domain} and {app} are filled by the page.
var domainPointRetryCopy = struct {
	Title, Note string
}{
	Title: "Finish pointing",
	Note:  "{domain} is not fully pointed at {app} yet. Point it again to finish.",
}

// purchaseReadyCopy is the done no-app purchase card's link to the domain's
// own page, which shows where the domain points now and offers Point while
// it points nowhere.
// Approved by delegation (Luna), 2026-11-19:
// docs/superpowers/specs/LUNA-COPY-RESULT-DOMAINS-2A-FINAL.md.
// {domain} is filled by the page.
var purchaseReadyCopy = struct {
	OpenDomain string
}{
	OpenDomain: "Open {domain}",
}

// Copy for transfers in (spec §12.3), approved by delegation (Luna), 2026-11-22:
// docs/superpowers/specs/LUNA-COPY-RESULT-TRANSFERS-1.md. No
// registrar or DNS host is named; nothing says the domain renews.

// domainDNSElsewhereCopy is a bought domain with no zone here (moved in by
// a transfer, its DNS hosted elsewhere): its chip, its DNS line, the note
// over its records to set (at its DNS host, not where it is registered),
// the owner's way to attach an address, and Point's refusal (lower case,
// as the point door's other refusals). {domain} is filled by the page.
var domainDNSElsewhereCopy = struct {
	Chip, Line, RecordsNote, AddAddress, PointRefused string
}{
	Chip:         "DNS hosted elsewhere",
	Line:         "{domain}’s DNS is hosted elsewhere, not here.",
	RecordsNote:  "{domain}’s DNS is hosted elsewhere, not here. Add these records at its DNS host. Checks run every few minutes.",
	AddAddress:   "Add an address",
	PointRefused: "this domain’s DNS is hosted elsewhere, so it can’t be pointed at an app here. attach its addresses to the app instead",
}

// domainMoveCopy is Move to Carloku on a domain registered elsewhere (its
// page's Registration section and its card's link), and a domain whose
// transfer is under way (its chip and the link to its card).
var domainMoveCopy = struct {
	Title, Move, Note, Moving, SeeMove string
}{
	Title:   "Registration",
	Move:    "Move to Carloku",
	Note:    "Move the registration here. Its DNS and email don’t change.",
	Moving:  "Moving here",
	SeeMove: "See the move",
}

// A live transfer's one-line status on its domain's card and page is its
// purchase card's (transferStatusLine), from transferCardCopy.

// domainPathsCopy is a domain page's Path routes section (#1722): every
// address with a published prefix map, each prefix and the hostname that
// serves it. Read-only; the note names the command that changes it.
var domainPathsCopy = struct {
	Title, Address, Path, ServedBy, Note string
}{
	Title:    "Path routes",
	Address:  "Address",
	Path:     "Path",
	ServedBy: "Goes to",
	Note:     "This is the published map. A request whose path starts with one of these segments goes to the app beside it, if that app can take it here. Everything else stays with the address’s own app. Change the map with carlos domains paths.",
}

// domainHostedCopy is the state detail of a domain's apex or www address
// when its zone is hosted here (bought here, not moved in): the member has
// nothing to create, and the point door is what writes those records
// (zonehost.ManagedFor), so the address lists none and says so instead
// (#2012). Nothing records whether the zone was pointed (a domain bought
// with no app and attached directly has a zone with no records), so the
// copy names the point command rather than saying the records are set.
// Checking replaces the no-edge-yet detail, Pending the no-record and
// points-elsewhere details, Unverified the add-the-TXT detail. {domain}
// is the registered domain and {app} the claim's app: a bare point would
// pick the app a project's .carlos/config names, which may not be it.
var domainHostedCopy = struct{ Checking, Pending, Unverified string }{
	Checking:   "We host the DNS for this domain, so there is nothing to create. Running carlos domains point {domain} --app {app} sets the records for this hostname. No edge has reported on it yet. Checks run every few minutes.",
	Pending:    "We host the DNS for this domain, so there is nothing to create. Running carlos domains point {domain} --app {app} sets the records for this hostname. DNS can take a few minutes to show them.",
	Unverified: "We host the DNS for this domain, so there is nothing to add. Running carlos domains point {domain} --app {app} sets the proof record for this hostname. Nothing is served for it until DNS shows the record. Then point the domain again to finish.",
}
