// The derived read-model: what a signed-in owner sees. Assembled fresh per
// page from the platform's two sources of truth — the host registry (routes)
// and the deployment bucket (signed channel pointers) — and never written
// back: slice 1 of the console is read-only against platform state.
package console

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/publicsuffix"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/perf"
	"github.com/carlosframework/platform/internal/regionlabel"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// AppView is everything the console shows about one app.
type AppView struct {
	App      string
	Routes   []RouteView
	Domains  []DomainView
	Channels []ChannelView
	Canaries []CanaryView
	// Ladder is the four rungs with what sits on each (ladder.go) — the same
	// channels and routes as the fields above, arranged as the pipeline they
	// actually are rather than as two alphabetical lists.
	Ladder []LadderRung
	// Production is the app's production-flag state (release.ProductionFlag)
	// as the console shows it — see ProductionView.
	Production ProductionView
	// routeFleet is the first fleet placement among this app's rows in the
	// console box's registry (fleetFromRoutes, the display fold, forward
	// rows included), folded from the listing Assemble already made.
	routeFleet string
	// RouteAccount is the account the app's ROUTES say it belongs to, when
	// that disagrees with the account whose page this is; "" when they agree
	// or there are no routes. It is the first mismatched account (kept for
	// any caller other than the banner — see AccountMismatch) — the banner
	// itself reads Mismatched/AllMismatched below.
	RouteAccount string
	// Mismatched is every non-platform route stamped to another account;
	// AllMismatched is whether that is ALL of them — only then is "this app
	// is not deploying" a claim the page can back.
	Mismatched    []MismatchedRoute
	AllMismatched bool
	// Pipeline is the app's declared release pipeline (release pipelines v2
	// §2) — nil for a legacy app that has never opted in, or when the read
	// failed (PipelineErr then says why: best-effort for a VIEW, a page that
	// cannot read the object degrades to the legacy ladder rather than
	// failing outright; a WRITE door such as handlePromote reads its own
	// copy and refuses on error instead, which is the place that
	// distinction is load-bearing).
	//
	// Assemble fills it from the app's frame (appframe.go), which reads the
	// pipeline alongside the channels so every app tab, the pending cards
	// and the Pipeline settings section share one read. Assemble itself
	// does not apply it: appPage (server.go) is the one place every APP
	// page funnels through, so it is the one place that rebuilds Ladder —
	// and corrects each ChannelView's BakedUntil, which the legacy per-app
	// table computes and which means nothing for a pipelined channel's own
	// window (Task 9 review) — from it (applyPipelineView). The account
	// home page never renders Ladder or Pipeline.
	Pipeline    *release.Pipeline
	PipelineErr string
	// partial is set when the app's copies elsewhere could not all be read:
	// some may be missing from Routes (AppView.blind).
	partial bool
}

// OneChannelPipeline reports whether this app has opted into a pipeline with
// exactly one channel — spec §5's "hide the vocabulary entirely" case: no
// ladder card, no promote form, no channel table on the app's pages at all,
// only the releases list and the live marker.
func (v AppView) OneChannelPipeline() bool {
	return v.Pipeline != nil && len(v.Pipeline.Channels) == 1
}

// MismatchedRoute is a viewer-safe account-review candidate assembled by the
// server after authorization. Assemble itself exposes owned routes only.
type MismatchedRoute struct{ Host, Account string }

// AccountMismatch reports whether the server found account-review candidates.
func (v AppView) AccountMismatch() bool { return len(v.Mismatched) > 0 }

// DomainView is one row of the app page's Domains table — the product
// surface for what routes always were. Unknowns stay empty strings here and
// render as the em-dash convention; Guidance is non-empty ONLY for a custom
// domain that isn't pointing at this deployment yet.
type DomainView struct {
	Domain, Type, DNS, TLS string
	Guidance               string
	// State, Reason and Detail are the derived lifecycle words (#299 §2a) —
	// the SAME three domainState() gives `carlos domains list` and the API
	// doors, from the same fleet-wide readings, so the console page and the
	// CLI can never tell a member two stories about one hostname. That was
	// the whole complaint #299 opened with.
	//
	// Empty on a row that has not been through settingsDomains: the shared
	// view builder (domainView, below) folds one box's own registry copy and
	// has no fleet fold to derive a state from. Readers must treat "" as
	// "this build did not derive one here", never as a verdict.
	State, Reason, Detail string
	// Claimed is Settings-only (settingsDomains, appsettings.go): true when
	// this row corresponds to a domain claim this app holds — routed or not
	// — which is what the Settings page uses to decide whether a detach
	// form belongs beside the row. A plain domainView row (no claim looked
	// up) always carries the zero value.
	Claimed bool
	// claim is the claim a Settings row was derived from (settingsDomains),
	// for Check now (domaincheck.go); nil on every other row. backoff is
	// its issuer rate limit (issuerBackoff), read apart from State.
	claim   *domains.Claim
	backoff bool
	// mixedDNS is set when this page's Check now found the host partly
	// pointing here: the state's sentence (it may say the DNS is correct)
	// is left out so the row does not contradict the check.
	mixedDNS bool
}

// Status is the one word the Domains table shows: the derived lifecycle
// state where there is one, and otherwise the raw DNS word this box
// stamped. Never both — a Status column and a DNS column side by side would
// be two answers to one question, which is what #299 was opened about.
func (d DomainView) Status() string {
	if d.State != "" {
		return d.State
	}
	return d.DNS
}

// Explain is the sentence under a Domains row, or "" for no sentence.
//
// A healthy row gets none: "live" beside a current renewal date says
// everything, and a paragraph repeating it under every working domain is
// noise that trains people to skip the paragraph under the broken one.
// Everything else gets the state's own detail — the same sentence the CLI
// prints, verbatim — followed by the DNS instructions when there are any.
//
// A row with no state at all keeps exactly today's behaviour: guidance
// alone. That is the platform-domain rows and anything the shared view
// builder produced without a fleet fold.
func (d DomainView) Explain() string {
	if d.State == "" {
		return d.Guidance
	}
	if d.State == StateLive || d.Detail == "" {
		return ""
	}
	if d.mixedDNS {
		return d.Guidance
	}
	if d.Guidance == "" {
		return d.Detail
	}
	return d.Detail + " " + d.Guidance
}

// DNSTargets is where this deployment tells a member to point a custom
// domain. Two facts, threaded together because the guidance is one
// sentence and needs both: the edge addresses an A record names, and —
// only on a deployment that STEERS (multi-region ingress spec, Part 4) —
// the steering hostname a non-apex host may CNAME to instead.
type DNSTargets struct {
	// ConfiguredIngress names the public union for A records. Beside it a
	// subdomain still gets the steering CNAME (see Server.dnsTargets).
	ConfiguredIngress bool
	// EdgeIPs is the DNS-only union chosen by Server.edgeIPs: static public
	// ingress when configured, otherwise PLATFORM_EDGE_IPS plus live boxes.
	// nil retains the legacy generic guidance.
	EdgeIPs []string
	// SteeringHost is the deployment's steering hostname (edge.<apps-domain>,
	// itself latency-routed with one record per armed edge). "" — every
	// deployment that does not set CARLOS_STEERING_ZONE_ID, which is all of
	// them today — keeps the guidance byte-for-byte what it has always been.
	SteeringHost string
}

// domainGuidance is shared by routed and claim-only custom domains. Where the
// deployment steers, a subdomain is offered the CNAME at the steering
// hostname, configured ingress or not; ingress mode names only the configured
// public union for A records. The public suffix list decides apexes, where a
// CNAME cannot coexist with the zone's SOA and NS records.
func domainGuidance(host string, t DNSTargets) string {
	target := "this deployment's edge IP"
	if len(t.EdgeIPs) > 0 {
		target = strings.Join(t.EdgeIPs, ", ")
	}
	aRecord := "Point an A record for " + host + " at " + target + "."
	switch {
	case t.ConfiguredIngress && (isApexDomain(host) || t.SteeringHost == ""):
		if isApexDomain(host) {
			return fmt.Sprintf("%s is an apex domain and cannot use a CNAME. Point its A record at the configured public ingress addresses: %s. Checks run every few minutes.", host, target)
		}
	case t.SteeringHost == "":
		// No steering: exactly the sentence this deployment has always shown.
	case isApexDomain(host):
		aRecord += " " + host + " is an apex domain and cannot carry a CNAME, so its A records round-robin across the edges without latency bias."
	default:
		aRecord = fmt.Sprintf("Point a CNAME for %s at %s. The steering service chooses a healthy edge. An A record for %s at %s also works. It distributes requests across the listed edges without choosing by location.", host, t.SteeringHost, host, target)
	}
	return aRecord + " Checks run every few minutes."
}

// cnameTarget is the name a host is told to CNAME at, or "" when the advice
// is A records only: the steering hostname, for a subdomain. domainGuidance
// and domainRecords both read it, so the sentence, the records and the
// domains door's cname_target never name two different targets.
func cnameTarget(host string, t DNSTargets) string {
	if isApexDomain(host) {
		return ""
	}
	return t.SteeringHost
}

// isApexDomain reports whether host is the registrable domain itself — the
// one place a CNAME is illegal (RFC 1034: a CNAME cannot coexist with the
// SOA and NS records an apex must carry). golang.org/x/net/publicsuffix is
// already in this module's dependency set (the edge's IDNA path pulls
// x/net), and the PSL is the only correct answer here: label counting calls
// "example.co.uk" a subdomain and would hand an apex a CNAME it cannot use.
//
// The error case — EffectiveTLDPlusOne returns one when the name IS a public
// suffix ("com", "co.uk") or is empty — is treated as an APEX, which keeps
// guidance on the A-record form for input no member should be attaching
// anyway. Note what this does NOT do: an unlisted TLD is not an error case.
// publicsuffix falls back to the implicit "*" rule, so "example.internal"
// comes back as its own eTLD+1 and reads as an apex, while
// "app.example.internal" reads as a subdomain and is offered the CNAME —
// which is the right answer for both, and not extra conservatism.
func isApexDomain(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	etld1, err := publicsuffix.EffectiveTLDPlusOne(h)
	if err != nil {
		return true
	}
	return etld1 == h
}

// verifyGuidance is the prove-you-control-it instruction for a pending claim
// (#215) — the sentence form of its TXT record, shared by the domains door
// and the Settings page so the two never word it differently.
func verifyGuidance(v dnsRecord) string {
	return "Add a TXT record at " + v.Name + " with the value " + v.Value +
		" to prove you control this hostname, then attach it again or run carlos domains verify."
}

// claimDomainView folds a domain claim that has no colocated registry row
// yet into its own Domains placeholder row — an alias claim (which never
// gets a route row; see domainattach.go) or a first-route claim before the
// provisioning reconciler has materialized its route.
func claimDomainView(host string, t DNSTargets) DomainView {
	return DomainView{Domain: host, Type: "custom · attaching", Claimed: true, Guidance: domainGuidance(host, t)}
}

// domainView folds one registry route into its Domains row. dns carries the
// deployment's edge addresses and steering hostname (see DNSTargets).
func domainView(rt registry.Route, dns DNSTargets) DomainView {
	typ := "custom"
	if rt.Platform {
		typ = "platform"
	}
	// Canary labeling is preserved: a canary follower's row says so, right
	// in its type cell, whichever type it is.
	if strings.HasPrefix(rt.Channel, "canary/") {
		typ += " · " + rt.Channel
	}
	// TLS: the route's status is the issuance signal (issuing/ready/failed);
	// a known cert expiry adds the renew-by date.
	tls := rt.Status
	if tls == "" {
		tls = "ready" // registry contract: empty status means ready
	}
	if rt.CertExpiresAt > 0 {
		tls += " · renews " + time.Unix(rt.CertExpiresAt, 0).UTC().Format("2006-01-02")
	}
	dv := DomainView{Domain: rt.Host, Type: typ, DNS: rt.DNSStatus, TLS: tls}
	// Guidance only for custom + non-pointing: platform domains are ours to
	// fix, and a pointing custom domain needs no pointing instructions.
	// "unresolved" is excluded too — that means OUR lookup failed, not that
	// the member's record is missing or wrong, so telling them to (re)point
	// it would blame them for our outage.
	if !rt.Platform && rt.DNSStatus != "pointing" && rt.DNSStatus != "unresolved" {
		dv.Guidance = domainGuidance(rt.Host, dns)
	}
	return dv
}

// CanaryView is one canary on the app page: a canary/<name> channel plus
// the hosts (routes) currently following it. A canary with no hosts is a
// pointer waiting for a route — real, serving nothing yet.
type CanaryView struct {
	Name       string // the short name: "rc" for channel canary/rc
	Channel    string // the full channel name
	Version    string
	PromotedAt time.Time
	Hosts      []string
	// PublicHosts are Hosts as the platform shows them (canonical.go), index
	// for index; nil when the view was built without a hostCanon.
	PublicHosts []string
	// Err mirrors ChannelView.Err: an unreadable pointer is one bad row.
	Err string
}

// ShownHosts are the hosts the Canaries table shows and links to: the
// name hosts where the account has a subdomain (canonical.go).
func (c CanaryView) ShownHosts() []string {
	if len(c.PublicHosts) == len(c.Hosts) {
		return c.PublicHosts
	}
	return c.Hosts
}

// RouteView is one row of the routes table.
type RouteView struct {
	Host, Kind, Status, Version, Channel string
	// PublicHost is Host as the platform shows it (canonical.go): the name
	// host where the account has a subdomain. "" when the view was built
	// without a hostCanon. Display only; Host is the identity.
	PublicHost string
	// Replica mirrors registry.Route.Replica (a remote row: the record's
	// role): an edge-checkout shard, for which no box derives a name.
	Replica bool
	// SignIn is a host with a sign-in gate (registry.Route.SignIn, or the
	// host's record, which wins over a local row not yet converged): shown
	// by its record host, never its name host (advertisesName).
	SignIn bool
	// Gated is a host behind a password or a sign-in gate, read as SignIn is.
	Gated       bool
	Hibernate   bool
	Platform    bool
	Restartable bool
	// Account is what the ROUTE says its account is (release.RouteAccount:
	// the stamped account, or the ops account when unstamped). Routes are
	// grouped by app NAME here, and app names are unique per account rather
	// than globally (Store.AppAccounts) — so a view's Routes can legitimately
	// contain another account's routes, and anything drawing a tenant
	// boundary off this list must compare this field against the account
	// being viewed. See handleApp's owner-metrics allowlist.
	Account string
	// Environment is the named config bundle this route is wired to — ""
	// means the app's default bundle alone (registry.Route's own
	// convention; see internal/appconfig.LoadMerged). Rendered as "default"
	// rather than left blank, in ladder.html.
	Environment string
	// Caps is the operator-granted capability tokens for this route on this
	// box (registry.Route.Caps: "" = nothing granted), rendered human-legible
	// ("host-role, port:25" rather than the storage column's "host-role,port:25").
	// Read-only: grants are written by `carlos route -grant/-revoke` on the
	// box, never from the console (spec §7 "nothing here touches the
	// console's gates" — this adds no route, no handler, no write path).
	//
	// Blank on any route whose Account is not the account being viewed: see
	// Assemble's byApp comment. Routes are grouped by app NAME, so this slice
	// can hold another tenant's rows, and a grant is the one field here that
	// names privileged ports and box authority.
	Caps string
	// Unit is the bespoke systemd unit bound to this route
	// (registry.Route.Unit, #110): set when an operator-run service owns the
	// route's process. The sweep samples stamped units (Task 5), so a stamped
	// route's silence is meaningful — see expectsReadings.
	Unit string
	// Backing mirrors registry.Route.Backing: "" = an exec child the
	// activator spawns, registry.BackingUnit = a carlos-app@<host> unit.
	Backing string
	// Provisioned mirrors registry.Route.Provisioned: minted from a bucket
	// instance record, so the activator runs its process by construction.
	Provisioned bool
	// Region is where this row runs, as the labels show it (region labels
	// spec §3.1): from the instance record when the row has one, else from
	// the registry row. Moving is the record's move phrase (§3.3), "" with
	// no move. Both are zero on a view assembled without a remote source.
	Region regionlabel.Label
	Moving string

	// serving is the build the agent last started for the row's process and
	// saw take connections, "" when nobody says: the registry's
	// ServingVersion, or a remote row's box report. Version is only the
	// installed build. The adopt pass can stamp it with an old process still
	// running, for a systemd unit too, so no page may say it runs.
	serving string
	// desired is how many copies the row's record asks for, 0 unless it asks
	// for more than one. Only the hub then says how they are.
	desired int

	// remote marks a row built from a bucket instance record whose route is
	// on another box (remoteinstances.go), not from the console box's own
	// registry. The rest are that row's live state from the box report it
	// joined: which box, its database size, the custom domains it routes to
	// the host, and whether its rollout report says the process is awake.
	// All zero on a local row.
	remote   bool
	box      string
	dbBytes  *int64
	aliases  []string
	boxAwake bool
	// boxAt is when the box wrote that report.
	boxAt time.Time
	// unknown says the row's process state is not known (remoteRoute):
	// its health reads "Can't tell right now".
	unknown bool
	// tenant is a remote row's record's account and app: the only tag its
	// metrics samples may carry (ownerAppMetricsFrom,
	// docs/superpowers/notes/remote-instance-metrics.md). Zero on a local
	// row, whose readings are not filtered by tag.
	tenant metrics.Owner
	// since is when this row's owner came to have the host: its instance
	// record's created_at (addRemoteRows, remoteRoute). Metrics samples
	// before it are not this owner's (ownerAppMetricsFrom).
	since time.Time
	// bounded says since applies to this row's readings, zero meaning no
	// readings at all: every remote row, and every local row that is
	// provisioned or has a record. A provisioned local row whose record
	// could not be read has an unknown start, so it shows nothing rather
	// than the whole window. Only a hand route with no record is unbounded.
	bounded bool
}

// humanizeCaps renders a registry.Route.Caps column for a person: the
// storage shape is comma-separated with no spaces (caps.Grants.String()'s
// canonical form, chosen so a re-grant of the same set writes the same
// bytes); a reader gets "host-role, port:25" instead.
func humanizeCaps(caps string) string {
	if caps == "" {
		return ""
	}
	return strings.Join(strings.Split(caps, ","), ", ")
}

// ChannelView is one row of the channels table.
type ChannelView struct {
	Name, Version string
	PromotedAt    time.Time
	// BakedUntil is zero when the channel is live. Otherwise it is
	// PromotedAt + the channel's DEFAULT hold (release.DefaultHolds) — an
	// APPROXIMATION the UI labels "bakes until ~": the authoritative bake
	// clock is each box's own first-seen record (release/bake.go), which the
	// console cannot see, and per-deployment hold overrides are not read here.
	BakedUntil time.Time
	// HasHistory is whether the pointer records previous versions — i.e.
	// whether a rollback has somewhere to go.
	HasHistory bool
	// Previous is the pointer's History[0]: the build this channel served
	// before, and the one Roll back puts back. "" when HasHistory is false.
	Previous string
	// Actor is who promoted the version this channel now holds, and Hotfix
	// whether they bypassed the ladder to do it — both read from the
	// pointer's own signed audit trail. Actor is "" for every pointer written
	// before the trail existed, which is most of the live fleet: that is
	// missing information, not an error, and the page says so.
	Actor  string
	Hotfix bool
	// PromotedBy is who made the write PromotedAt dates, for a line that
	// shows the two together ("3 hours ago by you@example.com", Live now,
	// #1776). It is the newest audit entry's actor only when that entry is
	// the write itself: it names this version and was stamped within
	// promotedByWindow of PromotedAt. A rollback re-signs the pointer but
	// appends nothing, so after one the newest entry is an older write, and
	// PromotedBy is "" rather than crediting the rollback to whoever
	// promoted that build before.
	PromotedBy string
	// FastTrack is the pointer's bake waiver (release.ChannelPointer) — the
	// badge is permanent, like the hotfix badge.
	FastTrack bool
	// Tag is the semver tag pointing at this channel's current release, if
	// any (release versioning spec, 2026-08-08). assembleChannels — the one
	// builder every app-page tab AND the account home page's app list share
	// — deliberately leaves this "": a full ListTags sweep is one List plus
	// one GetTag per tag, and every render except the releases tab throws
	// that read away unread. handleAppReleases fills it in, per row, after
	// Assemble returns, from the one tag read that render already needs for
	// its own Tags section. "" for a release nobody tagged, for every
	// channel below stable (no tag ever names one), and on every OTHER tab.
	Tag string
	// Err degrades a missing or invalid channel pointer to one row's error
	// text instead of a failed page.
	Err string
}

// ProductionView is the app's production-flag state as the console shows it
// (2026-08-04 console bake controls spec §7).
type ProductionView struct {
	// On is the flag as the bucket has it; the default (no object) is off.
	On bool
	// TurningOff marks an off-flag younger than the stable window while the
	// app still has held channels: hosts may still be ratcheting.
	// EffectiveAt is the ~estimate shown (set_at + the stable hold at the
	// MAXIMUM jitter, 1.25x) — each box's own clock and jitter govern,
	// exactly as BakedUntil is only ever an approximation, and this one errs
	// late on purpose (see assembleProduction).
	TurningOff  bool
	EffectiveAt time.Time
	SetAt       time.Time
	// Nudge: the app looks production-wired while bake is off. Detection
	// recommends; it never flips the flag.
	Nudge bool
	// Err is a flag object that exists but will not verify — shown, and
	// boxes treat it as production (they keep baking).
	Err string
}

// VersionView is one shipped release on the app page.
type VersionView struct {
	Version, Kind, BuiltAt string
	// Err degrades an unreadable manifest to one row's error text.
	Err string
	// Label is the manifest's own one-line summary (release versioning
	// spec, 2026-08-08) — "" for every release shipped before the field
	// existed, and for one whose manifest failed to read (Err is set
	// instead).
	Label string
	// Notes is the manifest's longer freeform changelog entry, alongside
	// Label — shown on the releases page inside a <details> so the table
	// stays scannable. Same "" rules as Label.
	Notes string
	// Tag is the tag name pointing at this release, if any. Versions itself
	// never reads ListTags — every caller that wants Tag populated joins
	// against tagByRelease's map itself (the CLI API's releases handler in
	// apiversion.go, and the console releases page in handleAppReleases).
	Tag string
	// JIT is the manifest's jit (`carlos ship --jit`, #405): every process
	// of this release runs without MemoryDenyWriteExecute. The releases API
	// row carries it only when true; the Releases tab shows it as a chip.
	JIT bool

	// The Releases tab's row state (releasesview.go, #1776), display only
	// and never on any wire: LiveOn names the channels serving this build,
	// Live is len(LiveOn) > 0, Previous marks a one-channel app's build
	// before the live one (the pointer's History[0], where Roll back lands),
	// Proposed a build a pending promote would make live, LabelRepeats a
	// Label that only restates the version, and Built is BuiltAt parsed
	// (zero when it does not parse).
	LiveOn       []string  `json:"-"`
	Live         bool      `json:"-"`
	Previous     bool      `json:"-"`
	Proposed     bool      `json:"-"`
	LabelRepeats bool      `json:"-"`
	Built        time.Time `json:"-"`
}

// TrashedAppView is one row of the Trash page: the app, who put it there,
// when, and the date the platform will destroy it on its own.
type TrashedAppView struct {
	App string
	// Actor is who trashed it, read from the BUCKET marker rather than the
	// row — the marker is where the deletion was actually recorded, and the
	// row only knows a timestamp. "" is missing information (an unreadable or
	// absent marker), rendered as the em-dash convention, never guessed at.
	Actor     string
	DeletedAt time.Time
	PurgesAt  time.Time
}

// TrashedApps folds an account's trashed rows together with what the bucket
// says about each one. Best effort by design: a marker that will not read
// costs this page an actor and nothing else, and the ROW's timestamp stands
// in for the marker's.
//
// The asymmetry with PurgeApp is deliberate. Reading a page is not
// destroying anything, so it may proceed on partial information; destruction
// re-reads the marker itself and refuses without one. A Trash page that went
// blank whenever the bucket hiccuped would hide the restore button at exactly
// the moment somebody needed it.
func TrashedApps(ctx context.Context, s release.Store, acct string, rows []TrashedApp) []TrashedAppView {
	out := make([]TrashedAppView, 0, len(rows))
	for _, row := range rows {
		v := TrashedAppView{App: row.App, DeletedAt: row.DeletedAt}
		if s != nil {
			switch tomb, err := release.ReadAppTombstone(ctx, s, acct, row.App); {
			case err != nil:
				log.Printf("console: trash marker %s/%s: %v", acct, row.App, err)
			case tomb != nil:
				// The marker's clock is the ONE clock this feature has: the
				// auto-purge pass destroys at the marker's DeletedAt +
				// TrashCooloff, so the date shown here must come from there
				// too or the page would promise a deadline nobody honours.
				v.Actor, v.DeletedAt = tomb.Actor, tomb.DeletedAt
			}
		}
		// One deadline, everywhere (temporary static sites spec §5): the
		// row's purge_after when the app was temporary at trash time, else
		// the marker's clock plus the 30-day cooloff.
		v.PurgesAt = effectivePurgeAt(v.DeletedAt.Unix(), row.PurgeAfter)
		out = append(out, v)
	}
	return out
}

// consoleRegistry lets requests and passes borrow a process-owned handle.
// Close is deliberately absent: closing it would break every later caller.
type consoleRegistry interface {
	Get(string) (*registry.Route, error)
	List() ([]registry.Route, error)
	ListAliases() ([]registry.RouteAlias, error)
	ListPaths() ([]registry.RoutePath, error)
	SetPlacement(string, string) error
	CreateFleet(registry.Fleet) (bool, error)
	DeleteEmptyManagedFleet(string, string) (bool, error)
	SetManagedFleetBucket(string, string, string) (bool, error)
	GetFleet(string) (*registry.Fleet, error)
	GetFleetContext(context.Context, string) (*registry.Fleet, error)
	ListFleets() ([]registry.Fleet, error)
	FleetOwners() (map[string]string, error)
	SetFleetSecretsKey(name, pub, fp, by string, at int64) error
	AddFleetBox(registry.FleetBox) error
	AddManagedFleetBox(registry.FleetBox, int64) error
	ListFleetBoxes(string) ([]registry.FleetBox, error)
	ListFleetBoxesContext(context.Context, string) ([]registry.FleetBox, error)
	SetFleetBoxToken(string, string, string) error
	SetFleetBoxTags(string, string, string) error
	SetFleetBoxStatus(string, string, string) error
	SetFleetBoxDraining(fleet, label string, since int64) (int64, error)
	ClearFleetBoxDraining(fleet, label string, since int64) (bool, error)
	MarkFleetBoxLabelled(fleet, label string, at int64) error
	PutForward(registry.Route) error

	// Linked deployments (§6.2): only the console's channel sync calls
	// PutLinkChannel (one writer).
	PutLinkChannel(registry.LinkChannel) (bool, error)
	RevokeLinkChannel(linkID string) (bool, error)
	LinkChannelAuth() (map[string]string, error)
	LinkOwners() (map[string]string, error)
	LinkSeen() (map[string]registry.LinkSeen, error)
	LinkForwards(linkID string) ([]registry.Route, error)
	DeleteLinkForward(host, linkID string) (bool, error)

	// The home side of a link (homelink.go): the link this deployment
	// holds and the apps it publishes through it.
	HomeLink() (*registry.HomeLink, error)
	PutHomeLink(registry.HomeLink) error
	SetHomeLinkUnlinkPending(id string, pending bool) error
	RotateHomeLinkKey(id, token string, pending bool) error
	ClearHomeLinkRotatePending(id string, gen uint64) (bool, error)
	DeleteHomeLink() error
	HomeLinkApps() ([]registry.HomeLinkApp, error)
	PutHomeLinkApp(registry.HomeLinkApp) error
	DeleteHomeLinkApp(name string) (bool, error)
}

var (
	regMu    sync.Mutex
	regCache = map[string]*registry.Registry{}
)

func openRegistry(path string) (consoleRegistry, error) {
	regMu.Lock()
	defer regMu.Unlock()
	if r, ok := regCache[path]; ok {
		return r, nil
	}
	r, err := registry.Open(path)
	if err != nil {
		return nil, err
	}
	regCache[path] = r
	return r, nil
}

// Assemble builds the view for the given (owned) apps: routes from the
// registry at regPath, channels from the release store s verified against
// pub, Domains rows with guidance targeting dns (the zero value = neither
// edge addresses nor a steering hostname known). Every app in apps gets an
// AppView, even an empty one; per-channel failures degrade to
// ChannelView.Err.
//
// remote, when not nil, adds a row for every instance record of the
// account's apps whose host has no row in the console box's registry
// (remoteinstances.go; page views pass Server.remoteSource). A host the
// registry has, under ANY account, gets no remote row: the local row is
// authoritative for its host (Status, Unit, Backing, Caps, the mismatch
// review), and a local row stamped to another account is the account
// review's business, not a reason to show a second row. A record that
// cannot be read costs that app its remote rows and nothing else. nil is
// the console box's registry alone.
func Assemble(ctx context.Context, regPath string, s release.Store, pub ed25519.PublicKey, acct string, apps []string, dns DNSTargets, remote *remoteRows) ([]AppView, error) {
	return assembleViews(ctx, regPath, acct, apps, dns, remote, func(app string) appFrame {
		return loadAppFrame(ctx, s, pub, acct, app)
	})
}

// assembleViews is Assemble with each app's release-store reads coming from
// frame: a fresh load for Assemble, the frame cache for a page view
// (Server.assembleApps).
func assembleViews(ctx context.Context, regPath, acct string, apps []string, dns DNSTargets, remote *remoteRows, frame func(app string) appFrame) ([]AppView, error) {
	reg, err := openRegistry(regPath)
	if err != nil {
		return nil, err
	}
	endDB := perf.SpanContext(ctx, "db")
	routes, err := reg.List()
	endDB()
	if err != nil {
		return nil, err
	}
	// Routes are scoped here, before any downstream view is assembled. App names
	// are account-local, so grouping by name first would mix legitimate sibling
	// apps and leak their host, environment, capability and health details into
	// one another's pages. Account-review candidates are derived separately by
	// the server, after it knows the viewer's memberships.
	byApp := map[string][]RouteView{}
	domainsByApp := map[string][]DomainView{}
	localHosts := make(map[string]bool, len(routes))
	for _, rt := range routes {
		localHosts[rt.Host] = true
		rtAcct := release.RouteAccount(rt)
		if rtAcct != acct {
			continue
		}
		ch := rt.Channel
		if ch == "" {
			ch = "stable" // registry contract: empty channel means stable
		}
		// The scoped guard described above: grants render only on rows the
		// viewing account owns. Fails closed — a route whose stamped account
		// disagrees with the account being viewed (the half-migrated state)
		// shows no grants rather than someone else's.
		capsFor := ""
		if rtAcct == acct {
			capsFor = humanizeCaps(rt.Caps)
		}
		// One RouteView and one DomainView per route, appended together:
		// AppView.Routes and AppView.Domains are PARALLEL slices, and
		// assembleOverview leans on that to account-filter domain rows
		// (DomainView carries no account of its own). Splitting these
		// appends apart breaks that join silently.
		rv := RouteView{
			Host: rt.Host, Kind: rt.Kind, Status: rt.Status,
			Version: rt.Version, Channel: ch, Hibernate: rt.Hibernate, // display: a resident reads as running, which is true
			Platform:    rt.Platform,
			Account:     rtAcct,
			Environment: rt.Environment,
			Caps:        capsFor,
			Unit:        rt.Unit, Backing: rt.Backing, Provisioned: rt.Provisioned, Replica: rt.Replica, SignIn: rt.SignIn != "", Gated: rt.Gated(),
			Restartable: release.Adoptable(rt),
			serving:     rt.ServingVersion,
		}
		if remote != nil && remote.labels {
			// The row's own label; addRemoteRows replaces it with the
			// record's, which also carries a move.
			rv.Region = regionlabel.ForRoute(rt, remote.home, remote.names)
		}
		byApp[rt.App] = append(byApp[rt.App], rv)
		domainsByApp[rt.App] = append(domainsByApp[rt.App], domainView(rt, dns))
	}
	now := time.Now()
	sorted := append([]string(nil), apps...)
	sort.Strings(sorted)
	var out []AppView
	seen := map[string]bool{}
	for _, app := range sorted {
		if app == "" || seen[app] {
			continue
		}
		seen[app] = true
		partial := false
		if remote != nil {
			byApp[app], domainsByApp[app], partial = addRemoteRows(remote, acct, app, localHosts, byApp[app], domainsByApp[app], dns)
		}
		f := frame(app)
		channels := assembleChannels(f, now)
		pv := assembleProduction(f, channels, byApp[app], now)
		if pv.Err == "" && !pv.On {
			// No production flag (or off): nothing bakes, so no estimate. An
			// Err keeps the estimate — boxes fail toward baking.
			for i := range channels {
				channels[i].BakedUntil = time.Time{}
			}
		}
		for i := range channels {
			if channels[i].FastTrack {
				channels[i].BakedUntil = time.Time{} // waived — nothing to wait out
			}
		}
		out = append(out, AppView{
			App:      app,
			Routes:   byApp[app], // List orders by host already
			Domains:  domainsByApp[app],
			Channels: channels,
			Canaries: assembleCanaries(channels, byApp[app]),
			// nil pipeline here, always: this Ladder is the legacy shape.
			// appPage (server.go) is where a single app's view gets
			// pipeline-aware (applyPipelineView), and rebuilds Ladder from
			// the corrected Channels once it has one.
			Ladder:      assembleLadder(channels, byApp[app], nil, now),
			Production:  pv,
			Pipeline:    f.Pipeline,
			PipelineErr: f.PipelineErr,
			partial:     partial,
			routeFleet:  fleetFromRoutes(routes, acct, app),
		})
	}
	return out, nil
}

// addRemoteRows appends a row for each of acct/app's records whose host the
// console box's registry does not have, keeping Routes and Domains parallel
// and in host order (assembleOverview joins them by index). partial says some
// record did not read, so a copy may be missing.
//
// The account check on each record is the tenant boundary and is made here
// again, not trusted to the reader: a record is acct's only when it sits
// under apps/<acct>/<app>/ AND says so (provision.GetRecord refuses one that
// disagrees with its own path; this refuses one a reader handed over from
// anywhere else).
func addRemoteRows(remote *remoteRows, acct, app string, localHosts map[string]bool, routes []RouteView, domains []DomainView, dns DNSTargets) (_ []RouteView, _ []DomainView, partial bool) {
	ownLocal := make(map[string]int, len(routes))
	for i, rt := range routes {
		ownLocal[rt.Host] = i
		// A provisioned row has a record by construction: until it is
		// read, its ownership start is unknown.
		routes[i].bounded = rt.Provisioned
	}
	facts := remote.facts(app)
	recs, err := remote.records(app)
	if err != nil {
		log.Printf("console: instance records %s/%s: %v", acct, app, err)
		partial = true
	}
	added := false
	for _, rec := range recs {
		if rec.Account != acct || rec.App != app || rec.Host == "" {
			continue
		}
		if localHosts[rec.Host] {
			// The host's row is the console box's own. Its record still
			// says when this owner came to have the hostname, which bounds
			// the row's metrics history: an earlier tenant of the same
			// hostname left samples under the same unit name.
			if i, ok := ownLocal[rec.Host]; ok {
				routes[i].since, routes[i].bounded = rec.CreatedAt, true
				// A record carrying a sign-in gate wins over a local row
				// not yet converged: another box may already enforce it,
				// so the row is shown by its record host (advertisesName).
				if rec.SignIn != nil {
					routes[i].SignIn = true
				}
				if recordGated(rec) {
					routes[i].Gated = true
				}
				routes[i].desired = desiredCopies(rec)
				if remote.labels {
					// The record says where the instance is, and carries
					// its move.
					routes[i].Region = regionlabel.ForRecord(rec, remote.home, remote.names)
					routes[i].Moving = regionlabel.MovePhrase(rec, remote.home, remote.names)
				}
			}
			continue
		}
		rv, dv := remoteRoute(rec, facts.host(rec), facts, acct, dns)
		if remote.labels {
			rv.Region = regionlabel.ForRecord(rec, remote.home, remote.names)
			rv.Moving = regionlabel.MovePhrase(rec, remote.home, remote.names)
		}
		routes = append(routes, rv)
		domains = append(domains, dv)
		added = true
	}
	if added {
		idx := make([]int, len(routes))
		for i := range idx {
			idx[i] = i
		}
		sort.SliceStable(idx, func(a, b int) bool { return routes[idx[a]].Host < routes[idx[b]].Host })
		r2 := make([]RouteView, len(routes))
		d2 := make([]DomainView, len(domains))
		for i, j := range idx {
			r2[i], d2[i] = routes[j], domains[j]
		}
		routes, domains = r2, d2
	}
	return routes, domains, partial
}

// assembleCanaries derives the canary list: every canary/* channel, with the
// hosts whose routes follow it.
func assembleCanaries(channels []ChannelView, routes []RouteView) []CanaryView {
	var out []CanaryView
	for _, ch := range channels {
		if !strings.HasPrefix(ch.Name, "canary/") {
			continue
		}
		cv := CanaryView{
			Name:       strings.TrimPrefix(ch.Name, "canary/"),
			Channel:    ch.Name,
			Version:    ch.Version,
			PromotedAt: ch.PromotedAt,
			Err:        ch.Err,
		}
		for _, rt := range routes {
			if rt.Channel == ch.Name && !isWorker(rt.Kind) {
				cv.Hosts = append(cv.Hosts, rt.Host)
			}
		}
		out = append(out, cv)
	}
	return out
}

// tagIndex folds an already-read tag list into a release version -> tag
// version map (release versioning spec, 2026-08-08) — the pure join, with
// no store read of its own. This is the ONE place the fold lives: a caller
// that already has a []release.Tag in hand (handleAppReleases, which reads
// tags once for both its Tags section and this map) calls this directly
// rather than re-listing just to build the same map tagByRelease below
// would.
func tagIndex(tags []release.Tag) map[string]string {
	m := make(map[string]string, len(tags))
	for _, t := range tags {
		m[t.Release] = t.Version
	}
	return m
}

// tagByRelease is tagIndex plus the read, for a caller with no tag slice of
// its own yet (apiversion.go's handleAPIReleasesList). Unlike a page
// render's usual degrade-and-continue posture, a listing failure here is
// RETURNED rather than swallowed into an empty map: an API caller that
// asked for tags and silently got none back would see a wrong 200 instead
// of the 502 a broken store deserves.
//
// Deliberately NOT called from assembleChannels: that builder is shared by
// every app-page tab and the account home page's whole app list, and a full
// ListTags sweep (one List, one GetTag per tag) thrown away by every
// caller except the releases tab would be a full tag-history read on every
// page view. handleAppReleases fills ChannelView.Tag itself, after Assemble
// returns, from the one read that render already needs.
func tagByRelease(ctx context.Context, s release.Store, acct, app string) (map[string]string, error) {
	tags, err := release.ListTags(ctx, s, acct, app)
	if err != nil {
		return nil, err
	}
	return tagIndex(tags), nil
}

// allChannels names the one row of a channel listing that could not be read:
// its error is every channel's (AppView.channel).
const allChannels = "(all)"

// assembleChannels turns the frame's channel pointers (the app's
// account-qualified channels, listed and resolved by loadAppFrame) into the
// view's rows. An app whose objects are still at the legacy unqualified keys
// lists as empty, exactly as the fleet sees it — the console showing
// channels the boxes cannot follow is the disagreement the retired
// read-fallback used to create.
func assembleChannels(f appFrame, now time.Time) []ChannelView {
	if f.ChannelsErr != "" {
		return []ChannelView{{Name: allChannels, Err: "listing channels: " + f.ChannelsErr}}
	}
	var out []ChannelView
	for _, fc := range f.Channels {
		name, p := fc.Name, fc.Pointer
		if fc.Err != "" || p == nil {
			out = append(out, ChannelView{Name: name, Err: fc.Err})
			continue
		}
		cv := ChannelView{
			Name: name, Version: p.Version, PromotedAt: p.PromotedAt,
			HasHistory: len(p.History) > 0,
			FastTrack:  p.FastTrack,
		}
		if len(p.History) > 0 {
			cv.Previous = p.History[0]
		}
		// The trail is newest first, but a rollback carries it forward
		// without appending: the entry that explains the CURRENT version is
		// the newest one naming it, not simply the newest one. No match — an
		// old pointer, or a version that arrived by rollback — leaves Actor
		// empty, which the page renders as "not recorded".
		for _, a := range p.Audit {
			if a.Version == p.Version {
				cv.Actor, cv.Hotfix = a.Actor, a.Hotfix
				break
			}
		}
		if len(p.Audit) > 0 {
			if a := p.Audit[0]; a.Version == p.Version && !a.At.IsZero() &&
				p.PromotedAt.Sub(a.At).Abs() <= promotedByWindow {
				cv.PromotedBy = a.Actor
			}
		}
		if hold := release.HoldFor(release.DefaultHolds, name); hold > 0 {
			if until := p.PromotedAt.Add(hold); now.Before(until) {
				cv.BakedUntil = until
			}
		}
		out = append(out, cv)
	}
	return out
}

// promotedByWindow is how close an audit entry's At must be to the
// pointer's PromotedAt to be the write that stamped it. The release package
// stamps both in the same call, moments apart (release.go, the audit entry
// just before signPointer); a rollback that follows a promote of the same
// build is minutes or more later in practice.
const promotedByWindow = time.Minute

// assembleProduction derives the console's view of the frame's production
// flag: on/off, the turning-off ratchet estimate, and the prod-wiring nudge.
func assembleProduction(f appFrame, channels []ChannelView, routes []RouteView, now time.Time) ProductionView {
	pv := ProductionView{}
	flag := f.Production
	switch {
	case f.ProductionErr != "":
		pv.Err = f.ProductionErr
		pv.On = true // what the boxes will do: fail toward baking
		return pv
	case flag != nil:
		pv.On = flag.Production
		pv.SetAt = flag.SetAt
	}
	held := false
	for _, cv := range channels {
		if cv.Err == "" && release.HoldFor(release.DefaultHolds, cv.Name) > 0 {
			held = true
			break
		}
	}
	if flag != nil && !flag.Production && held {
		// The estimate errs LATE, deliberately. A box ratchets from its OWN
		// first sighting of the off-flag, not from set_at, and it waits
		// hold*(1+jitter) with jitter in [0, 0.25) — so set_at + the bare hold
		// is the earliest any box could possibly honor it, and the console
		// would go on to claim "off — hosts adopt immediately" for up to
		// another 19 hours while the slowest boxes were still baking. Quoting
		// the maximum (1.25x) means the line is late rather than wrong; each
		// box's own clock still governs, as the wording says.
		hold := release.HoldFor(release.DefaultHolds, release.RungStable)
		if until := flag.SetAt.Add(time.Duration(float64(hold) * 1.25)); now.Before(until) {
			pv.TurningOff, pv.EffectiveAt = true, until
		}
	}
	if !pv.On {
		stableRoute := false
		for _, rt := range routes {
			if rung, ok := release.Rung(rt.Channel); ok && rung == release.RungStable {
				stableRoute = true
				break
			}
		}
		pv.Nudge = stableRoute || len(prodWiredCanaryHosts(routes)) > 0
	}
	return pv
}

// FleetView reads status/fleet.json off the console's release.Store handle
// and decodes it into status.Fleet — the exact shape internal/status's
// public page renders, so the operator view and the public page never
// disagree about what a field means. A snapshot that hasn't been published
// yet (no status-lease holder has run, or a brand-new deployment) is not an
// error: it returns a nil Fleet so the page can render its "no snapshots
// yet" empty state instead of a 500.
func FleetView(ctx context.Context, s release.Store) (*status.Fleet, error) {
	body, _, err := s.Get(ctx, "status/fleet.json")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var f status.Fleet
	if err := json.Unmarshal(body, &f); err != nil {
		return nil, err
	}
	return &f, nil
}

// HostRow is one box's PRIVATE detail line on the operator fleet page: the
// raw block status.Box carries and fleet.json deliberately never publishes
// (internal/status's package comment), plus whether the box is still
// reporting at all.
//
// Metrics is nil for a box that is STALE as well as for one that never
// reported any — suppression happens here, in the view model, not in the
// template. That is the point: an unreachable host's last happy numbers must
// never reach the page, and the only way to be sure of that is for the page
// to never be handed them. A template condition would be one careless
// {{if}}-rearrangement away from printing a dead box's memory as a current
// figure.
type HostRow struct {
	Label string
	// Name is the box's regional display name (status.Box.Name), or "".
	// Display only: rows sort and key by Label.
	Name   string
	Region string
	// Stale is status.BoxStale — the fleet's one staleness rule, measured
	// against status.SnapshotPeriod, so this table and the published boxes
	// table above it can never disagree about which host is dark.
	Stale bool
	// LastSeen is the snapshot's own GeneratedAt and Dark is how long ago that
	// was, pre-rendered ("1h2m"). Dark is set only for a stale row: it is the
	// one thing an unreachable host is allowed to say about itself.
	LastSeen time.Time
	Dark     string
	Metrics  *status.BoxMetrics
}

// HostRows reads every per-box snapshot (status.LoadBoxes — the same loader
// and the same skip-corrupt rule the public merge uses) and turns it into the
// operator page's private host table, sorted by label so the order is stable
// across refreshes.
//
// A nil store is not an error: a deployment configured without a bucket
// handle simply has no host detail to show, and the fleet page renders
// without the section rather than failing. Same posture for the caller on a
// read error — see handleBoxes.
func HostRows(ctx context.Context, s release.Store, now time.Time) ([]HostRow, error) {
	if s == nil {
		return nil, nil
	}
	boxes, err := status.LoadBoxes(ctx, s)
	if err != nil {
		return nil, err
	}
	return hostRowsFrom(boxes, now), nil
}

// hostRowsFrom is HostRows' table from boxes already read: a stale box's
// metrics dropped and its dark time set, sorted by label. The operator
// pages' reader (opHostRows) builds its rows here too.
func hostRowsFrom(boxes []status.Box, now time.Time) []HostRow {
	rows := make([]HostRow, 0, len(boxes))
	for _, b := range boxes {
		row := HostRow{
			Label:    b.Label,
			Name:     b.Name,
			Region:   b.Region,
			Stale:    status.BoxStale(b, now, status.SnapshotPeriod),
			LastSeen: b.GeneratedAt,
			Metrics:  b.Metrics,
		}
		if row.Stale {
			row.Dark = humanAge(now.Sub(b.GeneratedAt))
			row.Metrics = nil // an unreachable host shows no numbers at all
		}
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Label < rows[j].Label })
	return rows
}

// humanAge renders how long a box has been dark at the resolution an operator
// actually reads it at: minutes up to an hour, then hours and minutes, then
// days. Never seconds — a snapshot is only ever called stale after three
// missed five-minute ticks, so second-level precision would be false detail —
// and never a negative age: a box whose clock runs ahead of the console's
// reads as "0m", not as a time traveller.
func humanAge(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Hour:
		return strconv.Itoa(int(d.Minutes())) + "m"
	case d < 24*time.Hour:
		return strconv.Itoa(int(d.Hours())) + "h" + strconv.Itoa(int(d.Minutes())%60) + "m"
	default:
		return strconv.Itoa(int(d.Hours())/24) + "d" + strconv.Itoa(int(d.Hours())%24) + "h"
	}
}

// untilText renders a future horizon the way the cards speak: "~4h", never
// a timestamp. Past or zero is "now" — the wait is over, not unknown.
func untilText(t time.Time) string {
	if t.IsZero() || !t.After(time.Now()) {
		return "now"
	}
	return "~" + humanAge(time.Until(t))
}

// versionsCap bounds the app page's release list.
const versionsCap = 20

// tagsCap bounds the releases tab's Tags section the same way versionsCap
// bounds the table above it. release.ListTags is already semver-descending,
// so this is a plain slice truncate — the newest tagsCap tags, not an
// arbitrary subset.
const tagsCap = 20

// Versions lists an app's shipped releases — the distinct version dirs under
// apps/<app>/releases/ with each manifest's kind and build stamp — newest
// first by built_at (best effort: RFC3339 parses win, then version string),
// capped at versionsCap. Unreadable manifests degrade to a row error. It is
// VersionsPage's first page, so Overview and the API show exactly what the
// Releases tab's first page shows.
func Versions(ctx context.Context, s release.Store, acct, app string) ([]VersionView, error) {
	views, _, err := VersionsPage(ctx, s, acct, app, 1)
	return views, err
}

// VersionsPage is one page of Versions: page is 1-based, versionsCap rows a
// page, and more reports an older page.
//
// Manifests are read only for the page's at most versionsCap versions:
// release.VersionCandidatesPage ranks the listing by manifest mod time when
// the store carries stamps (both real stores do), and this fetches just that
// window, then sorts it by built_at — fetch-then-sort made this page O(every
// version ever shipped) in sequential bucket GETs, ~8s at 318 versions. Every
// page costs one listing plus at most versionsCap manifest GETs. A plain
// Store (test fakes only) still yields every version, fetched and sorted
// exactly as before, and the page is sliced from that.
func VersionsPage(ctx context.Context, s release.Store, acct, app string, page int) (views []VersionView, more bool, err error) {
	views, _, more, err = versionsPage(ctx, s, acct, app, page)
	return views, more, err
}

// versionsPage is VersionsPage plus newest: the names of page 1's versions,
// the Releases tab's canary choices, which must not change with ?page=.
// Ranked, they come from the same listing in its ranked order, with no
// manifest read; unranked (test fakes), from the sorted whole.
func versionsPage(ctx context.Context, s release.Store, acct, app string, page int) (views []VersionView, newest []string, more bool, err error) {
	page = max(page, 1)
	offset := (page - 1) * versionsCap
	cands, newest, more, ranked, err := release.VersionCandidatesWindow(ctx, s, acct, app, offset, versionsCap)
	if err != nil {
		return nil, nil, false, err
	}
	var out []VersionView
	for _, v := range cands {
		m, err := release.GetManifest(ctx, s, acct, app, v)
		if err != nil {
			out = append(out, VersionView{Version: v, Err: err.Error()})
			continue
		}
		out = append(out, VersionView{Version: v, Kind: m.Kind, BuiltAt: m.BuiltAt, Label: m.Label, Notes: m.Notes, JIT: m.JIT})
	}
	parse := func(s string) time.Time {
		t, _ := time.Parse(time.RFC3339, s)
		return t
	}
	sort.SliceStable(out, func(i, j int) bool {
		ti, tj := parse(out[i].BuiltAt), parse(out[j].BuiltAt)
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return out[i].Version > out[j].Version
	})
	if !ranked {
		// The unranked answer is every version: page the sorted whole.
		newest = nil
		for _, v := range out[:min(versionsCap, len(out))] {
			newest = append(newest, v.Version)
		}
		out = out[min(offset, len(out)):]
		if more = len(out) > versionsCap; more {
			out = out[:versionsCap]
		}
	}
	return out, newest, more, nil
}
