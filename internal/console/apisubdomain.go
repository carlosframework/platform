package console

// The account subdomain door (account subdomains spec §4.3):
//
//	GET    /api/cli/accounts/{account}/subdomain   show
//	POST   /api/cli/accounts/{account}/subdomain   set {"name": "harbour"}
//	DELETE /api/cli/accounts/{account}/subdomain   remove
//	GET    /api/cli/system/subdomain-inventory      the release inventory
//
// Only a platform operator, as a person: cliUser (a service credential is
// the same 401 as no credential) and then platformOperator (an owner of the
// ops account or an address on CARLOS_SYSTEM_OPERATORS), not the plan
// door's store.IsOperator. Anyone else gets a 404 carrying the
// not-operator answer, before any account is looked up, so the answer says
// nothing about which accounts exist. With host claims on every method
// refuses next: the claim mutation boundary has no account-level writes.
//
// Set judges every §4.2 rule (subdomainRefusal), writes the namespace claim
// (create-only; or, over a retired claim, an unretire by the same account or
// a replace by another one an hour after the remove, §4.3 rev 4), and reads
// again (§4.2, the race): anything of another account's under the name, a
// second name for the account, or a read that fails, and it undoes its own
// write, conditional on the ETag that write answered, and refuses. Remove
// retires the claim (etag-conditional) and never deletes it. Show and
// remove resolve deleted accounts (AccountAnyBySqid); set does not.
// Every write that lands resets the claim cache and bumps the serial, so
// boxes and display reads see it at once; refused and no-op requests do
// neither.
//
// The answers are approved copy (subdomain_copy.go). A refusal carries the
// rule's code (domains.SubdomainRefusal) beside the sentence, and the hosts
// it is about when it is about hosts, so the CLI can print the list.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
)

// subdomainReply is the door's answer about one account: its name ("" when
// it has none), the host its apps answer under (<name>.<apps-domain>), and
// the hosts other accounts have under it (show reports them; set answers
// it empty).
type subdomainReply struct {
	Account string     `json:"account"`
	Name    string     `json:"name"`
	Host    string     `json:"host"`
	Foreign []occupant `json:"foreign"`
	// CheckHost is set's answer only: one name host a box derives for the
	// account (<prefix>.<name>.<apps-domain> of one of its eligible
	// instance records), which the CLI handshakes with to see the name
	// served over TLS. Omitted when the account has none, or the walk
	// that finds one fails: the set itself has landed either way.
	CheckHost string `json:"check_host,omitempty"`
}

// The door's own refusal codes, beside domains.SubdomainRefusal's: stable
// wire values the CLI maps to its copy.
const (
	// subdomainCodeRollbackFailed: set wrote the claim, the re-read found a
	// conflict, and deleting the claim again failed; the name is held.
	subdomainCodeRollbackFailed domains.SubdomainRefusal = "rollback_failed"
	// subdomainCodeRemoveBlocked: remove refused while the account still
	// has hosts under the name.
	subdomainCodeRemoveBlocked domains.SubdomainRefusal = "remove_blocked"
	// subdomainCodeNotFound: the path names no account (live, for set; live
	// or deleted, for show and remove). Only an operator gets this far.
	subdomainCodeNotFound = "not_found"
)

// subdomainRefuse writes a refusal: the approved sentence, the rule's code,
// and, when the refusal is about hosts, those hosts (never null then).
func subdomainRefuse(w http.ResponseWriter, status int, code domains.SubdomainRefusal, msg string, hosts []occupant, listed bool) {
	body := map[string]any{"error": msg, "code": string(code)}
	if listed {
		if hosts == nil {
			hosts = []occupant{}
		}
		body["hosts"] = hosts
	}
	writeJSON(w, status, body)
}

// subdomainOperator is the door's gate before any account: a person, a
// platform operator, host claims off. It writes the refusal itself.
func (s *Server) subdomainOperator(w http.ResponseWriter, r *http.Request) (string, bool) {
	addr, ok := s.cliUser(w, r)
	if !ok {
		return "", false
	}
	if !s.platformOperator(addr) {
		jsonError(w, http.StatusNotFound, subdomainRefuseNotOperatorCopy)
		return "", false
	}
	if s.cfg.HostClaim {
		jsonError(w, http.StatusConflict, subdomainRefuseHostClaimsCopy)
		return "", false
	}
	return addr, true
}

// subdomainAccount is the gate plus the account the path names: a live one
// for set, a live or deleted one for show and remove. Not found is the
// plain 404.
func (s *Server) subdomainAccount(w http.ResponseWriter, r *http.Request, deleted bool) (string, *Account, bool) {
	addr, ok := s.subdomainOperator(w, r)
	if !ok {
		return "", nil, false
	}
	seg := r.PathValue("account")
	var acct *Account
	var err error
	if deleted {
		acct, _, err = s.store.AccountAnyBySqid(seg)
	} else {
		acct, err = s.store.AccountBySqid(seg)
	}
	if err != nil {
		log.Printf("console: subdomain door: account %q: %v", seg, err)
	}
	if err != nil || acct == nil {
		// JSON like every other answer of the door, with the plain 404's
		// own words; the CLI says it in its copy from the code.
		jsonErrorCode(w, http.StatusNotFound, subdomainCodeNotFound, "404 page not found")
		return "", nil, false
	}
	return addr, acct, true
}

// subdomainRoot is <name>.<apps-domain>, the host a name's apps answer
// under.
func (s *Server) subdomainRoot(name string) string {
	return name + "." + s.appsDomain()
}

// refuseSubdomain answers refusal ref of name for acct with its approved
// copy. raw is the name as typed (the shape answer quotes it), have the
// name the account holds (the has-one answer names it).
func (s *Server) refuseSubdomain(w http.ResponseWriter, ref domains.SubdomainRefusal, acct *Account, raw, name, have string, hosts []occupant) {
	root := s.subdomainRoot(name)
	switch ref {
	case domains.SubdomainShape:
		subdomainRefuse(w, http.StatusUnprocessableEntity, ref, fmt.Sprintf(subdomainRefuseShapeCopy, strings.TrimSpace(raw)), nil, false)
	case domains.SubdomainSqidShaped:
		subdomainRefuse(w, http.StatusUnprocessableEntity, ref, fmt.Sprintf(subdomainRefuseSqidShapedCopy, name), nil, false)
	case domains.SubdomainReserved:
		subdomainRefuse(w, http.StatusUnprocessableEntity, ref, fmt.Sprintf(subdomainRefuseReservedCopy, name), nil, false)
	case domains.SubdomainInfrastructure:
		subdomainRefuse(w, http.StatusUnprocessableEntity, ref, fmt.Sprintf(subdomainRefuseInfrastructureCopy, name), nil, false)
	case domains.SubdomainHeld:
		subdomainRefuse(w, http.StatusConflict, ref, fmt.Sprintf(subdomainRefuseHeldCopy, name), nil, false)
	case domains.SubdomainOccupied:
		subdomainRefuse(w, http.StatusConflict, ref, fmt.Sprintf(subdomainRefuseOccupiedCopy, root), hosts, true)
	case domains.SubdomainAccountHasOne:
		subdomainRefuse(w, http.StatusConflict, ref, fmt.Sprintf(subdomainRefuseHasOneCopy, acct.Sqid, have), nil, false)
	case domains.SubdomainRolledBack:
		subdomainRefuse(w, http.StatusConflict, ref, fmt.Sprintf(subdomainRefuseRolledBackCopy, root), hosts, true)
	default: // domains.SubdomainUnreadable, and anything this door does not name
		subdomainRefuse(w, http.StatusBadGateway, domains.SubdomainUnreadable, fmt.Sprintf(subdomainRefuseUnreadableCopy, root), nil, false)
	}
}

// refuseSubdomainUnreadable is the retryable answer naming where (the
// apps domain when no name is known yet).
func refuseSubdomainUnreadable(w http.ResponseWriter, where string) {
	subdomainRefuse(w, http.StatusBadGateway, domains.SubdomainUnreadable, fmt.Sprintf(subdomainRefuseUnreadableCopy, where), nil, false)
}

// foreignOccupants are the occupants other accounts than account hold.
func foreignOccupants(occ []occupant, account string) []occupant {
	out := []occupant{}
	for _, o := range occ {
		if o.Account != account {
			out = append(out, o)
		}
	}
	return out
}

// subdomainShown is the reply for acct holding name ("" for none).
func (s *Server) subdomainShown(acct *Account, name string, foreign []occupant) subdomainReply {
	if foreign == nil {
		foreign = []occupant{}
	}
	reply := subdomainReply{Account: acct.Sqid, Name: name, Foreign: foreign}
	if name != "" {
		reply.Host = s.subdomainRoot(name)
	}
	return reply
}

// subdomainCheckLimit bounds how many record bodies set reads looking for
// a check host.
const subdomainCheckLimit = 20

// subdomainSetReply is set's answer: show's, with a check host.
func (s *Server) subdomainSetReply(ctx context.Context, acct *Account, name string) subdomainReply {
	reply := s.subdomainShown(acct, name, nil)
	reply.CheckHost = s.subdomainCheckHost(ctx, acct.Sqid, name)
	return reply
}

// subdomainCheckHost is one host under name that a box derives for account
// (deriveNamespaceAliases): the first, by host, of the account's instance
// records at <prefix>.<sqid>.<apps-domain> that derivesName allows (not a
// replica, not a sidecar), as <prefix>.<name>.<apps-domain>; with none, the
// first such route of the account's in the console's registry
// (subdomainCheckRoute: platform app URLs above all, which have no record).
// A real host answers over TLS however the deployment issues certificates,
// wildcard or per host. "" when the account has none, or when the walk or
// every read fails (logged): the CLI then skips its TLS check.
func (s *Server) subdomainCheckHost(ctx context.Context, account, name string) string {
	domain := s.appsDomain()
	if domain == "" || s.cfg.Releases == nil {
		return ""
	}
	if h := s.subdomainCheckRecord(ctx, account, name); h != "" {
		return h
	}
	return s.subdomainCheckRoute(account, name)
}

// subdomainCheckRecord is subdomainCheckHost's instance-record half.
func (s *Server) subdomainCheckRecord(ctx context.Context, account, name string) string {
	domain := s.appsDomain()
	under := account + "." + domain
	hosts, err := provision.RecordHostDeclaredUnder(ctx, s.cfg.Releases, under)
	if err != nil {
		log.Printf("console: subdomain set %s %s: check host: %v", account, name, err)
		return ""
	}
	sort.Slice(hosts, func(i, j int) bool { return hosts[i].Host < hosts[j].Host })
	view := namespaceView{byAccount: map[string]string{account: name}}
	read := 0
	for _, h := range hosts {
		if h.Account != account || h.Host == under {
			continue
		}
		if read == subdomainCheckLimit {
			break
		}
		read++
		rec, _, err := s.readRecord(ctx, h.Account, h.App, h.Host)
		if err != nil || rec == nil {
			log.Printf("console: subdomain set %s %s: check host %s: %v", account, name, h.Host, err)
			continue
		}
		if !derivesName(true, false, rec.Role == "replica", rec.KindOrDefault()) {
			continue
		}
		if shown := canonicalHostIn(view, domain, h.Host); shown != h.Host {
			return shown
		}
	}
	return ""
}

// subdomainCheckRoute is subdomainCheckHost's registry half: the first, by
// shown host, of the account's routes in the console's registry that
// derivesName allows (provisioned or platform, not a sidecar or replica)
// and that sit at <prefix>.<sqid>.<apps-domain>, as
// <prefix>.<name>.<apps-domain>. "" when there is none or the registry does
// not read (logged).
func (s *Server) subdomainCheckRoute(account, name string) string {
	domain := s.appsDomain()
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		log.Printf("console: subdomain set %s %s: check host: registry: %v", account, name, err)
		return ""
	}
	routes, err := reg.List()
	if err != nil {
		log.Printf("console: subdomain set %s %s: check host: routes: %v", account, name, err)
		return ""
	}
	view := namespaceView{byAccount: map[string]string{account: name}}
	best := ""
	for _, rt := range routes {
		if rt.Account != account || !derivesName(rt.Provisioned, rt.Platform, rt.Replica, rt.Kind) {
			continue
		}
		if shown := canonicalHostIn(view, domain, rt.Host); shown != rt.Host && (best == "" || shown < best) {
			best = shown
		}
	}
	return best
}

// subdomainClock is the door's clock: subdomainNow, or time.Now when it is
// nil, so a &Server{} literal stays safe.
func (s *Server) subdomainClock() time.Time {
	if s.subdomainNow != nil {
		return s.subdomainNow()
	}
	return time.Now()
}

// retiredCooldownShown is when a retired name becomes available to another
// account, as the refusal names it ("2006-01-02 15:04 UTC"): rounded up to
// the minute, so the time named is never earlier than the door's.
func retiredCooldownShown(at time.Time) string {
	at = at.UTC()
	if t := at.Truncate(time.Minute); !t.Equal(at) {
		at = t.Add(time.Minute)
	}
	return at.Format("2006-01-02 15:04 UTC")
}

// refuseRetiredCooldown answers a set of a name another account removed
// less than domains.NamespaceCooldown ago: 409, like the door's other
// refusals of a name someone has, naming when it becomes available.
func refuseRetiredCooldown(w http.ResponseWriter, name string, available time.Time) {
	subdomainRefuse(w, http.StatusConflict, domains.SubdomainRetiredCooldown,
		fmt.Sprintf(subdomainRefuseRetiredCooldownCopy, name, retiredCooldownShown(available)), nil, false)
}

// subdomainWritten tells the readers a namespace claim changed: the claim
// cache and the display memo are reset (display reads re-read every claim)
// and the serial bumped (boxes reconcile now, not on the hourly floor).
func (s *Server) subdomainWritten(ctx context.Context) {
	s.claims.Reset()
	s.resetDisplayNamespaces()
	s.bumpSerial(ctx)
}

// handleAPISubdomainGet is show: the account's name, its host, and the hosts
// other accounts have under it. A walk that fails is the unreadable answer,
// never a name with an empty list; so is a namespace claim that did not read
// and may be this account's.
func (s *Server) handleAPISubdomainGet(w http.ResponseWriter, r *http.Request) {
	_, acct, ok := s.subdomainAccount(w, r, true)
	if !ok {
		return
	}
	ctx := r.Context()
	v, err := s.loadNamespaces(ctx)
	if err != nil {
		log.Printf("console: subdomain show %s: %v", acct.Sqid, err)
		refuseSubdomainUnreadable(w, s.appsDomain())
		return
	}
	name := v.byAccount[acct.Sqid]
	if name == "" {
		if v.mayHoldUnread(acct.Sqid) {
			refuseSubdomainUnreadable(w, s.appsDomain())
			return
		}
		writeJSON(w, http.StatusOK, s.subdomainShown(acct, "", nil))
		return
	}
	occ, err := s.namespaceOccupants(ctx, name)
	if err != nil {
		log.Printf("console: subdomain show %s: %v", acct.Sqid, err)
		refuseSubdomainUnreadable(w, s.subdomainRoot(name))
		return
	}
	writeJSON(w, http.StatusOK, s.subdomainShown(acct, name, foreignOccupants(occ, acct.Sqid)))
}

// handleAPISubdomainSet is set {"name": ...}.
func (s *Server) handleAPISubdomainSet(w http.ResponseWriter, r *http.Request) {
	addr, acct, ok := s.subdomainAccount(w, r, false)
	if !ok {
		return
	}
	if !s.allowWrite(Principal{Address: addr}, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, textTooManyRequests)
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if !readJSONStrictLimit(w, r, &req, 4<<10) {
		return
	}
	name, shaped := domains.NormalizeSubdomain(req.Name)
	if !shaped {
		s.refuseSubdomain(w, domains.SubdomainShape, acct, req.Name, "", "", nil)
		return
	}
	ctx := r.Context()
	s.subdomainMu.Lock()
	defer s.subdomainMu.Unlock()
	v, err := s.loadNamespaces(ctx)
	if err != nil {
		log.Printf("console: subdomain set %s %s: %v", acct.Sqid, name, err)
		s.refuseSubdomain(w, domains.SubdomainUnreadable, acct, req.Name, name, "", nil)
		return
	}
	if ref, occ := s.subdomainRefusal(ctx, v, acct.Sqid, name); ref != "" {
		if ref == domains.SubdomainRetiredCooldown {
			refuseRetiredCooldown(w, name, v.retired[name].AvailableAt())
			return
		}
		s.refuseSubdomain(w, ref, acct, req.Name, name, v.byAccount[acct.Sqid], occ)
		return
	}
	if v.byAccount[acct.Sqid] == name {
		// The name the account already holds: answered again, nothing
		// written.
		writeJSON(w, http.StatusOK, s.subdomainSetReply(ctx, acct, name))
		return
	}
	// One name per account, established by a complete read: a namespace
	// claim that did not read and may be this account's (it names the
	// account, or nothing read has said whose it is) could be a name it
	// already holds, so nothing is written until it reads.
	if v.mayHoldUnread(acct.Sqid) {
		log.Printf("console: subdomain set %s %s: a namespace claim that may be the account's did not read", acct.Sqid, name)
		s.refuseSubdomain(w, domains.SubdomainUnreadable, acct, req.Name, name, "", nil)
		return
	}
	undo, wrote := s.subdomainWrite(w, ctx, acct, addr, req.Name, name, s.subdomainClock())
	if !wrote {
		return
	}
	log.Printf("console: subdomain set: %s gave account %s the subdomain %s", addr, acct.Sqid, name)
	if found, conflict := s.subdomainReread(ctx, acct.Sqid, name); conflict {
		s.subdomainRollBack(w, ctx, acct, req.Name, name, found, undo)
		return
	}
	s.subdomainWritten(ctx)
	writeJSON(w, http.StatusOK, s.subdomainSetReply(ctx, acct, name))
}

// subdomainUndo is set's own write, as its rollback undoes it: the ETag the
// write answered, and whether it activated a retired claim (an unretire or
// a replace) rather than creating a fresh one.
type subdomainUndo struct {
	etag       string
	activation bool
}

// subdomainWrite is set's write, judged on a fresh read of the name's key
// (the view may be the claim cache's, a moment old):
//
//   - nothing there: the create-only write (domains.AttachAccountNamespace);
//     a create lost to a race judges what won it, below;
//   - the account's own retired claim: unretired at once;
//   - another account's retired claim: refused until an hour after its
//     retired_at (refuseRetiredCooldown), then replaced. The occupancy walk
//     before the write and the re-read after it are what refuse while
//     anything of the old holder's is still under the name;
//   - the account's own claim in force: answered again, nothing written;
//   - anything else: refused (a claim of another kind, or another
//     account's in force: occupied; the account's own untrusted one, or a
//     read that fails: unreadable).
//
// wrote is true only when a write landed; otherwise the answer is written.
// Each write is conditional on the revision read, so one that finds the key
// changed refuses, retryably, and writes nothing.
func (s *Server) subdomainWrite(w http.ResponseWriter, ctx context.Context, acct *Account, addr, raw, name string, now time.Time) (undo subdomainUndo, wrote bool) {
	domain := s.appsDomain()
	host := domains.NamespaceHost(name, domain)
	unreadable := func(what string, err error) {
		log.Printf("console: subdomain set %s %s: %s: %v", acct.Sqid, name, what, err)
		s.refuseSubdomain(w, domains.SubdomainUnreadable, acct, raw, name, "", nil)
	}
	cur, etag, err := domains.GetClaimETag(ctx, s.cfg.Releases, host)
	if errors.Is(err, os.ErrNotExist) {
		// Plain assignment, not :=, so the re-read below a lost race sets
		// the err the check after this block reads (#1141).
		var newETag string
		var created bool
		newETag, created, err = domains.AttachAccountNamespace(ctx, s.cfg.Releases, name, domain, acct.Sqid,
			now.UTC().Format(time.RFC3339), addr)
		if err != nil {
			unreadable("write", err)
			return subdomainUndo{}, false
		}
		if created {
			return subdomainUndo{etag: newETag}, true
		}
		// The key holds a claim now: judge it as if it had been there.
		cur, etag, err = domains.GetClaimETag(ctx, s.cfg.Releases, host)
	}
	if err != nil {
		unreadable("read "+host, err)
		return subdomainUndo{}, false
	}
	if r, ok := domains.RetiredAccountNamespaces([]domains.Claim{*cur}, domain)[name]; ok {
		var newETag string
		var done bool
		if r.Account == acct.Sqid {
			newETag, done, err = domains.UnretireAccountNamespace(ctx, s.cfg.Releases, name, domain, acct.Sqid, etag, now, addr)
		} else {
			if now.Before(r.AvailableAt()) {
				refuseRetiredCooldown(w, name, r.AvailableAt())
				return subdomainUndo{}, false
			}
			newETag, done, err = domains.ReplaceRetiredAccountNamespace(ctx, s.cfg.Releases, name, domain, acct.Sqid, etag, now, addr)
		}
		if err == nil && !done {
			err = errors.New("the retired claim changed before it could be written")
		}
		if err != nil {
			unreadable("write over the retired claim", err)
			return subdomainUndo{}, false
		}
		return subdomainUndo{etag: newETag, activation: true}, true
	}
	switch byName, _ := domains.AccountNamespaces([]domains.Claim{*cur}, domain); {
	case byName[name] == acct.Sqid:
		// The account's own name, which a view that had not seen it, or a
		// retry, asked for again.
		writeJSON(w, http.StatusOK, s.subdomainSetReply(ctx, acct, name))
	case cur.AccountNamespace && cur.Account == acct.Sqid:
		// Only a claim every reader trusts as the namespace is the
		// account's name; one they do not (pending, carrying more, a
		// retired_at that does not parse) is not, and reads as unread
		// until an operator fixes it.
		unreadable("read "+host, errors.New("the account's own claim there is not one the console trusts"))
	default:
		s.refuseSubdomain(w, domains.SubdomainOccupied, acct, raw, name, "",
			[]occupant{{Host: cur.Host, Account: cur.Account, App: cur.App, Source: occupantClaim}})
	}
	return subdomainUndo{}, false
}

// subdomainReread is set's read after its write (§4.2, the race): conflict
// when the walk under the name fails or finds another account's host, when
// the view does not show name as the account's, when the account now holds
// another name too, or when any namespace claim did not read, whoever it
// may belong to (one name per account is established by a complete read).
// found is the other accounts' hosts the walk found.
func (s *Server) subdomainReread(ctx context.Context, account, name string) (found []occupant, conflict bool) {
	v, err := s.loadNamespaces(ctx)
	if err != nil {
		log.Printf("console: subdomain set %s %s: re-read: %v", account, name, err)
		return nil, true
	}
	if v.byName[name] != account {
		log.Printf("console: subdomain set %s %s: re-read does not show the name as the account's", account, name)
		return nil, true
	}
	for other, a := range v.byName {
		if a == account && other != name {
			log.Printf("console: subdomain set %s %s: re-read: the account holds %s too", account, name, other)
			return nil, true
		}
	}
	for other := range v.unread {
		log.Printf("console: subdomain set %s %s: re-read: the namespace claim for %s did not read (account %q)", account, name, other, v.unreadBy[other])
		return nil, true
	}
	occ, err := s.namespaceOccupants(ctx, name)
	if err != nil {
		log.Printf("console: subdomain set %s %s: re-read: %v", account, name, err)
		return nil, true
	}
	if found = foreignOccupants(occ, account); len(found) > 0 {
		return found, true
	}
	return nil, false
}

// subdomainRollBack undoes set's own write and refuses with what the
// re-read found. A fresh create is deleted (DetachAccountNamespaceAt). An
// unretire or a replace is retired again, as the account it activated, at
// the door's clock (RetireAccountNamespace): never put back as it was, so
// a rollback never shortens a cooldown. The name was exposed as that
// account's while the write stood, and a create admitted under it then may
// still land, so the hour restarts from now (Astra final re-review,
// Important 1). Either is conditional on the ETag the write answered,
// never a fresh read, and every namespace write carries a fresh revision,
// so a later write at the key (another console's remove and set between
// the re-read and here, in the same second included) is never undone. An
// undo that does not land leaves the name held: the answer is a 500 saying
// so and how to remove it, and show reports the name; a key found empty
// instead is rolled back all the same. Either way the claim was written,
// so the readers are told.
func (s *Server) subdomainRollBack(w http.ResponseWriter, ctx context.Context, acct *Account, raw, name string, found []occupant, undo subdomainUndo) {
	defer s.subdomainWritten(ctx)
	domain := s.appsDomain()
	var undone bool
	var err error
	if undo.activation {
		_, undone, err = domains.RetireAccountNamespace(ctx, s.cfg.Releases, name, domain, acct.Sqid, undo.etag, s.subdomainClock())
	} else {
		undone, err = domains.DetachAccountNamespaceAt(ctx, s.cfg.Releases, name, domain, acct.Sqid, undo.etag)
	}
	if err == nil && !undone {
		if _, _, rerr := domains.GetClaimETag(ctx, s.cfg.Releases, domains.NamespaceHost(name, domain)); !errors.Is(rerr, os.ErrNotExist) {
			err = errors.New("the claim changed after set wrote it, so the later write stands")
		}
	}
	if err != nil {
		log.Printf("console: subdomain set %s %s: rollback: %v; the name is still held", acct.Sqid, name, err)
		jsonErrorCode(w, http.StatusInternalServerError, string(subdomainCodeRollbackFailed),
			fmt.Sprintf(subdomainRefuseRollbackFailedCopy, name, acct.Sqid, acct.Sqid))
		return
	}
	log.Printf("console: subdomain set %s %s: rolled back", acct.Sqid, name)
	s.refuseSubdomain(w, domains.SubdomainRolledBack, acct, raw, name, "", found)
}

// handleAPISubdomainDelete is remove: refused while the account itself
// still has anything under the name (claims, records, pending allocations:
// hosts attached by hand, which the name would otherwise orphan), or when
// the walk fails; otherwise the namespace claim is retired against the
// revision read (spec §4.3, rev 4), never deleted: boxes stop deriving
// from it, the account may set it again at once, and another account only
// an hour later. An account with no name (a retired one included) answers
// as show does, writing nothing.
func (s *Server) handleAPISubdomainDelete(w http.ResponseWriter, r *http.Request) {
	addr, acct, ok := s.subdomainAccount(w, r, true)
	if !ok {
		return
	}
	if !s.allowWrite(Principal{Address: addr}, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, textTooManyRequests)
		return
	}
	ctx := r.Context()
	s.subdomainMu.Lock()
	defer s.subdomainMu.Unlock()
	domain := s.appsDomain()
	v, err := s.loadNamespaces(ctx)
	if err != nil {
		log.Printf("console: subdomain remove %s: %v", acct.Sqid, err)
		refuseSubdomainUnreadable(w, domain)
		return
	}
	name := v.byAccount[acct.Sqid]
	if name == "" {
		if v.mayHoldUnread(acct.Sqid) {
			refuseSubdomainUnreadable(w, domain)
			return
		}
		writeJSON(w, http.StatusOK, s.subdomainShown(acct, "", nil))
		return
	}
	root := s.subdomainRoot(name)
	occ, err := s.namespaceOccupants(ctx, name)
	if err != nil {
		log.Printf("console: subdomain remove %s %s: %v", acct.Sqid, name, err)
		refuseSubdomainUnreadable(w, root)
		return
	}
	var own []occupant
	for _, o := range occ {
		if o.Account == acct.Sqid {
			own = append(own, o)
		}
	}
	if len(own) > 0 {
		subdomainRefuse(w, http.StatusConflict, subdomainCodeRemoveBlocked,
			fmt.Sprintf(subdomainRefuseRemoveBlockedCopy, acct.Sqid, root), own, true)
		return
	}
	host := domains.NamespaceHost(name, domain)
	_, etag, err := domains.GetClaimETag(ctx, s.cfg.Releases, host)
	if errors.Is(err, os.ErrNotExist) {
		writeJSON(w, http.StatusOK, s.subdomainShown(acct, "", nil))
		return
	}
	if err != nil {
		log.Printf("console: subdomain remove %s %s: read: %v", acct.Sqid, name, err)
		refuseSubdomainUnreadable(w, root)
		return
	}
	_, retired, err := domains.RetireAccountNamespace(ctx, s.cfg.Releases, name, domain, acct.Sqid, etag, s.subdomainClock())
	if err != nil || !retired {
		log.Printf("console: subdomain remove %s %s: retired %v, %v", acct.Sqid, name, retired, err)
		refuseSubdomainUnreadable(w, root)
		return
	}
	log.Printf("console: subdomain remove: %s took the subdomain %s from account %s (retired)", addr, name, acct.Sqid)
	s.subdomainWritten(ctx)
	writeJSON(w, http.StatusOK, s.subdomainShown(acct, "", nil))
}

// subdomainInventoryLabel is one label of the inventory: a label directly
// under the apps domain that is neither an account's sqid nor a held name,
// and every host under it.
type subdomainInventoryLabel struct {
	Label string     `json:"label"`
	Hosts []occupant `json:"hosts"`
}

// handleAPISubdomainInventory is the release inventory (§4.2, "What existed
// before"): every existing host two or more labels under the apps domain
// whose label is neither an account's sqid nor a held name, by label, with
// the account holding each. Strict: a read that fails is the unreadable
// answer, never a shorter list.
func (s *Server) handleAPISubdomainInventory(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.subdomainOperator(w, r); !ok {
		return
	}
	domain := s.appsDomain()
	labels, err := s.subdomainInventory(r.Context())
	if err != nil {
		log.Printf("console: subdomain inventory: %v", err)
		refuseSubdomainUnreadable(w, domain)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"apps_domain": domain, "labels": labels})
}

// subdomainInventory walks the claims and the declared instance records
// under the apps domain once each.
func (s *Server) subdomainInventory(ctx context.Context) ([]subdomainInventoryLabel, error) {
	labels := []subdomainInventoryLabel{}
	domain := s.appsDomain()
	if domain == "" {
		return labels, nil
	}
	if s.cfg.Releases == nil || s.store == nil {
		return nil, errors.New("no deployment bucket or console store")
	}
	v, err := s.loadNamespaces(ctx)
	if err != nil {
		return nil, err
	}
	if len(v.unread) > 0 {
		return nil, fmt.Errorf("%d namespace claim(s) could not be read", len(v.unread))
	}
	claims, unread, err := s.claims.ListWithUnread(ctx, s.cfg.Releases)
	if err != nil {
		return nil, err
	}
	// The "*" of a catch-all counts as a label: *.team.<apps> (an instance
	// catch-all on team.<apps>) is under team like x.team.<apps>, and blocks
	// assigning team to anyone but its holder just the same.
	under := func(host string) (string, bool) {
		label, depth := s.appsLabel(host)
		return label, depth >= 2
	}
	for _, u := range unread {
		if _, ok := under(u.Host); ok {
			return nil, fmt.Errorf("claim %s could not be read", u.Host)
		}
	}
	var hosts []occupant
	for _, c := range claims {
		if _, ok := under(c.Host); ok && !c.AccountNamespace {
			hosts = append(hosts, occupant{Host: c.Host, Account: c.Account, App: c.App, Source: occupantClaim})
		}
	}
	records, err := provision.RecordHostDeclaredUnder(ctx, s.cfg.Releases, domain)
	if err != nil {
		return nil, err
	}
	for _, rec := range records {
		if _, ok := under(rec.Host); ok {
			hosts = append(hosts, occupant{Host: rec.Host, Account: rec.Account, App: rec.App, Source: occupantRecord})
		}
	}
	// assigned answers whether label is an account's sqid (live or
	// deleted), a held name or a retired one, once per label. A retired
	// name is not free for anyone to adopt: its old holder sets it again,
	// or after the hour the occupancy walk judges another account.
	assigned := map[string]bool{}
	isAssigned := func(label string) (bool, error) {
		if got, ok := assigned[label]; ok {
			return got, nil
		}
		_, retired := v.retired[label]
		held := v.byName[label] != "" || retired
		if !held && domains.ValidSqid(label) {
			a, _, err := s.store.AccountAnyBySqid(label)
			if err != nil {
				return false, fmt.Errorf("account %s: %w", label, err)
			}
			held = a != nil
		}
		assigned[label] = held
		return held, nil
	}
	byLabel := map[string][]occupant{}
	for _, h := range hosts {
		label, _ := under(h.Host)
		held, err := isAssigned(label)
		if err != nil {
			return nil, err
		}
		if !held {
			byLabel[label] = append(byLabel[label], h)
		}
	}
	for label, hs := range byLabel {
		sort.Slice(hs, func(i, j int) bool {
			a, b := hs[i], hs[j]
			if a.Host != b.Host {
				return a.Host < b.Host
			}
			if a.Account != b.Account {
				return a.Account < b.Account
			}
			return a.Source < b.Source
		})
		labels = append(labels, subdomainInventoryLabel{Label: label, Hosts: hs})
	}
	sort.Slice(labels, func(i, j int) bool { return labels[i].Label < labels[j].Label })
	return labels, nil
}

// accountSubdomainPane fills the account settings page's read-only
// Subdomain cell: the name the account holds, or none. When that cannot be
// told (the view did not load, or a namespace claim that may be the
// account's did not read), the cell is left out rather than saying "None".
func (s *Server) accountSubdomainPane(ctx context.Context, p *page, acct *Account) {
	if s.appsDomain() == "" {
		p.AccountSubdomainKnown = true
		return
	}
	v, err := s.displayNamespaceView(ctx)
	if err != nil {
		log.Printf("console: account settings %s: subdomain: %v", acct.Sqid, err)
		return
	}
	if name := v.byAccount[acct.Sqid]; name != "" {
		p.AccountSubdomain, p.AccountSubdomainKnown = name, true
		return
	}
	p.AccountSubdomainKnown = !v.mayHoldUnread(acct.Sqid)
}
