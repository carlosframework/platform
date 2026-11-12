package console

// Account subdomains in the console (spec docs/superpowers/specs/
// 2026-11-11-account-subdomains-design.md §4.2, §4.3 and §4.5).
//
// Under Paul's choice B (rev 3) the label directly under the apps domain is
// platform-owned. A new host two or more labels under the apps domain, or a
// one-label host L.<apps> whose claim gains coverage below it, may only be
// created when L is the creator's own sqid or a subdomain it holds. Every
// console door that creates such a host asks createRefusal; the doors that
// already asked domainHostPolicy keep doing so, and its
// otherAccountsNamespace now knows held names as well as sqids.
//
// The rule only refuses new hosts. Re-attaching or changing a claim an
// account already holds (without new coverage) is not a create, so hosts
// made before the rule keep working.
//
// namespaceView is read once per request (loadNamespaces, one claim
// listing through the claim cache). A namespace claim that is listed but
// does not read counts as held by an unknown account: creating under that
// label is refused for everyone, and assigning that name is refused, until
// the read succeeds.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// namespaceView is the account namespaces in force under the apps domain,
// as one claim listing showed them: byName maps a held name to its
// account's sqid, byAccount a sqid to its name (domains.AccountNamespaces),
// and unread holds the names whose namespace claim was listed but could not
// be trusted this read, with unreadBy the account each such claim names
// when anything read said ("" when nothing did). retired holds the names
// whose claim a remove retired (spec §4.3, rev 4): such a name is nobody's
// for create purposes (labelOwner, so every create under it is refused,
// its old holder's included), the account that held it has no name, and
// only the assignment door looks at it again. The zero value holds no
// names, which is what a door that decides from sqids alone (detach, paths)
// passes.
type namespaceView struct {
	byName    map[string]string
	byAccount map[string]string
	unread    map[string]bool
	unreadBy  map[string]string
	retired   map[string]domains.RetiredNamespace
}

// mayHoldUnread reports whether account may hold a name this read could not
// trust: an unread namespace claim that names account, or names nobody
// known. A reader that answers "account has no name" must not, while this
// is true.
func (v namespaceView) mayHoldUnread(account string) bool {
	for name := range v.unread {
		if by := v.unreadBy[name]; by == "" || by == account {
			return true
		}
	}
	return false
}

// labelOwner is the account whose namespace label, one label directly under
// the apps domain, is: a name some account holds → that account; a
// sqid-shaped label → the label itself (whether or not an account holds it,
// which is otherAccountsNamespace's question); a name whose claim did not
// read → ("", false), held by an account nobody can name. Anything else is
// nobody's: ("", true).
//
// The held name is asked first: a name may be a 7-letter frozen-alphabet
// word (§4.2 rule 2 allows it), and while it is held it is that account's.
func (v namespaceView) labelOwner(label string) (owner string, known bool) {
	if v.unread[label] {
		return "", false
	}
	if acct, ok := v.byName[label]; ok {
		return acct, true
	}
	if domains.ValidSqid(label) {
		return label, true
	}
	return "", true
}

// loadNamespaces reads the namespace view: one ListWithUnread through the
// console's claim cache. A claim at the key of a label that can never be a
// name (one SubdomainRuleRefusal refuses, a short sqid-shaped label above
// all) is left out, read or not. Strict where it matters: a claim with
// AccountNamespace set at a namespace host that AccountNamespaces does not
// trust (pending, carrying anything but the namespace, an invalid account)
// counts as unread rather than as no name, and so does any claim at a
// namespace host whose body did not read (it may be a namespace claim). A
// retired claim the rules trust (domains.RetiredAccountNamespaces) is
// neither: it goes to retired. A listing that fails is an error; the
// caller decides what that means (a door refuses, a display site shows
// hosts unchanged).
func (s *Server) loadNamespaces(ctx context.Context) (namespaceView, error) {
	domain := s.appsDomain()
	if domain == "" {
		return namespaceView{}, nil
	}
	if s.cfg.Releases == nil {
		return namespaceView{}, errors.New("console: namespaces: no deployment bucket")
	}
	claims, unread, err := s.claims.ListWithUnread(ctx, s.cfg.Releases)
	if err != nil {
		return namespaceView{}, fmt.Errorf("console: namespaces: %w", err)
	}
	// Only a label that could ever be a name counts (SubdomainRuleRefusal:
	// the shape, the reserved labels, the sqid-shaped floor). The door
	// refuses every other one, so a claim at such a key is a direct bucket
	// write, and it must never make another account's sqid label, bdq in
	// *.bdq.<apps>, someone's name: the sqid stays its own account's.
	nameable := func(name string) bool { return domains.SubdomainRuleRefusal(name) == "" }
	var kept []domains.Claim
	for _, c := range claims {
		if name, ok := domains.ParseNamespaceHost(c.Host, domain); !ok || nameable(name) {
			kept = append(kept, c)
		}
	}
	v := namespaceView{unread: map[string]bool{}, unreadBy: map[string]string{}}
	v.byName, v.byAccount = domains.AccountNamespaces(kept, domain)
	v.retired = domains.RetiredAccountNamespaces(kept, domain)
	for _, u := range unread {
		if name, ok := domains.ParseNamespaceHost(u.Host, domain); ok && nameable(name) {
			v.unread[name] = true
			v.unreadBy[name] = u.Account
		}
	}
	for _, c := range kept {
		if !c.AccountNamespace {
			continue
		}
		if name, ok := domains.ParseNamespaceHost(c.Host, domain); ok {
			_, held := v.byName[name]
			if _, retired := v.retired[name]; !held && !retired {
				v.unread[name] = true
				v.unreadBy[name] = c.Account
				sayUntrustedNamespaceOnce(c)
			}
		}
	}
	return v, nil
}

// untrustedNamespaceSaid holds the namespace claims already logged as
// untrusted, so the line is written once per claim revision per process,
// not on every request that loads the view.
var untrustedNamespaceSaid sync.Map

// sayUntrustedNamespaceOnce logs a namespace claim the view counts as
// unread because AccountNamespaces does not trust it (pending, carrying
// more than the namespace, or an invalid account). No door writes such a
// claim, so only a direct bucket write gets here, and every create under
// its label is refused until an operator fixes or removes the claim: the
// line names it so they can.
func sayUntrustedNamespaceOnce(c domains.Claim) {
	key := c.Host + "\x00" + c.Account + "\x00" + c.CreatedAt
	if _, said := untrustedNamespaceSaid.LoadOrStore(key, true); !said {
		log.Printf("console: namespace claim %s (account %q) is not one this console trusts (pending, or carrying more than the namespace); every create under it is refused until it is fixed or removed", c.Host, c.Account)
	}
}

// appsDomain is the deployment's apps domain, normalized.
func (s *Server) appsDomain() string {
	return strings.ToLower(strings.TrimSpace(s.cfg.AppsDomain))
}

// appsLabel is the label directly under the apps domain that host is at or
// under, and how many labels host has under the apps domain: ("bdq", 2) for
// shop.bdq.<apps>, ("bdq", 1) for bdq.<apps>. ("", 0) when host is not
// under the apps domain (the apps domain itself included), or there is
// none.
func (s *Server) appsLabel(host string) (label string, depth int) {
	domain := s.appsDomain()
	if domain == "" {
		return "", 0
	}
	rest, ok := strings.CutSuffix(host, "."+domain)
	if !ok || rest == "" {
		return "", 0
	}
	return rest[strings.LastIndex(rest, ".")+1:], strings.Count(rest, ".") + 1
}

// createKind says what a door's write would create.
type createKind int

const (
	// createNewHost: a new claim, record or route at host.
	createNewHost createKind = iota + 1
	// createExpandsCoverage: a claim on host turns Catchall from false to
	// true (Wildcard+Catchall), so new names below host would serve.
	createExpandsCoverage
)

// createRefusal reports whether account may NOT create host: true unless the
// label directly under the apps domain is account's sqid or a name account
// holds. It applies to a host two or more labels under the apps domain, to a
// one-label host L.<apps> whose claim gains coverage below it
// (createExpandsCoverage), and to an instance catch-all "*.L.<apps>" or
// deeper, whose host the caller passes as written. Anything else, and
// anything outside the apps domain, is not this rule's.
//
// The door decides kind, and whether to ask at all, from the claim it has
// read: re-attaching or changing a claim the account already holds without
// new coverage is not a create (namespaceCreateRefusal). An unread label
// refuses everyone.
func (s *Server) createRefusal(v namespaceView, host, account string, kind createKind) bool {
	h, star := strings.CutPrefix(host, "*.")
	label, depth := s.appsLabel(h)
	if label == "" {
		return false
	}
	if depth == 1 && !star && kind != createExpandsCoverage {
		return false
	}
	owner, known := v.labelOwner(label)
	return !known || account == "" || owner != account
}

// createDoorRefusal is the answer to a create createRefusal refused, in the
// approved copy, naming <label>.<apps>: the retryable answer when the
// label's claim did not read; the other-account answer when another account
// holds the label as a name, or as its sqid (live or deleted,
// AccountAnyBySqid, the lookup otherAccountsNamespace makes); and otherwise
// the answer naming the fix (an operator assigns the label), or, for a label
// that can never be a name (SubdomainRuleRefusal), the answer that says to
// use the account's own label or a custom domain instead. A sqid-shaped
// label no account has held is nobody's. The text never names the other
// account. Only the refusal path pays the lookup.
func (s *Server) createDoorRefusal(v namespaceView, host, account string) *doorRefusal {
	label, _ := s.appsLabel(strings.TrimPrefix(host, "*."))
	where := label + "." + s.appsDomain()
	unreadable := &doorRefusal{Status: http.StatusBadGateway, Msg: fmt.Sprintf(subdomainCreateUnreadableCopy, where)}
	other := &doorRefusal{Status: http.StatusUnprocessableEntity, Msg: fmt.Sprintf(subdomainCreateOtherAccountCopy, where)}
	owner, known := v.labelOwner(label)
	switch {
	case !known:
		return unreadable
	case owner == "" || owner == account:
	case v.byName[label] != "":
		return other
	case s.store == nil:
		return unreadable
	default:
		a, _, err := s.store.AccountAnyBySqid(owner)
		if err != nil {
			log.Printf("console: namespace: account lookup for %s: %v", where, err)
			return unreadable
		}
		if a != nil {
			return other
		}
	}
	// Nobody's. A label §4.2 refuses as a name (a short sqid-shaped one, a
	// reserved one) can never be assigned, so the fix the unassigned answer
	// names is not on offer for it.
	if domains.SubdomainRuleRefusal(label) != "" {
		return &doorRefusal{Status: http.StatusUnprocessableEntity, Msg: fmt.Sprintf(subdomainCreateUnassignableCopy, where)}
	}
	return &doorRefusal{Status: http.StatusUnprocessableEntity, Msg: fmt.Sprintf(subdomainCreateUnassignedCopy, where)}
}

// servesBelow reports whether c serves names below its host right now: a
// verified claim with both Wildcard and Catchall (the box derives the
// catch-all row only for those, domains/aliases.go). A pending claim, or
// one with Catchall but not Wildcard, serves nothing below it.
func servesBelow(c *domains.Claim) bool {
	return c != nil && !c.Pending && c.Wildcard && c.Catchall
}

// namespaceCreateRefusal is a door's decision for a write at host, given
// the claim the door read there (nil when there is none) and whether the
// claim will serve names below host once the write lands (coverageAfter).
// A claim account already holds at host is not a new host, whoever's label
// it sits under; coverage it does not serve before the write and does
// after is new, and is a create under the label (createExpandsCoverage)
// however it comes about: Catchall turned on, Wildcard turned on beside a
// Catchall, or a pending claim with both verified. nil means the write may
// go ahead as far as the namespace is concerned.
func (s *Server) namespaceCreateRefusal(v namespaceView, host, account string, cur *domains.Claim, coverageAfter bool) *doorRefusal {
	held := cur != nil && cur.Account == account
	if !held && s.createRefusal(v, host, account, createNewHost) {
		return s.createDoorRefusal(v, host, account)
	}
	if coverageAfter && !(held && servesBelow(cur)) && s.createRefusal(v, host, account, createExpandsCoverage) {
		return s.createDoorRefusal(v, host, account)
	}
	return nil
}

// attachCreateRefusal is namespaceCreateRefusal for the attach doors. It
// reads host's claim only when the label is not the account's (the common
// case, the account's own sqid or a host outside the apps domain, costs
// nothing); a read that fails refuses, retryably. The attach itself never
// sets a capability, but it can verify a pending claim, which activates the
// Wildcard+Catchall that claim already carries, so that is coverage after
// too; wantCatchall is a door's request to turn Catchall on in the same
// call.
//
// When the decision rested on that read, the attach must write against
// exactly what was read: the returned pin is handed to the claim write
// (withClaimPin), which refuses if the claim has gone or changed since,
// and never creates in its place. Without it, the account detaching its
// own claim between this read and the write would let the attach create a
// fresh claim under a label that is not its own.
func (s *Server) attachCreateRefusal(ctx context.Context, v namespaceView, host, account string, wantCatchall bool) (*claimPin, *doorRefusal) {
	if !s.createRefusal(v, host, account, createNewHost) && !s.createRefusal(v, host, account, createExpandsCoverage) {
		return nil, nil
	}
	label, _ := s.appsLabel(host)
	unreadable := &doorRefusal{Status: http.StatusBadGateway, Msg: fmt.Sprintf(subdomainCreateUnreadableCopy, label+"."+s.appsDomain())}
	cur, etag, err := domains.GetClaimETag(ctx, s.cfg.Releases, host)
	switch {
	case errors.Is(err, os.ErrNotExist):
		cur, etag = nil, ""
	case err != nil:
		log.Printf("console: namespace: claim read for %s: %v", host, err)
		return nil, unreadable
	}
	held := cur != nil && cur.Account == account
	coverageAfter := wantCatchall || (held && cur.Wildcard && cur.Catchall)
	if ref := s.namespaceCreateRefusal(v, host, account, cur, coverageAfter); ref != nil {
		return nil, ref
	}
	return &claimPin{host: host, etag: etag, present: cur != nil,
		gone: s.createDoorRefusal(v, host, account), moved: unreadable}, nil
}

// claimPin is the revision of host's claim (or its absence) that a door's
// namespace decision was made on, and the answers the write gives when the
// claim is no longer that: gone (the decision admitted an existing claim
// that has since been removed: writing now would be a create, which the
// label does not allow) and moved (it changed: judged on a stale read, so
// try again).
type claimPin struct {
	host, etag string
	present    bool
	gone       *doorRefusal
	moved      *doorRefusal
}

// claimPinError is a pinned claim write refused because the claim is not
// what the decision read. claimRefusal answers it with its refusal.
type claimPinError struct{ ref *doorRefusal }

func (e *claimPinError) Error() string { return "console: namespace: " + e.ref.Msg }

type claimPinKey struct{}

// withClaimPin carries p to the claim write of this request
// (attachDomainClaim). A nil p carries nothing.
func withClaimPin(ctx context.Context, p *claimPin) context.Context {
	if p == nil {
		return ctx
	}
	return context.WithValue(ctx, claimPinKey{}, p)
}

// claimPinFor is the pin ctx carries for host, or nil.
func claimPinFor(ctx context.Context, host string) *claimPin {
	p, _ := ctx.Value(claimPinKey{}).(*claimPin)
	if p == nil || p.host != host {
		return nil
	}
	return p
}

// pinnedClaimStore is a release.Store whose one claim key answers only as
// the pin read it. A Get of the key that finds it gone, changed, or present
// where it was absent fails with the pin's refusal, so the claim writer
// (domains.AttachClaimProven, which reads before it writes and re-reads
// after a lost CAS) stops instead of creating or converging; a Put of the
// key is admitted only conditional on the pinned revision. Every other key
// passes through.
type pinnedClaimStore struct {
	release.Store
	key string
	pin *claimPin
}

func (p pinnedClaimStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	body, etag, err := p.Store.Get(ctx, key)
	if key != p.key {
		return body, etag, err
	}
	switch {
	case errors.Is(err, os.ErrNotExist) && p.pin.present:
		return nil, "", &claimPinError{p.pin.gone}
	case errors.Is(err, os.ErrNotExist):
		return body, etag, err
	case err != nil:
		return body, etag, err
	case !p.pin.present || etag != p.pin.etag:
		return nil, "", &claimPinError{p.pin.moved}
	}
	return body, etag, nil
}

func (p pinnedClaimStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if key == p.key {
		want := ""
		if p.pin.present {
			want = p.pin.etag
		}
		if ifMatch != want {
			if p.pin.present && ifMatch == "" {
				return "", &claimPinError{p.pin.gone}
			}
			return "", &claimPinError{p.pin.moved}
		}
	}
	return p.Store.Put(ctx, key, body, ifMatch)
}

// claimStoreFor is the store the claim write for host goes through: the
// deployment bucket, pinned when the request's namespace decision rested on
// the claim's revision.
func (s *Server) claimStoreFor(ctx context.Context, host string) release.Store {
	if p := claimPinFor(ctx, host); p != nil {
		return pinnedClaimStore{Store: s.cfg.Releases, key: domains.ClaimKey(host), pin: p}
	}
	return s.cfg.Releases
}

// doorNamespaces loads the view for a door that may create host. A host
// outside the apps domain needs no view: the zero one comes back and
// nothing is listed. Under the apps domain, a listing that fails refuses
// (every attach or create there, the account's own sqid included), and so
// does a host under a label whose namespace claim did not read; both with
// the retryable answer.
func (s *Server) doorNamespaces(ctx context.Context, host string) (namespaceView, *doorRefusal) {
	domain := s.appsDomain()
	h := strings.TrimPrefix(host, "*.")
	if domain == "" || (h != domain && !strings.HasSuffix(h, "."+domain)) {
		return namespaceView{}, nil
	}
	label, _ := s.appsLabel(h)
	where := domain
	if label != "" {
		where = label + "." + domain
	}
	v, err := s.loadNamespaces(ctx)
	if err != nil {
		log.Printf("console: namespace: %s: %v — refusing", host, err)
		return namespaceView{}, &doorRefusal{Status: http.StatusBadGateway, Msg: fmt.Sprintf(subdomainCreateUnreadableCopy, where)}
	}
	if label != "" && v.unread[label] {
		return v, &doorRefusal{Status: http.StatusBadGateway, Msg: fmt.Sprintf(subdomainCreateUnreadableCopy, where)}
	}
	return v, nil
}

// occupant is one thing that lives at or under a name: a claim, an instance
// record, or a pending allocation (a console create whose record is not
// written yet, which recovery writes later without a door).
type occupant struct {
	Host    string `json:"host"`
	Account string `json:"account"`
	App     string `json:"app"`
	Source  string `json:"source"`
}

// The occupant sources.
const (
	occupantClaim      = "claim"
	occupantRecord     = "record"
	occupantAllocation = "pending allocation"
)

// namespaceOccupants walks everything at or under <name>.<apps>: claims
// (the one-label apex included; the name's own namespace claim is the name,
// not an occupant), declared instance records (provision.RecordHostDeclared
// Under, ownership from the key) and pending allocations. Strict: a listing
// that fails, a claim at or under the name that did not read, or a record
// walk that is incomplete is an error, never a shorter list. Assignment, its
// re-read after the write, show and remove all use this one walk. Sorted by
// host, then account, app and source.
func (s *Server) namespaceOccupants(ctx context.Context, name string) ([]occupant, error) {
	domain := s.appsDomain()
	if domain == "" {
		return nil, errors.New("console: namespace occupants: no apps domain")
	}
	if s.cfg.Releases == nil {
		return nil, errors.New("console: namespace occupants: no deployment bucket")
	}
	if s.store == nil {
		return nil, errors.New("console: namespace occupants: no console store")
	}
	root := name + "." + domain
	under := func(host string) bool {
		host = strings.TrimPrefix(host, "*.")
		return host == root || strings.HasSuffix(host, "."+root)
	}
	self := domains.NamespaceHost(name, domain)
	claims, unread, err := s.claims.ListWithUnread(ctx, s.cfg.Releases)
	if err != nil {
		return nil, fmt.Errorf("console: namespace occupants: %w", err)
	}
	for _, u := range unread {
		if under(u.Host) {
			return nil, fmt.Errorf("console: namespace occupants: claim %s could not be read", u.Host)
		}
	}
	var out []occupant
	for _, c := range claims {
		if !under(c.Host) || (c.AccountNamespace && c.Host == self) {
			continue
		}
		out = append(out, occupant{Host: c.Host, Account: c.Account, App: c.App, Source: occupantClaim})
	}
	records, err := provision.RecordHostDeclaredUnder(ctx, s.cfg.Releases, root)
	if err != nil {
		return nil, fmt.Errorf("console: namespace occupants: %w", err)
	}
	for _, r := range records {
		out = append(out, occupant{Host: r.Host, Account: r.Account, App: r.App, Source: occupantRecord})
	}
	pending, err := s.store.PendingAllocationsUnder(root)
	if err != nil {
		return nil, fmt.Errorf("console: namespace occupants: pending allocations: %w", err)
	}
	for _, a := range pending {
		out = append(out, occupant{Host: a.Host, Account: a.Account, App: a.App, Source: occupantAllocation})
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Host != b.Host {
			return a.Host < b.Host
		}
		if a.Account != b.Account {
			return a.Account < b.Account
		}
		if a.App != b.App {
			return a.App < b.App
		}
		return a.Source < b.Source
	})
	return out, nil
}

// subdomainInfrastructure reports whether the deployment stands on name
// (§4.2 rule 4): <name>.<apps>, or anything at or below it, is denied by the
// reserved tier with only its one synthetic apps-domain entry removed
// (ReservePlatformDomains lists the whole apps domain, which would refuse
// every name), or by the platform tier; or a reserved or deny entry, a
// console host (exact), the demo domain or the demo API origin sits at or
// below <name>.<apps>. An operator deny entry that names the apps domain or
// an ancestor stays, and refuses every name. With no apps domain there is
// nowhere for a name to live, and the answer is true.
func (s *Server) subdomainInfrastructure(name string) bool {
	domain := s.appsDomain()
	if domain == "" {
		return true
	}
	root := name + "." + domain
	reserved := s.reservedDomainsWith(false, false)
	platform := s.platformDomains(false)
	if domains.HostDenied(root, reserved) || domains.HostDenied(root, platform) || s.demoDomainReserved(root) {
		return true
	}
	atOrBelow := func(entry string) bool {
		entry = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(entry)), ".")
		return entry != "" && (entry == root || strings.HasSuffix(entry, "."+root))
	}
	entries := slices.Concat(reserved, platform, s.consoleHosts(), s.cfg.DenyDomains,
		[]string{s.cfg.Demo.Domain, strings.TrimPrefix(s.cfg.DemoAPIOrigin, "https://")})
	return slices.ContainsFunc(entries, atOrBelow)
}

// subdomainRefusal applies every §4.2 rule to account taking name, in the
// spec's order after the store-free rules: a held sqid (live or deleted),
// another account's name or a name whose claim did not read, a name another
// account removed less than domains.NamespaceCooldown ago
// (SubdomainRetiredCooldown, §4.3 rev 4; the caller names the time from
// v.retired), the deployment's own hosts, an account that already holds
// another name, and
// anything another account has at or under the name (SubdomainOccupied,
// with those occupants). A read that fails is SubdomainUnreadable. "" means
// allowed; the account's own name asked again is allowed (the door makes it
// idempotent).
//
// Under choice B a console-made route comes from a claim, a record or an
// allocation, all of which the walk sees, so routes are not folded in.
// name is expected normalized (domains.NormalizeSubdomain); anything else
// is refused for shape.
func (s *Server) subdomainRefusal(ctx context.Context, v namespaceView, account, name string) (domains.SubdomainRefusal, []occupant) {
	if r := domains.SubdomainRuleRefusal(name); r != "" {
		return r, nil
	}
	// Rule 1: a sqid an account holds, live or deleted. Only a 7+ letter
	// sqid reaches here (shorter ones are rule 2's).
	if domains.ValidSqid(name) {
		if s.store == nil {
			return domains.SubdomainUnreadable, nil
		}
		a, _, err := s.store.AccountAnyBySqid(name)
		if err != nil {
			log.Printf("console: subdomain %s: account lookup: %v", name, err)
			return domains.SubdomainUnreadable, nil
		}
		if a != nil {
			return domains.SubdomainHeld, nil
		}
	}
	switch owner, known := v.labelOwner(name); {
	case !known:
		return domains.SubdomainUnreadable, nil
	case owner != "" && owner != account && v.byName[name] != "":
		return domains.SubdomainHeld, nil
	}
	if r, ok := v.retired[name]; ok && r.Account != account && s.subdomainClock().Before(r.AvailableAt()) {
		return domains.SubdomainRetiredCooldown, nil
	}
	if s.subdomainInfrastructure(name) {
		return domains.SubdomainInfrastructure, nil
	}
	if have, ok := v.byAccount[account]; ok && have != name {
		return domains.SubdomainAccountHasOne, nil
	}
	occupants, err := s.namespaceOccupants(ctx, name)
	if err != nil {
		log.Printf("console: subdomain %s: %v", name, err)
		return domains.SubdomainUnreadable, nil
	}
	var foreign []occupant
	for _, o := range occupants {
		if o.Account != account {
			foreign = append(foreign, o)
		}
	}
	if len(foreign) > 0 {
		return domains.SubdomainOccupied, foreign
	}
	return "", nil
}
