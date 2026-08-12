// Attach and detach a custom domain — the core both doors share (#82).
// Spec: docs/superpowers/specs/2026-08-12-domain-attach-design.md §3-§4.
//
// The attach splits on one question the console can answer: does the app
// already have a ready route? Yes → an ALIAS claim naming that route, and
// nothing else is written (the `route_aliases` row is derived box-side;
// minting a second route row is the #129 socket-race / #148 bare-alias
// class this design exists to avoid). No → a FIRST-ROUTE attach: the same
// claim with an empty route, plus a declared static route record in #137's
// vocabulary, which the provisioning reconciler materializes as the app's
// real primary route.
//
// The invariant: the write order is CLAIM THEN RECORD. The claim's
// create-only write IS the fleet-wide uniqueness check, so it must be
// decided before anything else about the host exists. That ordering also
// picks the failure worth having — a half-failed attach leaves at worst a
// claim with no record (inert: no route is materialized from a claim, and
// detach or a retry clears it), never a live route whose host is
// unclaimed. The record write failing therefore rolls the claim back
// best-effort and refuses; the reverse order would let two accounts each
// declare a record for one host and the loser find out from the fleet.
//
// audit + bumpSerial live in here rather than in the doors, so both doors
// get them, in the right place, for free: strictly after the write they
// announce.
package console

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/domainclaim"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// doorRefusal is a refusal the calling door translates into its own shape —
// a rendered message for the browser, a JSON error (or, for 404, the
// family's byte-identical http.NotFound) for the CLI API. Msg is
// member-facing and NEVER names another account: the 409 below is one
// string whoever holds the host, including the caller.
type doorRefusal struct {
	Status int
	Msg    string
}

// attachResult is what the doors report back. FirstRoute distinguishes the
// two mechanisms — true means a declared record was written and a real
// route is now materializing, which is the difference between "your domain
// serves the app the moment DNS points" and "a new route is being created".
type attachResult struct {
	Claim      domainclaim.Claim
	FirstRoute bool   // true when a declared record was written
	Channel    string // channel the first-route record follows ("" for alias)
}

// attachDomain claims host for acct's app and, when the app has no route to
// alias, declares the static route that becomes its first one. kindFlag and
// channelFlag may both be "" — the kind is then inferred (alias if there is
// a route, static otherwise) and the channel is the app's sole shipped one.
func (s *Server) attachDomain(ctx context.Context, acct *Account, app, host, kindFlag, channelFlag, principal string) (attachResult, *doorRefusal) {
	// Policy first: shape and platform space are decided before any write,
	// so a refused host never reaches a bucket key.
	if msg := attachHostRefusal(host, s.cfg.AppsDomain); msg != "" {
		return attachResult{}, &doorRefusal{http.StatusUnprocessableEntity, msg}
	}
	route, err := s.readyRouteHost(acct.Sqid, app, host)
	if err != nil {
		log.Printf("console: attach %s: registry: %v", host, err)
		return attachResult{}, &doorRefusal{http.StatusInternalServerError,
			"could not read this deployment's routes — try again in a moment"}
	}
	claim := domainclaim.Claim{
		Schema: 1, Host: host, Account: acct.Sqid, App: app, Route: route,
		CreatedAt: time.Now().UTC(), CreatedBy: principal,
	}

	// --- alias attach: the app already has a route to serve from ---------
	if route != "" {
		if err := domainclaim.Create(ctx, s.cfg.Releases, claim); err != nil {
			return attachResult{}, claimRefusal(host, err)
		}
		s.audit(acct, app, principal, "domain-attach", host+" → "+route)
		s.bumpSerial(ctx)
		return attachResult{Claim: claim}, nil
	}

	// --- first-route attach: this host becomes the app's primary --------
	if kindFlag != "" && kindFlag != "static" {
		return attachResult{}, &doorRefusal{http.StatusUnprocessableEntity,
			"an app with no running route can only attach a static domain — deploy first, then attach"}
	}
	channel, ref := s.attachChannel(ctx, acct.Sqid, app, channelFlag)
	if ref != nil {
		return attachResult{}, ref
	}
	if err := domainclaim.Create(ctx, s.cfg.Releases, claim); err != nil {
		return attachResult{}, claimRefusal(host, err)
	}
	rec := provision.Record{
		Schema: 1, Host: host, App: app, Account: acct.Sqid,
		Channel: channel, Kind: "static",
		CreatedAt: claim.CreatedAt, CreatedBy: principal,
	}
	if err := provision.CreateRecord(ctx, s.cfg.Releases, rec); err != nil {
		// The claim landed and the record did not. Take the claim back so
		// the host stays attachable — best effort, because the bucket that
		// just refused a write may refuse this one too; a stranded claim is
		// inert (nothing materializes from a claim alone) and its own owner
		// can clear it with detach.
		log.Printf("console: attach %s: record write: %v", host, err)
		if derr := domainclaim.Delete(ctx, s.cfg.Releases, host); derr != nil {
			log.Printf("console: attach %s: claim rollback: %v (claim is stranded — detach clears it)", host, derr)
		}
		return attachResult{}, &doorRefusal{http.StatusInternalServerError,
			"could not declare the route for this domain — nothing was attached, try again"}
	}
	s.audit(acct, app, principal, "domain-attach", host+" (first route, "+channel+")")
	s.bumpSerial(ctx)
	return attachResult{Claim: claim, FirstRoute: true, Channel: channel}, nil
}

// detachDomain releases host's claim and, when the claim minted the app's
// own route (empty Route — the first-route case), removes the declared
// record first so the reconciler's removal phase drops the route.
//
// Every non-answer is one refusal: absent, another account's, or this
// account's other app's all return the same 404, which the doors render as
// http.NotFound — a detach must not be the probe that confirms a host is
// claimed, or by whom.
func (s *Server) detachDomain(ctx context.Context, acct *Account, app, host, principal string) *doorRefusal {
	notAttached := &doorRefusal{http.StatusNotFound, "not attached to this app"}
	// A host that is not even a hostname cannot be a claim key: refuse it
	// here rather than handing it to a store as a key segment.
	if !provision.ValidHostShape(host) {
		return notAttached
	}
	claim, _, err := domainclaim.Get(ctx, s.cfg.Releases, host)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return notAttached
		}
		log.Printf("console: detach %s: claim read: %v", host, err)
		return &doorRefusal{http.StatusInternalServerError,
			"could not read this domain's claim — try again in a moment"}
	}
	if claim.Account != acct.Sqid || claim.App != app {
		return notAttached
	}
	if claim.Route == "" {
		// First-route: the record goes before the claim, the mirror of
		// attach. A record left behind by a released claim would keep a
		// route alive for a host anyone may now claim.
		if err := provision.DeleteRecord(ctx, s.cfg.Releases, acct.Sqid, app, host); err != nil {
			log.Printf("console: detach %s: record delete: %v", host, err)
			return &doorRefusal{http.StatusInternalServerError,
				"could not remove this domain's route — it is still attached, try again"}
		}
	}
	if err := domainclaim.Delete(ctx, s.cfg.Releases, host); err != nil {
		log.Printf("console: detach %s: claim delete: %v", host, err)
		return &doorRefusal{http.StatusInternalServerError,
			"could not release this domain's claim — try again in a moment"}
	}
	s.audit(acct, app, principal, "domain-detach", host)
	s.bumpSerial(ctx)
	return nil
}

// readyRouteHost answers "does this app already have a route to alias?" with
// the host of the first one, or "" for none. The selection is
// domains.firstReadyUpstream's, minus the upstream copy: only the HOST is
// needed here, because nothing about the primary's upstream is copied —
// the alias resolves to it at request time, box-side.
//
// An empty Registry path is "no routes", not an error: a console configured
// without a registry (and every test that wants the first-route branch) has
// nothing to alias, and a missing DB must not be reported as a route.
//
// attaching is the host being attached, and it is skipped as a candidate:
// a claim whose route names its own host is a self-alias, which is not a
// thing the box side can resolve. That case is real — an operator-added
// custom-domain route (story.carlosframework.com, spec §7) that no claim
// covers yet — and skipping it lands the attach on the first-route branch,
// where the declared record describes the row that already exists and
// #137's adopt-on-match transfers ownership with no box command. That is
// the backfill, arriving through the member's own door.
func (s *Server) readyRouteHost(sqid, app, attaching string) (string, error) {
	if s.cfg.Registry == "" {
		return "", nil
	}
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		return "", err
	}
	routes, err := reg.List() // host order
	if err != nil {
		return "", err
	}
	for _, rt := range routes {
		if rt.App != app || release.RouteAccount(rt) != sqid {
			continue
		}
		// A platform mint is not a source to alias — aliasing a mint is
		// self-reference, the same rule firstReadyUpstream carries — and a
		// route that is not ready has nothing to serve yet.
		if rt.Platform || rt.Status != "ready" || rt.Host == attaching {
			continue
		}
		return rt.Host, nil
	}
	return "", nil
}

// attachChannel resolves the channel a first-route record follows: the flag
// when given, otherwise the app's sole shipped channel. Nothing shipped and
// several channels are both refusals rather than guesses — a record pointed
// at the wrong channel serves the wrong build from a domain the member just
// published.
func (s *Server) attachChannel(ctx context.Context, sqid, app, channelFlag string) (string, *doorRefusal) {
	if channelFlag != "" {
		return channelFlag, nil
	}
	prefix := release.ChannelsPrefix(sqid, app)
	keys, err := s.cfg.Releases.List(ctx, prefix)
	if err != nil {
		log.Printf("console: attach: list channels %s/%s: %v", sqid, app, err)
		return "", &doorRefusal{http.StatusInternalServerError,
			"could not list this app's channels — try again in a moment"}
	}
	var names []string
	for _, k := range keys {
		name, ok := strings.CutSuffix(strings.TrimPrefix(k, prefix), ".json")
		if !ok || name == "" {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	switch len(names) {
	case 0:
		return "", &doorRefusal{http.StatusUnprocessableEntity,
			"nothing shipped yet — carlos ship first"}
	case 1:
		return names[0], nil
	}
	return "", &doorRefusal{http.StatusUnprocessableEntity,
		"this app follows several channels (" + strings.Join(names, ", ") +
			") — say which one this domain serves"}
}

// claimRefusal maps a lost claim create onto the door's answer. The 409 is
// ONE string whoever holds the host — including the caller's own account:
// the message a prober gets may never depend on who the holder is. Seeing
// your own claims is what the GET is for.
func claimRefusal(host string, err error) *doorRefusal {
	if errors.Is(err, release.ErrCASConflict) {
		return &doorRefusal{http.StatusConflict, "host unavailable"}
	}
	log.Printf("console: attach %s: claim write: %v", host, err)
	return &doorRefusal{http.StatusInternalServerError,
		"could not claim this domain — try again in a moment"}
}
