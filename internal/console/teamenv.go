// Owned environments at the console's doors (team-scoped credentials §3,
// §3a): the platform-managed keys a team may not write, and the rule for a
// PERSON binding an instance into an owned environment — an explicit scope
// in the request, and the floor barrier (teamfloor.go) — so "only an
// explicit act puts things in scope" holds at every door that binds.
package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sort"

	"github.com/carlosframework/platform/internal/provision"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/objstore"
)

// platformManagedKeys is the set of var names the delivery walks own in
// app's bundles (§3a), computed from the app's records rather than a
// constant list (round 3, P3-2): the SMTP five from the mail record's
// prefix (mail.EnvNames) and the submit transport's From the switch
// delivers in their place (mail.MailFromName, <stem>_MAIL_FROM), the
// object-store five and the scan callback secret from each store record's
// prefix (the app store and env's own store), plus the five fixed names:
// the mail-events key, CARLOS_RELAY, CARLOS_MAIL, CARLOS_INFERENCE
// (inference_identity.go) and CARLOS_IMAGE_KEY (apiimages.go). A team's PUT /config
// refuses any of them; adopt and fork never copy them. An app with no mail
// or store record contributes only the fixed names: a prefix the member
// has not chosen yet protects nothing.
func (s *Server) platformManagedKeys(ctx context.Context, acct, app, env string) (map[string]bool, error) {
	keys := map[string]bool{MailEventsKeyEnv: true, relayVar: true, mailTransportVar: true, inferenceVar: true, imageKeyEnv: true}
	if rec, _, err := mail.Get(ctx, s.cfg.Releases, acct, app); err != nil {
		return nil, fmt.Errorf("mail record: %w", err)
	} else if rec != nil && rec.Declared != nil && rec.Declared.EnvPrefix != "" {
		h, p, u, pw, f := mail.EnvNames(rec.Declared.EnvPrefix)
		for _, k := range []string{h, p, u, pw, f} {
			keys[k] = true
		}
		// The From is managed whether or not the app is switched now: the
		// switch writes it and switch-off takes it out. A prefix with no
		// _SMTP stem names no From and is never delivered one.
		if mf, err := mail.MailFromName(rec.Declared.EnvPrefix); err == nil {
			keys[mf] = true
		}
	}
	stores := []string{""}
	if env != "" {
		stores = append(stores, env)
	}
	for _, in := range stores {
		rec, _, err := objstore.GetIn(ctx, s.cfg.Releases, acct, app, in)
		if err != nil {
			return nil, fmt.Errorf("store record: %w", err)
		}
		if rec == nil || rec.Declared == nil || rec.Declared.EnvPrefix == "" {
			continue
		}
		b, r, e, ak, sk := objstore.EnvNames(rec.Declared.EnvPrefix)
		for _, k := range []string{b, r, e, ak, sk, rec.Declared.EnvPrefix + "_SCAN_CALLBACK_SECRET"} {
			keys[k] = true
		}
	}
	return keys, nil
}

// mailTransportVar is the variable a box composes for each instance from
// the app's submission switch (CARLOS_MAIL=submit, decision 11): the
// agent sets or strips it at every spawn, so a bundle's copy is never
// read, and a team has no business writing one.
const mailTransportVar = "CARLOS_MAIL"

// platformManagedList is the keys of m that are platform-managed, sorted:
// what adopt and fork strip (§5), and what a team write is refused for.
func platformManagedList(managed map[string]bool, names []string) []string {
	var out []string
	for _, k := range names {
		if managed[k] {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// environmentBindingRefusal is the rule for binding an instance into env
// at the create and rebind doors, for EVERY principal (§3):
//
//   - an unowned environment (or none) binds as it always did: nil;
//   - a person binding into an owned environment must name its owner in
//     the request's scope (the CLI's --scope), or the bind is refused
//     naming the owner — a member can see the environment anyway, and
//     the refusal is what makes the capture of a derived or pre-created
//     name gain nothing (§3, round 1 P1-2);
//   - a team credential (tv != nil) reaches here only for an environment
//     it owns (teamInScope refused everything else), and needs no scope
//     field;
//   - either way, the floor barrier (teamfloor.go) must admit the
//     placement, and the hosting box for a rebind.
//
// It is called once the environment is FINAL — after the private-storage
// policy has derived one from the host, so a derived name that lands on
// an owned environment meets the same rule as a typed one.
func (s *Server) environmentBindingRefusal(ctx context.Context, reg consoleRegistry, tv *teamView, acct *Account, app, env, scope, placed, region, host, hosting string) *doorRefusal {
	if env == "" || !appconfig.ValidEnvironmentName(env) {
		// Nothing to bind into, or a name ValidateShape refuses in its
		// own words: neither can be owned.
		return nil
	}
	owner := ""
	if tv != nil {
		// The scoped door read the bundle already; its cache answers.
		res := tv.owner(ctx, s, env)
		if res.err != nil {
			log.Printf("console: environment binding %s/%s (%s): %v", acct.Sqid, app, env, res.err)
			return &doorRefusal{Status: http.StatusBadGateway, Msg: "could not read the config — try again"}
		}
		owner = res.scope
	} else {
		m, _, found, err := appconfig.GetEnvironment(ctx, s.cfg.Releases, acct.Sqid, app, env)
		if err != nil {
			log.Printf("console: environment binding %s/%s (%s): %v", acct.Sqid, app, env, err)
			return &doorRefusal{Status: http.StatusBadGateway, Msg: "could not read the config — try again"}
		}
		if found {
			owner = m.OwnerScope
		}
	}
	if owner == "" {
		return nil
	}
	if tv == nil && scope != owner {
		return &doorRefusal{Status: http.StatusConflict, Msg: ownedBindingMsg(env, owner, host)}
	}
	return s.teamFloorRefusal(ctx, reg, placed, region, host, hosting)
}

// ownedBindingMsg is the one sentence for a person's bind into an owned
// environment without its scope, at the door and under the lock alike.
func ownedBindingMsg(env, owner, host string) string {
	return fmt.Sprintf("environment %s is owned by team scope %s. binding %s into it is an explicit act: pass --scope %s to do it",
		env, owner, host, owner)
}

// The lock-held half of the binding rule (whole-branch review P2-1). The
// door's check above runs before the record write takes the app lock, and
// a team's PUT /config creates a name UNDER that lock (teamApplyEnvironment),
// so between the two a name the person's record is about to bind could
// become owned, with no scope ever typed. Every record writer that holds
// the lock asks ownedBindingRecheck before it writes, from the scope the
// door put on the context: the request's own scope for a person, the
// credential's for a team.

// bindingScope is what the door allows a record to bind into: the scope
// the request named, or the team's own.
type bindingScope struct{ scope string }

type bindingScopeKey struct{}

// withBindingScope marks ctx with the scope a bind may name. Every create
// and rebind door sets it, so a writer that finds none refuses an owned
// environment outright.
func withBindingScope(ctx context.Context, scope string) context.Context {
	return context.WithValue(ctx, bindingScopeKey{}, bindingScope{scope})
}

// ownedBindingError is the re-check's refusal: the 409 the door would have
// given, raised from under the lock.
type ownedBindingError struct{ msg string }

func (e *ownedBindingError) Error() string { return e.msg }

// ownedBindingRecheck re-reads rec's environment under the app lock the
// caller holds and refuses an owned one the context's scope does not
// match. An unbound record, an unowned environment and a name that does
// not parse pass with no read beyond the bundle's. The same read failure
// answer as the door's.
func (s *Server) ownedBindingRecheck(ctx context.Context, rec provision.Record) error {
	env := rec.Environment
	if env == "" || !appconfig.ValidEnvironmentName(env) || s.cfg.Releases == nil {
		return nil
	}
	m, _, found, err := appconfig.GetEnvironment(ctx, s.cfg.Releases, rec.Account, rec.App, env)
	if err != nil {
		return fmt.Errorf("console: re-read environment %s under the app lock: %w", env, err)
	}
	if !found || m.OwnerScope == "" {
		return nil
	}
	allowed, _ := ctx.Value(bindingScopeKey{}).(bindingScope)
	if allowed.scope != m.OwnerScope {
		return &ownedBindingError{ownedBindingMsg(env, m.OwnerScope, rec.Host)}
	}
	return nil
}

// writeOwnedBindingRefusal answers an ownedBindingError from a record
// writer; false for any other error.
func writeOwnedBindingRefusal(w http.ResponseWriter, err error) bool {
	var ob *ownedBindingError
	if !errors.As(err, &ob) {
		return false
	}
	jsonError(w, http.StatusConflict, ob.msg)
	return true
}

// teamOf is teamFrom on a request, for the audit rows of a handler that
// has no view in hand.
func teamOf(r *http.Request) *teamView {
	tv, _ := teamFrom(r.Context())
	return tv
}

// teamAuditSuffix is tv.auditSuffix for a nil-safe caller: "" for every
// non-team principal, so no other row changes.
func teamAuditSuffix(tv *teamView) string {
	if tv == nil {
		return ""
	}
	return tv.auditSuffix()
}

// teamFilterRecords keeps the records in scope: bound to an environment
// the scope owns. Order is kept, so the list's cursor still means one
// page in a stable order.
func (s *Server) teamFilterRecords(ctx context.Context, tv *teamView, recs []provision.Record) ([]provision.Record, error) {
	out := recs[:0:0]
	for _, rec := range recs {
		ok, err := tv.ownsRecord(ctx, s, rec)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, rec)
		}
	}
	return out, nil
}

// mintOwnedEnvironment asks the delivery walks for env's own platform
// credentials (§3a): the mail walk's per-environment SMTP user and the
// relay's per-environment identity. Best-effort: a walk that fails is
// logged, and the app-level enable or the reconcile repairs it; except a
// switched app's From delivery, whose failure is returned (*envFromError,
// P2-4) for the door to answer.
func (s *Server) mintOwnedEnvironment(ctx context.Context, acct *Account, app, env string) error {
	return s.mintOwnedEnvironmentCredentials(ctx, acct, app, env)
}

// mintOwnedEnvironmentCredentials and reapOwnedEnvironmentCredentials are
// the console's calls into the ownership-aware walks (teamcreds.go).
