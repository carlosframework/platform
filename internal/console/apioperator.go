package console

import (
	"context"
	"log"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/svcrole"
)

// The operator doors, GET /api/cli/operator/...: what the operator pages
// show, for `carlos operator` and for an agent that watches for abuse
// (spec 2026-12-23-operator-review-and-suspension-design.md §4). They read
// the console's own database and write nothing.
//
// Whatever a customer can choose (an address, a name, a web address, an
// activity detail) is under a key named untrusted, and nothing outside such
// a key is theirs, so an agent can tell data from the console's own words.
// No answer holds an IP address, a token, a setting or app data.

// operatorDoorPrefix is every operator door's path. A service credential
// refused under it gets the bare 404 a person does (cliGateRefused).
const operatorDoorPrefix = "/api/cli/operator/"

const (
	operatorPeoplePageSize = 100
	operatorFeedPageSize   = 100
)

// operatorCopy is every sentence these doors and the moderator mint say.
var operatorCopy = map[string]string{
	"mint.ops_only": "a moderator credential can only be created in the ops account",
	"mint.no_app":   "a moderator credential isn’t bound to an app. leave out --app",
	"mint.browser":  "Create a moderator credential with carlos services create. Nothing was minted.",
	// What a moderator covers, where any other credential says "the whole
	// account" or "app shop", and when it ends.
	"cred.scope":    "the whole platform: reads, and stops abuse within its limits",
	"cred.expires":  "expires %s",
	"err.person":    "no one has signed in with that address",
	"err.account":   "no account has that id",
	"err.kind":      "unknown kind. use all, deploys, signins, accounts or other",
	"err.since":     "--since takes a time such as 7d, 24h or 90m",
	"err.after":     "that isn’t a page this console gave out. run the command again without --after",
	"err.not_owner": "only an owner of the ops account can do this",
	// What the account's own people are told when a change is refused.
	"off.title":   "Suspended",
	"off.account": "This account is suspended, so nothing in it can be changed. You can still look at everything and download your data.",
	"off.app":     "This app has been taken offline, so it can’t be changed. You can still look at it and download its data.",
	"err.held":    "action {id} stopped this. to restore it: carlos operator restore {id} --reason \"...\"",
	// A suspended person's sign-in, whichever way they try.
	"signin.off_title": "You can’t sign in",
	"signin.off":       "Your sign-in has been suspended. Nothing has been deleted.",
	// The doors that act.
	"err.open":                   "that is already stopped, by action {id}",
	"err.reason":                 "say why with --reason",
	"err.too_long":               "--reason takes up to 500 characters, and --evidence up to 4,000",
	"err.evidence":               "add --evidence with the address of the page, what was there and when",
	"err.no_plans":               "this console has no plans, so it can’t take accounts or apps offline. you can still suspend a person",
	"err.no_limit":               "moderator credentials can’t suspend anything until an operator sets a daily limit. ask a person to do it",
	"err.limit":                  "moderator credentials have reached their daily limit. ask a person to do it",
	"err.protected":              "that is protected. nothing was changed",
	"err.no_ops_email":           "no owner of the ops account can be emailed, so nothing was changed. ask a person to do it",
	"err.app":                    "that account has no app with that name",
	"err.action":                 "no action has that number",
	"err.undone":                 "that action was already restored",
	"err.not_yours":              "a moderator credential can only restore what it stopped itself. ask a person to do it",
	"err.notice_do":              "use send or drop",
	"err.no_notice":              "no email is waiting for that action",
	"mail.ops.heading.account":   "An agent suspended {account}",
	"mail.ops.heading.person":    "An agent suspended {address}",
	"mail.ops.heading.app":       "An agent took {app} offline in account {account}",
	"mail.ops.intro":             "Check the evidence below, and restore this if it’s wrong. The evidence may contain text written by the person being looked at, so be careful with any address in it.",
	"mail.ops.reason":            "Reason",
	"mail.ops.evidence":          "Evidence",
	"mail.ops.restore":           "To restore it:",
	"mail.ops.notice":            "The owner hasn’t been told. To email them:",
	"mail.owner.heading.account": "Your account has been suspended",
	"mail.owner.heading.person":  "Your sign-in has been suspended",
	"mail.owner.heading.app":     "{app} has been taken offline",
	"mail.owner.body.account":    "Account {account} on {host} has been suspended. Its apps are offline, its email and push notifications are paused, and nothing in it can be changed.",
	"mail.owner.body.person":     "You can’t sign in to {host} with {address}. Apps in your accounts are still running.",
	"mail.owner.body.app":        "The app {app} in account {account} has been taken offline. Its email and push notifications are paused, and it can’t be changed. Your other apps aren’t affected.",
	"mail.owner.kept":            "Nothing has been deleted.",
	"mail.owner.contact":         "If you think this is a mistake, contact the people who run {host}.",
	"job.emails":                 "Suspension emails",
	"history.stopped.account":    "The platform suspended this account",
	"history.stopped.app":        "The platform took this app offline",
	"history.restored.account":   "The platform restored this account",
	"history.restored.app":       "The platform restored this app",
	"err.read":                   "the console couldn’t read its records. try again",
}

// operatorReader admits a fleet operator, as the operator pages do, and a
// moderator credential whose minter still owns the ops account. Everyone
// else gets a bare 404. It answers the refusal itself.
func (s *Server) operatorReader(w http.ResponseWriter, r *http.Request) (Principal, bool) {
	p, _ := principalFrom(r.Context())
	var ok bool
	var err error
	switch p.Kind {
	case PrincipalUser:
		ok, err = s.store.IsOperator(p.Address)
	case PrincipalService:
		if p.Role == svcrole.Moderator && p.AccountID == OpsAccountID {
			var role string
			role, err = s.store.Role(OpsAccountID, p.Address)
			ok = role == RoleOwner
		}
	}
	if err != nil {
		log.Printf("console: operator door: %v", err)
	}
	if err != nil || !ok {
		http.NotFound(w, r)
		return Principal{}, false
	}
	w.Header().Set("Cache-Control", "no-store")
	return p, true
}

func operatorReadFailed(w http.ResponseWriter, what string, err error) {
	log.Printf("console: operator %s: %v", what, err)
	jsonError(w, http.StatusInternalServerError, operatorCopy["err.read"])
}

// opTime is t for the wire: nil, so left out, when it is zero.
func opTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

type operatorAddress struct {
	Address string `json:"address"`
}

type operatorName struct {
	Name string `json:"name"`
}

type operatorApp struct {
	Created    time.Time  `json:"created"`
	Expires    *time.Time `json:"expires,omitempty"`
	Demo       bool       `json:"demo"`
	Linked     bool       `json:"linked"`
	LastDeploy *time.Time `json:"last_deploy,omitempty"`
	Untrusted  struct {
		App string `json:"app"`
		// Address is the app's platform address, "" before its first
		// deploy. Custom domains are in the bucket and are not here.
		Address      string `json:"address"`
		LastDeployBy string `json:"last_deploy_by"`
		LastRelease  string `json:"last_release"`
	} `json:"untrusted"`
}

type operatorPersonAccount struct {
	Account   string        `json:"account"`
	Role      string        `json:"role"`
	Plan      string        `json:"plan"`
	Added     time.Time     `json:"added"`
	Apps      []operatorApp `json:"apps"`
	Untrusted operatorName  `json:"untrusted"`
}

type operatorPersonAnswer struct {
	Joined      time.Time               `json:"joined"`
	LastSeen    *time.Time              `json:"last_seen,omitempty"`
	AppsCreated int                     `json:"apps_created"`
	Accounts    []operatorPersonAccount `json:"accounts"`
	Untrusted   operatorAddress         `json:"untrusted"`
}

type operatorMemberView struct {
	Role      string          `json:"role"`
	Added     time.Time       `json:"added"`
	LastSeen  *time.Time      `json:"last_seen,omitempty"`
	Untrusted operatorAddress `json:"untrusted"`
}

type operatorAccountAnswer struct {
	Account   string               `json:"account"`
	Created   time.Time            `json:"created"`
	Deleted   bool                 `json:"deleted"`
	Plan      string               `json:"plan"`
	Members   []operatorMemberView `json:"members"`
	Apps      []operatorApp        `json:"apps"`
	Untrusted operatorName         `json:"untrusted"`
}

type operatorPersonRow struct {
	Joined      time.Time  `json:"joined"`
	LastSeen    *time.Time `json:"last_seen,omitempty"`
	Accounts    int        `json:"accounts"`
	AppsCreated int        `json:"apps_created"`
	Untrusted   struct {
		Address      string `json:"address"`
		FirstAccount string `json:"first_account"`
	} `json:"untrusted"`
}

// operatorPeopleAnswer is one page. Next is the after that carries on, ""
// on the last page: people who join meanwhile push the list down, so a row
// may repeat on the next page and none is missed.
type operatorPeopleAnswer struct {
	Total  int                 `json:"total"`
	Next   string              `json:"next"`
	People []operatorPersonRow `json:"people"`
}

type operatorEntry struct {
	ID        int64     `json:"id"`
	At        time.Time `json:"at"`
	Account   string    `json:"account"`
	Action    string    `json:"action"`
	Untrusted struct {
		Who         string `json:"who"`
		AccountName string `json:"account_name"`
		App         string `json:"app"`
		Detail      string `json:"detail"`
	} `json:"untrusted"`
}

type operatorActivityAnswer struct {
	Next    string          `json:"next"`
	Entries []operatorEntry `json:"entries"`
}

func (s *Server) operatorAppView(r OperatorAppRow) operatorApp {
	v := operatorApp{Created: r.Created, Expires: opTime(r.ExpiresAt), Demo: r.Demo, Linked: r.Linked, LastDeploy: opTime(r.LastDeploy)}
	v.Untrusted.App, v.Untrusted.Address = r.App, s.opAppAddress(r)
	v.Untrusted.LastDeployBy, v.Untrusted.LastRelease = r.LastDeployBy, maskIPs(opReleaseText(r.LastDetail))
	return v
}

// opWholeNumber is raw as a whole number above 0; 0 when it is empty. ok is
// false for anything else.
func opWholeNumber(raw string) (n int64, ok bool) {
	if raw == "" {
		return 0, true
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	return n, err == nil && n > 0
}

// operatorDetailActions is the actions whose detail these doors return: who
// published what, and where. Most other details can hold a setting's value,
// which the doors never return, so any action not named here, a new one
// included, shows its name alone. "create" is out for that reason: it can
// name the app's default region (createview.go). Add one only after reading
// every line that writes its detail.
var operatorDetailActions = map[string]bool{
	"promote": true, "rollback": true, "ship": true,
	auditFirstSignin: true, auditSignin: true, auditInviteSent: true, auditInviteAccepted: true,
	auditAccountCreated: true, auditAccountDeleted: true,
	"rename": true, "move": true, "trash": true, "restore": true, "purge": true, "expire": true,
	"domain-attach": true, "domain-detach": true,
}

// operatorActor is the address the activity of who is stored under: their
// users row's, or, for history with no such row, the spelling given and
// then its lower-cased form, as operatorPersonNamed tries them. "" when
// nothing is stored under either.
func (s *Server) operatorActor(ctx context.Context, who string) (string, error) {
	p, err := s.operatorPersonNamed(ctx, who)
	if err != nil {
		return "", err
	}
	if p != nil {
		return p.Address, nil
	}
	for _, address := range []string{strings.TrimSpace(who), opCanonicalAddress(who)} {
		did, err := s.store.ActivityFeedContext(ctx, ActivityFilter{Actor: address}, 0, 1)
		if err != nil {
			return "", err
		}
		if len(did) > 0 {
			return address, nil
		}
	}
	return "", nil
}

// opNext is the after that carries on from n: n alone, or with the page's
// own since behind a dot, so that every page of a list is cut where its
// first one was.
func opNext(n int64, since time.Time) string {
	next := strconv.FormatInt(n, 10)
	if !since.IsZero() {
		next += "." + strconv.FormatInt(since.Unix(), 10)
	}
	return next
}

// opSinceAfter reads since (Unix seconds) and after (opNext's form, whose
// own since wins), answering the 400 itself when either is malformed.
func opSinceAfter(w http.ResponseWriter, v url.Values) (since time.Time, after int64, ok bool) {
	at, ok := opWholeNumber(v.Get("since"))
	if !ok {
		jsonError(w, http.StatusBadRequest, operatorCopy["err.since"])
		return time.Time{}, 0, false
	}
	page, cut, paged := strings.Cut(v.Get("after"), ".")
	after, ok = opWholeNumber(page)
	if ok && paged {
		at, ok = opWholeNumber(cut)
		ok = ok && at > 0 && after > 0
	}
	if !ok {
		jsonError(w, http.StatusBadRequest, operatorCopy["err.after"])
		return time.Time{}, 0, false
	}
	return timeOrZero(at), after, true
}

// handleAPIOperatorPeople is GET /api/cli/operator/people.
func (s *Server) handleAPIOperatorPeople(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.operatorReader(w, r); !ok {
		return
	}
	q := r.URL.Query()
	since, after, ok := opSinceAfter(w, q)
	if !ok {
		return
	}
	f := OperatorPeopleFilter{Search: strings.TrimSpace(q.Get("q")), Since: since,
		Domain: strings.TrimPrefix(strings.TrimSpace(q.Get("domain")), "@")}
	rows, total, more, err := s.store.OperatorPeople(r.Context(), f, int(after), operatorPeoplePageSize)
	if err != nil {
		operatorReadFailed(w, "people", err)
		return
	}
	v := operatorPeopleAnswer{Total: total, People: []operatorPersonRow{}}
	for _, p := range rows {
		row := operatorPersonRow{Joined: p.Joined, LastSeen: opTime(p.LastSeen), Accounts: p.Accounts, AppsCreated: p.Apps}
		row.Untrusted.Address, row.Untrusted.FirstAccount = p.Address, p.FirstAccount
		v.People = append(v.People, row)
	}
	if more {
		v.Next = opNext(after+int64(len(rows)), since)
	}
	writeJSON(w, http.StatusOK, v)
}

// handleAPIOperatorPerson is GET /api/cli/operator/people/{address}.
func (s *Server) handleAPIOperatorPerson(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.operatorReader(w, r); !ok {
		return
	}
	p, err := s.operatorPersonNamed(r.Context(), r.PathValue("address"))
	if err != nil {
		operatorReadFailed(w, "person", err)
		return
	}
	if p == nil {
		jsonError(w, http.StatusNotFound, operatorCopy["err.person"])
		return
	}
	ids := make([]int64, len(p.Accounts))
	for i, a := range p.Accounts {
		ids[i] = a.ID
	}
	apps, err := s.store.OperatorAppsOf(r.Context(), ids)
	if err != nil {
		operatorReadFailed(w, "person's apps", err)
		return
	}
	v := operatorPersonAnswer{Joined: p.Joined, LastSeen: opTime(p.LastSeen), AppsCreated: p.Apps,
		Accounts: []operatorPersonAccount{}, Untrusted: operatorAddress{p.Address}}
	for _, a := range p.Accounts {
		held := operatorPersonAccount{Account: a.Sqid, Role: a.Role, Plan: a.Plan, Added: a.Added,
			Apps: []operatorApp{}, Untrusted: operatorName{a.Name}}
		for _, app := range apps {
			if app.AccountID == a.ID {
				held.Apps = append(held.Apps, s.operatorAppView(app))
			}
		}
		v.Accounts = append(v.Accounts, held)
	}
	writeJSON(w, http.StatusOK, v)
}

// handleAPIOperatorAccount is GET /api/cli/operator/accounts/{account}, the
// account's sqid. A deleted account answers too: its history is still
// history.
func (s *Server) handleAPIOperatorAccount(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.operatorReader(w, r); !ok {
		return
	}
	a, err := s.store.OperatorAccountDetail(r.Context(), r.PathValue("account"))
	if err != nil {
		operatorReadFailed(w, "account", err)
		return
	}
	if a == nil {
		jsonError(w, http.StatusNotFound, operatorCopy["err.account"])
		return
	}
	members, err := s.store.OperatorMembers(r.Context(), a.ID)
	if err != nil {
		operatorReadFailed(w, "account's members", err)
		return
	}
	apps, err := s.store.OperatorAppsOf(r.Context(), []int64{a.ID})
	if err != nil {
		operatorReadFailed(w, "account's apps", err)
		return
	}
	v := operatorAccountAnswer{Account: a.Sqid, Created: a.Created, Deleted: a.Deleted, Plan: a.Plan,
		Members: []operatorMemberView{}, Apps: []operatorApp{}, Untrusted: operatorName{a.Name}}
	for _, m := range members {
		v.Members = append(v.Members, operatorMemberView{Role: m.Role, Added: m.Added, LastSeen: opTime(m.LastSeen),
			Untrusted: operatorAddress{m.Address}})
	}
	for _, app := range apps {
		v.Apps = append(v.Apps, s.operatorAppView(app))
	}
	writeJSON(w, http.StatusOK, v)
}

// handleAPIOperatorActivity is GET /api/cli/operator/activity: the Activity
// page's rows, newest first, with its filters. Unlike the page, a kind, an
// account or an address it does not know is refused: an agent must not read
// a mistyped filter as "nothing happened". An address with history is known
// even with no users row.
func (s *Server) handleAPIOperatorActivity(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.operatorReader(w, r); !ok {
		return
	}
	q := r.URL.Query()
	since, after, ok := opSinceAfter(w, q)
	if !ok {
		return
	}
	kind := feedKindOf(q.Get("kind"))
	if k := q.Get("kind"); k != "" && kind.Key != k {
		jsonError(w, http.StatusBadRequest, operatorCopy["err.kind"])
		return
	}
	f := kind.filter()
	if who := q.Get("who"); strings.TrimSpace(who) != "" {
		var err error
		if f.Actor, err = s.operatorActor(r.Context(), who); err != nil {
			operatorReadFailed(w, "activity's person", err)
			return
		}
		if f.Actor == "" {
			jsonError(w, http.StatusNotFound, operatorCopy["err.person"])
			return
		}
	}
	if sqid := q.Get("account"); sqid != "" {
		a, err := s.store.OperatorAccountBySqidContext(r.Context(), sqid)
		if err != nil {
			operatorReadFailed(w, "activity's account", err)
			return
		}
		if a == nil {
			jsonError(w, http.StatusNotFound, operatorCopy["err.account"])
			return
		}
		f.AccountID = a.ID
	}
	rows, err := s.store.ActivityFeedSince(r.Context(), f, since, after, operatorFeedPageSize+1)
	if err != nil {
		operatorReadFailed(w, "activity", err)
		return
	}
	v := operatorActivityAnswer{Entries: []operatorEntry{}}
	if len(rows) > operatorFeedPageSize {
		rows = rows[:operatorFeedPageSize]
		v.Next = opNext(rows[len(rows)-1].ID, since)
	}
	for _, row := range rows {
		e := operatorEntry{ID: row.ID, At: row.At, Account: row.AccountSqid, Action: row.Action}
		e.Untrusted.Who, e.Untrusted.AccountName = row.Address, row.AccountName
		e.Untrusted.App = row.App
		if operatorDetailActions[row.Action] {
			e.Untrusted.Detail = maskIPs(row.Detail)
		}
		v.Entries = append(v.Entries, e)
	}
	writeJSON(w, http.StatusOK, v)
}

// opIPWord is a word that could be an IP address, with a port or a prefix
// length.
var opIPWord = regexp.MustCompile(`[0-9A-Za-z:.%]+(/[0-9]{1,3})?`)

// maskIPs is s with every IP address in it, prefix length and port
// included, replaced: a customer's own rules can put a visitor's address
// in an activity detail, and these doors never return one. An address is a
// whole word, or all of one after a label and a colon (peer:203.0.113.7),
// so a version or a Ruby constant is left alone.
func maskIPs(s string) string {
	return opIPWord.ReplaceAllStringFunc(s, func(word string) string {
		bare := strings.TrimRight(word, ".:%")
		for at := 0; ; {
			if isIPText(bare[at:]) {
				return bare[:at] + "[ip address]" + word[len(bare):]
			}
			colon := strings.IndexByte(bare[at:], ':')
			if colon < 0 {
				return word
			}
			at += colon + 1
		}
	})
}

// isIPText says whether s is an IP address, alone or with a prefix length
// or a port.
func isIPText(s string) bool {
	if _, err := netip.ParseAddr(s); err == nil {
		return true
	}
	if _, err := netip.ParsePrefix(s); err == nil {
		return true
	}
	_, err := netip.ParseAddrPort(s)
	return err == nil
}
