// The CLI's instance provisioning API: the verbs that turn "place an
// instance" into a data write in the deployment bucket, so a signup path
// holding no AWS credentials and no box access can provision one in
// seconds. The record it writes is the whole authorization; the agent's
// reconcile pass (internal/provision) is what turns it into a route, on its
// own box only.
//
// This was the FIRST console family a non-human principal could speak to,
// and for a while it carried its own resolver (apiInstancePrincipal) to do
// it. That resolver is gone: service principals are a platform-wide idea now
// (svcprincipal.go, spec 2026-08-18), and its rules — the sqid-only match,
// the exact app binding, the `app:<sqid>/<app>` audit actor — live in the
// shared path (apiAccountApp) where every family gets them. What is left
// here is the same gate with the instance BUDGET bound to it.
//
// Two shapes of bearer reach it: a person's token, resolved through exactly
// the same membership-proving lookup every other CLI verb uses, or a service
// credential bound to one account and — for the legacy app tokens this
// family minted — one app, which must match the path it is used on EXACTLY.
// Every refusal before that proof is the family's byte-identical 404 — an
// unknown account, someone else's account, an unclaimed app and a service
// credential probing a foreign path are all one answer, so probing teaches
// nothing.
//
// Spec: docs/superpowers/specs/2026-08-04-instance-provisioning-design.md
// §7 (the verbs), §8 (the credential), §10 (the DNS seam), §11 (security).
package console

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/gate"
	"github.com/carlosframework/platform/internal/hostops"
	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/ratelimit"
	"github.com/carlosframework/platform/internal/regionlabel"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/seeds"
	"github.com/carlosframework/platform/internal/status"
)

// instanceStoreTimeout bounds every store round trip these handlers make,
// the same 15s the rest of the CLI API uses: a wedged bucket costs one
// request 15 seconds, not a console goroutine forever.
const instanceStoreTimeout = 15 * time.Second

// instanceListMax caps one list answer (spec §7): instance fleets can be
// large, and a caller that needs more than 500 is not using this door for
// what it is. The response says so with `truncated` rather than silently
// serving a prefix.
const instanceListMax = 500

// The instance create's stages instanceCreateHook names (#447, spec §13 W11).
const (
	// instanceCreateAfterClaimCheck: the door's holder and claim checks
	// have been judged and admitted the host; no lock is held.
	instanceCreateAfterClaimCheck = "after-claim-check"
	// instanceCreateAfterRestoreProof: a restore's early restoreProof was
	// eligible (instance restore #658); no lock is held.
	instanceCreateAfterRestoreProof = "after-restore-proof"
	// instanceCreateAfterChannelCheck: the door has read the channel the
	// instance follows, where it used to judge the email submission switch
	// before any lock (ruled 2026-11-14: it now judges under the app lock at
	// the record write); no lock is held.
	instanceCreateAfterChannelCheck = "after-channel-check"
	// instanceCreateAfterSizeCheck: the door's early process-size check
	// (sizedCreateEarly) has passed, before anything is provisioned; the
	// fleet's lock may be held, the app lock is not (#1743).
	instanceCreateAfterSizeCheck = "after-size-check"
	// instanceCreateAfterRecordWrite: the record write returned with the
	// record written, still inside the app lock and the host exclusion
	// (createRecordMarked, createRecordWithLifetime).
	instanceCreateAfterRecordWrite = "after-record-write"
)

// instanceCreateHook, when set, is called at each stage of an instance
// create with the host. A TEST SEAM (nil in production): the interleaving
// witnesses park a create there while a placements PUT runs. An
// atomic.Pointer, as lifetimeLockHook is, so a test may set it while a
// handler goroutine reads it.
var instanceCreateHook atomic.Pointer[func(stage, host string)]

func instanceCreateStage(stage, host string) {
	if h := instanceCreateHook.Load(); h != nil {
		(*h)(stage, host)
	}
}

// instanceGate is the preamble every instance verb shares, in the order the
// family fixed (handleAPIPromote): principal FIRST, budget second, then the
// deployment's own readiness. The order is load-bearing — a rate limit
// answered before the principal is proven would be a 429 where a 404
// belongs, and "this path is rate limited" is itself the answer that an app
// exists here.
//
// The principal proof is apiAccountApp's, which is to say the general one:
// this family no longer resolves its own callers. The string it returns is
// the audit actor either way — an address for a person, app:<sqid>/<app> for
// a legacy app token exactly as before, service:<sqid>/<name> for a named
// service credential.
func (s *Server) instanceGate(w http.ResponseWriter, r *http.Request) (string, *Account, string, bool) {
	return s.instanceGateFor(w, r, "instance")
}

// instanceGateFor is instanceGate with the noun its 429 uses. The BUDGET is
// deliberately shared across every family that gates here — one credential
// doing one kind of work, and one place for the ordering to live — but a
// member creating sidecars should not be told they made too many "instance
// requests" when they hit it. Only the sentence varies; nothing about the
// order, the key or the limiter does.
func (s *Server) instanceGateFor(w http.ResponseWriter, r *http.Request, noun string) (string, *Account, string, bool) {
	return s.instanceGateSaying(w, r, noun, mainGateCopy())
}

// instanceGateSaying is instanceGateFor with the sentences of c.
func (s *Server) instanceGateSaying(w http.ResponseWriter, r *http.Request, noun string, c gateCopy) (string, *Account, string, bool) {
	principal, acct, app, ok := s.apiAccountAppSaying(w, r, s.store.HasAppIn, c)
	if !ok {
		return "", nil, "", false
	}
	// Keyed on the TOKEN, not the address (see cliInstanceBurst): the
	// principal here is frequently an app, which has no address of its own,
	// and a signup burst is the workload rather than the abuse.
	if !s.cli.instances.allow(hashToken(bearer(r)), time.Now()) {
		jsonError(w, http.StatusTooManyRequests, c.tooMany(noun))
		return "", nil, "", false
	}
	// A console with no deployment bucket configured can answer none of
	// these. Same shape as promote's signing-key check, and in the same
	// place: after the gate, before anything reaches for the store.
	if s.cfg.Releases == nil {
		jsonError(w, http.StatusServiceUnavailable, c.noBucket)
		return "", nil, "", false
	}
	return principal, acct, app, true
}

// instanceManifest reads the app's instances manifest and answers the
// caller itself when it cannot be had. ok=false means a response has
// already been written.
//
// CREATE is its only caller, and deliberately so: the manifest is policy
// about what may be BROUGHT INTO existence (which domain, which pool, which
// regions, which channel). Reads and deletes are about what already exists,
// which no version of this manifest can retract.
//
// The two failures are kept apart on purpose: ABSENCE is an answer — the
// feature does not exist for this app — while a read failure is the bucket
// being unreachable. Reporting a hiccup as "instances are not enabled"
// would tell an app its feature had been switched off.
func (s *Server) instanceManifest(ctx context.Context, w http.ResponseWriter, acct *Account, app string) (*provision.Manifest, bool) {
	m, err := provision.GetManifest(ctx, s.cfg.Releases, acct.Sqid, app)
	switch {
	case err == nil:
		return m, true
	case errors.Is(err, os.ErrNotExist):
		// The platform-host door's default manifest (apiplatformhost.go):
		// admission for this one request, never written, and only for the
		// app incarnation it was read from. Read here and nowhere else.
		if d, ok := ctx.Value(defaultManifestKey{}).(defaultManifest); ok {
			return s.admitDefaultManifest(ctx, w, acct, app, d)
		}
		// Membership (or binding) is already proven, so this may name its
		// cause and the operator act that fixes it.
		jsonError(w, http.StatusConflict,
			"instances are not enabled for "+app+" — an operator writes apps/"+
				acct.Sqid+"/"+app+"/instances.json (carlos instances enable)")
		return nil, false
	default:
		log.Printf("console: api instances manifest %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, "could not read instance settings")
		return nil, false
	}
}

// instanceListRecord wraps provision.Record with the console's own
// staged_version join (Task 8, issue #78) rather than adding the field to
// Record itself: Record is the wire shape CreateRecord persists to the
// bucket, and staged_version is never written there — it is computed fresh
// at every list call from status/boxes/*.json, so giving Record the field
// would risk a future write path serializing a stale or zero value into a
// stored record that this join was never meant to touch.
type instanceListRecord struct {
	provision.Record
	// PublicHost is as apiRecordView's: the host as the platform shows it.
	PublicHost string `json:"public_host,omitempty"`
	// StagedVersion is registry.Route.Version as last reported by whichever
	// box's adopt pass claimed this host, read from that box's own
	// status/boxes/<label>.json (internal/status's bucket-private Metrics
	// block — see its package doc). Empty both for a host no box has ever
	// reported AND for one whose last-reporting box has gone stale (see
	// loadBoxJoin below, which asks status.BoxStale the same question
	// the operator fleet page does): fresh-ish for as long as some box keeps
	// reporting it, but a box that has gone silent drops OUT of the join
	// rather than going on serving that box's last-known version as if it
	// were current. The deploy watch does NOT read this field.
	StagedVersion string `json:"staged_version"`
	// RegionName is the record's label and MovePhrase its move's phrase
	// (region labels spec §4), from the console's name map: no read.
	RegionName string `json:"region_name"`
	MovePhrase string `json:"move_phrase,omitempty"`
	// Upstreams is the per-upstream probe state the box's edge currently
	// believes for this host (status.BoxMetrics.Upstreams), joined from the
	// same snapshots and under the same staleness rule as StagedVersion — a
	// box that has gone silent drops out rather than going on answering for
	// upstreams it may no longer be probing. It is what lets `carlos
	// instances` say WHICH upstream is down without a box session, and it is
	// omitempty because that is the honest shape for the overwhelming
	// majority of records: only a route with more than one addr (or an
	// explicit probe block) is probed at all, so every single-upstream record
	// in production carries no such key and parses exactly as it always did.
	Upstreams []status.UpstreamState `json:"upstreams,omitempty"`
	// Health is the same one-word state the Running tab's column shows,
	// computed by instanceHealth below from the registry row joined with the
	// metrics sweep. Additive on the wire (a client that never heard of it
	// keeps parsing the record it always parsed) and annotation-grade: a
	// record whose health could not be computed still lists, reading
	// "Setting up" rather than failing the call.
	Health string `json:"health"`
	// ServedBy is where this host is OBSERVED to be served (issue #337):
	// every box whose control/edges/<box>.json names it, with that box's AWS
	// region — the same files the edges backhaul on, so this is what the
	// platform itself routes by, not a guess. A list, not a scalar: an
	// everywhere-class route is genuinely served on every box. Distinct from
	// Record.Region, which is the REQUESTED placement code ("" =
	// unconstrained, "fleet/<name>"), and absent for a host no file names.
	ServedBy []servedBy `json:"served_by,omitempty"`
	// HiddenGate shadows Record.Gate for encoding/json (a shallower field of
	// the same name wins), so the bcrypt hash never leaves the console; it
	// is always "" and omitted. Gated is what a member may know. The other
	// Hidden fields shadow the sign-in evidence the same way, and GateKind
	// and SigninState are the sign-in contract (signin_views.go).
	HiddenGate         string    `json:"gate,omitempty"`
	HiddenSignIn       *struct{} `json:"signin,omitempty"`
	HiddenGateSince    int64     `json:"gate_since,omitempty"`
	HiddenGateIndexGen uint64    `json:"gate_index_gen,omitempty"`
	Gated              bool      `json:"gated"`
	GateKind           string    `json:"gate_kind"`
	SigninState        string    `json:"signin_state"`
	// DBBytes is the on-disk size of this instance's SQLite database (file
	// plus -wal) as its box last measured it (status.BoxMetrics.RouteDBBytes),
	// under the same staleness rule as StagedVersion. Absent when no fresh
	// box has sized it: not minted yet, no database file yet, or a route
	// whose database lives somewhere the platform does not know about.
	DBBytes *int64 `json:"db_bytes,omitempty"`
	// Rollout is this host's rollout as its box last reported it
	// (zero-downtime spec §9.1), joined under StagedVersion's staleness rule.
	// Absent when no fresh box reports one: a box from before plan 5, one
	// with CARLOS_SWAP off, or one gone dark. The deploy watch reads it.
	Rollout *rolloutView `json:"rollout,omitempty"`
	// UpdateReport is this host's update report as its box last gave it
	// (status.BoxMetrics.Updates and UpdateSettings), joined under the same
	// staleness and tenant rules as Rollout. It is named update_report
	// because the embedded record already owns "updates" (its own setting).
	UpdateReport *updatesJoinView `json:"update_report,omitempty"`
	// ConfigRefusal is the config guard's refusal of this host as a box
	// reports it (status.BoxMetrics.ConfigRefusals; fleet secrets key spec
	// §5.7): why a box will not take the instance. A refusal names only a
	// host, so it is set only here, on the caller's own row, matched by host
	// (plan ruling R-3), and never from a box of a fleet the caller does not
	// own. Absent when no fresh box reports one.
	ConfigRefusal *configRefusalView `json:"config_refusal,omitempty"`
	// RefusalsCapped is true when a box of the caller's own fleet reported
	// more refused hosts than its snapshot lists, this host is not among
	// those listed and the box does not have it awake: the refusal, if there
	// is one, is out of sight (refusalFor). Never set from a platform box.
	RefusalsCapped bool `json:"refusals_capped,omitempty"`
	// StartRefusal is why the box the record is tied to will not start it:
	// it was tied or moved and there is no database to start it from
	// (#1969), with what the owner can do (startrefusal.go).
	StartRefusal *startRefusalView `json:"start_refusal,omitempty"`
	// SettingsDefault says the record and the app's policy together ask for
	// today's behaviour (provision.EffectiveUpdates(...).Default()), so the
	// CLI can tell an instance on a box that ignores settings from one that
	// never asked for any.
	SettingsDefault bool `json:"settings_default"`
	// Egress is this host's egress read-back (status.BoxMetrics.Egress,
	// #328), joined under DBBytes' rules, as a member may see it
	// (memberEgressView). Absent when no fresh box reports one, which is
	// most hosts: a host with no allow and nothing to say is not reported.
	Egress *memberEgress `json:"egress,omitempty"`
	// ProcessSizes is the app's process sizes, worker to size, as the
	// console's table holds them (#1743, spec §6.7): the same on every
	// record of the app, and absent for an app with none. ProcessInForce
	// is what the record's box reports for its workers, from the worker
	// half of its size cell ("sidekiq:12g", "sidekiq:8g>12g",
	// "sidekiq:shared"; processInForceCell), absent when no fresh box
	// reports the host awake. Both additive; an old CLI ignores them.
	ProcessSizes   map[string]string `json:"process_sizes,omitempty"`
	ProcessInForce string            `json:"process_in_force,omitempty"`
	// RouteHeld is FPR-C08 naming the record's fleet when the record is
	// placed on a fleet and a row at its host on the console's box, the hub,
	// is not served toward that fleet for the record's app and account
	// (forwardHeldReason; fleet public routes spec §4.3 step 4, plan ruling
	// P-3). The CLI's REASON cell shows it.
	// It is set only on the caller's own record and says nothing of the
	// row that holds the host. Absent otherwise.
	RouteHeld string `json:"route_held,omitempty"`
	// DeployStatus is replicaDeployStatus: the release and box-by-box swap
	// state of a record with a copy assignment. Absent otherwise.
	DeployStatus string `json:"deploy_status,omitempty"`
	// DesiredCopies and Copies are the live view of a record with more than
	// one copy (replicaViews): one entry per assigned box with the hub's own
	// reading of its build, state, health and workers, then one "missing"
	// entry per slot no box holds. Absent for a record with one copy. The
	// record stays one host object; nothing here is a record of its own.
	DesiredCopies int             `json:"desired_copies,omitempty"`
	Copies        []replicas.Copy `json:"copies,omitempty"`
}

// hubRouting is the console box's registry as its edge routes it: the rows
// by host, and the fleet arm's Served answer (edge.FleetArmVerdict: where
// each host's entry goes after the platform-alias fold, so a platform alias
// goes where its source goes) over the same listing and the same registry's
// fleets table. The console's box is
// the hub (plan ruling P-3), so the verdict is the one that box's Reload
// makes: hub and tunnels both on.
type hubRouting struct {
	rows   map[string]registry.Route
	served map[string]edge.FleetServed
}

// forwardHeldReason is FPR-C08 for rec, or "": rec is placed on a fleet, a
// row holds its host on the console's box, the hub, and the edge's own
// decision (hubRouting.served, edge.FleetArmVerdict) does not send that row
// toward rec's fleet for rec's app and account. The hub's forward phase
// leaves a row it did not mint as it is and mints nothing there (spec §4.3
// step 4, §4.7), so requests for the host do not reach the fleet. No row is
// not held, and neither is a row served toward rec's fleet for its app and
// account: rec's own forward row, or a legacy row of the app on that fleet
// that the edge admits (accountless, or the fleet owner's). Anything else
// is held: a row the edge sends down its own Tunnel, refuses, does not
// serve (not ready, a sidecar, not on a fleet), or serves toward another
// fleet, app or account. This function decides nothing about eligibility.
// held nil (the registry could not be read) says nothing.
func forwardHeldReason(held *hubRouting, rec provision.Record) string {
	fleet, placed := registry.FleetPlacement(rec.Region)
	if !placed || held == nil {
		return ""
	}
	if _, ok := held.rows[rec.Host]; !ok {
		return ""
	}
	if held.served[rec.Host] == (edge.FleetServed{Fleet: fleet, App: rec.App, Account: rec.Account}) {
		return ""
	}
	return fmt.Sprintf("another route on the router holds this name, so requests do not reach fleet %s. the deployment's operator can remove that route", fleet)
}

// memberEgress is a host's egress read-back as a member sees it on the
// instance list: the addresses its slice holds, and when the allow is not
// simply in force a member state word with a fixed reason. A box's own
// Detail and Refused entries are operator diagnostics and are never copied:
// they can name another tenant's host and unit, or the box's own addresses
// and prefixes. Nor does it carry the fleet-address report's conflicts:
// that an address belongs to a fleet box is fleet topology. The operator
// view (status --layout) carries all of it.
type memberEgress struct {
	Allowed []string `json:"allowed,omitempty"`
	State   string   `json:"state,omitempty"`
	Reason  string   `json:"reason,omitempty"`
}

// The member states and their fixed reasons. Copy: approved by delegation, Luna pass 2026-10-26.
const (
	memberEgressPending      = "pending"
	memberEgressFailing      = "failing"
	memberEgressNotAvailable = "not_available"

	memberEgressPendingReason      = "the allow takes effect when the instance next starts"
	memberEgressFailingReason      = "the box could not apply the allow, and tries again"
	memberEgressNotAvailableReason = "the allow is not in force on this box"
)

// memberEgressView projects a box's read-back for host onto memberEgress,
// nil when no fresh box reported one. Root's "failing" and "pending" keep
// their word; every other state (the policy unreadable, unverifiable or
// expired, the box not wholly nested, claims on, or one this console does
// not know) and a refusal with no state are "not_available".
//
// The held addresses are shown only on a clean report: no state, which
// root records only when the slice reads back exactly the desired list
// (final review F3 residual). With any state the slice may still hold what
// it held before the change: after a host name passes to another tenant
// and the reset fails, that is the previous tenant's allow, reported under
// the new tenant's name. Then a member sees the state word and its fixed
// reason only. The operator view shows the held list whatever the state.
func memberEgressView(h status.HostEgress, ok bool) *memberEgress {
	if !ok {
		return nil
	}
	e := &memberEgress{}
	if h.State == "" {
		e.Allowed = h.Allowed
	}
	switch {
	case h.State == memberEgressFailing:
		e.State, e.Reason = memberEgressFailing, memberEgressFailingReason
	case h.State == memberEgressPending:
		e.State, e.Reason = memberEgressPending, memberEgressPendingReason
	case h.State != "" || len(h.Refused) > 0:
		e.State, e.Reason = memberEgressNotAvailable, memberEgressNotAvailableReason
	}
	return e
}

// instanceHealth computes each record host's health word the same way the
// Running tab does — registry row joined with the metrics sweep — so the
// API, the CLI and the page can never disagree about an instance's state.
// A record with no registry row yet is still provisioning: "Setting up".
// Failures degrade to that same word rather than erroring the list: health
// here is an annotation on the record, not the record.
//
// The tenant boundary is the recs slice and nothing else. recs arrives
// already scoped to one account+app (provision.ListRecords under that app's
// own prefix), and every lookup below is keyed on a host drawn FROM recs —
// the registry read returns the whole box's routes, including other tenants',
// and none of them can enter hosts, unitByHost or the answer. That matters
// twice over: OwnerAppMetrics' allowlist is exactly the hosts and stamped
// units it is handed, so a foreign unit name reaching unitByHost would widen
// the metrics view past the caller's own app.
//
// A forward row (fleet public routes spec §4.2) is not local: the hub only
// passes the host's requests to the fleet, so a fleet-placed record with a
// forward row here takes its word as a record with no row here does, from
// the boxes that report it and then fleetHealth.
//
// held is the registry listing by host and the fleet arm's answer over it,
// for the held-host reason (forwardHeldReason); nil when the routes or the
// fleets table could not be read.
func (s *Server) instanceHealth(ctx context.Context, recs []provision.Record) (health map[string]string, held *hubRouting) {
	out := make(map[string]string, len(recs))
	for _, rec := range recs {
		out[rec.Host] = "Setting up"
	}
	if s.cfg.Registry == "" {
		// A console with no registry configured cannot know any route's
		// state; opening "" would hand sqlite a throwaway temp DB and answer
		// the same "Setting up" a page later, having created a file for it.
		return out, nil
	}
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		log.Printf("console: api instances health: registry %s: %v", s.cfg.Registry, err)
		return out, nil
	}
	routes, err := reg.List()
	if err != nil {
		log.Printf("console: api instances health: registry list: %v", err)
		return out, nil
	}
	byHost := make(map[string]registry.Route, len(routes))
	for _, rt := range routes {
		byHost[rt.Host] = rt
	}
	if fleets, err := reg.ListFleets(); err != nil {
		log.Printf("console: api instances health: registry fleets: %v", err)
	} else if links, err := reg.LinkOwners(); err != nil {
		log.Printf("console: api instances health: registry links: %v", err)
	} else {
		owners := make(map[string]string, len(fleets))
		for _, f := range fleets {
			owners[f.Name] = f.Account
		}
		held = &hubRouting{rows: byHost, served: edge.FleetArmVerdict(routes, edge.ForwardOwners{Fleets: owners, Links: links}, true, true).Served}
	}
	// routeFor is the join reduced to the routes that ANSWER for these
	// records, built once and used by both loops so the two can never drift.
	routeFor := make(map[string]registry.Route, len(recs))
	unitByHost := map[string]string{}
	for _, rec := range recs {
		rt, ok := byHost[rec.Host]
		if !ok {
			continue // no route minted yet: the record stays "Setting up"
		}
		if rt.IsForward() {
			continue // not local: the remote join below answers for it
		}
		// A row stamped to another app or account is not this record's route.
		// The box's own reconcile pass says so — it refuses to converge such
		// a row ("exists but was not minted by this pass — leaving it
		// alone", reconcile.go) — and reporting it here would be worse than
		// useless twice: the caller would read a neighbour's health word as
		// its own instance's, and the neighbour's stamped Unit would enter
		// unitByHost, widening OwnerAppMetrics' allowlist past this app's own
		// units. An UNSTAMPED row (either column empty: hand-added, or minted
		// before the column existed) still joins — refusing those would read
		// live instances as forever "Setting up".
		if (rt.App != "" && rt.App != rec.App) || (rt.Account != "" && rt.Account != rec.Account) {
			continue
		}
		routeFor[rec.Host] = rt
		if rt.Unit != "" {
			unitByHost[rec.Host] = rt.Unit
		}
	}
	// A record whose route is on another box has no row here. Its health
	// comes from the box that reports it, the same join the app pages make
	// (remoteinstances.go): only a report whose rollout names this record's
	// own account and app. Its word comes from the rollout's awake, down
	// and transient, and, as on the Running tab, a reading its box tagged
	// with this record's own account and app counts as awake
	// (ownerAppMetricsFrom's tenant rule). A record no box reports stays
	// "Setting up" when every box was read; when the read was incomplete,
	// the record is placed on a customer fleet, or the only report names no
	// tenant, its state is unknown and says so.
	if s.cfg.Releases != nil {
		var facts appFacts
		loaded := false
		type remoteWord struct {
			rec    provision.Record
			kind   string
			status string
			awake  bool
		}
		var pending []remoteWord
		for _, rec := range recs {
			if rt, local := byHost[rec.Host]; local && !rt.IsForward() {
				continue
			}
			if !loaded {
				facts, loaded = s.remoteFacts(ctx, rec.Account, rec.App), true
			}
			rep := facts.host(rec)
			if rep == nil {
				if _, fleetPlaced := registry.FleetPlacement(rec.Region); facts.seen(rec.Host) || !facts.complete() || fleetPlaced {
					out[rec.Host] = healthUnknown
				}
				continue
			}
			if rep.transient {
				// Starting or stopping on its box: not asleep, not up.
				out[rec.Host] = healthUnknown
				continue
			}
			kind := rec.Kind
			if kind == "" {
				kind = "instance"
			}
			status := "ready"
			if rep.down {
				// Held down after a failed hold-mode build: "Failed", as the
				// page says.
				status = "failed"
			}
			pending = append(pending, remoteWord{rec: rec, kind: kind, status: status, awake: rep.awake})
		}
		if len(pending) > 0 {
			hosts := make([]string, 0, len(pending))
			since := make(map[string]time.Time, len(pending))
			tenants := make(map[string]metrics.Owner, len(pending))
			for _, p := range pending {
				hosts = append(hosts, p.rec.Host)
				since[p.rec.Host] = p.rec.CreatedAt
				tenants[p.rec.Host] = metrics.Owner{Account: p.rec.Account, App: p.rec.App}
			}
			reporting := map[string]bool{}
			am, err := s.ownerAppMetricsFrom(ctx, hosts, nil, since, tenants)
			if err != nil {
				log.Printf("console: api instances health: remote metrics: %v", err)
			}
			for _, m := range am {
				if m.Reporting() {
					reporting[m.Host] = true
				}
			}
			for _, p := range pending {
				out[p.rec.Host] = healthWord(p.kind, p.status, p.rec.HibernateOrDefault(), p.awake || reporting[p.rec.Host], true)
			}
		}
	}
	// Readings start with each record's created_at, as on the app pages: a
	// previous tenant's samples of the same hostname are not this one's.
	sinceByHost := make(map[string]time.Time, len(routeFor))
	for _, rec := range recs {
		if _, ok := routeFor[rec.Host]; ok {
			sinceByHost[rec.Host] = rec.CreatedAt
		}
	}
	for h, word := range s.healthByHost(ctx, routeFor, sinceByHost) {
		out[h] = word
	}
	return out, held
}

// fleetHealth fills in, from join, the health of each record placed on a
// customer fleet that instanceHealth left unknown: the platform's boxes do
// not report fleet-placed hosts, but the fleet's own boxes' rollout reports
// do, and join (loadRolloutJoin) reads them for the caller's own fleets
// only. join.rollout keeps its tenant rule: a report is used only when it
// names this account and app. A view whose box could not arm its scheduler
// (Unavailable, which also covers a refused view with no tenant to check)
// or whose host is starting or stopping (Transient) says nothing about the
// host's state, and the word stays unknown, as it does for a view whose
// box generated its snapshot no later than the record was created: that
// report may be about an earlier lifetime of the same host, account and
// app (appFacts.host's rule for a platform-remote record). Otherwise the
// word is the platform-remote one (instanceHealth): awake is Running, a
// host held down after a failed hold-mode build is Failed.
func fleetHealth(health map[string]string, recs []provision.Record, join boxJoin, acct, app string) {
	for _, rec := range recs {
		if health[rec.Host] != healthUnknown {
			continue
		}
		if _, fleetPlaced := registry.FleetPlacement(rec.Region); !fleetPlaced {
			continue
		}
		v := join.rollout(rec.Host, acct, app)
		if v == nil || v.Unavailable != "" || v.Transient || !v.at.After(rec.CreatedAt) {
			continue
		}
		kind := rec.Kind
		if kind == "" {
			kind = "instance"
		}
		st := "ready"
		if v.Attempt == status.AttemptDown {
			st = "failed"
		}
		health[rec.Host] = healthWord(kind, st, rec.HibernateOrDefault(), v.Awake, true)
	}
}

// healthByHost is the metrics half of a health answer, shared by
// instanceHealth (records joined to routes) and handleAPIRoutes (routes
// directly, issue #64) so the two — and the Running tab, which uses the
// same healthWord — can never disagree about an instance's state.
//
// routeFor arrives ALREADY SCOPED to the caller's own account and app.
// This function performs no tenant check of its own and must never be
// handed an unfiltered registry listing: OwnerAppMetrics' allowlist is
// exactly the hosts and stamped units it is given, so a foreign unit name
// reaching unitByHost below would widen the metrics view past the caller's
// own app. The scoping lives in each caller, beside the reason that
// caller's rows are the caller's to see.
//
// sinceByHost bounds a host's readings by when its owner came to have it
// (ownerAppMetricsFrom); nil for routes the caller has no record for.
func (s *Server) healthByHost(ctx context.Context, routeFor map[string]registry.Route, sinceByHost map[string]time.Time) map[string]string {
	out := make(map[string]string, len(routeFor))
	hosts := make([]string, 0, len(routeFor))
	unitByHost := map[string]string{}
	for h, rt := range routeFor {
		hosts = append(hosts, h)
		if rt.Unit != "" {
			unitByHost[h] = rt.Unit
		}
	}
	am, err := s.ownerAppMetricsFrom(ctx, hosts, unitByHost, sinceByHost, nil)
	if err != nil {
		// An unreadable sweep is not knowledge that these instances are
		// down: every host reads as not-reporting below, which healthWord
		// turns into "No readings" or "Not responding" per expectsReadings —
		// the same answer the page gives when the sweep is unavailable.
		log.Printf("console: health by host: metrics: %v", err)
		am = nil
	}
	rep := make(map[string]bool, len(am))
	for _, m := range am {
		if m.Reporting() {
			rep[m.Host] = true
		}
	}
	for h, rt := range routeFor {
		status := rt.Status
		if status == "" {
			status = "ready" // registry contract: empty status means ready
		}
		out[h] = healthWord(rt.Kind, status, rt.Hibernate, rep[h],
			expectsReadings(rt.Provisioned, rt.Unit, rt.Backing))
	}
	return out
}

// boxJoin is everything the list annotates a record with from the FLEET's own
// snapshots, gathered in one pass: the staged version and the per-upstream
// probe table, both host-keyed.
//
// One struct and one loader rather than two functions, because the two joins
// must vote on staleness with the same reading of the same objects: a second
// LoadBoxes call could see a box go stale between them and answer a record's
// version from a box whose upstream table it had just refused, which is a
// disagreement no reader could diagnose.
type boxJoin struct {
	versions  map[string]string
	serving   map[string]string
	upstreams map[string][]status.UpstreamState
	dbBytes   map[string]int64
	egress    map[string]status.HostEgress
	rollouts  map[string]rolloutView
	updates   map[string]updatesJoinView
	// sizeCells is each host's size cell (status.RowLayout.Size) and the
	// box that sent it (#1743): what processInForce reads.
	sizeCells map[string]boxSizeCell
	// refusals is each host's config refusal as the freshest box reporting
	// one gave it. capped is the customer fleet boxes (cappedKey) whose refusal list
	// was shorter than their total (status.BoxMetrics.ConfigRefusalsTotal),
	// and cappedFleets the fleets of the account that have such a box.
	// Platform boxes are never in either.
	refusals     map[string]status.ConfigRefusal
	capped       map[string]bool
	cappedFleets map[string]bool
	starts       startRefusals
}

// configRefusalView is one host's config refusal as a member sees it: the
// box's closed reason word, when the stretch began and how many wakes or
// admissions it refused. The box's Last and Host stay out: the host is the
// row's own.
type configRefusalView struct {
	Reason string    `json:"reason"`
	Since  time.Time `json:"since"`
	Count  int       `json:"count"`
}

// foldRefusals adds box b's config refusals to the join. fleet names the
// customer fleet b belongs to, "" for a platform box. A host two boxes both
// refuse keeps the most recent refusal.
func (j *boxJoin) foldRefusals(b status.Box, fleet string) {
	m := b.Metrics
	if j.refusals == nil {
		j.refusals = map[string]status.ConfigRefusal{}
	}
	for _, r := range m.ConfigRefusals {
		if had, ok := j.refusals[r.Host]; ok && had.Last.After(r.Last) {
			continue
		}
		j.refusals[r.Host] = r
	}
	// Only a customer fleet's box makes a capped report: its owner can read
	// its journal. A platform box carries many tenants, so its capped list is
	// mostly other accounts' refusals and says nothing a customer may see.
	if fleet != "" && m.ConfigRefusalsTotal > len(m.ConfigRefusals) {
		if j.capped == nil {
			j.capped = map[string]bool{}
			j.cappedFleets = map[string]bool{}
		}
		j.capped[cappedKey(fleet, b.Label)] = true
		j.cappedFleets[fleet] = true
	}
}

// cappedKey is the key of a capped fleet box in boxJoin.capped.
func cappedKey(fleet, label string) string { return fleet + "/" + label }

// refusalFor is the join's config refusal for the caller's own row, matched
// by host and by nothing else (R-3): a refusal names only a host, so a host
// the caller has no row for is never shown. When the row has none listed,
// capped says a box of the caller's own fleet reported a longer list than it
// published and this row may be one of the unlisted (FSK-C55). That needs
// all of: the box is a customer fleet box of a fleet the caller owns (a
// platform box never says it); it is the row's box, meaning it reports the
// host or, for a row no box reports and placed on that fleet, it is a box of
// the fleet (a refused instance is the one a box does not report); and the
// box does not have the row awake, since a serving instance is not refused.
// ro is the row's tenant-checked rollout view.
func (j boxJoin) refusalFor(rec provision.Record, ro *rolloutView) (v *configRefusalView, capped bool) {
	if r, ok := j.refusals[rec.Host]; ok {
		return &configRefusalView{Reason: r.Reason, Since: r.Since, Count: r.Count}, false
	}
	if len(j.capped) == 0 {
		return nil, false
	}
	for f := range recordFleets([]provision.Record{rec}) {
		switch {
		case ro == nil:
			if j.cappedFleets[f] {
				return nil, true
			}
		case !ro.Awake && !ro.refused && j.capped[cappedKey(f, ro.Box)]:
			return nil, true
		}
	}
	return nil, false
}

// updatesJoinView is one host's update report as a member sees it. account
// and app are the report's tenant: the entry's own (status.HostUpdates.Account
// and .App) when it names one, else the one the SAME box's rollout report
// gives for the host (status.HostRollout.Account and .App), else none. They
// decide whether the report may be joined (update).
type updatesJoinView struct {
	Desired         string `json:"desired,omitempty"`
	Reason          string `json:"reason,omitempty"`
	Detail          string `json:"detail,omitempty"`
	Baking          string `json:"baking,omitempty"`
	Major           *int   `json:"major,omitempty"`
	Pending         uint64 `json:"pending,omitempty"`
	Completed       uint64 `json:"completed,omitempty"`
	CompletedFailed bool   `json:"completed_failed,omitempty"`
	// Enforced says the box applies update settings at all
	// (status.BoxMetrics.UpdateSettings); a box from before them reports
	// nothing, and an empty view must not read as "following its channel".
	Enforced     bool `json:"enforced"`
	account, app string
}

// update is the join's answer for host, or nil when the box has nothing on
// it or names another tenant for it. The cross-tenant rule is rollout's: a
// box's report about a host never surfaces on another tenant's list or page.
// A report is this account's and this app's only when its tenant is known
// and is this one (Astra r1, R18). Owning the hostname now is not enough: a
// snapshot stays fresh for minutes, and the host may have been another
// tenant's when the box wrote it, on a platform box as on a fleet box. A
// report with no known tenant yields whether the box enforces settings and
// nothing else, so an old box still reads "settings not enforced" and nothing
// about any instance crosses.
func (j boxJoin) update(host, acct, app string) *updatesJoinView {
	v, ok := j.updates[host]
	if !ok {
		return nil
	}
	if v.account == "" && v.app == "" {
		return &updatesJoinView{Enforced: v.Enforced}
	}
	if v.account != acct || v.app != app {
		return nil
	}
	return &v
}

// rolloutView is one host's rollout as a member sees it. account and app are
// the report's own, kept so the join can refuse to cross tenants (rollout).
type rolloutView struct {
	Box           string `json:"box"`
	Installed     string `json:"installed"`
	Serving       string `json:"serving,omitempty"`
	Good          string `json:"good,omitempty"`
	Awake         bool   `json:"awake"`
	Attempt       string `json:"attempt,omitempty"`
	AttemptBuild  string `json:"attempt_build,omitempty"`
	HeldBy        string `json:"held_by,omitempty"`
	Reason        string `json:"reason,omitempty"`
	ConfigPending bool   `json:"config_pending,omitempty"`
	// Transient is the box's word that the host's process is starting or
	// stopping (status.HostRollout.Transient): neither asleep nor awake.
	Transient bool `json:"transient,omitempty"`
	// SchedulerIdle is the box's scheduler for this app: nothing queued,
	// running or settling, first-wake observations included (spec §9.1's
	// "a box is done" half).
	SchedulerIdle bool `json:"scheduler_idle"`
	// Unavailable is the reason code a box gives for being unable to arm its
	// rollout scheduler (RolloutReport.Unavailable). When set, the view is
	// only Box, Installed and this: the box reports no per-host state. The
	// one exception is a host a box that declined the flag reports held by
	// the failure book it honours (Task 10), whose view also carries Good,
	// the attempt, HeldBy and its epoch.
	Unavailable string `json:"unavailable,omitempty"`
	// Workers is a rootfs instance's workers as its box reports them
	// (status.HostRollout.Workers, sorted by name). Copied only into a view
	// that carries the report's account and app, so rollout's tenant check
	// guards it; a refused view never has any.
	Workers      []workerView `json:"workers,omitempty"`
	account, app string
	// heldEpoch is the box's epoch for HeldBy's restriction
	// (status.HostRollout.HeldEpoch), and heldBook the failure book it
	// counts in (HeldBook, final review round 1, finding 3). Neither is
	// shown: the retry doors sign both into their grant (retryHostBuild).
	heldEpoch uint64
	heldBook  string
	// retryV is the retry protocol the box takes (status.HostRollout.RetryV):
	// 0 is a box built before the host-retry log, which reads no grant
	// there, so the retry doors write it none (retryHostBuild).
	retryV int
	// refused marks a view built from an Unavailable box, which has no
	// account or app to check (hosts are unique; the caller filtered by app).
	refused bool
	// at is when the reporting box generated its snapshot (status.Box's
	// GeneratedAt). Not shown: fleetHealth uses a view only when it is
	// later than the record's creation, so a report about an earlier
	// lifetime of the same host never describes this one.
	at time.Time
}

// workerView is one worker of a rootfs instance as a member sees it
// (status.WorkerState): its name, the box's state word and its restarts.
type workerView struct {
	Name     string `json:"name"`
	State    string `json:"state"`
	Restarts int    `json:"restarts,omitempty"`
}

// workerViews copies a host's reported workers, nil for none.
func workerViews(ws []status.WorkerState) []workerView {
	if len(ws) == 0 {
		return nil
	}
	out := make([]workerView, len(ws))
	for i, w := range ws {
		out[i] = workerView{Name: w.Name, State: w.State, Restarts: w.Restarts}
	}
	return out
}

// rollout is the join's answer for host, or nil unless the report is this
// account's and this app's: a report is the box's word about a route, and a
// route stamped to another app is not this record's (instanceHealth's rule).
func (j boxJoin) rollout(host, acct, app string) *rolloutView {
	v, ok := j.rollouts[host]
	if !ok || (!v.refused && (v.account != acct || v.app != app)) {
		return nil
	}
	return &v
}

// dbSize is the join's database size for host, nil when no fresh box
// reported one — so the wire field is absent rather than a 0 that reads as
// an empty database.
func (j boxJoin) dbSize(host string) *int64 {
	n, ok := j.dbBytes[host]
	if !ok {
		return nil
	}
	return &n
}

// boxSizeCell is one host's size cell as box sent it.
type boxSizeCell struct{ box, cell string }

// foldSizeCells adds box b's size cells to the join, a later box's word
// replacing an earlier one's only when override is set (foldRollout's
// rule, so the cell and the rollout view of a host come from one box).
func (j *boxJoin) foldSizeCells(b status.Box, override bool) {
	if b.Metrics.Layout == nil {
		return
	}
	for host, rl := range b.Metrics.Layout.Rows {
		if rl.Size == "" {
			continue
		}
		if _, had := j.sizeCells[host]; had && !override {
			continue
		}
		if j.sizeCells == nil {
			j.sizeCells = map[string]boxSizeCell{}
		}
		j.sizeCells[host] = boxSizeCell{box: b.Label, cell: rl.Size}
	}
}

// processInForce is host's process_in_force for an app whose wanted
// process sizes are wanted: the worker half of the size cell its box sent
// (processInForceCell), "" when no fresh box sent one. A size cell names
// no tenant, so it is read only from the box whose rollout view ro
// vouches for the host as this account's and this app's (rollout): a host
// name that passed to another tenant shows nothing of the last one's.
func (j boxJoin) processInForce(host string, ro *rolloutView, wanted map[string]string) string {
	c, ok := j.sizeCells[host]
	if !ok || ro == nil || ro.refused || ro.Box != c.box {
		return ""
	}
	return processInForceCell(c.cell, wanted)
}

// egressFor is the join's member view of host's egress, nil when no fresh
// box reported one (memberEgressView), or when the entry is not this
// account's and this app's (final review F3): a host name can pass to
// another tenant while a box still reports the last one's allow, so an
// entry is shown only for the tenant the box stamped on it, and one it
// could not attribute (no tenant) is never shown to a member. The
// rollout join's rule (rollout), without its refused-box exception.
func (j boxJoin) egressFor(host, acct, app string) *memberEgress {
	h, ok := j.egress[host]
	if !ok || h.Account == "" || h.Account != acct || h.App != app {
		return nil
	}
	return memberEgressView(h, ok)
}

// loadBoxJoin builds boxJoin from every NON-STALE box's own
// private Metrics block (status/boxes/*.json), through status.LoadBoxes —
// the same loader the operator fleet page's HostRows reads through
// (internal/console/view.go) — and status.BoxStale, the fleet's one
// staleness rule (internal/status/fleet.go: "Every caller ... asks this
// function, never its own subtraction"). A box that stopped reporting is
// EXCLUDED from the join entirely rather than contributing its last-known
// reading: the alternative would let a route adopted a week ago on a now-
// dark box keep answering staged_version queries as if it were as current
// as a box that reported thirty seconds ago, which is exactly the kind of
// reassuring-but-wrong answer internal/status's whole design refuses to
// give (see BoxStale's own doc). now is passed in, not read internally, so
// this and BuildFleet/HostRows always vote on staleness using the request's
// own clock rather than three independent time.Now() calls that could
// disagree at a period boundary.
//
// A store that cannot be listed at all — not one corrupt object, the whole
// read failing — degrades to "no staged versions known" rather than
// answering a 500: this join is best-effort observability on top of the
// list, never load-bearing for it. A nil store (a console with no
// deployment bucket configured) is not reachable via handleAPIInstanceList
// today — instanceGate already refuses those with a 503 before this ever
// runs — but the nil check is kept here too so this helper degrades safely
// for any future caller that reaches it before that gate.
func loadBoxJoin(ctx context.Context, s release.Store, now time.Time) boxJoin {
	j, _ := loadBoxJoinComplete(ctx, s, now)
	return j
}

// loadBoxJoinComplete is loadBoxJoin that also says whether every box's
// snapshot was read (status.LoadBoxesComplete): false when the listing
// failed, was capped, or skipped an object it could not read. The join is
// still best-effort; completeness is what lets a reader tell "no box reports
// this host" from "the report may be the one that was not read" (Astra plan
// 6 R1 #4: the deploy watch must not URL-poll on the second).
func loadBoxJoinComplete(ctx context.Context, s release.Store, now time.Time) (boxJoin, bool) {
	if s == nil {
		return boxJoin{}, false
	}
	boxes, complete, err := status.LoadBoxesComplete(ctx, s)
	if err != nil {
		log.Printf("console: api instances: could not load status boxes for the list join: %v", err)
		return boxJoin{}, false
	}
	return joinBoxes(boxes, now), complete
}

// platformBoxJoin is loadBoxJoinComplete on the console's release store,
// its box reports read once per request (loadBoxes).
func (s *Server) platformBoxJoin(ctx context.Context, now time.Time) (boxJoin, bool) {
	if s.cfg.Releases == nil {
		return boxJoin{}, false
	}
	boxes, complete, err := s.loadBoxes(ctx, s.cfg.Releases, "")
	if err != nil {
		log.Printf("console: api instances: could not load status boxes for the list join: %v", err)
		return boxJoin{}, false
	}
	return joinBoxes(boxes, now), complete
}

// loadRolloutJoin is the box join the instance list, the instance page and
// the host-retry door share (Astra plan 6 R1 #6), so the three never
// disagree about a host's rollout: the platform's boxes (status/boxes/),
// then the rollout reports of the customer-fleet boxes of THIS account's
// fleets (fleets/<name>/status/boxes/, the prefix systemBoxes reads). A
// fleet another account owns is never read: fleet names are one flat
// namespace across accounts, and its boxes are written by machines this
// account does not control. boxJoin.rollout still checks the report's own
// account and app.
//
// Hosts are assumed unique to one box. When two boxes name the same host (a
// move in flight, a report not yet stale), the last platform box read wins,
// as loadBoxJoin always did, and a platform box wins over any fleet box,
// then the first fleet box read wins: the operator's boxes are the ones this
// console trusts most.
//
// complete is false when a read failed on a source that could hold the
// reports in question: any platform box snapshot, and the fleets relevant
// names (Astra plan 6 R2: an unreadable snapshot on a fleet none of the
// app's instances is placed on says nothing about the app, and must not
// block its deploy watch's fallback). relevant nil counts every fleet of the
// account. A registry that cannot be read counts only when relevant names
// some fleet. A console with no route registry, or none yet, has no fleets
// and is complete on its platform boxes alone. Every fleet of the account is
// still READ, whatever relevant says: completeness is scoped, the join's
// content is not.
func (s *Server) loadRolloutJoin(ctx context.Context, acct string, now time.Time, relevant map[string]bool) (boxJoin, bool) {
	j, complete := s.platformBoxJoin(ctx, now)
	if s.cfg.Releases == nil || s.cfg.Registry == "" {
		return j, complete
	}
	counts := func(fleet string) bool { return relevant == nil || relevant[fleet] }
	unreadable := relevant == nil || len(relevant) > 0
	reg, err := s.openPassRegistry()
	switch {
	case errors.Is(err, os.ErrNotExist):
		return j, complete // no registry file yet: no fleets
	case err != nil:
		log.Printf("console: rollout join %s: open registry: %v", acct, err)
		return j, complete && !unreadable
	}
	fleets, err := reg.ListFleets()
	if err != nil {
		log.Printf("console: rollout join %s: list fleets: %v", acct, err)
		return j, complete && !unreadable
	}
	for _, f := range fleets {
		if f.Account != acct {
			continue
		}
		boxes, fleetComplete, err := s.loadBoxes(ctx, s.cfg.Releases, "fleets/"+f.Name+"/")
		if err != nil {
			log.Printf("console: rollout join %s: fleet %s boxes: %v", acct, f.Name, err)
			complete = complete && !counts(f.Name)
			continue
		}
		complete = complete && (fleetComplete || !counts(f.Name))
		j.joinFleet(f.Name, boxes, now)
	}
	return j, complete
}

// warmRolloutBoxes makes the box-report reads loadRolloutJoin makes for acct
// (the platform's, and each of acct's own fleets'), at once, into the
// request memo, so a caller can start them beside other reads and have
// loadRolloutJoin find them done. It decides nothing: a read that fails
// here fails the same way for loadRolloutJoin, which reports it.
func (s *Server) warmRolloutBoxes(ctx context.Context, acct string) {
	if s.cfg.Releases == nil {
		return
	}
	prefixes := []string{""}
	if s.cfg.Registry != "" {
		if reg, err := s.openPassRegistry(); err == nil {
			if fleets, err := reg.ListFleets(); err == nil {
				for _, f := range fleets {
					if f.Account == acct {
						prefixes = append(prefixes, "fleets/"+f.Name+"/")
					}
				}
			}
		}
	}
	forEachLimit(len(prefixes), readConcurrency, func(i int) {
		_, _, _ = s.loadBoxes(ctx, s.cfg.Releases, prefixes[i])
	})
}

// recordFleets is the set of customer fleets that could hold reports for
// recs: the fleet each record is placed on (its Region, "fleet/<name>"),
// and either end of a move in flight. Never nil, so an app with no
// fleet-placed record counts no fleet at all.
func recordFleets(recs []provision.Record) map[string]bool {
	out := map[string]bool{}
	for _, rec := range recs {
		places := []string{rec.Region}
		if rec.Move != nil {
			places = append(places, rec.Move.From, rec.Move.To)
		}
		for _, p := range places {
			if f, ok := registry.FleetPlacement(p); ok {
				out[f] = true
			}
		}
	}
	return out
}

// joinBoxes is loadBoxJoin's fold over snapshots already read, so a page that
// has its boxes reads them once.
func joinBoxes(boxes []status.Box, now time.Time) boxJoin {
	j := boxJoin{versions: map[string]string{}, serving: map[string]string{}, upstreams: map[string][]status.UpstreamState{},
		dbBytes: map[string]int64{}, egress: map[string]status.HostEgress{}, rollouts: map[string]rolloutView{}}
	for _, b := range boxes {
		if b.Metrics == nil || status.BoxStale(b, now, status.SnapshotPeriod) {
			continue
		}
		for host, v := range b.Metrics.RouteVersions {
			j.versions[host] = v
		}
		for host, v := range b.Metrics.RouteServing {
			j.serving[host] = v
		}
		for host, ups := range b.Metrics.Upstreams {
			j.upstreams[host] = ups
		}
		for host, n := range b.Metrics.RouteDBBytes {
			j.dbBytes[host] = n
		}
		for host, e := range b.Metrics.Egress {
			j.egress[host] = e
		}
		j.foldRollout(b, true)
		j.foldUpdates(b, true)
		j.foldRefusals(b, "")
		j.foldSizeCells(b, true)
	}
	return j
}

// foldUpdates adds box b's update report to the join, under foldRollout's
// override rule (a fleet box never replaces a host a platform box already
// reported). Every host the box serves gets a view saying whether the box
// enforces settings; the hosts it reports on carry the report. The tenant is
// the report's own, else whatever the same box's rollout report names for
// the host (updatesJoinView).
func (j *boxJoin) foldUpdates(b status.Box, override bool) {
	m := b.Metrics
	enforced := m.UpdateSettings >= status.UpdateSettingsProtocol
	if j.updates == nil {
		j.updates = map[string]updatesJoinView{}
	}
	put := func(host string) {
		if _, had := j.updates[host]; had && !override {
			return
		}
		v := updatesJoinView{Enforced: enforced}
		if m.Rollout != nil {
			if hr, ok := m.Rollout.Hosts[host]; ok {
				v.account, v.app = hr.Account, hr.App
			}
		}
		if u, ok := m.Updates[host]; ok {
			v.Desired, v.Reason, v.Detail, v.Baking, v.Major = u.Desired, u.Reason, u.Detail, u.Baking, u.Major
			v.Pending, v.Completed, v.CompletedFailed = u.Pending, u.Completed, u.CompletedFailed
			if u.Account != "" || u.App != "" {
				v.account, v.app = u.Account, u.App
			}
		}
		j.updates[host] = v
	}
	for host := range m.RouteVersions {
		put(host)
	}
	for host := range m.Updates {
		put(host)
	}
}

// foldRollout adds box b's rollout report to the join. override false keeps
// a host the join already has: the caller folds platform boxes first, and a
// fleet box's word about a host never replaces a platform box's.
func (j *boxJoin) foldRollout(b status.Box, override bool) {
	ro := b.Metrics.Rollout
	if ro == nil {
		return
	}
	if j.rollouts == nil {
		j.rollouts = map[string]rolloutView{}
	}
	put := func(host string, v rolloutView) {
		if _, had := j.rollouts[host]; had && !override {
			return
		}
		j.rollouts[host] = v
	}
	if ro.Unavailable != "" {
		// The scheduler could not arm. Say so for every host this box
		// serves, from the version it reports for it. A box that declined
		// the flag but honours its failure book also reports the hosts the
		// book holds (Task 10, plan review #5): those keep the code, and
		// carry the hold and its epoch so a retry can be signed for them
		// (retryHostBuild), under the report's own account and app. A
		// refused view has no account or app for rollout to check, so it
		// never carries workers; only the tenant-tagged views below do.
		for host, v := range b.Metrics.RouteVersions {
			if _, held := ro.Hosts[host]; held {
				continue
			}
			put(host, rolloutView{Box: b.Label, Installed: v, Unavailable: ro.Unavailable, refused: true, at: b.GeneratedAt})
		}
		for host, hr := range ro.Hosts {
			put(host, rolloutView{Box: b.Label, Installed: hr.Installed, Good: hr.Good, Attempt: hr.Attempt, AttemptBuild: hr.AttemptBuild,
				HeldBy: hr.HeldBy, Reason: hr.Reason, Unavailable: ro.Unavailable, Workers: workerViews(hr.Workers),
				account: hr.Account, app: hr.App, heldEpoch: hr.HeldEpoch, heldBook: hr.HeldBook, retryV: hr.RetryV, at: b.GeneratedAt})
		}
		return
	}
	// Plan 5 marks every host a failure record holds as failed. The
	// record's own Host is the one the build failed on; the rest are held
	// by it (spec §9.1), so their attempt is cleared and HeldBy kept. A
	// hold-mode host left down (AttemptDown) stays as it is.
	failedOn := map[[4]string]bool{}
	for _, f := range ro.Failures {
		failedOn[[4]string{f.Account, f.App, f.Build, f.Host}] = true
	}
	for host, hr := range ro.Hosts {
		if hr.Attempt == status.AttemptFailed && !failedOn[[4]string{hr.Account, hr.App, hr.AttemptBuild, host}] {
			hr.Attempt, hr.AttemptBuild = "", ""
		}
		a := ro.Apps[hr.Account+"/"+hr.App]
		put(host, rolloutView{
			Box: b.Label, Installed: hr.Installed, Serving: hr.Serving, Good: hr.Good, Awake: hr.Awake,
			Attempt: hr.Attempt, AttemptBuild: hr.AttemptBuild, HeldBy: hr.HeldBy, Reason: hr.Reason,
			ConfigPending: hr.ConfigPending, Transient: hr.Transient, SchedulerIdle: a.Queued == 0 && a.Running == 0 && a.Settling == 0,
			Workers: workerViews(hr.Workers),
			account: hr.Account, app: hr.App, heldEpoch: hr.HeldEpoch, heldBook: hr.HeldBook, retryV: hr.RetryV,
			at: b.GeneratedAt,
		})
	}
}

// joinFleetRollouts folds customer-fleet boxes into the join: their rollout
// reports only, and never over a host a platform box already reported. Their
// route versions, upstreams and database sizes stay out, so the list's other
// columns are the platform join's, as before. Staleness is the platform's
// rule (status.BoxStale).
func (j *boxJoin) joinFleetRollouts(boxes []status.Box, now time.Time) {
	j.joinFleet("", boxes, now)
}

// joinFleet is joinFleetRollouts for the boxes of the named customer fleet,
// which is what lets a capped refusal list be pinned to its fleet. The
// refusals are the fleet box's own word about hosts, folded by host, and
// shown only on the rows of the account that owns the fleet (loadRolloutJoin
// reads no other).
func (j *boxJoin) joinFleet(fleet string, boxes []status.Box, now time.Time) {
	for _, b := range boxes {
		if b.Metrics == nil || status.BoxStale(b, now, status.SnapshotPeriod) {
			continue
		}
		j.foldRollout(b, false)
		j.foldUpdates(b, false)
		j.foldRefusals(b, fleet)
		j.starts.fold(b, fleet, now)
		j.foldSizeCells(b, false)
	}
}

// listProcessSizes is the app's wanted process sizes for the instances
// list, nil for none, none on a console that ignores process sizes. It
// reads the app's tracked marker first (sizedCreateSizes), and the
// console's table only for a tracked app, so a never-sized app reads
// neither size table (ruling F2, Review D R3 P2-3). A read that fails is
// logged and answers nil: the columns are information.
func (s *Server) listProcessSizes(ctx context.Context, acct *Account, app string) map[string]string {
	if s.processSizesIgnored() {
		return nil
	}
	sizes, err := s.sizedCreateSizes(ctx, acct.ID, app)
	if err != nil {
		log.Printf("console: api instances list %s/%s: process sizes: %v", acct.Sqid, app, err)
		return nil
	}
	return sizes
}

// handleAPIInstanceList answers `carlos instances list`: this app's records,
// capped and honest about the cap, each carrying its best-effort
// staged_version (Task 8, issue #78) — fresh-ish while some box keeps
// reporting the host, dropped rather than stale once none does — and its
// health word, plus the same q/health/limit/cursor controls the Running tab
// has, applied SERVER-side so the CLI and the page filter identically.
//
// Every addition is additive on the wire and defaults to today's answer: no
// params means the full `instanceListMax` page, `instances` and `truncated`
// exactly as before, with `health` on each record and `total`/`counts`/
// `next_cursor` alongside. Counts cover every record regardless of the
// filter — they are the whole app's health story, and a filtered count could
// not lead anywhere.
func (s *Server) handleAPIInstanceList(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.instanceGate(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
	defer cancel()
	// The four reads below are independent, so they run at once: the
	// records, the box reports the rollout join reads (into the request
	// memo, where loadRolloutJoin and instanceHealth find them), the edges
	// files, and the app's update policy.
	var (
		recs      []provision.Record
		truncated bool
		skipped   []string
		err       error
		served    map[string][]servedBy
		manifest  *provision.Manifest
		policyErr error
	)
	runConcurrently(
		func() {
			// Judged when the request was admitted with lifetimes on: a
			// record its slot no longer vouches for is not listed.
			// Unjudged (nil) as main.
			recs, truncated, skipped, err = s.listRecordsComplete(ctx, acct.Sqid, app, instanceListMax)
		},
		func() { s.warmRolloutBoxes(ctx, acct.Sqid) },
		func() { served = loadEdgesJoin(ctx, s.cfg.Releases) },
		func() { manifest, policyErr = provision.GetManifest(ctx, s.cfg.Releases, acct.Sqid, app) },
	)
	if err != nil {
		log.Printf("console: api instances list %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, "could not list instances")
		return
	}
	// A team credential's list is the in-scope rows and nothing else,
	// filtered HERE, before total, counts and the cursor are computed from
	// them (§4, round 1 P2-7): a count of the whole app would say how many
	// instances the scope cannot see.
	if tv, ok := teamFrom(r.Context()); ok {
		if recs, err = s.teamFilterRecords(ctx, tv, recs); err != nil {
			log.Printf("console: api instances list %s/%s (team %s): %v", acct.Sqid, app, tv.scope, err)
			jsonError(w, http.StatusBadGateway, "could not list instances")
			return
		}
	}
	relevant := recordFleets(recs)
	if len(skipped) > 0 {
		// A skipped record's placement is unknown, so every fleet the account
		// has, and the platform, counts toward completeness (nil means all).
		// Astra plan 6 R3: an unreadable record must not drop its fleet.
		log.Printf("console: api instances list %s/%s: %d record(s) unreadable %v; every fleet counts toward the rollout join",
			acct.Sqid, app, len(skipped), skipped)
		relevant = nil
	}
	join, joinComplete := s.loadRolloutJoin(ctx, acct.Sqid, time.Now(), relevant)
	// The app's update policy, read once: an absent manifest is no policy,
	// and a read error is logged and treated the same. The list never fails
	// for it; SettingsDefault is then computed from the record alone.
	var policy *provision.UpdatePolicy
	if policyErr == nil {
		policy = manifest.Updates
	} else if !errors.Is(policyErr, os.ErrNotExist) {
		log.Printf("console: api instances list %s/%s: update policy: %v; settings_default computed from the records alone", acct.Sqid, app, policyErr)
	}
	params := r.URL.Query()
	q := parseInstanceQuery(params)
	// The default stays the whole cap, so a client that sends no limit gets
	// the answer it always got. A limit outside (0, instanceListMax) is
	// ignored rather than refused — a bad page size is not worth an error
	// where the honest full page is right there.
	limit := instanceListMax
	if raw := params.Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n < instanceListMax {
			limit = n
		}
	}
	health, held := s.instanceHealth(ctx, recs)
	fleetHealth(health, recs, join, acct.Sqid, app)
	// A record with more than one copy takes its word from the hub's live
	// reading only (replicaview.go), before counts and the health filter.
	views := s.replicaViewsLogged(ctx, recs)
	for host, v := range views {
		health[host] = replicaHealthWord(v)
	}
	canon := s.canon(ctx) // one namespace listing for every row
	signinState, err := s.signinStateRead(ctx, acct, app, "list")
	if err != nil {
		jsonError(w, http.StatusBadGateway, "could not list instances")
		return
	}
	wantedSizes := s.listProcessSizes(ctx, acct, app)
	counts := map[string]int{}
	matched := make([]instanceListRecord, 0, len(recs))
	home, names := s.regionHome(), s.regionNames()
	for _, rec := range recs {
		h := health[rec.Host]
		counts[h]++
		// q matches the host the list shows as well as the identity host,
		// as the page's filter does: a search for the name URL a row
		// prints finds that row.
		public := recordPublicHost(canon, rec)
		if q.Q != "" && !strings.Contains(rec.Host, q.Q) && (public == "" || !strings.Contains(public, q.Q)) {
			continue
		}
		if q.Channel != "" && rec.Channel != q.Channel {
			continue
		}
		if q.Health != "" && h != q.Health {
			continue
		}
		ro := join.rollout(rec.Host, acct.Sqid, app)
		refusal, refusalsCapped := join.refusalFor(rec, ro)
		matched = append(matched, instanceListRecord{Record: recordForAccount(rec), PublicHost: public,
			ConfigRefusal: refusal, RefusalsCapped: refusalsCapped,
			StartRefusal:  s.startRefusalFor(ctx, join.starts, rec, ro, policy, recs),
			StagedVersion: join.versions[rec.Host], Health: h, Upstreams: join.upstreams[rec.Host],
			ServedBy: served[rec.Host], Gated: recordGated(rec), GateKind: recordGateKind(rec), SigninState: signinState,
			DBBytes:         join.dbSize(rec.Host),
			Rollout:         ro,
			UpdateReport:    join.update(rec.Host, acct.Sqid, app),
			SettingsDefault: provision.EffectiveUpdates(rec, policy).Default(),
			RegionName:      regionlabel.ForRecord(rec, home, names).Text,
			MovePhrase:      regionlabel.MovePhrase(rec, home, names),
			Egress:          join.egressFor(rec.Host, acct.Sqid, app),
			RouteHeld:       forwardHeldReason(held, rec),
			DeployStatus:    replicaDeployStatus(rec),
			DesiredCopies:   views[rec.Host].Desired,
			Copies:          views[rec.Host].Copies})
		if row := &matched[len(matched)-1]; processCapable(rec) {
			// Left out for an app with no process size and no worker
			// cell: the plain record is the one it always was.
			row.ProcessSizes, row.ProcessInForce = wantedSizes, join.processInForce(rec.Host, ro, wantedSizes)
		}
	}
	total := len(matched)
	// provision.ListRecords returns records host-sorted and nothing above
	// re-orders them, which is the whole basis of the cursor: "resume after
	// this host" only means one page in a stable order.
	start := 0
	if after, ok := decodeInstanceCursor(q.Cursor); ok {
		for i, rec := range matched {
			if rec.Host > after {
				start = i
				break
			}
			start = i + 1
		}
	}
	next := ""
	end := start + limit
	if end < total {
		next = encodeInstanceCursor(matched[end-1].Host)
	} else {
		end = total
	}
	answer := map[string]any{
		"instances": matched[start:end], "truncated": truncated,
		"total": total, "counts": counts, "next_cursor": next,
	}
	// Additive and only when true, so a complete join's answer is the bytes
	// it always was: the box join behind the rollout views could not read
	// every box's report, so a record with no rollout may yet have one.
	if !joinComplete {
		answer["rollout_incomplete"] = true
	}
	if s.cfg.HostClaim {
		pending, err := s.claimPendingViews(ctx, acct.Sqid, app, "instance")
		if err != nil {
			writeClaimResponseError(w, err)
			return
		}
		answer["operations"] = pending
	}
	writeJSON(w, http.StatusOK, answer)
}

// handleAPIInstanceGet answers one record. A host with no record is the
// byte-identical 404 — a record's existence is not a thing to probe for
// either, and this way "no such instance" and "no such app" read alike.
func (s *Server) handleAPIInstanceGet(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.instanceGate(w, r)
	if !ok {
		return
	}
	host := r.PathValue("host")
	// Shape-checked before the key builder, not after. A {host} segment
	// arrives percent-decoded, so "..%2f..%2fchannels" reaches this handler
	// as a path with separators in it; RecordKey would happily join it. A
	// host that cannot name a record is simply not found — the same answer
	// a host that names no record gets.
	if !provision.ValidHostShape(host) {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
	defer cancel()
	// Judged when the request was admitted with lifetimes on: a stale body
	// reads as absent. Unjudged (nil) as main.
	rec, _, err := s.readRecord(ctx, acct.Sqid, app, host)
	if errors.Is(err, os.ErrNotExist) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Printf("console: api instances get %s/%s/%s: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusBadGateway, "could not read the instance")
		return
	}
	signinState, err := s.signinStateRead(ctx, acct, app, "get")
	if err != nil {
		jsonError(w, http.StatusBadGateway, "could not read the instance")
		return
	}
	home, names := s.regionHome(), s.regionNames()
	writeJSON(w, http.StatusOK, instanceGetRecord{Record: recordForAccount(*rec), PublicHost: recordPublicHost(s.canon(ctx), *rec),
		ServedBy: loadEdgesJoin(ctx, s.cfg.Releases)[host], Gated: recordGated(*rec), GateKind: recordGateKind(*rec), SigninState: signinState,
		RegionName: regionlabel.ForRecord(*rec, home, names).Text, MovePhrase: regionlabel.MovePhrase(*rec, home, names)})
}

// instanceGetRecord is the single-record answer: the stored record plus the
// same observed-placement join the list carries (issue #337). Only that —
// the get has never carried staged_version/health, and growing it to the
// list's full row is a separate decision from telling a consumer where one
// instance lives.
type instanceGetRecord struct {
	provision.Record
	// PublicHost is as apiRecordView's.
	PublicHost string     `json:"public_host,omitempty"`
	ServedBy   []servedBy `json:"served_by,omitempty"`
	// The gate fields are instanceListRecord's.
	HiddenGate         string    `json:"gate,omitempty"`
	HiddenSignIn       *struct{} `json:"signin,omitempty"`
	HiddenGateSince    int64     `json:"gate_since,omitempty"`
	HiddenGateIndexGen uint64    `json:"gate_index_gen,omitempty"`
	Gated              bool      `json:"gated"`
	GateKind           string    `json:"gate_kind"`
	SigninState        string    `json:"signin_state"`
	// RegionName is the record's label and MovePhrase its move's phrase
	// (region labels spec §4), from the console's name map: no read.
	RegionName string `json:"region_name"`
	MovePhrase string `json:"move_phrase,omitempty"`
}

// apiRecordView is a record as the write doors answer it: the whole record
// with the gate hash shadowed and a gated flag in its place. Every handler
// that used to writeJSON a bare record answers through this, so there is one
// place — not five — where "the hash never leaves" has to hold.
type apiRecordView struct {
	provision.Record
	// The gate fields are instanceListRecord's, less SigninState: this view
	// carries what the record says and nothing read beside it.
	HiddenGate         string    `json:"gate,omitempty"`
	HiddenSignIn       *struct{} `json:"signin,omitempty"`
	HiddenGateSince    int64     `json:"gate_since,omitempty"`
	HiddenGateIndexGen uint64    `json:"gate_index_gen,omitempty"`
	Gated              bool      `json:"gated"`
	GateKind           string    `json:"gate_kind"`
	// PublicHost is the record's host as the platform shows it: the name
	// host where the account has a subdomain (account subdomains spec §4.8,
	// canonical.go). Host stays the identity; a client prints this one when
	// it is present. Omitted when it would be Host itself.
	PublicHost string `json:"public_host,omitempty"`
	// PrivateStoreBucket is the bucket the create door provisioned for this
	// instance under the app's private-storage policy (issue #412), empty on
	// every other record and every other door. Not part of the record: it is
	// a fact about what this one request did, and the record's own
	// Environment is what names the store afterwards.
	PrivateStoreBucket string `json:"private_store_bucket,omitempty"`
	// RegionFrom and RegionName say how this create chose its region and
	// what the place is called (spec §7): facts about this request, not
	// part of the record.
	RegionFrom string `json:"region_from,omitempty"`
	RegionName string `json:"region_name,omitempty"`
	// RegionLabel is the record's region label (region labels spec §4),
	// on every create, a fleet-placed one included ("fleet <name>").
	RegionLabel string `json:"region_label,omitempty"`
	// Restore says the create door accepted this record as a restore
	// (instance restore #658, spec §3). It does not claim data came back:
	// the first wake finds whatever the replica holds.
	Restore bool `json:"restore,omitempty"`
}

// recordForAccount is rec without what is for an operator alone: what a box
// may still hold after a move, by its label and path (MoveOutcome.Left). Every
// view an account's member can read carries a record through it.
func recordForAccount(rec provision.Record) provision.Record {
	rec.LastMove = outcomeForAccount(rec.LastMove)
	return rec
}

func outcomeForAccount(o *provision.MoveOutcome) *provision.MoveOutcome {
	if o == nil || o.Left == nil {
		return o
	}
	out := *o
	out.Left = nil
	return &out
}

func recordView(rec provision.Record) apiRecordView {
	return apiRecordView{Record: recordForAccount(rec), Gated: recordGated(rec), GateKind: recordGateKind(rec)}
}

// publicRecordView is recordView with PublicHost, the record's host as the
// platform shows it (canonical.go).
func (s *Server) publicRecordView(ctx context.Context, rec provision.Record) apiRecordView {
	v := recordView(rec)
	v.PublicHost = recordPublicHost(s.canon(ctx), rec)
	return v
}

// replicaFields is the #162 slice of the instance-create body. Role and
// placement travel together or not at all — "a replica without a placement"
// and "a placement without a replica role" are both half a decision, and
// each half alone produces a record some other box will act on while the
// writer thinks they asked for nothing. Replicas (the home's own placement
// set) rides the same body so one call can provision the replica AND publish
// where the account's replicas live.
type replicaFields struct {
	Role     string   `json:"role,omitempty"`
	Replicas []string `json:"replicas,omitempty"`
}

// checkReplicaCreate is the create door's replica rails (#162). Returns nil
// when the request carries no replica fields at all — the overwhelmingly
// common shape, byte-identical to every create before this door existed —
// and a refusal when it carries half of one. The home's own placement set is
// canonicalized (sorted, deduped, ValidRegion-checked) in place, so the wire
// column never carries a non-canonical order and the reconciler's converge
// has nothing to re-canonicalize on the next pass.
func checkReplicaCreate(req replicaFields, rec *provision.Record) *doorRefusal {
	if req.Role == "" && len(req.Replicas) == 0 {
		return nil
	}
	// A replica's placement IS its region — one placement, the create's own
	// --region — so an empty one is half a replica: a mirror with nowhere to
	// live. (The armed-placement gate below refuses one that names no real
	// box; this refuses one that names nothing at all.)
	if req.Role != "" && rec.Region == "" {
		return &doorRefusal{Status: http.StatusBadRequest,
			Msg: "role replica needs a placement — pass the placement code the replica lives in as the create's region"}
	}
	// A replica does not carry a replica set of its own: the set is the
	// HOME's opt-in naming where its replicas live, and a replica of a
	// replica is not a shape the platform carries.
	if req.Role != "" && len(req.Replicas) > 0 {
		return &doorRefusal{Status: http.StatusBadRequest,
			Msg: "role replica with replicas: the placement set is the HOME record's opt-in — a replica does not carry one"}
	}
	// The home's own placement set is canonicalized (sorted, deduped,
	// ValidRegion-checked) in place, so the wire column never carries a
	// non-canonical order and the reconciler's converge has nothing to
	// re-canonicalize on the next pass.
	if len(req.Replicas) > 0 {
		norm, err := provision.ValidReplicas(req.Replicas)
		if err != nil {
			return &doorRefusal{Status: http.StatusBadRequest, Msg: err.Error()}
		}
		rec.Replicas = norm
	}
	return nil
}

// handleAPIInstanceCreate is the point of the feature: one create-only
// write to the bucket, in spec §7's refusal order — gate, budget, manifest,
// host, region, channel, write. Every field the record carries that policy
// governs (pool, and the channel default) is stamped from the MANIFEST, not
// from the request: the body below has no pool field to lie in at all.
func (s *Server) handleAPIInstanceCreate(w http.ResponseWriter, r *http.Request) {
	r, logStoreTiming := s.traceInstanceCreate(r) // #1653 Step 0: logs only a private-storage create
	defer logStoreTiming()
	principal, acct, app, ok := s.instanceGate(w, r)
	if !ok {
		return
	}
	// A PERSON must be able to write the control plane's own instance
	// record — that is the act that makes `carlos deploy -app console`
	// resolve a host at all, and refusing it here would close the door this
	// family exists to open. A SERVICE credential must not: the record it
	// would write is the thing the reconciler then owns, and ownership of
	// the console's route is not a CI token's to acquire (controlplane.go).
	//
	// Straight after instanceGate, which is to say after the family's
	// byte-identical 404 and before the manifest read: a non-member must
	// never learn from this door that an app here carries the flag.
	// principalFrom's ok is discarded for the reason handleAPIPromote's
	// comment gives — cliRoute stashed the principal before the handler
	// started, so it is already present.
	p, _ := principalFrom(r.Context())
	if s.refuseServiceControlPlane(w, p, acct.ID, app, "create its instance records") {
		return
	}
	// A create admitted with lifetimes on is bound to the app lifetime it
	// was admitted for: the protocol compares it under the app lock, so a
	// purge and a recreate under the same name meanwhile is refused.
	lifetime, ok := s.doorLifetime(w, r, acct, app)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
	defer cancel()
	// The live edges snapshot (the edges files and the box reports) is read
	// while the checks before its first use run: the placement gate, R9 and
	// the answer's region name all ask it, and nothing they ask depends on
	// anything read before it (console-slow-writes). It runs under the
	// door's deadline (ctx), as the checks that ask for it do.
	defer s.prefetchLiveEdges(ctx)()
	m, ok := s.instanceManifest(ctx, w, acct, app)
	if !ok {
		return
	}
	var req struct {
		Host    string `json:"host"`
		Region  string `json:"region"`
		Channel string `json:"channel"`
		Message string `json:"message"`
		// The route SHAPE fields (route-records design §3, HA design §II).
		// All optional, all defaulting to the exact route this door minted
		// before they existed, and all gated by provision.ValidateShape
		// below — the same door the reconcile pass re-checks them at, because
		// neither side trusts the other about what is in the bucket.
		//
		// What is deliberately NOT here: pool (manifest policy), hibernate
		// and unit (operator columns with their own verbs), and anything
		// that could widen which HOST this app may claim — the suffix check
		// below is unchanged, so a "kind":"static" body cannot reach for a
		// hostname outside the app's own domain.
		//
		// Environment WAS on that list until 2026-09-04, and the omission
		// had a cost worth recording. Config in CARLOS is per-app, so a
		// second instance standing alongside a live one inherits the
		// default bundle — including whatever single origin the app's
		// framework compares the request's Origin header against. That
		// makes every POST to the new host fail closed: sign-in, magic
		// links, WebAuthn RP ID, the cookie Secure flag, all keyed off a
		// scalar that names the OTHER host. `carlos canary` mints exactly
		// such a route, so without this field the verb hands you a live
		// hostname that cannot accept a form submission for any app that
		// carries config, which is most of them.
		//
		// It is not an operator column in the way pool and unit are. Those
		// govern host resources the member has no standing over; a config
		// bundle is the app's own, written by the app's own `carlos env
		// --environment`, and binding one of an app's routes to one of its
		// own bundles is squarely inside what a member already controls.
		// ValidateShape (provision.go) checks the name, and the same
		// control-plane guard the PATCH door applies is applied above.
		Kind        string            `json:"kind"`
		Environment string            `json:"environment"`
		Addrs       []string          `json:"addrs"`
		Health      *provision.Health `json:"probe"`
		// The replica fields (#162), embedded so their wire keys sit beside
		// kind/environment's — one flat body, no nesting for the caller to
		// discover.
		replicaFields
		// The seed doors (seeded-instances spec §4, §5.1): a create that
		// starts from a sibling's replica or an uploaded snapshot. Both run
		// every check below, then leave this handler (apiinstanceseed.go,
		// apiinstanceimport.go).
		From   *seedFromReq   `json:"from,omitempty"`
		Import *seedImportReq `json:"import,omitempty"`
		// Scope is a PERSON's explicit act of binding this instance into an
		// environment a team scope owns (team-scoped credentials §3): it
		// must equal the environment's owner, or the create is refused
		// naming it. Ignored for an unowned environment. A team credential
		// sends none; the scoped registration already decided its reach.
		Scope string `json:"scope"`
		// Restore brings a deleted instance back over its own hostname
		// (instance restore #658, spec §3): the same create, decided by
		// restoreProof at the door and again under the core's locks.
		Restore bool `json:"restore"`
	}
	// The body first, then the sign-in shape lock, shared, before any other
	// lock and held through the create and any seed's record: a protected
	// app gets no instance (spec §4).
	h, unhold, ok := s.readJSONUnderSignin(w, r, &req, acct, app)
	if !ok {
		return
	}
	defer unhold()
	message, ok := checkedActivityMessage(w, req.Message)
	if !ok {
		return
	}
	// A team credential creates socket-backed instances only, from nothing
	// (§4): no addrs, no static, no seed, no import, no replica. Each is a
	// refusal on the request's shape, constant for every account and app.
	tv, team := teamFrom(r.Context())
	if team {
		switch {
		case req.From != nil || req.Import != nil:
			teamRefuse(w, "cannot seed or import an instance")
			return
		case strings.TrimSpace(req.Role) != "" || len(req.Replicas) > 0:
			teamRefuse(w, "cannot create a replica or name replica placements")
			return
		case !(provision.Record{Kind: strings.TrimSpace(req.Kind), Addrs: req.Addrs}).DerivesPaths():
			teamRefuse(w, "creates socket-backed instances only: kind instance, with no addrs")
			return
		}
	}
	seeded := req.From != nil || req.Import != nil
	if ref := seedCreateRefusal(req.From != nil, req.Import != nil, strings.TrimSpace(req.Kind), req.Addrs, strings.TrimSpace(req.Role), req.Replicas); ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	host := strings.TrimSpace(req.Host)
	// Path-traversal defence stated as such (spec §11): this host becomes a
	// bucket key segment here and, on the box, the <host>.sock and
	// <host>.db path segments. Nothing below runs until it is one label
	// plus the app's own domain.
	if !provision.ValidHost(host, m.Domain) {
		jsonError(w, http.StatusBadRequest,
			"invalid host — an instance host is one DNS label followed by ."+m.Domain)
		return
	}
	// The app's placement, read once: a restore's early proof needs it, and
	// every create's region resolution below.
	var (
		reg    consoleRegistry
		placed string
	)
	readPlacement := func() bool {
		var err error
		if reg, err = openRegistry(s.cfg.Registry); err != nil {
			log.Printf("console: api instances create %s/%s: open registry: %v", acct.Sqid, app, err)
			jsonError(w, http.StatusBadGateway, "could not check this app's placement")
			return false
		}
		if placed, err = s.appPlacement(reg, acct, app); err != nil {
			log.Printf("console: api instances create %s/%s: check placement: %v", acct.Sqid, app, err)
			jsonError(w, http.StatusBadGateway, "could not check this app's placement")
			return false
		}
		return true
	}
	// A restore (instance restore #658, spec §3 item 1): ownership, then
	// eligibility, right after the host is validated and the app's own
	// placement and pool are read, and before the sibling, holder and claim
	// checks or anything else that could name another owner, region
	// resolution, the leftover rail or any history-dependent check. Another
	// owner is answered S1 whatever else is wrong with the request. Every
	// check below still runs once ownership has passed. This call holds no
	// lock and is advisory: the deciding one runs under the create core's
	// locks (createRecordWithLifetimeLocked), and its verdict alone decides.
	// An ordinary create keeps its order exactly.
	var restore *restoreAsk
	restoreRegion := ""
	if req.Restore {
		if !readPlacement() {
			return
		}
		ask := restoreAsk{Account: acct.Sqid, App: app, Lifetime: lifetime, Host: host,
			Region: s.homeRegionIn(strings.TrimSpace(req.Region)), RegionSpecified: strings.TrimSpace(req.Region) != "",
			AccountID: acct.ID, Kind: strings.TrimSpace(req.Kind), Role: strings.TrimSpace(req.Role),
			Placement: placed, Pool: m.Pool, Addrs: req.Addrs, From: req.From != nil, Import: req.Import != nil}
		v := s.restoreProof(ctx, ask)
		if v.Refusal != nil {
			writeDoorRefusalJSON(w, r, v.Refusal)
			return
		}
		// Row 5 as this request was admitted: a unit admitted before the
		// cutover never reaches the lifetime create, so it cannot restore.
		if !lifetimesUnit(r.Context()) {
			jsonError(w, http.StatusConflict, msgRestoreUnavailable(host))
			return
		}
		restore, restoreRegion = &ask, v.Region
		instanceCreateStage(instanceCreateAfterRestoreProof, host)
	}
	// Choice B (account subdomains §4.2): an instance record is a new host,
	// so under the apps domain its own label (not the manifest domain's
	// standing) must be this account's sqid or a name it holds. Every
	// create through this door asks, the seed, import and restore forms
	// included; a restore has already had its ownership answer above. A
	// one-label host (harbour.<apps>, bdq.<apps>, from a manifest pinned to
	// the apps domain itself) is refused when it is another account's
	// namespace, as the attach doors refuse it.
	if nv, ref := s.doorNamespaces(ctx, host); ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	} else if s.createRefusal(nv, host, acct.Sqid, createNewHost) || s.otherAccountsNamespace(nv, host, acct.Sqid) {
		ref := s.createDoorRefusal(nv, host, acct.Sqid)
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	if err := s.demoRecordReservation(r.Context(), provision.Record{Host: host}); err != nil {
		jsonError(w, http.StatusConflict, demoCopy["DEMO-POLICY"])
		return
	}
	// A temporary app serves one static site at its own platform address
	// (spec §4, ruling 5): anything else is estate an automatic purge would
	// have to tear down, or a host outside what its expiry drops.
	if apex := s.apexHost(acct.Sqid, app); strings.TrimSpace(req.Kind) != "static" || apex == "" || host != apex {
		if s.refuseTemporary(w, acct, app, "serve anything but a static site at "+app+"'s own platform address") {
			return
		}
	}
	// The account's platform subdomain is a SHARED namespace: every app's
	// apex lives at <app>.<sqid>.<AppsDomain>, and a manifest pinned there
	// (the member-facing enable door) makes every sibling's apex a valid
	// host shape for THIS app. A record at a sibling's apex would mint a
	// real route there first, and the domains pass would then skip the
	// sibling's own apex mint forever (byHost) — one app quietly serving
	// another's public URL (review 2026-08-06 #1). Within-account only, but
	// reachable by an app token, so it is refused rather than trusted to
	// membership: a label naming another claimed app in the account belongs
	// to that app. Custom-domain manifests never enter apex space (ValidHost
	// pinned the suffix above), so this check cannot touch them.
	//
	// "Claimed" includes an app in the TRASH. A trashed app's name is
	// reserved until purge — CreateAppIn and RenameAppIn both refuse it — and
	// so is its apex: were the check live apps only, a sibling could take the
	// apex while the app sat in the trash and keep it across a restore, with
	// the domains pass deferring to the sibling's route for ever. That is
	// also where `carlos email events push` sends the restored app's
	// recipients' addresses (discussion 153). Only a purge frees the apex.
	// The name arriving after the instance — a create, rename or move — is
	// the other way in, and apex.go closes it.
	//
	// The same question answers a second one further down (the steering
	// default), so it is asked once, here, and named: is this manifest
	// pinned to the account's platform subdomain, or to a domain of the
	// app's own?
	platformNamespace := s.cfg.AppsDomain != "" && m.Domain == acct.Sqid+"."+s.cfg.AppsDomain
	// siblingLabel is set when this host sits at a label that is not the
	// app's own — the case re-checked after the record is written, below.
	siblingLabel := ""
	if platformNamespace {
		if label := strings.TrimSuffix(host, "."+m.Domain); label != app {
			siblingLabel = label
			live, trashed, err := s.store.AppNameState(acct.ID, label)
			if err != nil {
				log.Printf("console: api instances create sibling check %s/%s: %v", acct.Sqid, label, err)
				jsonError(w, http.StatusInternalServerError, "could not check the host — try again")
				return
			}
			switch {
			case live:
				jsonError(w, http.StatusConflict,
					host+" is app "+label+"'s platform apex — create it as an instance of "+label+" instead")
				return
			case trashed:
				jsonError(w, http.StatusConflict,
					host+" is app "+label+"'s platform apex, and "+label+" is in the trash — its apex stays reserved until it is purged")
				return
			}
		}
	}
	// The sibling check above names apps; this one names HOSTS. Records are
	// keyed per app, so another app of this account may already hold the very
	// host this one is asking for without being called by its label: canary
	// "a" of app "b-c" and canary "a-b" of app "c" are both a-b-c (the flat
	// canary host, discussion 207). The provisioning pass would keep one
	// record and skip the other, so the loser would look created and serve
	// nothing. Refused here, for every host, on the same fail-closed terms as
	// the apex checks; a host this app already holds falls through to the
	// create's own "already exists".
	//
	// KNOWN LIMIT, filed as amadan discussion 232: this is a check, then a
	// write, and CreateRecord's conditional write protects only this app's
	// own account/app/host key. Two creates for one host from two different
	// apps, racing, can both pass and both be written; the provisioning pass
	// then keeps one and skips the other ("duplicate host"). Closing that
	// needs host-scoped atomic ownership, which is a gap in the instance door
	// that predates the flat canary host and is not built here. The
	// sequential case, the common one, is closed.
	//
	// The holder check and the claim check below are two reads of
	// different objects, made at once (console-slow-writes); their answers
	// are judged in the order they always were, so the holder's refusal
	// still comes first.
	var (
		hold, claimHold   *apexHold
		holdErr, claimErr error
	)
	runConcurrently(
		func() { hold, holdErr = s.hostHolder(ctx, acct, host, app) },
		func() { claimHold, claimErr = s.hostClaimHolder(ctx, acct, host, app) },
	)
	switch hold, err := hold, holdErr; {
	case err != nil:
		log.Printf("console: api instances create %s/%s: host holder check %s: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusInternalServerError, "could not check the host — try again")
		return
	case hold != nil:
		jsonError(w, http.StatusConflict, hostHeldSentence(host, hold))
		return
	}
	// An attached alias has no record and may have no route yet, so the
	// holder check cannot see it; its authoritative claim is one read.
	switch hold, err := claimHold, claimErr; {
	case err != nil:
		log.Printf("console: api instances create %s/%s: host claim check %s: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusInternalServerError, "could not check the host — try again")
		return
	case hold != nil:
		jsonError(w, http.StatusConflict, claimHeldSentence(host, hold))
		return
	}
	instanceCreateStage(instanceCreateAfterClaimCheck, host)
	// A fleet-placed app (customer-fleets plan, `carlos apps place`) governs
	// every one of its instances' Region uniformly — spec's "one flag on the
	// app, all its instances follow" (appPlacement, fleets.go) — so when a
	// placement exists it OVERRIDES whatever the request body sent, and the
	// ordinary region/allow-list validation below never runs at all: a
	// "fleet/<name>" value would fail provision.ValidRegion's shape anyway
	// (no "/"), which is exactly why this has to be a check made BEFORE
	// that validation, not alongside it.
	// A restore read it already, before its early proof.
	if restore == nil && !readPlacement() {
		return
	}
	if s.cfg.Demo.Fleet != "" && placed == "fleet/"+s.cfg.Demo.Fleet {
		jsonError(w, http.StatusConflict, demoCopy["DEMO-POLICY"])
		return
	}
	// The app's region is the default for a create that names none
	// (nearest-region spec §7, R2). It runs BEFORE every check an explicit
	// region meets, and never for a fleet-placed app, a replica, or anything
	// but a socket-backed instance. Named pools need explicit HA membership.
	// A restore takes the stored body's region instead (spec §3 item 2) and
	// meets every check after this one unchanged.
	raw := strings.TrimSpace(req.Region)
	regionFrom := ""
	if raw != "" {
		regionFrom = "request"
	}
	if restore != nil {
		raw = restoreRegion
	} else if raw == "" && placed == "" && strings.TrimSpace(req.Role) == "" &&
		(provision.Record{Kind: strings.TrimSpace(req.Kind), Addrs: req.Addrs}).DerivesPaths() {
		appRegion, _, err := s.appRegion(r.Context(), acct.ID, app)
		if err != nil {
			log.Printf("console: api instances create %s/%s: read app region: %v", acct.Sqid, app, err)
			jsonError(w, http.StatusBadGateway, msgAppRegionUnreadable)
			return
		}
		if appRegion != "" && (m.Pool == "" || s.poolInHAPools(appRegion, m.Pool)) {
			raw, regionFrom = appRegion, "app"
		}
	}
	if placed != "" {
		regionFrom = "fleet"
	}
	// The home region's NAME normalizes to the record's "" before any
	// validation (issue #346): pickers speak the code, records keep the
	// unconstrained value reconcile has always scoped by.
	region := s.homeRegionIn(raw)
	// An APP-DERIVED region needs positive eligibility — the secrets key
	// included (R9) — and never rides the dormant gate (codex R2-2).
	if regionFrom == "app" {
		// Active HA eligibility is checked from the shared observation after validation.
		var cands []regionCandidate
		if !s.haCreate(region, m.Pool) {
			snap, err := s.liveEdges(ctx)
			if err != nil {
				log.Printf("console: api instances create %s/%s: read edges: %v", acct.Sqid, app, err)
				jsonError(w, http.StatusServiceUnavailable, msgAppRegionUnconfirmed(s.homeRegionOut(region)))
				return
			}
			// Incomplete evidence for a non-home region is "could not confirm"
			// (C28, the same answer as a failed listing), not C16: the region
			// may well be fine, and a box that could not be read is the one
			// that may not be (re-review r1). The home needs no evidence.
			if region != "" && !snap.EvidenceComplete() {
				log.Printf("console: api instances create %s/%s: incomplete edges or snapshot read, region %s unconfirmed", acct.Sqid, app, region)
				jsonError(w, http.StatusServiceUnavailable, msgAppRegionUnconfirmed(s.homeRegionOut(region)))
				return
			}
			cands = s.regionCands(snap)
			reason := "absent"
			if c, ok := findCandidate(cands, region); ok {
				reason = c.unavailableReason()
			}
			// Region HA (spec 2 §7, H27): the region is judged by the eligible
			// set the create door's chooser will choose from, never by every
			// sibling's own answer, and an empty set is the door's no-room
			// refusal, alert included.
			if x := s.placementChooser(""); x != nil {
				switch boxes, err := x.PlaceableBoxes(ctx, s.cfg.claimPlacementRegion(region)); {
				case errors.Is(err, hostops.ErrContract):
					reason = "absent"
				case err != nil:
					log.Printf("console: api instances create %s/%s: region %s placeable boxes: %v", acct.Sqid, app, region, err)
					jsonError(w, http.StatusServiceUnavailable, msgAppRegionUnconfirmed(s.homeRegionOut(region)))
					return
				case len(boxes) == 0:
					writeClaimResponseError(w, s.noRoom(ctx, region))
					return
				default:
					reason = ""
				}
			}
			// Each list names only what an explicit request for this same
			// instance would pass (codex plan-R4 2): instanceChoices.
			if reason != "" {
				jsonError(w, http.StatusBadRequest, msgAppRegionUnavailable(s.homeRegionOut(region), reason, s.instanceChoices(ctx, m.Regions, cands, region)))
				return
			}
		}
		if !instanceRegionAllowed(m.Regions, region) {
			jsonError(w, http.StatusBadRequest, msgAppRegionNotAllowed(s.homeRegionOut(region), s.instanceChoices(ctx, m.Regions, cands, region)))
			return
		}
		for _, rep := range req.Replicas {
			if s.homeRegionIn(strings.TrimSpace(rep)) == region {
				jsonError(w, http.StatusBadRequest, msgReplicaOverlap(s.homeRegionOut(region)))
				return
			}
		}
	}
	// The replica rails (#162) run BEFORE the region allow-list, because
	// half a decision is a different refusal from "wrong region": a role
	// with no placement, or a set on a replica, is a shape error the
	// caller can fix from the message alone, and the record must not
	// carry either into the shape validation below. The rails also
	// canonicalize the placement set, so the record ValidateShape sees —
	// and the bucket receives — is the canonical form.
	probeRec := provision.Record{Kind: strings.TrimSpace(req.Kind), Region: region, Role: strings.TrimSpace(req.Role)}
	if ref := checkReplicaCreate(req.replicaFields, &probeRec); ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	if placed != "" {
		// A fleet-placed app governs every instance's Region uniformly, and
		// the armed/hosting gate below is skipped for it — the fleet is the
		// placement, validated by its own rail. A replica under that regime
		// would land wherever the fleet says, unchecked by anything that
		// knows what a replica placement means (#162): refused, not guessed.
		// Delete the app's placement first, or place the replica's account
		// on a fleet that spans the placement you want.
		if probeRec.Role == "replica" {
			jsonError(w, http.StatusBadRequest,
				"role replica on a fleet-placed app: the app's fleet placement ("+placed+") governs every instance's region, and a replica's placement must be an armed, hosting platform region — remove the app's placement first")
			return
		}
		region = placed
	} else if !provision.ValidRegion(region) || !instanceRegionAllowed(m.Regions, region) {
		msg := "invalid region"
		if len(m.Regions) > 0 {
			msg = "region " + s.homeRegionOut(region) + " is not one this app runs in — allowed: " + strings.Join(s.homeRegionsOut(m.Regions), ", ")
		}
		jsonError(w, http.StatusBadRequest, msg)
		return
	}
	// The armed-placement gate (issue #329): a non-empty region that names
	// no armed box is an instance NOTHING will ever mint — the record would
	// sit dark forever, which is worse than a refusal that lists the real
	// choices. Placed apps skipped (their value is a fleet, validated by its
	// own rail above); the unconstrained "" region skipped (it means "the
	// deployment's home", which always exists); and the whole gate is
	// dormant until some box publishes a placement code, so a console rolled
	// ahead of its fleet changes nothing.
	//
	// The gate has TWO bars, and which one applies depends on what is being
	// created. Every kind needs the region to be REACHABLE — a box nothing
	// can dial homes nothing. Only a socket-backed instance additionally
	// needs the region to HOST, because only that kind is spawned by an
	// activator: a static route is served from bucket bytes by every armed
	// edge with no process at all, and an addr-backed service proxies to a
	// process the platform never starts. Gating those two on hosting would
	// refuse a perfectly serveable static site in a region for want of a
	// hibernation bucket it would never have used. The predicate is
	// provision.Record's own (DerivesPaths), asked of a probe record rather
	// than restated here, so it cannot drift from what reconcile will mint.
	// HA capacity precedes this placement refusal, after the input and permanent rails.
	// Other regions keep this check at its original position.
	checkPlacement := func() bool {
		if placed == "" && region != "" {
			// Region HA (spec 2 §7, H27): a region with no box that has room is
			// the no-room refusal, before this gate answers it as a 400.
			if !s.haCreate(region, m.Pool) {
				if err := s.roomIn(ctx, region, m.Pool); err != nil {
					writeClaimResponseError(w, err)
					return false
				}
			}
			probe := provision.Record{Kind: strings.TrimSpace(req.Kind), Addrs: req.Addrs, Role: probeRec.Role}
			caps, published := s.placementsIn(ctx)
			// The replica placement rides the same gate as the record's own
			// region (#162): a replica named into a placement no box announces
			// is a mirror nothing will ever provision — an order ledger in a
			// region that does not exist. Dormant with the rest of the gate
			// until a box publishes a placement code.
			if published && probe.Role == "replica" {
				switch {
				case !caps[region].Reachable:
					jsonError(w, http.StatusBadRequest,
						"replica placement "+region+" is not armed in this deployment — armed: "+armedCodes(reachableSet(caps)))
					return false
				case !caps[region].Hosting:
					jsonError(w, http.StatusBadRequest,
						"replica placement "+region+" is reachable but cannot host an instance — no box there has its hibernation activator configured. Regions that can: "+armedCodes(hostingSet(caps)))
					return false
				}
			}
			switch {
			case !published:
				// Dormant: the fleet predates the placement field.
			case !caps[region].Reachable:
				jsonError(w, http.StatusBadRequest,
					"region "+region+" is not armed in this deployment — armed: "+armedCodes(reachableSet(caps)))
				return false
			case probe.DerivesPaths() && !caps[region].Hosting:
				jsonError(w, http.StatusBadRequest,
					"region "+region+" is reachable but cannot host an instance — no box there has its hibernation activator configured. Regions that can: "+armedCodes(hostingSet(caps)))
				return false
			}
			// R9: a socket-backed instance or a replica needs its config,
			// secrets and store binding rendered on the box, which only a box
			// holding the deployment's secrets key can do. Refused only when a
			// CURRENT writer proves the region keyless; unknown keeps today's
			// behaviour, so roll order never refuses a working region.
			if probe.DerivesPaths() || probe.Role == "replica" {
				if snap, err := s.liveEdges(ctx); err == nil {
					if c, ok := findCandidate(s.regionCands(snap), region); ok && c.NoKeyProven {
						jsonError(w, http.StatusBadRequest, msgNoSecretsKey(s.homeRegionOut(region)))
						return false
					}
				}
			}
		}
		return true
	}
	if !s.haCreate(region, m.Pool) && !checkPlacement() {
		return
	}
	channel := strings.TrimSpace(req.Channel)
	if channel == "" {
		resolved, ref := s.instanceChannel(ctx, acct.Sqid, app, m)
		if ref != nil {
			jsonError(w, ref.Status, ref.Msg)
			return
		}
		channel = resolved
	}
	if !release.ValidChannel(channel) {
		jsonError(w, http.StatusBadRequest, "invalid channel name")
		return
	}
	// The channel's head, read once (pointer, then manifest) for the two
	// checks that ask it: an exec-shaped create is the only one either
	// asks about. nil when it was not read or could not be; chHeadErr says
	// it could not be (a pointer or manifest read that failed), which only
	// D1 asks (fleetCreateLabel refuses it, M2 review P2).
	var (
		chHead    *channelHead
		chHeadErr error
	)
	if kind := strings.TrimSpace(req.Kind); kind == "" || kind == "instance" {
		chHead, chHeadErr = s.readChannelHeadChecked(ctx, acct.Sqid, app, channel)
	}
	if ref := staticHeadRefusal(chHead, app, channel, strings.TrimSpace(req.Kind), host); ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	if kind := strings.TrimSpace(req.Kind); m.PrivateStorage && (kind == "" || kind == "instance") {
		// Fail fast, before paid work (a private store is provisioned before
		// the record): the serving judgement under the app lock for its own
		// moment. The one that binds is made under the app lock immediately
		// before the record write, on every create
		// (createRecordMarkedLocked, createRecordWithLifetimeLocked, the
		// claim create), so a switch-on that lands in between is still
		// judged (ruled 2026-11-14).
		env := strings.TrimSpace(req.Environment)
		unlockApp := s.lockApp(acct.Sqid, app)
		ref := s.judgeServing(ctx, acct.Sqid, app, servingChange{channel: &channel, env: &env})
		unlockApp()
		if ref != nil {
			jsonError(w, ref.Status, ref.Msg)
			return
		}
	}
	instanceCreateStage(instanceCreateAfterChannelCheck, host)
	// Managed fleets 1b (rules 1, 7, 8): on a fleet the console labels, the
	// record names the box that runs it. The fleet's lock is held from this
	// read until the record is written, so concurrent creates count each
	// other's records and spread. A one-box fleet reads nothing beyond its
	// registry rows.
	//
	// Fleet record labels D1 (fleetcreate.go): on a fleet with two or more
	// active boxes, a process create is labelled or refused below, before
	// any write (fleetCreateLabel); the view read here, and its error, are
	// what it decides on. fleetActive is the view the rootfs admission asks
	// about the chosen box: there, a complete view; on a host-claim console,
	// one the activation gate admits, as before D1. Otherwise nil, and the
	// rootfs admission asks as it always did.
	var (
		fleetActive *fleetView
		fleetName   string
		fleetSeen   fleetView
		fleetErr    error
	)
	unlockFleet := func() {}
	defer func() { unlockFleet() }()
	if fleet, ok := registry.FleetPlacement(placed); ok {
		unlockFleet = s.lockFleet(fleet)
		fleetName = fleet
		fleetSeen, fleetErr = s.loadFleetView(ctx, fleet)
		switch v := fleetSeen; {
		case fleetErr != nil:
			log.Printf("console: api instances create %s/%s: fleet %s view: %v", acct.Sqid, app, fleet, fleetErr)
		case s.cfg.HostClaim && v.labelActive(), !s.cfg.HostClaim && v.Active:
			fleetActive = &v
		}
	}
	// A D1-eligible create (fleetCreateApplies on the record's kind and
	// addresses) whose selected release could not be read is C39 here,
	// before the history fallback below would answer C08 for a manifest
	// that stays unreadable (M2 re-review B). Other creates are unchanged.
	if chHeadErr != nil && fleetName != "" &&
		s.fleetCreateApplies(fleetSeen, fleetErr, provision.Record{Kind: strings.TrimSpace(req.Kind), Addrs: req.Addrs}) {
		log.Printf("console: api instances create %s/%s/%s: fleet %s: selected release cannot be read (%v); refused", acct.Sqid, app, host, fleetName, chHeadErr)
		w.Header().Set("Retry-After", fleetCreateRetryAfter)
		jsonError(w, http.StatusServiceUnavailable, msgFleetCreateUnavailable(fleetName))
		return
	}
	// Rootfs apps (rootfs spec §5.0, §5.6, §5.7; Plan 4 Task 3). Only a
	// socket-backed instance is a process the platform starts, so only its
	// create asks what the creating release is: a static or addr-backed
	// record of a rootfs app is minted as today, with no extra read. Once
	// the hostname history is active, a fleet must also be examined before
	// a data create may target it (hostsTargetRefusal, below), rootfs or not
	// (row 3.7, accepted).
	var head rootfsHead
	if (provision.Record{Kind: strings.TrimSpace(req.Kind), Addrs: req.Addrs}).DerivesPaths() {
		var ref *doorRefusal
		if head, ref = s.rootfsHeadFrom(ctx, acct.Sqid, app, chHead); ref != nil {
			jsonError(w, ref.Status, ref.Msg)
			return
		}
		if chHead != nil {
			if ref := s.statelessPublicationRefusal(ctx, acct.Sqid, app, channel, chHead.Manifest, nil, ""); ref != nil {
				jsonError(w, ref.Status, ref.Msg)
				return
			}
		}

		// The first-kind boundary (rootfs.go): no first ship has fixed the
		// app's kind yet, so the record writer reads it again under the
		// app lock. Every later context of this request derives from r.
		if head.Unfixed {
			r = r.WithContext(withUnfixedFirstKind(r.Context(), acct.Sqid, app))
			ctx = withUnfixedFirstKind(ctx, acct.Sqid, app)
		}
		if head.Rootfs {
			if ref := s.rootfsCreateRefusal(ctx, reg, acct, app, placed, region, m.Pool, probeRec.Role, seeded, fleetActive); ref != nil {
				jsonError(w, ref.Status, ref.Msg)
				return
			}
		}
	}
	rec := provision.Record{
		Schema:  1,
		Host:    host,
		Slug:    strings.TrimSuffix(host, "."+m.Domain),
		App:     app,
		Account: acct.Sqid,
		Pool:    m.Pool,
		Region:  region,
		Channel: channel,
		// UTC, like every other timestamp written to the bucket: these
		// records are read on boxes in other regions.
		CreatedAt:   time.Now().UTC(),
		CreatedBy:   principal,
		Kind:        strings.TrimSpace(req.Kind),
		Environment: strings.TrimSpace(req.Environment),
		Addrs:       req.Addrs,
		Health:      req.Health,
	}
	// The replica rails already ran above (before the region allow-list),
	// on a probe record; the canonicalized answers carry onto the real one
	// here. The role lands only as "replica" — checkReplicaCreate refused
	// everything else before this point.
	rec.Role = probeRec.Role
	rec.Replicas = probeRec.Replicas
	// Kind and hibernation are fixed at creation (spec §5.0): a record whose
	// creating release is rootfs is minted rootfs-v1 with that release's
	// hibernation stated, before ValidateShape (Plan 3's rules), buildClaim
	// and the record write all see it. The rule is
	// provision.RuntimeFromManifest's, stamped here by hand because the head
	// may be a first ship's kind marker with no manifest yet (row 3.4).
	if head.Rootfs && rec.DerivesPaths() {
		h := head.Hibernate
		rec.Runtime, rec.Hibernate = provision.RuntimeRootfsV1, &h
	}
	// Every instance record draws its own asset generation at create (edge
	// asset cache design §6). Drawn here, once, so the seed and import doors
	// below and the claim path's buildClaim all write this same token.
	if err := provision.EnsureAssetGen(&rec); err != nil {
		log.Printf("console: api instances create %s/%s/%s: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusBadGateway, "could not create the instance — try again")
		return
	}
	// A static platform host is HA by default. Static is the one serving
	// class every platform box materializes unconditionally
	// (provision.everywhereClass): no unit, no process, content read from
	// the bucket channel pointer, so a far edge serves it with no home box
	// and no backhaul. The content half of that is already true — every
	// armed edge holds the site and its account wildcard cert. What was
	// missing is DNS: with no opt-in the host resolves to one edge, so
	// several healthy boxes hold the site and every visitor is sent to one
	// of them.
	//
	// Scoped to the platform namespace deliberately. internal/steering's
	// steeredHosts only ever builds latency records for hosts under the
	// apps domain, so defaulting a custom domain's record to "latency"
	// would write an opt-in no pass will ever honour (#306's shape); a
	// custom domain reaches the edges by its owner's own DNS, and the
	// console's attach guidance already tells them to CNAME the steering
	// hostname.
	//
	// Scoped to static deliberately too: a home-boxed route reaches a far
	// edge by backhaul, a different trade with a different cost, not one to
	// make silently for every app on the deployment.
	//
	// And it honours v1's pool rail, the same one the PATCH door enforces
	// with a 409 (steering needs the shared pool, because a pool's own
	// edges are not the deployment's). A default that quietly wrote what
	// the update door refuses would be the worse kind of inconsistency: the
	// record would carry an opt-in nobody could have asked for through the
	// front door, and the converger would skip it anyway.
	//
	// This is a value at MINT, never a converge: `carlos steering --app x
	// --host y off` is the escape hatch, and nothing re-stamps a record
	// that already exists. The opt-in is inert on a deployment that has not
	// set CARLOS_STEERING_ZONE_ID, so a single-box deployment states the
	// intent harmlessly and becomes HA the day it arms a second edge.
	if rec.Kind == "static" && platformNamespace && rec.Pool == "" {
		rec.Steering = "latency"
	}
	// The app's private-storage policy (issue #412, spec §6): every instance
	// gets a config environment of its own, named for the host's first
	// label, with an object store bound to it.
	//
	// An EXPLICIT environment in the request wins, and the policy still
	// applies to it. The policy fills a blank; it does not seize the axis.
	// What it promises is that this record's bundle carries the store
	// coordinates — not that the bundle has any particular name — so
	// honouring the caller's own name keeps `carlos canary` working on such
	// an app, and two instances naming one environment share its store
	// exactly as they already share its config (#408 §5: sharing is
	// visible, not refused).
	//
	// Stamped BEFORE ValidateShape so the shape rail sees the same
	// environment the box will, and before the ceiling and the walk below so
	// neither can be asked about a record that was never legal.
	//
	// A seeded instance takes no explicit environment under the policy: its
	// store must be new and empty, and a named one may be shared (spec §4).
	if seeded && m.PrivateStorage && strings.TrimSpace(req.Environment) != "" {
		s.refuseSeededEnvironment(w)
		return
	}
	if m.PrivateStorage {
		env, derived := rec.Environment, false
		if env == "" {
			env, derived = rec.Slug, true
		}
		if ref := s.instanceStoreNames(acct, app, env, derived); ref != nil {
			jsonError(w, ref.Status, ref.Msg)
			return
		}
		rec.Environment = env
	}
	// The shape rails, at the door — kind vocabulary, one upstream shape per
	// record, addr syntax, and the combinations that would wedge a host (a
	// static route with an upstream, a hibernating addr-backed one). The
	// message is ValidateShape's own: it names WHICH upstream is wrong, which
	// is the only thing the caller can act on, and it is the identical
	// sentence the box's reconcile pass would print if a record carrying this
	// shape ever reached it from another writer.
	if err := provision.ValidateShape(rec); err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	if ref := s.haCreateShapeRefusal(rec); ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	// The HA pool gate (hapool.go), keyed on the record's pool alone: after
	// membership and the shape rails, before the environment binding and
	// everything behind it (store ceiling, leftover LISTs, capacity, the
	// seed, import and restore arms, every write).
	if s.refuseHAPool(w, acct, app, rec.Pool, "api instances create") {
		return
	}
	// Binding into an OWNED environment (team-scoped credentials §3): a
	// person's explicit scope, and the floor barrier for everyone. After
	// the private-storage policy has stamped the final environment, so a
	// derived name that lands on an owned one meets the same rule. Behind
	// it, on the same final environment and before anything is provisioned,
	// a region with a secrets key of its own (region secrets key spec §6,
	// regionKeyCreateRefusal); the binding's refusal comes first.
	if ref := cmp.Or(s.environmentBindingRefusal(ctx, reg, tv, acct, app, rec.Environment, strings.TrimSpace(req.Scope), placed, region, host, ""), s.regionKeyCreateRefusal(ctx, acct, app, placed, rec.Environment, region, rec.Replicas)); ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	// The same rule again under the record lock (ownedBindingRecheck, in
	// every writer below): the scope this request may bind into rides the
	// context from here, through every context derived from r.
	{
		allowed := strings.TrimSpace(req.Scope)
		if tv != nil {
			allowed = tv.scope
		}
		r = r.WithContext(withBindingScope(r.Context(), allowed))
		ctx = withBindingScope(ctx, allowed)
	}
	if s.refuseMemberUpstreams(w, p, rec.Addrs, nil) {
		return
	}
	// The hostname history's admission (hostsused.go): a data-kind create
	// is refused once the history is invalidated, or while an active
	// history's start-up check has not passed (S5). Exempt kinds pass.
	if rec.DataKind() {
		if ref := s.admitDataCreate(r.Context(), rec.Host); ref != nil {
			writeDoorRefusalJSON(w, r, ref)
			return
		}
		// Once active, only a region or fleet complete examined (S4).
		if ref := s.hostsTargetRefusal(r.Context(), rec.Region); ref != nil {
			writeDoorRefusalJSON(w, r, ref)
			return
		}
	}
	// THE STORE IS PROVISIONED BEFORE THE RECORD IS WRITTEN, and a failure
	// here means no record at all (issue #412, spec §7). This ordering is
	// the load-bearing decision of the feature, so it is argued here rather
	// than assumed:
	//
	// Record first, and a failed walk leaves an instance whose bundle has no
	// store coordinates. It wakes, finds none, and runs on local disk — the
	// exact outcome the policy was declared to prevent, arrived at silently,
	// with no verb to repair it (there is no `instances create --resume`).
	//
	// Store first, and a failed record write leaves a store for an
	// environment no instance is bound to. That is visible — `store status`
	// lists every store of the app — and, because the environment is DERIVED
	// FROM THE HOST, a retry of the same host reuses it exactly: GrantIn is
	// idempotent, so the second attempt short-circuits and costs nothing.
	//
	// So: no instance record is ever created under this policy without its
	// store already provisioned and delivered.
	privateBucket := ""
	if ref := s.privateStoreCeiling(ctx, m, acct, app, rec.Environment); ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	// Capacity must not hide a duplicate outside the leftover rail's scope.
	if s.haCreate(region, rec.Pool) && !s.leftoverCheckApplies(region, rec.Pool) && !(s.shouldStampHA(rec) && !seeded && rec.DerivesPaths()) {
		if _, _, err := s.readRecord(ctx, acct.Sqid, app, host); err == nil {
			jsonError(w, http.StatusConflict, "instance "+host+" already exists")
			return
		} else if !errors.Is(err, os.ErrNotExist) {
			jsonError(w, http.StatusBadGateway, "could not create the instance — try again")
			return
		}
	}
	// The leftover-replica rail (#199, createleftovers.go): a host still
	// holding a deleted instance's replica or move staging is refused, so
	// the new record cannot inherit that database. Last of the checks, after
	// every validation above, and BEFORE the store walk below, so a refused
	// create never provisions a bucket either.
	//
	// A restore never asks it (spec §3 item 4): the replica under its own
	// hostname is the data it brings back, and its duplicate and staging
	// answers are restoreProof's (the admission table's rows 4 and 12).
	if restore == nil {
		if ref := s.leftoverReplicaRefusal(r.Context(), instanceDoorAnswers(leftoverCreate{
			HAData: s.shouldStampHA(rec) && !seeded && rec.DerivesPaths(),
			// An import is looked at here only when its box won't do it: with
			// the history on the box checks the whole prefix, and an import
			// into high availability is about to be refused.
			files:  rec.DerivesPaths() && (req.Import == nil || req.Import.Kind == seeds.KindFile || !s.hostsActive() && !s.shouldStampHA(rec)),
			seeded: seeded,
			logTag: "api instances create " + acct.Sqid + "/" + app,
			host:   host, region: region, pool: rec.Pool, proofExempt: seeded || !rec.DataKind(),
			exists: func(ctx context.Context) (bool, error) {
				// Judged when admitted on (a nil judge is GetRecord): a stale
				// body is no record, and the create replaces it.
				_, _, err := s.readRecord(ctx, acct.Sqid, app, host)
				if errors.Is(err, os.ErrNotExist) {
					return false, nil
				}
				return err == nil, err
			},
		})); ref != nil {
			setNoCapacityRetryAfter(w, ref)
			jsonError(w, ref.Status, ref.Msg)
			return
		}
	}
	// Plain, seeded and imported creates hold the account lock even without
	// plans: fleet key replacement checks their records under the same lock.
	// With plans on, the running-things count and write also share this hold.
	defer s.lockAccountTimed(ctx, acct.Sqid)()
	if err := s.checkRunningThings(r.Context(), acct, addsInstance(app, host)); err != nil {
		if isPlanCap(err) {
			writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "cap"})
			return
		}
		log.Printf("console: api instances create %s/%s: plan cap: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, "could not create the instance — try again")
		return
	}
	if seeded && s.haRegion(region) {
		c := seedCreate{rec: rec, placed: placed, m: m, app: app}
		if ref := seedDoorPlacementRefusal(c, req.Import); ref != nil {
			jsonError(w, ref.Status, ref.Msg)
			return
		}
		if req.Import != nil && s.refuseHASeed(w, &rec, req.Import.Kind) {
			return
		}
	}
	if ref := s.requireHACreateCapacity(ctx, region, rec.Pool); ref != nil {
		setNoCapacityRetryAfter(w, ref)
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	if s.haCreate(region, rec.Pool) && !checkPlacement() {
		return
	}
	// Every ordinary check has passed: a seed door takes over from here, and
	// writes its own record (apiinstanceseed.go). A seeded or imported record
	// is not labelled, and the fleet's lock is let go first, so a long copy
	// never holds up the fleet's other creates: the record is created
	// unlabelled, as on main, and the relabel pass labels it by its binding
	// once it has run (Task 6).
	if req.From != nil || req.Import != nil {
		// A sized app's seed or import is refused (PZ-41) before the seed
		// door does any paid work (Review D P2-2); its writer asks again
		// under the app lock.
		if s.sizedCreateRefused(ctx, w, acct, app, &rec, seedRequestDoor(req.Import != nil), fleetName) {
			return
		}
		unlockFleet()
		unlockFleet = func() {}
	}
	if req.From != nil {
		s.createFrom(w, r, seedCreate{acct: acct, app: app, principal: principal, message: message, m: m,
			rec: rec, placed: placed, regionFrom: regionFrom, siblingLabel: siblingLabel, lifetime: lifetime, hold: h}, *req.From)
		return
	}
	if req.Import != nil {
		s.createImport(w, r, seedCreate{acct: acct, app: app, principal: principal, message: message, m: m,
			rec: rec, placed: placed, regionFrom: regionFrom, siblingLabel: siblingLabel, lifetime: lifetime, hold: h}, *req.Import)
		return
	}
	// Born HA (region HA P1a): only here, after the seed doors above have
	// taken their records, so a seed or an import is never stamped.
	rec.HA = s.shouldStampHA(rec)
	// The fleet box (managed fleets 1b, rule 1; fleet record labels D1): the
	// ready box holding the fewest records, stamped with the time it was
	// assigned, before the claim, lifetime and plain writers below all write
	// this rec. The box is marked labelled in the registry first (Task 6):
	// from then on its detach needs the machine's termination confirmed
	// (rule 5, detachHeld).
	//
	// On a fleet with two or more active boxes a process create is labelled
	// or refused here (fleetCreateLabel): every check above reads, and
	// nothing has been written yet. The channel head's manifest, verified
	// against its signed promotion record, decides an always-on binary's
	// eligibility and a stateless release's box.
	//
	// On a host-claim console D1 is off, as before it: a static record, a
	// record the platform cannot move (rule 11), no box to choose and a mark
	// that fails all leave the record unlabelled.
	if fleetName != "" && s.fleetCreateApplies(fleetSeen, fleetErr, rec) {
		if ref := s.fleetCreateLabel(ctx, reg, fleetName, fleetSeen, fleetErr, &rec, chHead, chHeadErr); ref != nil {
			if ref.Msg == msgFleetCreateUnavailable(fleetName) {
				w.Header().Set("Retry-After", fleetCreateRetryAfter) // C39 only
			}
			jsonError(w, ref.Status, ref.Msg)
			return
		}
	} else if s.cfg.HostClaim && fleetActive != nil && fleetLabelsRecord(rec) && movable(rec) {
		if box := fleetActive.chooseDestination(rec.Runtime == provision.RuntimeRootfsV1, ""); box != "" {
			if chHead != nil {
				if ref := s.statelessPublicationRefusal(ctx, acct.Sqid, app, channel, chHead.Manifest, fleetActive, box); ref != nil {
					jsonError(w, ref.Status, ref.Msg)
					return
				}
			}
			fleet, _ := registry.FleetPlacement(placed)
			now := time.Now()
			if err := reg.MarkFleetBoxLabelled(fleet, box, now.UnixNano()); err != nil {
				log.Printf("console: api instances create %s/%s/%s: mark %s/%s labelled: %v; created unlabelled", acct.Sqid, app, host, fleet, box, err)
			} else {
				rec.FleetBox, rec.FleetBoxAt = box, now.UTC().Format(time.RFC3339Nano)
			}
		} else {
			log.Printf("console: api instances create %s/%s/%s: fleet %s has no box to label it to; created unlabelled", acct.Sqid, app, host, placed)
		}
	}
	// An app with a process size (#1743): its size and label rule, after
	// the labeller above and before anything is provisioned, so a refusal
	// leaves no paid store (Review D P2-2). A record it labels (a one-box
	// fleet) is written labelled; the writer asks again under the app lock.
	if s.sizedCreateRefused(ctx, w, acct, app, &rec, "", fleetName) {
		return
	}
	// A fresh budget for the write and its rollback: validation and the
	// rail's listings may have spent most of the original one.
	cancel()
	ctx, cancel = context.WithTimeout(r.Context(), instanceStoreTimeout)
	defer cancel()
	buildClaim := func(now time.Time, acquisition string) (hostops.Record, error) {
		rec.CreatedAt = time.Time{}
		rec.Acquisition = acquisition
		region := s.cfg.claimPlacementRegion(rec.Region)
		prepared, err := hostops.PrepareInstance(rec, now, region)
		if err == nil {
			rec.CreatedAt = now
		}
		return prepared, err
	}
	// Region HA (spec 2 §7, H27): the box is chosen before the door's first
	// write, the environment binding below, so a create refused for want of
	// room changes nothing. beginClaimCreate keeps this choice.
	createContext := r.Context()
	var createUnlock func()
	defer func() {
		if createUnlock != nil {
			createUnlock()
		}
	}()
	if s.cfg.HostClaim {
		var ref *doorRefusal
		createContext, createUnlock, ref = s.beginCopiesMutation(createContext, acct, app)
		if ref != nil {
			jsonError(w, ref.Status, ref.Msg)
			return
		}
		if err := s.copiesCreateCheckHolding(createContext, &rec, &createUnlock); err != nil {
			var selection *statelessSelectionError
			if errors.As(err, &selection) {
				writeDoorRefusal(w, selection.ref)
				return
			}
			jsonError(w, http.StatusServiceUnavailable, copiesUnread)
			return
		}
		// The claim create publishes the record under this hold
		// (finishClaimCreate), or re-takes it (finishCopiesClaimCreate):
		// the serving judgement, under it.
		if ref := s.judgeServing(createContext, acct.Sqid, app, servingChange{record: &rec}); ref != nil {
			writeDoorRefusal(w, ref)
			return
		}
		var chooseErr error
		if createContext, chooseErr = s.chooseCreateFirst(createContext, host, buildClaim); chooseErr != nil {
			writeClaimResponseError(w, chooseErr)
			return
		}
	}
	// An environment named without a store walk of its own takes the store
	// from a seed that made it (final review F3, seedenvbind.go).
	if !m.PrivateStorage && !s.bindEnvironmentCreate(ctx, w, rec) {
		return
	}
	var claimRequest *claimCreateRequest
	if s.cfg.HostClaim {
		var createErr error
		claimRequest, createErr = s.beginClaimCreate(createContext, acct, app, host, principal, buildClaim)
		if createErr != nil {
			writeClaimResponseError(w, createErr)
			return
		}
		defer claimRequest.Close()
		createContext = claimRequest.Context
		if m.PrivateStorage {
			createUnlock()
			createUnlock = nil
			createContext = context.WithValue(createContext, copiesHeldKey{}, copiesHeld{})
			claimRequest.Context = createContext
		}
	}
	if m.PrivateStorage {
		// r.Context(), not ctx: the walk takes storeGrantTimeout, which is
		// longer than this handler's own deadline.
		var storeResponse http.ResponseWriter = w
		if claimRequest != nil {
			storeResponse = &claimPrivateResponse{header: make(http.Header)}
		}
		storeRec, ok := s.instanceStoreProvision(createContext, storeResponse, acct, app, rec.Environment, principal)
		if !ok {
			if claimRequest != nil {
				writeJSON(w, http.StatusAccepted, map[string]string{"host": host, "operation_id": claimRequest.Observed.Claim.Op.ID, "phase": claimRequest.Observed.Claim.Op.Kind})
			}
			return
		}
		privateBucket = storeBucketName(storeRec)
		// And a fresh deadline for what is left. The walk can have consumed
		// every second of the handler's original budget, and the record
		// write below inheriting a spent context would fail immediately
		// after the bucket had already been paid for — the one shape of
		// failure this whole ordering exists to avoid.
		cancel()
		var recancel context.CancelFunc
		ctx, recancel = context.WithTimeout(r.Context(), instanceStoreTimeout)
		defer recancel()
	}
	var recordWriteErr error
	switch {
	case claimRequest != nil && m.PrivateStorage:
		if !s.finishCopiesClaimCreate(w, claimRequest, acct, app) {
			return
		}
	case claimRequest != nil:
		// P9: no storage walk released the hold, so keep its admission and
		// memo through publication without a second config/incarnation read.
		if !s.finishClaimCreate(w, claimRequest) {
			return
		}
	case lifetimesUnit(ctx):
		// Dispatch by the admitted unit (lifetimes.go): the lifetime
		// create, which answers the record as written. A seeded or imported
		// create left this handler above; this plain one may record a
		// restore origin (restore_origin.go), and only for this call. A
		// restore carries its intent instead, never the origin: the core
		// decides it again under its locks (restore_door.go).
		var created *provision.Record
		originCtx := ctx
		switch {
		case restore != nil:
			originCtx = withRestore(ctx, *restore)
		case req.From == nil && req.Import == nil:
			originCtx = withOriginEligible(ctx)
		}
		if created, recordWriteErr = s.createRecordWithLifetime(originCtx, h, rec, lifetime); recordWriteErr == nil {
			rec = *created
		}
	default:
		// The hostname history's mark for a data kind, then the
		// create-only write (hostsused.go).
		var created *provision.Record
		if created, recordWriteErr = s.createRecordMarked(ctx, rec); recordWriteErr == nil {
			rec = *created
		}
	}
	if err := recordWriteErr; err != nil {
		var selection *statelessSelectionError
		if errors.As(err, &selection) {
			writeDoorRefusal(w, selection.ref)
			return
		}
		if writeOwnedBindingRefusal(w, err) {
			return
		}
		if ref, ok := lifetimeCreateRefusal(host, err, msgLifetimeCreatePending); ok {
			if !errors.Is(err, errLifetimeSettling) && !errors.As(err, new(*hostHeldError)) {
				log.Printf("console: api instances create %s/%s/%s: %v", acct.Sqid, app, host, err)
			}
			lateCreateRefusal(w, ref, fleetName, privateBucket, acct.Sqid, app, host)
			writeDoorRefusalJSON(w, r, ref)
			return
		}
		if errors.Is(err, release.ErrCASConflict) {
			// A lost race against a second signup for the same host, or a
			// plain duplicate. Either way the winner's record stands.
			jsonError(w, http.StatusConflict, "instance "+host+" already exists")
			return
		}
		log.Printf("console: api instances create %s/%s/%s: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusBadGateway, "could not create the instance — try again")
		return
	}
	// The sibling check above and this write are two stores, so an app can be
	// created under the label between them (claimApp asked apexHolder before
	// the record existed). Re-read after writing, and on a hit take the record
	// back: the name that arrived owns its apex. The same after-the-commit
	// re-check a rename makes (appsettings.go).
	if siblingLabel != "" {
		if live, trashed, err := s.store.AppNameState(acct.ID, siblingLabel); err == nil && (live || trashed) {
			// Admitted on, the undo retires only the lifetime this create
			// made: a successor of the hostname since is left untouched.
			undo := retireAny
			if lifetimesUnit(ctx) {
				undo = retireExpectIncarnation(rec.Incarnation)
			}
			if derr := s.retireInstanceRecord(ctx, h, acct.Sqid, app, host, principal, mustCreateIncarnation(acct.Sqid, app, host, rec.CreatedAt), undo); derr != nil {
				log.Printf("console: api instances create %s/%s/%s: %s was claimed mid-create and UNDO FAILED: %v", acct.Sqid, app, host, siblingLabel, derr)
			}
			if privateBucket != "" {
				// The one window where this feature's ordering leaves
				// residue, logged in those words rather than papered over:
				// tearing the bucket down from a path nobody drove would
				// make this the platform's first automatic destroyer of
				// tenant data, which the per-environment store spec rules
				// out (#408 §3). It is listed by `carlos store status`.
				log.Printf("console: api instances create %s/%s/%s: %s was claimed mid-create; the record was withdrawn and its store %s WAS LEFT BEHIND", acct.Sqid, app, host, siblingLabel, privateBucket)
			}
			jsonError(w, http.StatusConflict,
				host+" is app "+siblingLabel+"'s platform apex — it was created while this instance was being written; the instance was not kept")
			return
		}
	}
	// DNS seam (spec §10): on a single-region deployment nothing writes
	// DNS — the app's wildcard already resolves every instance host to the
	// edge. Multi-region wants <slug>.<domain> CNAME -> <region>.<domain>
	// (TTL 60) written HERE, after the record write and before the
	// response, behind an interface the deployment configures (nil =
	// wildcard-covered). Recorded, not built.
	s.auditActivity(acct, app, principal, Activity{
		Action: "instance-create", TargetType: "instance", Target: host, Message: message,
		Detail: "created instance " + host + " (cli)" + teamAuditSuffix(tv),
	})
	// The record is what a box's reconcile leg mints a route from, so this is
	// a box-consumed write (carlos-deploy §3): announce it, and the instance
	// is serving seconds after signup instead of on the hour.
	s.bumpCreateSerial(ctx)
	out := s.publicRecordView(ctx, rec)
	out.PrivateStoreBucket = privateBucket
	out.RegionFrom = regionFrom
	out.Restore = restore != nil
	// Every non-fleet placement is named, replicas included (codex
	// plan-R3 6); a fleet-placed record's Region is the fleet itself.
	if placed == "" {
		out.RegionName = s.placeOf(rec.Region, s.candsOrHome(ctx))
	}
	out.RegionLabel = regionlabel.ForRecord(rec, s.regionHome(), s.regionNames()).Text
	writeJSON(w, http.StatusCreated, out)
}

// instanceChannel answers "which channel is this record born on" for a
// create that named none — amadan carlos/platform#5, where a brand-new app's
// first instance landed on "stable" and the first deploy then met stable's
// passkey, as did the obvious repair of moving it to edge.
//
// The rungs, in order, and why each one is above the next:
//
//	manifest channel  app policy, written at `carlos instances enable
//	                  -channel`. An app that declared one is not re-decided
//	                  here, in either direction — this is what keeps tito's
//	                  per-customer creates landing where every sibling is.
//	sibling records   the channel this app's OTHER instances follow, when
//	                  they agree. A record per customer is the flagship's
//	                  shape, and a new one quietly landing on the pipeline
//	                  entry would serve that customer the edge build.
//	                  canary/* siblings do not vote: a canary instance is
//	                  made to verify a build and deleted after, so the
//	                  throwaway must not set policy for the real one.
//	pipeline entry    where this app's releases actually land
//	                  (release.Pipeline.Entry), which is what `carlos
//	                  deploy` resolves its own channel from. An app with no
//	                  pipeline.json falls to the starter pipeline's entry,
//	                  which is also the legacy ladder's: nothing is promoted
//	                  ONTO edge — merging is what puts a build there.
//
// Two cases refuse rather than guess, because a record's channel is chosen
// once and this door cannot take it back:
//
//	an unreadable pipeline is NOT an absent one (apipipeline.go's rule) — a
//	bucket hiccup must not mint a production route by falling through, and
//	instances that disagree have no default worth inventing (attachChannel's
//	refusal, same words, same reason).
//
// A caller who named a channel never reaches here: an explicit channel is
// the caller's decision, is shape-checked only, and costs no bucket reads.
func (s *Server) instanceChannel(ctx context.Context, sqid, app string, m *provision.Manifest) (string, *doorRefusal) {
	if m.Channel != "" {
		return m.Channel, nil
	}
	recs, _, err := s.listRecords(ctx, sqid, app, instanceListMax)
	if err != nil {
		log.Printf("console: api instances create %s/%s: list siblings: %v", sqid, app, err)
		return "", &doorRefusal{Status: http.StatusBadGateway,
			Msg: "could not read this app's instances — try again, or pass -channel"}
	}
	var found []string
	for _, rec := range recs {
		if rung, ok := release.Rung(rec.Channel); rec.Channel == "" || (ok && rung == release.RungCanary) {
			continue
		}
		if !slices.Contains(found, rec.Channel) {
			found = append(found, rec.Channel)
		}
	}
	slices.Sort(found)
	if len(found) > 1 {
		return "", &doorRefusal{Status: http.StatusUnprocessableEntity,
			Msg: "this app's instances follow several channels (" + strings.Join(found, ", ") +
				") — pass -channel to say which one this instance follows"}
	}
	if len(found) == 1 {
		return found[0], nil
	}
	p, err := release.GetPipeline(ctx, s.cfg.Releases, s.cfg.ReleasePub, sqid, app)
	if err != nil {
		log.Printf("console: api instances create %s/%s: pipeline read: %v", sqid, app, err)
		return "", &doorRefusal{Status: http.StatusBadGateway,
			Msg: "could not read this app's pipeline — try again, or pass -channel"}
	}
	if p != nil {
		return p.Entry(), nil
	}
	return release.DefaultPipelineChannels()[0].Name, nil
}

// staticHeadRefusal refuses the one instance record that can never work: a
// process-backed route on a channel whose head is a STATIC release.
//
// The record would be created happily, provisioned into a real route, and
// then fail every wake forever — a static release's manifest carries a "site"
// tar and no build for any box's platform, so nothing is ever staged and no
// live symlink is ever written. What the member saw before this door existed
// was "nothing is promoted for this instance's channel" against a `carlos
// channels` that showed the promote plainly there, with no path from either
// to the real problem (skills#29). internal/release's noHeadReason now names
// that state honestly when a box is already in it; this is the door that
// stops it being reachable.
//
// Only the exec shapes are gated. A "service" record proxies to declared
// upstreams and a "static" record reads the channel pointer directly —
// neither stages a binary, so neither has anything to mismatch. An empty kind
// is the default, which IS "instance": that is precisely the request the
// reporter made.
//
// The check reads nothing itself: head is the create door's one read of
// the channel's pointer and manifest (readChannelHead), shared with the
// rootfs check. A head that could not be read (nil) degrades to nil here.
// This is a guard against a shape mistake, not a rail against a hostile
// caller, and a bucket hiccup must not stop an ordinary member declaring an
// ordinary instance. A brand-new app with nothing promoted yet reads as nil
// too, which is the common first-instance case.
func staticHeadRefusal(head *channelHead, app, channel, kind, host string) *doorRefusal {
	if kind != "" && kind != "instance" {
		return nil
	}
	if head == nil || head.Manifest.Kind != "static" {
		return nil
	}
	return &doorRefusal{Status: http.StatusUnprocessableEntity,
		Msg: "channel " + channel + " serves a static release (" + head.Version + "), and an instance runs a process — " +
			"a static site is served straight off the channel pointer, so it needs no instance at all. " +
			"Pass --kind static, or let one command do the whole thing: carlos deploy --app " + app +
			" --kind static --host " + host + " <site-dir>"}
}

// refuseMemberUpstreams answers whether this caller may point a route at
// addrs, and writes the refusal when not. Stating an upstream is an
// operator's act: the edge dials these addresses from inside the platform,
// so a member's could reach the box's own services (the console on
// 127.0.0.1:8090) or another tenant's private upstream (discussion 214,
// item 4). Paul's ruling on discussion 50 (option a): members
// state none until the "own fleet" allowance exists, public addresses
// included, and operators keep today's rail.
//
// kept lists the addresses the record already carries. Those pass whoever
// sends them, so a member whose route an operator pointed somewhere can
// keep it, change its probe, or drop a dead upstream; only adding one is
// refused.
//
// "Operator" is a person holding the operator bit. A service credential
// never is one, whichever account it belongs to. A failed operator lookup
// refuses, so a database blip is not the way past it.
func (s *Server) refuseMemberUpstreams(w http.ResponseWriter, p Principal, addrs, kept []string) bool {
	added := false
	for _, a := range addrs {
		if !slices.Contains(kept, a) {
			added = true
			break
		}
	}
	if !added {
		return false
	}
	if p.Kind == PrincipalUser {
		op, err := s.store.IsOperator(p.Address)
		if err != nil {
			log.Printf("console: upstream rail: is-operator %s: %v", p.Address, err)
			jsonError(w, http.StatusServiceUnavailable, "could not check who may set these upstreams — nothing was changed. Try again.")
			return true
		}
		if op {
			return false
		}
	}
	jsonError(w, http.StatusForbidden, "only a platform operator can point an instance at its own backends")
	return true
}

// handleAPIInstanceUpdate repoints a live instance's UPSTREAM SET, probe
// config and (Task 3, multi-region-steering plan) DNS STEERING opt-in — the
// fields of a record that are meant to change while the instance keeps
// serving (HA design, issue #152; steering, 2026-08-20 multi-region ingress
// design Part 4). Everything else about a record stays where it is: identity
// (host/app/account) is checked at create and never touched again, policy
// (pool, domain) is the manifest's, and region has its own writer in
// placement.
//
// It is a PATCH, and the body's fields are independently optional, because
// "leave the probe alone while I add an upstream" is the ordinary request. A
// body carrying NONE of them is refused rather than treated as a no-op write:
// it would cost a bucket round trip and a fleet-wide serial bump to change
// nothing.
//
// The write is guarded by the etag the record was READ under
// (provision.UpdateRecord): the caller decided this upstream set (or this
// steering opt-in) given the record they were shown, so a concurrent writer
// means the decision was made about bytes that no longer exist, and the
// honest answer is 409 — the same answer the enable door gives for the same
// reason.
//
// Steering carries its own two rails, beyond the CAS guard every field here
// shares: an invalid value is ValidateShape's own 400 (ValidSteering is
// already one of its checks, so a bad vocabulary word needs no extra code
// here), and asking to turn latency ON for a record whose Pool != "" is a
// 409 naming the v1 constraint verbatim (plan-2 ledger: a steered
// pool-scoped route would get latency records pointing at edges that
// structurally cannot serve it — the per-pool-record-scoping alternative is
// a recorded future, not v1). The rail reads the FETCHED RECORD's Pool —
// stamped once at create and never touched by this door — not the app's
// manifest, which may have moved to a different pool since; the record is
// the source of truth this door edits, and the manifest's current value is
// not it. Turning steering OFF is never blocked by this rail: only the
// latency-on request needs the shared pool.
//
// Every refusal before the principal is proven is the family's byte-identical
// 404 (instanceGate), including a host that names no record: a record's
// existence is not a thing to probe for here any more than it is on GET.
func (s *Server) handleAPIInstanceUpdate(w http.ResponseWriter, r *http.Request) {
	principal, acct, app, ok := s.instanceGate(w, r)
	if !ok {
		return
	}
	// Same split as create, for a sharper reason: the provisioning
	// reconciler converges a route's Channel and Environment FROM this
	// record on every pass (AGENTS.md), so a PATCH here repoints the
	// control plane. An operator doing that deliberately is legitimate; a CI
	// credential doing it is the console being moved by something with no
	// standing to move it. Placed before the host shape check so that no
	// branch of this handler reaches a write without passing it.
	p, _ := principalFrom(r.Context())
	if s.refuseServiceControlPlane(w, p, acct.ID, app, "change its instance records") {
		return
	}
	host := r.PathValue("host")
	// Shape-checked before the key builder, exactly as GET does it and for
	// the same reason: a {host} segment arrives percent-decoded, so
	// "..%2f..%2fchannels" reaches this handler as a path with separators in
	// it and RecordKey would happily join it. The manifest's suffix rule is
	// deliberately NOT applied — that is create-time policy ("which hosts may
	// this app claim"), and an app that has since moved domains must still be
	// able to repoint the upstreams of the instances it already has.
	if !provision.ValidHostShape(host) {
		http.NotFound(w, r)
		return
	}
	// Addrs is a POINTER and Probe a RawMessage because absent, empty and
	// null are three different requests (the apiConfigApply precedent): an
	// omitted field leaves what the record carries, `"addrs":[]` clears the
	// upstream set, and `"probe":null` clears the probe while `"probe":{}`
	// asks for the platform defaults.
	//
	// The two are deliberately NOT symmetric about null, and the asymmetry is
	// worth stating because it is invisible from the types: `"probe":null`
	// CLEARS the probe (a RawMessage records that the key was present), while
	// `"addrs":null` is indistinguishable from an absent key to a *[]string
	// and therefore means "leave the upstream set alone". Clearing the set is
	// spelled `"addrs":[]`, which is also the only spelling that says what it
	// means.
	//
	// Steering is a *string, plainer than either: it is one scalar fact, not
	// a set or a block, so there is no empty-vs-null distinction to carry.
	// Absent (nil) leaves the record's steering alone; `"steering":""` turns
	// it off; `"steering":"latency"` turns it on (subject to the pool rail
	// below).
	// Environment is a *string for the same reason Steering is: one scalar
	// fact, so absent (nil) leaves the record's binding alone and
	// `"environment":""` returns the route to the app's default bundle.
	// Rebinding is exactly what the handler doc above describes as
	// legitimate-when-deliberate — this door repoints the control plane, and
	// refuseServiceControlPlane has already decided whether this caller may.
	var req struct {
		Addrs       *[]string       `json:"addrs"`
		Probe       json.RawMessage `json:"probe"`
		Steering    *string         `json:"steering"`
		Environment *string         `json:"environment"`
		// Gate is a *string like Steering: absent leaves the gate alone,
		// "" opens the host, anything else is the new password — hashed
		// here, never stored or echoed (spec §5.2). The plaintext crosses
		// the wire once, over TLS, the same as a sign-in.
		Gate *string `json:"gate"`
		// Assets is the instance's asset-cache opt-out (edge asset cache
		// design §3.2): "on" follows the release, "off" catches nothing.
		// Absent leaves the record alone. assetsSwitch (apiassets.go) reads
		// it and holds the refusal for anything else.
		Assets *string `json:"assets"`
		// Pages is the instance's page-cache opt-out, shaped like Assets:
		// "on" takes part, "off" publishes no page index. pagesSwitch
		// (apipages.go) reads it and holds the refusal for anything else.
		Pages *string `json:"pages"`
		// Message is the caller's optional reason for the change, recorded on
		// the audit row (checkedActivityMessage owns its refusal).
		Message string `json:"message"`
		// RateLimit is the instance's rate-limit settings, replaced whole:
		// absent (or null) leaves them alone, {} clears them back to the
		// platform defaults, anything else is the new set (spec §5.2).
		RateLimit *ratelimit.Settings `json:"rate_limit"`
		// Scope is a person's explicit act of rebinding into an owned
		// environment (team-scoped credentials §3), as on create.
		Scope string `json:"scope"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	// The sign-in shape lock, shared, after the body and before any other
	// lock, held through the write: a protected app's addresses and
	// password stay as they are (spec §4).
	hold, unhold, ok := s.signinDoorJSON(w, r, acct, signinAppsIf(req.Addrs != nil || req.Gate != nil, app)...)
	if !ok {
		return
	}
	defer unhold()
	if req.Addrs == nil && req.Probe == nil && req.Steering == nil && req.Environment == nil && req.Gate == nil &&
		req.RateLimit == nil && req.Assets == nil && req.Pages == nil {
		jsonError(w, http.StatusBadRequest,
			"nothing to update — send addrs, probe, steering, environment, gate, or a combination")
		return
	}
	// Turning a password off is the owner's act (H4-M12): the browser asks
	// an owner and a passkey, and the CLI has no step-up yet, so this door
	// asks the owner. Setting one stays any member's. A platform's
	// per-customer credential is no owner here (apiStepUpOwnerOnly).
	if req.Gate != nil && *req.Gate == "" && !s.apiStepUpOwnerOnly(w, r, acct, "turn off an instance's password") {
		return
	}
	// A team credential may not repoint a hostname's upstream (§4): addrs
	// and steering are refused on shape, before anything is read.
	tv, team := teamFrom(r.Context())
	if team && (req.Addrs != nil || req.Steering != nil) {
		teamRefuse(w, "cannot change an instance's addrs or steering")
		return
	}
	message, ok := checkedActivityMessage(w, req.Message)
	if !ok {
		return
	}
	var probe *provision.Health
	if req.Probe != nil {
		if err := json.Unmarshal(req.Probe, &probe); err != nil {
			jsonError(w, http.StatusBadRequest,
				`invalid probe — want an object like {"path":"/healthz","status":200} or null to stop probing`)
			return
		}
	}
	// Before the record is read: a value that is neither on nor off is
	// refused with nothing read or written.
	assets, ok := assetsSwitch(w, req.Assets)
	if !ok {
		return
	}
	pages, ok := pagesSwitch(w, req.Pages)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
	defer cancel()
	rec, etag, err := s.readRecord(ctx, acct.Sqid, app, host)
	if errors.Is(err, os.ErrNotExist) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Printf("console: api instances update read %s/%s/%s: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusBadGateway, "could not read the instance")
		return
	}
	// The record as it stands, kept whole before anything below mutates it:
	// the shape rail past ValidateShape is a comparison BETWEEN the stored
	// route and the patched one, not a property of either alone.
	stored := *rec
	if req.Addrs != nil {
		// This door states the upstream set WHOLE, so it also retires the
		// legacy single-addr spelling of the same fact. Leaving Addr standing
		// would make every patch of a record minted before Addrs existed fail
		// provision.ValidateShape's "addr and addrs both set" rail — a refusal
		// about a field the caller never sent, on the exact records (kass,
		// keymail, the consoles) this feature exists to give a second upstream
		// to. Clearing it is not a widening: AddrsOrDefault already folds Addr
		// into the same one-element set this replaces.
		rec.Addrs, rec.Addr = *req.Addrs, ""
	}
	if req.Probe != nil {
		rec.Health = probe
	}
	if req.Steering != nil {
		rec.Steering = *req.Steering
	}
	if req.Environment != nil {
		rec.Environment = strings.TrimSpace(*req.Environment)
		// A team rebinds only into an environment it owns, never to the
		// default bundle (§4): the same not-found an unknown environment
		// gets. A person binding into an owned environment names its
		// scope, and everyone meets the floor barrier, on the placement
		// and on the box hosting this instance (§3, round 2 P3).
		if rec.Environment != stored.Environment || team {
			if team {
				owned, err := tv.ownsEnvironment(ctx, s, rec.Environment)
				if err != nil {
					log.Printf("console: api instances update %s/%s/%s: environment %q: %v", acct.Sqid, app, host, rec.Environment, err)
					jsonError(w, http.StatusBadGateway, "could not read the instance")
					return
				}
				if !owned {
					http.NotFound(w, r)
					return
				}
			}
			if rec.Environment != "" {
				reg, err := openRegistry(s.cfg.Registry)
				if err != nil {
					log.Printf("console: api instances update %s/%s/%s: open registry: %v", acct.Sqid, app, host, err)
					jsonError(w, http.StatusBadGateway, "could not check this app's placement")
					return
				}
				placed, err := s.appPlacement(reg, acct, app)
				if err != nil {
					log.Printf("console: api instances update %s/%s/%s: check placement: %v", acct.Sqid, app, host, err)
					jsonError(w, http.StatusBadGateway, "could not check this app's placement")
					return
				}
				region := stored.Region
				if placed != "" {
					region = placed
				}
				// And the region's own secrets key, as at create
				// (regionKeyCreateRefusal), behind the binding's refusal.
				if ref := cmp.Or(s.environmentBindingRefusal(ctx, reg, tv, acct, app, rec.Environment, strings.TrimSpace(req.Scope), placed, region, host, s.hostingBoxOf(ctx, host)), s.regionKeyCreateRefusal(ctx, acct, app, placed, rec.Environment, stored.Region, stored.Replicas)); ref != nil {
					jsonError(w, ref.Status, ref.Msg)
					return
				}
				// A switched app's owned environment must hold its From
				// (P2-4, ruled 2026-11-14).
				// The serving judgement of the new binding is made under the
				// record lock, immediately before the write, below.
			}
		}
	}
	// The gate is the one field this door does not store as it was sent: the
	// record carries a bcrypt hash and nothing else, so the plaintext lives
	// only in this stack frame. Not trimmed either — a password's leading and
	// trailing spaces are part of it, and the login POST compares the bytes
	// the member typed.
	if req.Gate != nil {
		if *req.Gate == "" {
			rec.Gate = ""
		} else {
			// CheckPassword's sentences name the rule and never the value:
			// nothing below (and nothing logged) can echo the password back.
			if err := gate.CheckPassword(*req.Gate); err != nil {
				jsonError(w, http.StatusBadRequest, err.Error())
				return
			}
			h, err := gate.Hash(*req.Gate)
			if err != nil {
				log.Printf("console: api instances update %s/%s/%s: hash gate: %v", acct.Sqid, app, host, err)
				jsonError(w, http.StatusInternalServerError, "could not set the password — try again")
				return
			}
			rec.Gate = h
		}
	}
	if req.Assets != nil {
		rec.Assets = assets
	}
	if req.Pages != nil {
		rec.Pages = pages
	}
	// Checked here rather than left to ValidateShape so that a value above
	// the account's plan ceiling is refused in the plan's terms (approved
	// copy), and a failure to read the plan is the console's fault, not a
	// 400. The zero Settings is stored as no settings at all, so a record
	// cleared to the defaults reads exactly like one never set.
	if req.RateLimit != nil {
		if err := s.checkRateLimit(acct, *req.RateLimit); err != nil {
			if isRateLimitRefusal(err) {
				jsonError(w, http.StatusBadRequest, err.Error())
				return
			}
			log.Printf("console: api instances update %s/%s/%s: rate limit: %v", acct.Sqid, app, host, err)
			jsonError(w, http.StatusBadGateway, "could not update the instance — try again")
			return
		}
		if req.RateLimit.Canonical() == "" {
			rec.RateLimit = nil
		} else {
			set := *req.RateLimit
			rec.RateLimit = &set
		}
	}
	// The same door the create path and the box's reconcile pass check
	// against, so a shape that could not have been created cannot be patched
	// into existence either — and the caller gets ValidateShape's own
	// sentence, which names the offending upstream. It is also this
	// door's own invalid-value 400 for steering: ValidSteering is already
	// one of ValidateShape's checks, so "geo" or "Latency" is refused here
	// with no code of this handler's own.
	if err := provision.ValidateShape(*rec); err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	// An address the record already carries is not a new statement, so a
	// member may keep it: dropping one dead upstream from an operator-made
	// set is theirs to do.
	if req.Addrs != nil && s.refuseMemberUpstreams(w, p, *req.Addrs, stored.AddrsOrDefault()) {
		return
	}
	// v1's pool guardrail (multi-region-steering plan, plan-2 ledger):
	// latency steering needs the SHARED pool, because a pool's own edges are
	// the only ones that can serve a pool-scoped route — a steered
	// non-shared-pool route would advertise latency records pointing at
	// edges that structurally cannot answer for it. The per-pool-record
	// alternative is a recorded future, not v1.
	//
	// rec.Pool is read straight off the bytes GetRecordETag fetched moments
	// ago — this door never writes Pool and never re-derives it from the
	// app's manifest, which may have moved to a different pool since the
	// record was created. The record is the source of truth this door
	// edits; the manifest's CURRENT value is not it, and using it here would
	// let an operator's later `instances enable` silently flip what an
	// already-provisioned route is allowed to do. Turning steering OFF is
	// never blocked: only a request that leaves this record at "latency"
	// needs the shared pool.
	if rec.Steering == "latency" && rec.Pool != "" {
		jsonError(w, http.StatusConflict,
			"steering requires the shared pool — pool-scoped steering is a recorded future")
		return
	}
	// The rail this door needs beyond ValidateShape: a patch may repoint a
	// route's upstreams, never change what KIND of thing the route is.
	// DerivesPaths is that line exactly — it decides whether the route owns a
	// <host>.sock and a <host>.db — and the reconcile pass refuses to converge
	// a row across it in place (the "record describes a different route SHAPE"
	// log). Allowing the patch anyway would answer 200 for a change that can
	// never take effect: a socket-backed instance handed addrs would keep
	// serving its socket while the box logged the same complaint every pass,
	// and an addrs-backed route emptied to nothing would become a route that
	// serves nothing at all. Transitions go through delete + create, which
	// this API already supports, and which lets the box retire the old route's
	// derived paths honestly.
	if stored.DerivesPaths() != rec.DerivesPaths() {
		jsonError(w, http.StatusBadRequest,
			"that changes the instance's route SHAPE, not just its upstreams — a socket-backed instance "+
				"and an upstream-backed one are different routes, and a box cannot convert one into the other "+
				"in place; delete "+host+" and create it again with the shape you want")
		return
	}
	// A new environment binding is serialised with a seed's store teardown,
	// and takes the store from the seed (final review F3, seedenvbind.go).
	unlockEnv, ok := s.lockEnvironmentUpdate(ctx, w, stored, *rec)
	if !ok {
		return
	}
	defer unlockEnv()
	// provision.UpdateRecord marshals the whole record through the canonical
	// writer: nothing here hand-builds an object body, so upstream ORDER —
	// which the reconcile pass's shapeMismatch compares verbatim against the
	// registry's joined column — lands exactly as the caller stated it.
	// Under the lock, the environment this record binds is re-read
	// (ownedBindingRecheck): a name made owned since the door's check is
	// refused with the door's own words.
	lctx := withBindingScope(ctx, strings.TrimSpace(req.Scope))
	if team {
		lctx = withBindingScope(ctx, tv.scope)
	}
	if err := s.withRecordLock(rec.Account, rec.App, func() error {
		if err := s.ownedBindingRecheck(lctx, *rec); err != nil {
			return err
		}
		// A rebind of a switched app's instance into an owned environment
		// without its From is refused (ruled 2026-11-14), under the app
		// lock, immediately before the write.
		if rec.Environment != stored.Environment {
			if ref := s.judgeServing(ctx, rec.Account, rec.App, servingChange{env: &rec.Environment}); ref != nil {
				return &statelessSelectionError{ref}
			}
		}
		return provision.UpdateRecord(ctx, s.cfg.Releases, *rec, etag)
	}); err != nil {
		if writeOwnedBindingRefusal(w, err) {
			return
		}
		var selection *statelessSelectionError
		if errors.As(err, &selection) {
			writeDoorRefusal(w, selection.ref)
			return
		}
		if errors.Is(err, release.ErrCASConflict) {
			jsonError(w, http.StatusConflict,
				"instance "+host+" changed while this request was in flight — read it again and re-apply")
			return
		}
		log.Printf("console: api instances update %s/%s/%s: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusBadGateway, "could not update the instance — try again")
		return
	}
	if req.Gate != nil && rec.Gate != "" {
		// The sign-in gate's touch, under this door's hold (spec §4.2): best
		// effort, so the password stands whatever it does.
		s.signinTouchAfterPassword(r.Context(), hold, rec.Account, rec.App, rec.Host)
	}
	// "upstreams" no longer names the whole of what this door can change
	// (steering joined it in Task 3), so the audit line names exactly the
	// fields THIS request carried rather than either overclaiming ("upstreams"
	// on a steering-only patch) or going field-agnostic ("updated instance
	// <host> (cli)" alone) — this is a security surface, and "did anyone turn
	// on steering for this host last week?" has to stay answerable from the
	// audit log. Built from the same req.* nil checks the mutation above
	// already made, so it can never drift from what was actually applied.
	var changed []string
	if req.Addrs != nil {
		changed = append(changed, "addrs")
	}
	if req.Probe != nil {
		changed = append(changed, "probe")
	}
	if req.Steering != nil {
		changed = append(changed, "steering")
	}
	if req.Environment != nil {
		changed = append(changed, "environment")
	}
	// "gate" names that the host's password was set or cleared, never which
	// it was: the audit log answers "did anyone change the gate on this host
	// last week?" without becoming a place a password can be read.
	if req.Gate != nil {
		changed = append(changed, "gate")
	}
	if req.Assets != nil {
		changed = append(changed, "assets")
	}
	if req.Pages != nil {
		changed = append(changed, "pages")
	}
	if req.RateLimit != nil {
		changed = append(changed, "rate_limit")
	}
	s.auditActivity(acct, app, principal, Activity{
		Action: "instance-update", TargetType: "instance", Target: host, Message: message,
		Detail: "updated instance " + host + " (" + strings.Join(changed, ", ") + ") (cli)" + teamAuditSuffix(tv),
	})
	// Strictly after the write landed, and exactly once: the record is what a
	// box's reconcile leg converges upstreams from (provision.convergeOwned),
	// so this announcement is what makes the new set live in seconds instead
	// of on the hour.
	s.bumpSerial(ctx)
	writeJSON(w, http.StatusOK, s.publicRecordView(ctx, *rec))
}

// handleAPIInstanceDelete retires an instance's route authorization. The
// record is deleted; the parked database and blobs are deliberately
// untouched (spec §3.2) — retiring a route is not destroying a customer's
// data. Idempotent: the caller's goal is "not there", and a second delete
// has reached it.
func (s *Server) handleAPIInstanceDelete(w http.ResponseWriter, r *http.Request) {
	principal, acct, app, ok := s.instanceGate(w, r)
	if !ok {
		return
	}
	message, ok := checkedActivityMessage(w, r.Header.Get(activityMessageHeader))
	if !ok {
		return
	}
	// The eighth destructive door, and the one with the shortest fuse:
	// deleting a control-plane app's record is how the provisioning
	// reconciler's removal phase is TOLD to retire the console's route, so a
	// single call here takes the control plane off the air. That is the same
	// class of act as trash, purge and store-destroy, and it wears their
	// refusal — outright, for anyone, service or person alike, until the
	// flag is cleared (controlplane.go).
	//
	// FIRST, ahead of the shape check and the store: the app is already
	// past instanceGate's byte-identical 404, and nothing below this line
	// may run for a flagged app.
	if s.refuseControlPlane(w, acct, app, "deleted") {
		return
	}
	host := r.PathValue("host")
	ctx, cancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
	defer cancel()
	// SHAPE ONLY, always — and the manifest is not read here at all. The
	// domain-suffix rule is CREATE-time policy ("which hosts may this app
	// claim"), and deletion has to outlive every version of it: a retired
	// manifest, an app that moved domains, a record written under a domain
	// the manifest no longer names. Any of those checked against today's
	// manifest would refuse to delete records that exist, stranding
	// provisioned routes with nothing left able to retire them. What
	// deletion actually needs from validation is the traversal defence: a
	// {host} arrives percent-decoded, so "..%2f..%2finstances.json" reaches
	// here with separators in it and RecordKey would happily join it.
	// ValidHostShape is exactly that check, and there is no path through
	// this handler on which an unvalidated host reaches RecordKey.
	if !provision.ValidHostShape(host) {
		jsonError(w, http.StatusBadRequest, "invalid host")
		return
	}
	// The sign-in shape lock, shared, before any other lock and held to the
	// end of the delete: a protected app's instance is not deleted (spec §4).
	h, unhold, ok := s.signinDoorJSON(w, r, acct, app)
	if !ok {
		return
	}
	defer unhold()
	// Held to the end of the delete: creating a sender takes the same lock
	// and re-checks the instance under it (instance senders decision 13).
	defer mail.LockApp(acct.Sqid, app)()
	if s.refuseInstanceDeleteWithSender(ctx, w, acct.Sqid, app, host) {
		return
	}
	// Admitted on, a hostname whose create, retirement or migration is
	// still settling is refused up front (lifetimes.go); the delete itself
	// is a retirement (importDeleteRule, lifetimes_retire.go), which admits
	// again under the locks.
	if lifetimesUnit(ctx) {
		switch err := s.hostSettling(acct.Sqid, app, host); {
		case errors.Is(err, errLifetimeSettling):
			jsonError(w, http.StatusConflict, msgLifetimeSettling)
			return
		case err != nil:
			log.Printf("console: api instances delete %s/%s/%s: %v", acct.Sqid, app, host, err)
			jsonError(w, http.StatusBadGateway, "could not delete the instance — try again")
			return
		}
	}
	// With CARLOS_MOVES_PHASE1 on, a host being moved is not deleted
	// (M-C19, apiinstancemove.go); with it off this is main's door.
	if s.refuseDeleteDuringMove(ctx, w, acct.Sqid, app, host) {
		return
	}
	if answered, finished := s.refuseImportDelete(w, r, h, acct, app, host); answered {
		if finished {
			s.auditActivity(acct, app, principal, Activity{
				Action: "instance-delete", TargetType: "instance", Target: host, Message: message,
				Detail: "deleted instance " + host + " (cli)" + teamAuditSuffix(teamOf(r)),
			})
			s.bumpSerial(ctx)
			writeJSON(w, http.StatusOK, map[string]any{"result": "deleted"})
		}
		return
	}
	// Reached on a claim console only: importDeleteRule answers every
	// claims-off delete.
	if err := s.retireInstanceRecord(ctx, h, acct.Sqid, app, host, principal, "", retireAny); err != nil {
		if ref, ok := lifetimeRetireRefusal(err, msgLifetimeSettling, msgLifetimeDeletePending, http.StatusBadGateway); ok {
			jsonError(w, ref.Status, ref.Msg)
			return
		}
		// An accepted delete is this principal's durable request: audit it
		// and announce it before answering 202 with the operation.
		if accepted, ok := claimRetireAcceptedOf(err); ok {
			s.auditActivity(acct, app, principal, Activity{
				Action: "instance-delete", TargetType: "instance", Target: host, Message: message,
				Detail: "delete of instance " + host + " accepted, operation " + accepted.operation + " (cli)" + teamAuditSuffix(teamOf(r)),
			})
			s.bumpSerial(ctx)
		}
		if s.writeClaimPending(w, err) {
			return
		}
		log.Printf("console: api instances delete %s/%s/%s: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusBadGateway, "could not delete the instance — try again")
		return
	}
	// DNS seam (spec §10): a multi-region deployment retires the instance's
	// CNAME here, after the record is gone.
	//
	// Audited whether or not an object was actually there to remove:
	// idempotency makes "deleted" and "already gone" indistinguishable from
	// the store, and the fact worth recording is that this principal asked
	// for this host to stop existing.
	s.auditActivity(acct, app, principal, Activity{
		Action: "instance-delete", TargetType: "instance", Target: host, Message: message,
		Detail: "deleted instance " + host + " (cli)" + teamAuditSuffix(teamOf(r)),
	})
	// Retiring a route is reconcile's work too, and the direction people want
	// FAST: the announcement is what takes the route down in seconds.
	s.bumpSerial(ctx)
	writeJSON(w, http.StatusOK, map[string]any{"result": "deleted"})
}

// handleAPIInstanceToken mints the app-held credential (spec §8). Gated by
// apiPerson and then apiAccountApp DIRECTLY, not by the instance gate:
// minting is a human act, and a credential may never mint a credential —
// including itself. A service principal meets the 401 a fabricated token
// meets, the same one it met when this door's only resolver was cliUser.
// Budgeted on the address-keyed write limiter for the same reason: the
// principal a mint belongs to is a person.
//
// That 401 is the INNER of two walls, and it is the one nothing can reach:
// the outer is cliRoute, where this door's zero Set refuses every role,
// admin included (TestNoRoleReachesAMintFleetOrPolicyDoor,
// TestAdminIsRefusedAtAClosedDoor). Both are kept, because the inner one
// used to be a side effect of resolving through cliUser and would otherwise
// have vanished the day that resolution became principal-aware.
func (s *Server) handleAPIInstanceToken(w http.ResponseWriter, r *http.Request) {
	if !s.apiPerson(w, r) {
		return
	}
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	p, _ := principalFrom(r.Context())
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests — wait a minute and try again")
		return
	}
	var req struct {
		Label string `json:"label"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	// Same de-fanging every terminal label gets: this string is rendered on
	// the minter's tokens page, where it is the one field a human reads to
	// decide whether to revoke.
	label := cleanLabel(req.Label)
	if label == "" {
		label = app + " instance token"
	}
	raw, err := s.store.NewAppTokenContext(r.Context(), acct.ID, app, addr, label, time.Now())
	if errors.Is(err, errMinterNotMember) {
		http.NotFound(w, r) // removed while the request was in flight: the family's 404
		return
	}
	if err != nil {
		log.Printf("console: api instance token %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusInternalServerError, "could not mint the token — try again")
		return
	}
	s.audit(acct, app, addr, "instance-token", "minted an instance token for "+app+" (cli)")
	// Shown exactly once: only the hash is stored, so there is no second
	// copy to hand out and no way to recover this one. Delivery to the app
	// is the config-env layer, like any other app secret —
	// `carlos secrets set -app <app> CARLOS_INSTANCE_TOKEN=...`.
	writeJSON(w, http.StatusCreated, map[string]any{
		"token": raw, "account": acct.Sqid, "app": app,
	})
}

// instanceSeed bounds (issue #66). Seed becomes the argv the activator execs
// the app's OWN binary with on first wake — the caller already controls that
// binary via ship, so the bound here is manifest hygiene, not privilege: a
// manifest is read forever, and an unbounded argv written once would be
// permanent.
const (
	instanceSeedMaxArgs   = 16
	instanceSeedMaxArgLen = 256
)

// handleAPIInstanceEnable is the member-facing half of `carlos instances
// enable` (issue #66): the one bucket-only prerequisite that kept the
// otherwise-API path from "promoted" to "reachable" needing a box shell.
//
// The security line it holds: the manifest's DOMAIN is pinned server-side to
// <account-sqid>.<AppsDomain> — the account's own platform subdomain — and
// nothing the request carries can name another. Custom domains (tito's
// go.tito.io) stay an operator act in store mode, and an existing manifest
// under any other domain is refused with a 409, never overwritten: this door
// can hand an account keys only to hostnames that were already hers.
//
// Gated by apiPerson and then apiAccountApp DIRECTLY, not the instance gate:
// enabling is policy, a human act — a service credential meets the 401 here
// that it meets at the token mint, and for the same reason. The manifest
// this door writes is standing policy about what may ever be BROUGHT INTO
// existence for the app; a credential the app itself holds must not be able
// to rewrite the bounds it runs inside. Budgeted on the address-keyed write
// limiter for the same reason.
//
// The door is registered with the zero Set (authcli.go), so no role reaches
// it and a service credential is refused out at cliRoute with the same 403
// the mint door gives. That registration is the load-bearing wall; apiPerson
// is the second one, stated here because the person-only rule is a fact
// about the SUBJECT of this door rather than about any caller's role, and
// because it used to hold only as a side effect of resolving through
// cliUser. Pinned by TestAPIInstanceEnableRefusals, TestEnableStaysAHumanAct
// and TestApiPersonIsTheInnerWall.
func (s *Server) handleAPIInstanceEnable(w http.ResponseWriter, r *http.Request) {
	if !s.apiPerson(w, r) {
		return
	}
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	p, _ := principalFrom(r.Context())
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests — wait a minute and try again")
		return
	}
	if ref := s.instancesConfigured(); ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	// Channel and Seed are pointers because "absent" and "empty" are
	// different requests on the wire (the apiConfigApply precedent): an
	// omitted field preserves what the manifest already carries, an explicit
	// value replaces it — including seed's explicit [] meaning "clear".
	//
	// PrivateStorage joined them on 2026-09-22 (issue #412) as a pointer for
	// exactly the same reason: an app that already gives its instances their
	// own storage must not lose the policy to a `carlos instances enable
	// -channel beta` that never mentioned it.
	var req struct {
		Channel        *string   `json:"channel"`
		Seed           *[]string `json:"seed"`
		PrivateStorage *bool     `json:"private_storage"`
		// StoreVersioning is a pointer for PrivateStorage's reason: an
		// enable that does not mention it keeps what the manifest says
		// (store versioning spec §6.3).
		StoreVersioning *bool `json:"store_versioning"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Channel != nil && !release.ValidChannel(*req.Channel) {
		jsonError(w, http.StatusBadRequest, "invalid channel name")
		return
	}
	if req.Seed != nil {
		if len(*req.Seed) > instanceSeedMaxArgs {
			jsonError(w, http.StatusBadRequest, "seed takes at most 16 arguments")
			return
		}
		for _, arg := range *req.Seed {
			if arg == "" || len(arg) > instanceSeedMaxArgLen {
				jsonError(w, http.StatusBadRequest, "each seed argument must be 1-256 bytes")
				return
			}
		}
	}
	// After the request's own validation, as before the extraction: a body
	// the caller can fix answers 400 before a domain only an operator can
	// (TestAPIInstanceEnableValidationOrder).
	domain, domainRef := s.instancesDomain(acct)
	if domainRef != nil {
		jsonError(w, domainRef.Status, domainRef.Msg)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
	defer cancel()
	ctx, copiesUnlock, copiesLockRef := s.beginCopiesMutation(ctx, acct, app)
	if copiesLockRef != nil {
		jsonError(w, copiesLockRef.Status, copiesLockRef.Msg)
		return
	}
	defer copiesUnlock()

	m, etag, _, ref := s.readEnableManifest(ctx, acct, app, domain)
	if ref != nil {
		writeHARefusal(w, ref)
		return
	}
	// Pool and Regions survive untouched on an update: they are operator
	// policy this door never speaks for, in either direction. The one
	// exception is a born-HA app's first manifest, whose Pool and Regions
	// readEnableManifest set once, from the app's row (haManifestBinding);
	// a legacy app's (no ha_pool on its row) are never touched. (Recorded
	// debt: fields ADDED to schema 1 after this binary would be dropped by
	// this read-modify-write, the same property the store-mode upsert has —
	// an additive manifest field needs the console upgraded before members
	// enable through it.)
	if req.Channel != nil {
		m.Channel = *req.Channel
	}
	if req.Seed != nil {
		m.Seed = *req.Seed
	}
	// Turning the policy ON is checked against what this deployment and this
	// account can actually do; turning it OFF never is (spec §5). The
	// asymmetry is deliberate: a policy that cannot be honoured fails once
	// per signup in a door whose caller is a machine, so the person
	// declaring it is told now — but an account whose entitlement was later
	// declined must be able to get its create door working again without
	// waiting on an operator.
	if req.PrivateStorage != nil && *req.PrivateStorage &&
		s.refuseTemporary(w, acct, app, "give its instances private storage") {
		return
	}
	if req.PrivateStorage != nil && *req.PrivateStorage && !m.PrivateStorage {
		if !s.instancePrivateStorageAllowed(ctx, w, acct) {
			return
		}
	}
	if req.PrivateStorage != nil {
		m.PrivateStorage = *req.PrivateStorage
	}
	// Turning store versioning on needs a deployment that can version
	// stores; turning it off is never refused, as with private storage.
	if req.StoreVersioning != nil && *req.StoreVersioning && !m.StoreVersioning && !s.versioningConfiguredOr(w) {
		return
	}
	if req.StoreVersioning != nil {
		m.StoreVersioning = *req.StoreVersioning
	}
	if req.Channel != nil {
		if ref := s.judgeServing(ctx, acct.Sqid, app, servingChange{channel: &m.Channel}); ref != nil {
			jsonError(w, ref.Status, ref.Msg)
			return
		}
	}
	if ref := s.writeEnableManifest(ctx, acct, app, addr, m, etag,
		"enabled instances under "+domain+privateStorageAuditSuffix(req.PrivateStorage)+" (cli)"); ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"app": app, "domain": m.Domain, "pool": m.Pool, "channel": m.Channel,
		"regions": m.Regions, "seed": m.Seed, "private_storage": m.PrivateStorage,
		"store_versioning": m.StoreVersioning,
	})
}

// instancesConfigured is the enable door's first configuration refusal,
// before it reads the request body: no deployment bucket, or no platform
// apps domain. Membership must already be proven: the refusals name the
// operator act that fixes them.
func (s *Server) instancesConfigured() *doorRefusal {
	if s.cfg.Releases == nil {
		return &doorRefusal{Status: http.StatusServiceUnavailable,
			Msg: "no deployment bucket on this host — the console is running without one"}
	}
	if s.cfg.AppsDomain == "" {
		// 503, not 409: the missing piece is deployment configuration
		// (PLATFORM_APPS_DOMAIN on the console), not anything about this app.
		return &doorRefusal{Status: http.StatusServiceUnavailable,
			Msg: "this console has no platform apps domain configured — an operator enables instances in store mode (carlos instances enable) or sets PLATFORM_APPS_DOMAIN on the console"}
	}
	return nil
}

// instancesDomain is the domain the enable door pins acct's manifests to,
// <account-sqid>.<AppsDomain>, or the refusal when this console cannot
// write one: instancesConfigured's, or an apps domain that is not a valid
// domain. The door runs instancesConfigured before reading the body and
// this after validating it; enableHAManifest runs this alone.
func (s *Server) instancesDomain(acct *Account) (string, *doorRefusal) {
	if ref := s.instancesConfigured(); ref != nil {
		return "", ref
	}
	domain := acct.Sqid + "." + s.cfg.AppsDomain
	// The domain is about to be stamped into a manifest every future host
	// gets checked against, and ValidHost only regex-checks the leading
	// label — the suffix rides into bucket keys verbatim. Store mode
	// validates its -domain for exactly this reason (instances_cli.go); a
	// misconfigured PLATFORM_APPS_DOMAIN ("*.oncarlos.com" copied off a DNS
	// record) must refuse here, not surface as records reconcile skips
	// forever. The console also refuses garbage at boot (cmd/console); this
	// guard covers embedders that build Config directly.
	if !provision.ValidHostShape(domain) {
		return "", &doorRefusal{Status: http.StatusServiceUnavailable,
			Msg: "this console's PLATFORM_APPS_DOMAIN is not a valid domain — fix the console configuration"}
	}
	return domain, nil
}

// readEnableManifest is the enable door's read, under beginCopiesMutation's
// lock: app's manifest and the etag the write is guarded by. The
// platform-host door (apiplatformhost.go) also calls it, with no lock and
// for the read alone: its result is bound to the incarnation the door's
// gate captured first, and instanceManifest uses it only while the app is
// still that incarnation (admitDefaultManifest). An absent
// manifest is the FIRST create (created true): a new one under domain. A
// manifest under any other domain is refused. haManifestBinding then binds
// (first create) or checks (update) a born-HA app's Pool and Regions.
//
// Read WITH the etag and write guarded by it: the domain-conflict refusal is
// only honest if nothing can land between this read and the write.
// PutManifest's upsert re-reads inside, so an operator's store-mode
// manifest written into that window would be silently re-homed — the exact
// overwrite the 409 exists to prevent.
func (s *Server) readEnableManifest(ctx context.Context, acct *Account, app, domain string) (m *provision.Manifest, etag string, created bool, ref *doorRefusal) {
	m, etag, err := provision.GetManifestETag(ctx, s.cfg.Releases, acct.Sqid, app)
	switch {
	case errors.Is(err, os.ErrNotExist):
		m, etag, created = &provision.Manifest{Schema: 1, App: app, Domain: domain}, "", true
	case err != nil:
		log.Printf("console: instances enable read %s/%s: %v", acct.Sqid, app, err)
		return nil, "", false, &doorRefusal{Status: http.StatusBadGateway, Msg: "could not read instance settings"}
	case m.Domain != domain:
		// Never overwritten from here: a manifest naming any other domain
		// was written by an operator in store mode, and re-homing every
		// FUTURE host check under the platform domain would be this door
		// rewriting operator policy. Membership is proven, so naming the
		// standing domain leaks nothing the caller cannot already read.
		return nil, "", false, &doorRefusal{Status: http.StatusConflict,
			Msg: "instances for " + app + " are managed under " + m.Domain +
				" — changing an app's instance domain is an operator act (carlos instances enable, store mode)"}
	}
	if ref := s.haManifestBinding(ctx, acct, app, m, created); ref != nil {
		return nil, "", false, ref
	}
	return m, etag, created, nil
}

// writeEnableManifest is the enable door's write, under the same lock as
// readEnableManifest: the copies channel check, the etag-guarded put, the
// audit line (detail) and the serial bump.
func (s *Server) writeEnableManifest(ctx context.Context, acct *Account, app, addr string, m *provision.Manifest, etag, detail string) *doorRefusal {
	if ref := s.copiesChannelRefusal(ctx, acct, app, m.Channel); ref != nil {
		return ref
	}
	if err := provision.PutManifestIfMatch(ctx, s.cfg.Releases, acct.Sqid, app, *m, etag); err != nil {
		if errors.Is(err, release.ErrCASConflict) {
			return &doorRefusal{Status: http.StatusConflict,
				Msg: "instance settings changed while this request was in flight — try again"}
		}
		log.Printf("console: instances enable %s/%s: %v", acct.Sqid, app, err)
		return &doorRefusal{Status: http.StatusBadGateway, Msg: "could not enable instances — try again"}
	}
	s.audit(acct, app, addr, "instance-enable", detail)
	// The manifest names the channel every minted route follows, so a change
	// here changes what boxes converge onto — reconcile reads it each pass.
	s.bumpSerial(ctx)
	return nil
}

// privateStorageAuditSuffix names the policy in the audit line only when
// this request SPOKE to it. An enable that changed a channel says nothing
// about storage, and a row that restated the standing policy every time
// would make the one request that changed it impossible to find.
func privateStorageAuditSuffix(req *bool) string {
	switch {
	case req == nil:
		return ""
	case *req:
		return ", every instance with storage of its own"
	default:
		return ", instances sharing the app's storage"
	}
}

// instanceRegionAllowed applies the manifest's region allow-list. An empty
// list means any shape-valid region (spec §3.1) — including the empty,
// unconstrained one, which is what a single-region deployment uses.
func instanceRegionAllowed(allowed []string, region string) bool {
	return len(allowed) == 0 || slices.Contains(allowed, region)
}
