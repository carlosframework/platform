// The service-credential API (issue #220, spec §6): mint, list, rotate and
// revoke the principal that is not an address.
//
// This is the highest-authority surface the console has. Everything a
// credential can ever do is decided here, once, at mint — the reach is a
// property of the credential rather than of whoever holds it next month —
// so the doors are modelled on fleets.go: the same account resolution, the
// same mint-once discipline (the plaintext appears in the create and rotate
// responses and nowhere else, because only its hash is stored), the same
// byte-identical refusals.
//
// Two rules distinguish this file from every other /api/cli/ family:
//
//   - Every door registers with the ZERO role set, so no service credential
//     reaches any of them — not even an admin one, and not even to rotate
//     itself. That is the escalation cut spec §3 turns on, and it is
//     enforced in cliRoute, before these handlers run. Nothing here
//     re-checks it: one place per rule.
//   - Every door is OWNER-gated (apiOwnerAccount). Minting is an authority
//     grant that outlives its minter and is not the ordinary member write it
//     resembles.
package console

import (
	"errors"
	"log"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/svcrole"
)

// serviceView is the wire shape of one listed credential — deliberately NOT
// CLIToken, which carries the token hash in its ID field. The listing must
// never echo a secret and must never echo the stored hash either: the hash
// is not a secret, but it is the handle a revoke-by-id door addresses rows
// with, and an API that hands it out invites a caller to build one.
type serviceView struct {
	Name string `json:"name"`
	Role string `json:"role"`
	// App is the scope: the empty string means account-scoped, and it is
	// rendered rather than omitted so "bound to nothing" and "bound to an
	// app whose name did not survive the wire" cannot be confused.
	App string `json:"app"`
	// Created is when the credential was GRANTED; Rotated is when its
	// current secret began. The two answer different questions — how long
	// has this existed, and how old is the secret in use right now — and a
	// rotation policy needs the second without destroying the first
	// (svcprincipal.go, RotateServicePrincipal).
	Created  string `json:"created"`
	Rotated  string `json:"rotated"`
	LastUsed string `json:"last_used"`
	MintedBy string `json:"minted_by"`
}

// apiOwnerAccount is apiPrincipalAccount plus the owner check, for the doors
// whose subject is a credential rather than an app.
//
// The two refusals are deliberately different and the difference is the
// point. A caller who does not hold this account at all gets the family's
// byte-identical 404 from apiPrincipalAccount — unchanged, and the reason it
// must stay byte-identical is that a distinct answer here would confirm the
// account exists. A caller who DOES hold it but is only a member gets a 403:
// they have already proved membership, so there is nothing left to conceal,
// and a 404 would send an ordinary member hunting for a typo in a sqid they
// typed correctly.
//
// A service principal never arrives here: every door in this file registers
// with the zero role Set, so the role gate refuses it before the handler
// runs (spec §3). This gate does not need to re-check that, and deliberately
// does not — one place per rule. It fails closed anyway if that ever
// changed: AccountByID, which the service branch resolves through, does not
// populate Role, so a service's account row could not equal RoleOwner.
//
// Account.Role is populated by AccountsFor's join, so the check is one
// comparison rather than a second query.
func (s *Server) apiOwnerAccount(w http.ResponseWriter, r *http.Request) (Principal, *Account, bool) {
	p, acct, ok := s.apiPrincipalAccount(w, r)
	if !ok {
		return Principal{}, nil, false
	}
	if acct.Role != RoleOwner {
		jsonError(w, http.StatusForbidden, "only an account owner can manage service credentials")
		return Principal{}, nil, false
	}
	return p, acct, true
}

// doorsFor lists the /api/cli/ patterns a role reaches, sorted.
//
// It reads s.cliRoles — the SAME map the gate consults on every request — so
// the answer create hands back cannot drift from what the credential will
// actually be admitted to. A hand-written list in a help string would be
// right on the day it was written and wrong on the day a door moved.
//
// This exists because of CLAUDE.md's no-infra rule read as a rule about
// comprehension rather than only about access: an operator must be able to
// see what they granted without reading a spec.
func (s *Server) doorsFor(role svcrole.Role) []string {
	out := make([]string, 0, len(s.cliRoles))
	for pattern, set := range s.cliRoles {
		if set.Permits(role) {
			out = append(out, pattern)
		}
	}
	sort.Strings(out)
	return out
}

// handleAPIServiceCreate answers `carlos services create`: mints a
// credential bound to this account and, optionally, to one app inside it.
//
// The plaintext is in this response and nowhere else. Only its sha256 hex
// reaches the database, so there is no second copy for a later door to hand
// out and nothing to recover if it is lost — the answer to a lost secret is
// rotate, which is one command.
func (s *Server) handleAPIServiceCreate(w http.ResponseWriter, r *http.Request) {
	p, acct, ok := s.apiOwnerAccount(w, r)
	if !ok {
		return
	}
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests — wait a minute and try again")
		return
	}
	var req struct {
		Name string `json:"name"`
		Role string `json:"role"`
		App  string `json:"app"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	// ValidTunnelName, the grammar a fleet label takes, and for the same
	// reason: this is a handle an operator types on a command line, and it
	// is what rotate and revoke address the credential by for the rest of
	// its life. A name carrying a path separator or a space would reach the
	// column verbatim with nothing downstream able to fix it.
	name := strings.TrimSpace(req.Name)
	if !registry.ValidTunnelName(name) {
		jsonError(w, http.StatusBadRequest,
			"invalid credential name — 1-32 characters of a-z, 0-9 and hyphen")
		return
	}
	role, ok := svcrole.Parse(strings.TrimSpace(req.Role))
	if !ok {
		roles := svcrole.All()
		names := make([]string, len(roles))
		for i, r := range roles {
			names[i] = string(r)
		}
		jsonError(w, http.StatusBadRequest,
			"unknown role — one of: "+strings.Join(names, ", "))
		return
	}
	// An app-scoped credential must name an app that is actually in this
	// account. Otherwise the mint succeeds against nothing, and the day
	// somebody creates an app of that name the credential silently acquires
	// authority over an app its minter never chose. The 404 is the family's:
	// the caller already holds this account, so it says only that the app is
	// not here.
	app := strings.TrimSpace(req.App)
	if app != "" {
		found, err := s.store.HasAppIn(acct.ID, app)
		if err != nil {
			log.Printf("console: service create %s/%s: has-app %s: %v", acct.Sqid, name, app, err)
			jsonError(w, http.StatusInternalServerError, "could not check the app — try again")
			return
		}
		if !found {
			http.NotFound(w, r)
			return
		}
	}
	actor := auditActor(p, acct)
	secret, err := s.store.NewServicePrincipal(acct.ID, name, app, role, actor, time.Now())
	if err != nil {
		// The sentinel, not a string match: a name collision is the
		// caller's to fix and a busy database is not, and the two must not
		// answer alike.
		if errors.Is(err, ErrServiceNameTaken) {
			jsonError(w, http.StatusConflict, "a credential named "+name+" already exists in this account")
			return
		}
		log.Printf("console: service create %s/%s: %v", acct.Sqid, name, err)
		jsonError(w, http.StatusInternalServerError, "could not mint the credential — try again")
		return
	}
	scope := "the whole account"
	if app != "" {
		scope = "app " + app
	}
	s.audit(acct, name, actor, "service-create",
		"minted service credential "+name+" with role "+string(role)+" over "+scope+" (cli)")
	writeJSON(w, http.StatusCreated, map[string]any{
		"name":    name,
		"role":    string(role),
		"app":     app,
		"account": acct.Sqid,
		"token":   secret,
		"doors":   s.doorsFor(role),
	})
}

// handleAPIServiceList answers `carlos services list`: every live credential
// bound to this account, service-named and legacy-nameless alike, so that
// absorbing the old kind='app' rows into this model does not make them
// invisible. A credential nobody can see is one nobody rotates.
//
// Never the hash and never a secret — see serviceView.
func (s *Server) handleAPIServiceList(w http.ResponseWriter, r *http.Request) {
	_, acct, ok := s.apiOwnerAccount(w, r)
	if !ok {
		return
	}
	rows, err := s.store.ServicePrincipals(acct.ID)
	if err != nil {
		log.Printf("console: service list %s: %v", acct.Sqid, err)
		jsonError(w, http.StatusInternalServerError, "could not list credentials")
		return
	}
	out := make([]serviceView, 0, len(rows))
	for _, t := range rows {
		out = append(out, serviceView{
			Name:     t.Name,
			Role:     t.Role,
			App:      t.App,
			Created:  serviceStamp(t.CreatedAt),
			Rotated:  serviceStamp(t.RotatedAt),
			LastUsed: serviceStamp(t.LastUsed),
			MintedBy: t.Address,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"services": out})
}

// serviceStamp renders a timestamp for the listing, with the ZERO time rendered as
// an empty string rather than as 1 Jan 1970. A credential that has never
// been used, and a legacy row minted before rotated_at existed, must not
// read as fifty-six years stale on the page an owner uses to decide what to
// rotate — that is the same failure CLIToken.NeverExpires exists to prevent
// at the other end of the row.
func serviceStamp(t time.Time) string {
	if t.IsZero() || t.Unix() == 0 {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// mintedName is the {name} path segment, refused unless it is a name that
// could have been minted (handleAPIServiceCreate's grammar, applied to the
// same column from the other side).
//
// It costs nothing in behaviour — an unmintable name can never match a live
// row, so the store would answer "no such credential" anyway — and it buys
// one thing: an arbitrary path segment, of arbitrary length, never reaches
// the audit trail's app column on the revoke path, which audits even when
// nothing matched. Callers turn a false into whatever their door's
// no-such-credential answer already is, so this narrows no answer and
// widens none.
func mintedName(r *http.Request) (string, bool) {
	// No TrimSpace: create stores the trimmed name, so the stored value
	// always satisfies this exactly, and a padded segment would not match a
	// row in any case.
	name := r.PathValue("name")
	return name, registry.ValidTunnelName(name)
}

// handleAPIServiceRotate answers `carlos services rotate`: a fresh secret
// for a credential that already exists, its hash replacing the stored one.
//
// ROTATION KEEPS THE IDENTITY. Same row, same name, same role, same scope,
// same audit history and same rate-limit budget (principalKey keys a service
// on its name for exactly this reason) — only the secret moves. What it does
// do, immediately, is stop the OLD secret working: CLIPrincipal resolves by
// hash, and the old hash is gone from the table the moment this write lands.
func (s *Server) handleAPIServiceRotate(w http.ResponseWriter, r *http.Request) {
	p, acct, ok := s.apiOwnerAccount(w, r)
	if !ok {
		return
	}
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests — wait a minute and try again")
		return
	}
	name, ok := mintedName(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	secret, err := s.store.RotateServicePrincipal(acct.ID, name, time.Now())
	if err != nil {
		// Within an account the caller already owns, an unknown name is an
		// ordinary not-found rather than a cross-tenant probe — the same
		// reasoning findFleetBox gives for a bad box label inside an owned
		// fleet. The sentinel is what separates it from a store failure.
		if errors.Is(err, ErrNoServicePrincipal) {
			http.NotFound(w, r)
			return
		}
		log.Printf("console: service rotate %s/%s: %v", acct.Sqid, name, err)
		jsonError(w, http.StatusInternalServerError, "could not rotate the credential — try again")
		return
	}
	actor := auditActor(p, acct)
	s.audit(acct, name, actor, "service-rotate", "rotated the secret of service credential "+name+" (cli)")
	writeJSON(w, http.StatusOK, map[string]any{
		"name":    name,
		"account": acct.Sqid,
		"token":   secret,
	})
}

// handleAPIServiceRevoke answers `carlos services revoke`: the credential
// stops resolving, at once and for good.
//
// REVOCATION IS IDEMPOTENT, and that is a deliberate refusal to be precise.
// An unknown name, an already-revoked one and a live one all answer the same
// 200, because the person reaching for this door is usually racing a
// compromise and must not have to work out whether their first attempt
// landed. The one thing they need to know afterwards — that the credential
// is dead — is true in every one of those cases.
//
// It costs nothing in disclosure: the caller is the account's owner, so
// "does a credential of this name exist here" is not a fact being kept from
// them. It is available from the listing one door away.
func (s *Server) handleAPIServiceRevoke(w http.ResponseWriter, r *http.Request) {
	p, acct, ok := s.apiOwnerAccount(w, r)
	if !ok {
		return
	}
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests — wait a minute and try again")
		return
	}
	name, ok := mintedName(r)
	if !ok {
		// The same answer an unknown name gets, because that is what it is.
		writeJSON(w, http.StatusOK, map[string]any{"result": "revoked"})
		return
	}
	err := s.store.RevokeServicePrincipal(acct.ID, name, time.Now())
	if err != nil && !errors.Is(err, ErrNoServicePrincipal) {
		log.Printf("console: service revoke %s/%s: %v", acct.Sqid, name, err)
		jsonError(w, http.StatusInternalServerError, "could not revoke the credential — try again")
		return
	}
	// Audited even when nothing matched: "someone tried to revoke X" is
	// worth having in the trail of an account whose credentials are being
	// argued about, and the detail says which it was.
	actor := auditActor(p, acct)
	detail := "revoked service credential " + name + " (cli)"
	if err != nil {
		detail = "revoked service credential " + name + " — nothing live of that name (cli)"
	}
	s.audit(acct, name, actor, "service-revoke", detail)
	// The body carries no name and nothing else request-derived: it is the
	// same bytes for a live credential, an already-revoked one and a name
	// that never existed, which is what makes the idempotence above visible
	// from the outside rather than merely true inside.
	writeJSON(w, http.StatusOK, map[string]any{"result": "revoked"})
}
