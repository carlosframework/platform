// Package edge is the deployment host's front door: TLS termination
// (autocert), a host→backend reverse proxy, and a live-reloading route table.
//
// Ported from Eleven's router.go (elevenmessenger/messenger: router.go;
// design in its docs/instance-router.md) — the identity-free shape: the
// atomically-swapped host→upstream map, the retrying unix dialer that masks
// instance restarts, autocert with the route table as HostPolicy, the
// registry fingerprint watcher, SIGHUP reload, the unknown-host fallback, and
// the hibernation-activator hook — with titogo internal/carlos/router.go's
// additions carried in: -dev (plain-HTTP mode, so multi-instance routing runs
// locally with no DNS/TLS) and the first-observed-fingerprint reload. Dropped
// on port: titogo's Stripe relay, auth/identity, root-domain platformIndex;
// Eleven's mesh (its wildcard DNS-01 certs were later ported back —
// wildcard.go). New here: TCP upstreams (Route.Addr) so whole-app tenants sit
// behind the edge without unix-socket support, and the static serving class
// stub (static.go).
package edge

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/http/httputil"
	"net/textproto"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"weak"

	"github.com/carlosframework/platform/internal/apperr"
	"github.com/carlosframework/platform/internal/clientip"
	"github.com/carlosframework/platform/internal/cliflag"
	"github.com/carlosframework/platform/internal/consolefleet"
	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/edgeproof"
	"github.com/carlosframework/platform/internal/edgerules"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/gate"
	"github.com/carlosframework/platform/internal/geo"
	"github.com/carlosframework/platform/internal/geoip"
	"github.com/carlosframework/platform/internal/lbhealth"
	"github.com/carlosframework/platform/internal/pageindex"
	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/ratelimit"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/reqrec"
	"github.com/carlosframework/platform/internal/signin"
	"github.com/carlosframework/platform/internal/tunnelclient"
	"golang.org/x/crypto/acme/autocert"
)

// Default cache sizing for EnableCache: 4096 entries is comfortably above a
// single box's route × Vary-variant count, and 1 MiB caps a single cached
// body well above a typical HTML page while still bounding worst-case memory
// (4096 * 1MiB = 4GiB ceiling, never actually reached in practice since most
// bodies are far smaller).
const (
	DefaultCacheMaxEntries   = 4096
	DefaultCacheMaxBodyBytes = 1 << 20 // 1 MiB
)

// DefaultCacheMaxTTL is the ceiling every cached entry's TTL is clamped to,
// however long the app's own s-maxage or max-age asks for. It is what makes spec decision
// 4 true — "a lost purge self-heals within a bounded window": without a
// ceiling, an app setting max-age=31536000 turns one dropped purge call into a
// permanently wrong page. Five minutes is short enough that a missed purge is
// a blip and long enough that a crawler sweep still rides the cache.
const DefaultCacheMaxTTL = 5 * time.Minute

// Activator is the hibernation seam (implemented by the activator package):
// given a hibernate-flagged instance route, it wakes (or joins an in-progress
// wake of) the backing process before letting the request through, and
// reports whether it wrote the response. nil = no hibernation, pure proxy.
type Activator interface {
	ServeHTTP(w http.ResponseWriter, r *http.Request, rt registry.Route, proxy http.Handler) bool
	RetireExcept(keep map[string]bool)
	// AdmitHeldLeg admits one upstream leg of an edge-held event stream, or
	// errors when the instance is not awake on a current generation. It
	// never starts a wake and the leg is never activity.
	AdmitHeldLeg(ctx context.Context, rt registry.Route) (HeldLeg, error)
	// HeldAdmissible reports whether AdmitHeldLeg would admit a leg for host
	// now, without waiting: the instance is awake and may take one. A held
	// stream reopens its leg only then; it is not a test of whether the
	// host is hibernate-managed.
	HeldAdmissible(host string) bool
	// SetHeldWakeHook installs the callback the activator calls when host
	// may have become admissible: a wake that something else started has
	// completed, a recovery hold released, a fence lifted. It only notifies
	// the held streams (Edge.HeldWake); it never wakes the host.
	SetHeldWakeHook(f func(host string))
}

// Edge terminates TLS (autocert) and reverse-proxies each configured host to
// its backend. The host→backend map is swapped atomically, so reloads and
// zero-downtime deploys never drop a live connection.
type Edge struct {
	shutdownStarted func(time.Time)
	// inherited is what the agent took from systemd at its entry
	// (WithInheritedListeners); nil: RunWithActivatorReady's own take.
	inherited *InheritedListeners
	// replicaConsole forwards fleet replica calls to the operator-configured
	// console endpoint (replicaConsoleAddrEnv); nil uses the accountless
	// console.service route. Set before serving.
	replicaConsole http.Handler
	// consoleFleet and consoleFleetProxy are the console's fleet socket
	// (hub console spec §6), used when replicaConsole is nil and root's
	// record says the console holds its directory alone. consoleFleetReason
	// is the last reason it was not used, so each is logged once;
	// lastReplicaCall is the last box call for the heartbeat.
	consoleFleet       consoleFleetSource
	consoleFleetProxy  http.Handler
	consoleFleetReason atomic.Pointer[string]
	lastReplicaCall    atomic.Pointer[ReplicaConsoleCall]
	haIngress          atomic.Pointer[haIngressLookup]
	haIngressBlocked   atomic.Pointer[map[string]bool]
	// ReplicaProbe is configured before the first syncReplicaProbes call.
	// Nil uses the private box landing over the existing tunnel transport.
	ReplicaProbe  func(context.Context, string, string) (replicas.Copy, error)
	replicaMu     sync.Mutex
	replicaProbes *replicaProber
	// replicaStopping (sticky, set by beginShutdown) and replicaSyncSeen
	// (syncReplicaProbes has synced its routes) decide whether a sample is
	// complete (ReplicaSampled). Both are guarded by replicaMu.
	replicaStopping bool
	replicaSyncSeen bool
	// retired: the hosts whose replica copy this box retired within the
	// grace (#511 R28, retiredcopy.go). Reload writes it; ServeHTTP reads it.
	retired retiredCopies

	demoTraffic      *demoTrafficState
	demoTrafficOnce  sync.Once
	demoBox          string
	demoReportOrigin string
	demoTermsURL     string
	demoAPIAlias     demoAPIAliasConfig
	demo             demo.Config
	demoNames        atomic.Pointer[map[string]bool] // includes marked routes refused by reload
	devbox           bool                            // installs front-door proxy hooks on every reload
	reg              *registry.Registry
	// hold is this Edge's local-upstream hold settings (localhold.go), set
	// before the startup Reload and read by it.
	hold      localHold
	upstreams atomic.Pointer[routeTable] // the routing snapshot (pathremote.go)
	// pathRows is the route_paths rows Reload reuses while unchanged.
	pathRows pathRowCache
	// act, when non-nil, is the hibernation activator: hibernate-flagged
	// instance routes stop being always-on backends and become on-demand
	// processes woken per request. Nil keeps the proxy-only behavior; with it
	// set, unflagged routes are still proxied straight (the flag is per host).
	admission HAAdmission
	act       Activator
	// managedProbe answers the hub's readiness probe on a managed box
	// (fleetprobe.go); nil everywhere else.
	managedProbe ManagedProbeResponder
	// fleetProbeSeen is the hub's memory of probe signatures already
	// taken, so a captured probe is not accepted twice (fleetprobe.go).
	fleetProbeSeen fleetProbeReplays
	// held is the edge-held event streams this edge holds (heldstream.go),
	// built in New with DefaultHeldConfig; SetHeldConfig replaces it before
	// serving.
	held *heldSet
	// gate is the password curtain (internal/gate) for routes whose row
	// carries a gate hash. Always constructed: the check is one string
	// compare on up.route.Gate for every ungated host, and the limiter it
	// carries is shared across the box's gated hosts.
	gate *gate.Gate
	// fallbackURL, when set, is where requests for unknown hosts are redirected
	// (e.g. the apex marketing site) instead of a bare 404 — a wildcard DNS
	// record then makes typo'd or retired subdomains land somewhere useful. Note
	// the limit: over HTTPS this only helps hosts that still HAVE a cert (e.g. a
	// removed instance); a never-served host fails the TLS handshake first,
	// because HostPolicy refuses to mint certs for unknown hosts (anything else
	// would let strangers burn the ACME rate limit). The :80 path always works.
	//
	// Hosts under a platform domain are the exception (pending.go, #174): they
	// get the 503 pending page, which reaches this URL only through its
	// script, after the retry window. curl, crawlers and no-JS clients see the
	// 503 and never the redirect.
	fallbackURL string
	// platformDomains and pendingBody are the "not here YET" answer
	// (pending.go, #174): an unknown host strictly under one of these gets a
	// 503 retry page instead of unknownHost's 404 or fallback redirect. Both
	// are set together by setPlatformDomains, at start; nil domains (every
	// test that builds an Edge with New, and a deployment with neither env
	// set) keep the old answer for every host.
	platformDomains []string
	pendingBody     []byte
	// staticParents is the static wildcard parents alone (pending.go's
	// pendingNudges): on a group member, the names whose pending answer may
	// still wake the home map's early look.
	staticParents []string
	// steeringHost is this deployment's DNS-steering hostname
	// (edge.<apps-domain>), or "" when the deployment does not steer — which
	// is every deployment today. Set once at construction from the
	// environment; see steeringprobe.go for why it is a serving concern at
	// all.
	steeringHost string
	// lbHealth is the load balancer health state (region HA spec 2 §6):
	// lbhealth.Default with CARLOS_REGION_HA on, nil and inert with it
	// off. Set once in New.
	lbHealth *lbhealth.State
	// probing is set while a serving-path probe (servingPathLive) is
	// waiting on a lock, so a wedged lock costs one goroutine, not one a
	// tick.
	probing atomic.Bool
	// hubArmed is Reload's hub test (HubArmed on a box whose tunnels are
	// enabled), stored by every Reload: on the hub a fleet-arm row skips
	// the box's own tenant admission (fleetArmAdmitted).
	hubArmed atomic.Bool
	// demoMoved is independent of live routes and retains only verified notices.
	demoMoved atomic.Pointer[map[string]democlaim.Moved]
	// appsDomain is the platform apps domain (PLATFORM_APPS_DOMAIN,
	// normalized), read once in New; cookieLogged is the set of route hosts
	// whose cookie rewrite has been logged. Both serve cookiescope.go. ""
	// disables the rewrite, which is every test Edge and every deployment
	// without an apps domain.
	appsDomain   string
	cookieLogged sync.Map // route host → true
	// Static serving config (EnableStatic): the deployment store the site
	// tars are fetched from, the release pubkey channel pointers must verify
	// against, and the on-box cache the trees are extracted into. staticStore
	// nil = static serving not configured; static routes answer 404 (the
	// route can still exist and mint its cert before the config lands).
	staticStore    release.Store
	staticPub      ed25519.PublicKey
	staticCacheDir string
	// signinLists is what sign-in admission reads the accounts' revocation
	// lists through (signin.go): with none, a sign-in target admits nobody.
	signinLists signinListsHolder
	// signinMirror is the revocation-list mirror EnableStatic builds and
	// installs as signinLists (signin_mirror.go); signinMirrorStop ends its
	// worker (tests). signinClock, when set, is the clock sign-in admission,
	// its legs and the mirror judge on (SetSigninClock); nil is time.Now.
	signinMirror     *SigninMirror
	signinMirrorStop func()
	signinClock      atomic.Pointer[func() time.Time]
	// localStaticRoot, when set (WithLocalStatic), is the directory static
	// routes are served from instead of staticStore. See localstatic.go.
	localStaticRoot string
	// staticLock is this process's shared hold on the static cache
	// (sweepStaticCache): an edge sweeps only when it is alone. staticTrees
	// is the process's record of that cache (static_trees.go).
	staticLock    *os.File
	staticTrees   *staticTrees
	staticRecheck time.Duration
	// staticLive is each static channel's handler (its account, app and
	// channel), which a reload reuses: a rebuilt one would serve nothing
	// until it had read the bucket again, and drop a download in progress.
	// Weak, so a channel with no route left lets its handler go. Guarded by
	// reloadMu; EnableStatic and SetStaticRecheck, before Reload, clear it.
	staticLive map[[3]string]weak.Pointer[staticSite]
	// staticRatchet is #253's ratchet for static pointer reads: marks under
	// <dataDir>/pointer-digests, root's under /opt read too.
	staticRatchet *release.DigestRatchet
	// usageMeter, when non-nil, is where ServeHTTP records the request/byte
	// count of every route it serves (see EnableUsage). Atomic because it is
	// armed by the agent role after Edge construction, mirroring how
	// tunnelLoop attaches via the ready hook — serving may already be
	// underway.
	usageMeter atomic.Pointer[UsageMeter]
	// errSink, when set, receives edge-observed errors (an upstream 5xx)
	// — spec 2026-09-07 §3.2. Nil disables emission; nothing else changes.
	errSink atomic.Pointer[errorSinkRef]
	// analyticsMeter, when set, receives one observation per completed
	// response for an app whose analytics are switched on (analytics.go,
	// spec 2026-09-07 §3.3), and analyticsOn is that switch map keyed
	// sqid+"/"+app. Both are atomic for the same reason usageMeter is: the
	// agent role arms the meter after construction, and the telemetry pass
	// replaces the switch map while serving is underway. Nil meter or nil
	// map = the edge observes nothing, which is every `carlos edge` box and
	// every app nobody has switched on.
	analyticsMeter atomic.Pointer[analyticsMeterRef]
	analyticsOn    atomic.Pointer[map[string]bool]
	// protectRecordOnly is the record-only switch map (guard.go), keyed as
	// analyticsOn is and replaced by the same pass. Nil = no app is record
	// only, which is every box until the pass first runs.
	protectRecordOnly atomic.Pointer[map[string]bool]
	// requestRecords, when set, receives every response the observer defer
	// sees and every protection-rule match (reqrecords.go). Atomic like
	// analyticsMeter, so it can be wired after construction while serving
	// is underway. Nil = no request records, which is every box until it is
	// wired.
	requestRecords atomic.Pointer[requestRecorderRef]
	// geo is the GeoIP reader every request's lookup goes through (geoip
	// spec §5.4); never nil after New, empty until a database is installed.
	// geoLookup is what decideGeo calls: geo.Lookup in production, a spy in
	// tests (loopback test traffic is never Locatable). geoMirror fills geo
	// when this edge has a deployment store and is not a tunnel client;
	// geoMode is what the heartbeat reports (mirror | tunnel | none).
	geo             *geo.Swappable
	geoLookup       func(net.IP) geo.Snapshot
	geoMirror       *geoMirror
	geoMode         string
	geoTunnelClient bool
	// tunnels, when non-nil, is the reverse-channel hub (tunnel.go): remote
	// hosts register on its reserved hostname and routes with Tunnel set are
	// proxied over the channel they name. nil = tunnel serving not configured
	// on this box: a route's Tunnel binding is then ignored and it falls back
	// to its socket/addr, or goes unserved if it has neither — the same
	// nil-means-disabled convention as act/cache/staticStore.
	tunnels *TunnelHub
	// warm is the fleet warm-up (fleetwarm.go, hub HA spec §3.4): from
	// the moment this edge starts serving, fleet requests with no channel
	// or no live copy are held for one instead of refused. Made by newEdge
	// and handed to the hub (EnableTunnels) and the replica prober.
	warm *fleetWarm
	// door, when non-nil, is the fleet store door (storedoor.go): the five
	// release.Store operations served over HTTPS under /store/ on the SAME
	// reserved hostname the hub answers on, so a fleet box needs no AWS
	// credentials on the deployment bucket. It exists only when BOTH halves
	// it needs are configured — the hub (its only credential source) and the
	// deployment store (EnableStatic's handle, reused, never a second
	// client) — so armStoreDoor is called from both EnableXxx, whichever
	// lands second. nil = /store/ falls through to the hub's own 404, the
	// same nil-means-disabled convention as act/cache/staticStore.
	door *storeDoor
	// fleetAccounts is the reload-time fleet→account-sqid snapshot the door's
	// ACL is derived from, refreshed on the SAME pass that feeds the hub's
	// dynamic auth table (Reload, below) so a box's credentials and its
	// tenancy can never come from two different reads of the registry.
	// Atomic: written by Reload while requests are being served. Fleet
	// owners only: a link's ID is never a fleet here, so no link credential
	// can resolve to a tenancy at the door.
	fleetAccounts atomic.Pointer[map[string]string]
	// cache, when non-nil, answers cacheable GET/HEAD requests without ever
	// invoking the hibernation activator or the backend — the mitigation
	// this whole feature exists for. nil disables caching entirely.
	cache *Cache
	// logN counts occurrences per throttle key so logThrottled can rate-limit
	// a repeating complaint. Two callers today: Carlos-Purge complaints, which
	// are driven by app responses on the request hot path and would otherwise
	// be one journal line per request, and Reload's unparseable-health line,
	// which repeats on every reload for as long as the bad row exists. Lazily
	// created under logMu.
	logMu sync.Mutex
	logN  map[string]int
	// reloadHooks (OnReload) run after every successful route swap: the
	// wildcard manager recomputes its parent set from them and the cert warm
	// looks for new hosts (#386). Copy-on-write behind an atomic pointer
	// because registration happens in RunWithActivator after Watch may
	// already be reloading.
	reloadHooks atomic.Pointer[[]func()]
	// probers owns the health-probe goroutines for multi-upstream addr routes
	// (prober.go) and the live set multiProxy picks from. Created in New,
	// BEFORE the startup Reload — Reload calls Sync on it unconditionally and
	// a nil *proberSet panics by design, so a construction path that skipped
	// this would be a wiring bug that fails loudly rather than a fleet that
	// quietly 503s. Never stopped in production (the edge lives as long as the
	// process); tests Stop it so probe goroutines don't outlive them.
	probers *proberSet
	// assets, when non-nil, is the armed edge asset cache (assetcatch.go):
	// the disk store, the home's own catch and the fill coalescer. Nil (a box
	// without CARLOS_ASSET_CACHE=1) keeps every request on today's path.
	// Stored by EnableAssetCache (assetarm.go) from the agent's ready hook,
	// which runs while the tunnel loop may already be serving, hence the
	// atomic. Once armed it is never set back to nil.
	assets atomic.Pointer[assetState]
	// images, when non-nil, is armed image resizing (imagearm.go): nil keeps
	// every request under /.carlos/img/ on today's path. Set once, by
	// EnableImageResize, and never changed after.
	images     atomic.Pointer[imageState]
	imagesOnce sync.Once
	// edgeRules, when non-nil, arms app edge rules (edgerules.go, #1689):
	// Reload loads app_edge_rules into each upstream, and ServeHTTP enforces
	// them and holds a route whose app has no row. Stored by EnableEdgeRules
	// from the agent's ready hook; never set back to nil.
	edgeRules atomic.Pointer[edgeRulesArm]
	// reloadOwed is set when a reload fails on an armed edge and cleared by
	// the next successful one (noteReloadDone); Watch reloads on its next
	// tick while it is set, even with the fingerprint unchanged.
	reloadOwed atomic.Bool
	// pages, when non-nil, is the home box's page index (pagecache.go),
	// stored by EnablePageCache. Nil serves no page and stores none; the
	// page diagnostics still run.
	pages atomic.Pointer[pageindex.Index]
	// pageRoutes is every row the last successful Reload read from the
	// registry, before it left out sidecars, rows that are not ready and
	// every other row it does not serve; pageRoutesRead says one has. The
	// page cache's reload hook (applyPageRoutes) judges a departure from it,
	// never from the live table. Both are guarded by reloadMu.
	pageRoutes     []registry.Route
	pageRoutesRead bool
	// pageHookOnce registers applyPageRoutes with OnReload once, however
	// often EnablePageCache runs.
	pageHookOnce sync.Once
	// pageOpening is set while the page cache is configured but its index
	// is not open (SetPageCacheOpening): every instance stays off the LRU.
	pageOpening atomic.Bool
	// preBind times the steps before the public bind and holds their
	// shared deadline (prebind.go).
	preBind preBindClock
	// onServing is what OnServing registered before the listeners served;
	// serving says they do. Both guarded by servingMu.
	servingMu sync.Mutex
	serving   bool
	onServing []func()
	// stopping is set when the graceful shutdown begins (beginShutdown),
	// under handoffMu, which ArmUnlessStopping holds across its handoff.
	handoffMu sync.Mutex
	stopping  bool
	// stopped is closed when stopping is set (shutdownBegun), made on
	// first ask. Under handoffMu.
	stopped chan struct{}
	// holdsStop is closed, and holdsReleased set, at the end of
	// beginShutdown (holdsDone): the local holds' signal, after every
	// shutdown refusal is in place. holdsReleased is under handoffMu.
	holdsStop     atomic.Pointer[chan struct{}]
	holdsReleased bool
	// holdWaiting, when set (tests), is called once per request when one
	// of its local holds first waits.
	holdWaiting func()
	// gzipOn is the CARLOS_EDGE_GZIP kill switch, read once in New. When
	// false, ServeHTTP never constructs a gzipWriter and the writer stack is
	// byte-for-byte what it was before compression existed (compress.go).
	gzipOn bool
	// guard is CARLOS_EDGE_PROTECT, read once in New: what the edge does
	// with a request matching a hard or probe rule (guard.go). By default
	// each rule's own mode: from catalogue version 2 the hard tier blocks
	// and the probe tier watches; the probe-burst rule blocks (#491).
	guard guardMode
	// guardMint is mintRef, bound once in New: a method value taken per
	// request would allocate for every guarded request, and most never
	// mint a code.
	guardMint func(reqrec.Tier, string) string
	// burst is the probe-burst limiter (burst.go): not-founds counted per
	// app and client in the observer defer, and the box-wide cool-downs the
	// guard checks catalogue requests against.
	burst *burstLimiter
	// notices carries this box's trips to the other platform edges and
	// applies theirs here (burst_notice.go). Created in New.
	notices *burstNotices
	// issuer, when set, gates certificate ISSUANCE on this box holding the
	// deployment's housekeeper lease (certsync.go). It arrives through
	// WithIssuerGate because internal/host imports this package and never the
	// reverse. nil = ungated, which is `carlos edge` without the agent and
	// every single-box deployment's behaviour to date: mint as always.
	// Serving is never gated by it.
	issuer IssuerGate
	// contends reports whether this box takes part in the issuer election
	// at all (WithIssuerContender) — the cert backfill's eligibility, a
	// coarser question than the gate above answers. nil = does not contend.
	contends func() bool
	// box is this box's own label — the SAME derivation its edges file is
	// published under (internal/host's metricsBoxLabel), handed down through
	// WithBoxLabel for the reason the issuer gate is: that package imports
	// this one and never the reverse. It is what the home map excludes its own
	// hosts by; "" (bare `carlos edge`) leaves the map offering nothing.
	box string
	// changeWatch resolves the process's change-index watch (#336), handed
	// down through WithChangeWatch. The cert mirror and the home map call it
	// on every poll. nil, or a nil watch, keeps both on today's full reads.
	departureTick func(context.Context, DepartureView)
	changeWatch   func() *release.ChangeWatch
	// homes, when non-nil, is the mirror of control/edges/ plus the mesh keys
	// (homemap.go): who homes a host this box does not serve, and what proves
	// an inbound hop. Atomic because it is armed in RunWithActivatorReady after
	// construction, and read on the request path while that is happening.
	homes atomic.Pointer[homeMap]
	// peerDrained is the hook a fold runs when it first sees a peer's file
	// say ha_drained (hadrain.go, SetPeerDrainedHook).
	peerDrained atomic.Pointer[func(string)]
	// peerUndrained is the hook a fold runs when a peer it noted drained
	// no longer says so (SetPeerUndrainedHook).
	peerUndrained atomic.Pointer[func(string)]
	// conns is the planned-handover connection drain (hadrainconns.go,
	// region HA §25.4 step 4): every request ServeHTTP serves, counted.
	conns connDrain
	// plain tracks :80's requests for the fixed box's ingress drain only
	// (ingressdrain.go); §25's connection drain never touches it.
	plain connDrain
	// proxy is the PROXY protocol v2 ingress (proxyingress.go): nil unless
	// CARLOS_INGRESS_PROXY_SOURCES armed it at start.
	proxy atomic.Pointer[proxyIngress]
	// certs is the certificate mirror newCertMirror built, which control
	// requests choose their TLS name from (hadrain.go).
	certs atomic.Pointer[certMirror]
	// backhaulTransports caches the outbound TLS transport of each backhaul
	// target, keyed by the home box's EIP — see backhaulTransport. Bounded by
	// the number of BOXES in the deployment, never by hostnames: a catch-all
	// row in another box's edges file makes every subdomain under it a
	// backhaul target, and keying per host would let a stranger's stream of
	// invented hostnames grow this map without limit.
	backhaulTransports sync.Map
	// takeTransports is the take requests' own transports, per dial
	// address (hatake.go).
	takeTransports  sync.Map
	backhaulHolders backhaulHolderCache
	// backhaulHolds counts the requests held through a refused backhaul
	// destination (backhaul_hold.go).
	backhaulHolds backhaulHolds
	// forwardTransports is the same for region HA forwards (forwardha.go),
	// keyed by the holder's dial address: their own cache, with their own
	// 2 s connect bound, so backhaulTo's transports never change.
	forwardTransports sync.Map
	// backhaulInflight counts the hops currently in flight toward each home
	// box — the containment half of the egress ruling (backhaulAcquire).
	// Keyed by BOX for the same reason backhaulTransports is keyed by EIP: a
	// catch-all row in another box's edges file makes every invented
	// subdomain a backhaul target, so a per-host key would let a stranger
	// grow this map without limit. Bounded by the deployment's box count.
	backhaulInflight sync.Map // box → *atomic.Int64
	// backhaulShares counts, per destination box, the slots each client
	// holds, for the fair share in backhaulAcquire. Keyed by box for the
	// reason backhaulInflight is; each Shares bounds its own client keys.
	backhaulShares sync.Map // box → *ratelimit.Shares
	// backhaulStreamInflight and backhaulStreamShares are the same pair for
	// the stream pool: the slots upgrade requests (WebSockets) take, held
	// for the life of the socket (backhaulAcquireStream). Keyed by box for
	// the same reason.
	backhaulStreamInflight sync.Map // box → *atomic.Int64
	backhaulStreamShares   sync.Map // box → *ratelimit.Shares
	// backhaulShed counts the hops backhaulAdmit refused, by kind, since
	// this edge started (BackhaulSheds).
	backhaulShed struct{ requests, streams, fairShare atomic.Uint64 }
	// bodyReads counts, per client, the request bodies this edge is still
	// waiting on (readBoundedBody), built on first use. Its own Shares, not
	// a box's: the wait happens before any hop is admitted.
	bodyReadsOnce sync.Once
	bodyReads     *ratelimit.Shares
	// The edge-local door (door.go, #175 P7). doorPath and doorAddr come from
	// WithEdgeDoor: the socket to listen on ("" = no door, the default) and
	// the box's public address, which every door request presents as its
	// own. doorKeys is the signed door-key mirror armDoor builds; nil admits
	// nothing. closeDoor, set once the door is open, shuts it and removes the
	// socket. All four are written before the door listens and never after.
	doorPath  string
	doorAddr  string
	doorKeys  *doorKeyMirror
	closeDoor func()
	// doorLookup finds doorAddr once the edge serves (WithEdgeDoorLookup,
	// armDoorAfterServing); nil when the address was given. doorBackoff is
	// the wait after the n-th failed lookup (nil: doorLookupBackoff). With a
	// lookup, doorAddr, doorKeys and closeDoor are written by the arming
	// goroutine before the door listens; closeDoor under handoffMu.
	doorLookup  func() string
	doorBackoff func(int) time.Duration
	// orders holds every ACME order until the cert mirror's first pass
	// (ordergate.go); nil (open) without a cert mirror.
	orders *orderGate
	// gens is the activator's generation view (zero-downtime spec §7.2),
	// set in New only when the activator implements GenSource AND its
	// switch is on; genPools is the edge's per-generation-socket idle
	// pools, retired through gens.OnGenRetired. Both nil with the switch off
	// (CARLOS_SWAP unset), and then nothing below reads them: managed
	// routes get unixProxy(t.Socket) and the row's version, as before.
	gens     GenSource
	genPools *GenPools
	// The per-instance rate limit (ratelimit.go, #358). rateMode is
	// CARLOS_RATE_LIMIT, read once in New. rateLimiter holds every
	// instance's buckets and in-flight slots, keyed by route host, in memory
	// only: a restart refills them, which both do within seconds anyway.
	// rateCeiling is the plan ceiling hook (SetRateCeilingFor), atomic
	// because the agent arms it after construction; nil is no ceiling.
	rateMode    RateMode
	rateLimiter *ratelimit.Limiter
	rateCeiling atomic.Pointer[func(registry.Route) ratelimit.Ceiling]
	// planThrottle, planLimiter and upgrades are the plan throttle (plans
	// 4c, planthrottle.go): the hook, the per-account buckets, and each
	// account's open upgraded connections, closable when it is throttled.
	planThrottle atomic.Pointer[func(registry.Route) (plans.Throttle, bool)]
	planGoverned atomic.Pointer[func(registry.Route) bool]
	// planDisabled is the turned-off hook (plans 4d, plandisabled.go).
	planDisabled atomic.Pointer[func(registry.Route, string) bool]
	planLimiter  *ratelimit.Limiter
	upgradesMu   sync.Mutex
	upgrades     map[string]map[*int]context.CancelFunc
	// open is the hub's registry of upgraded streams over its tunnels
	// (upgrades.go, #471): reservations by host and counts per channel
	// connection. Its lock is never held with upgradesMu.
	open openUpgrades
	// reloadMu makes Reloads run one at a time (#471 spec §4.6.1): Reload
	// takes it first and holds it to return, through its registry reads,
	// SetLinkAuth (the link credentials, applied as soon as they are read,
	// before every other read), the build, SetDynamicAuth, the swap and the
	// sweep of open upgrades.
	// So maps are published in the order their registry reads were made.
	// It is the outermost lock: request serving and upgrade admission never
	// take it, and nothing holding openUpgrades.mu or TunnelHub.mu waits
	// for it.
	reloadMu sync.Mutex
	// hooks, reloadSeq and watchTick are test seams, nil and unused in
	// production: Reload's and Watch's hooks at fixed points (reloadHooks),
	// the counter that numbers each Reload for them, and a tick channel
	// that stands in for Watch's 2 s ticker.
	hooks     *reloadHooks
	reloadSeq atomic.Uint64
	watchTick <-chan time.Time
	// pageMarkSeen is a test seam, nil in production: responseModifier
	// hands it each response once takePageMark has read it, so a test can
	// see which proxied requests carried a page mark holder.
	pageMarkSeen func(*http.Response)
}

// reloadHooks are Reload's and Watch's test hooks (#471 spec §8.2 case
// 18). Edge.hooks is nil in production, so none runs. Each Reload numbers
// itself and passes its id. enter runs before Reload takes reloadMu;
// afterRead after its last registry read, and an error from it is returned
// as the Reload's, before anything else is applied (the link credentials
// already are: SetLinkAuth runs at the top of Reload, before every other
// read, so a revocation never waits on the rest); beforePublish just
// before the swap, and an error from it is returned before the swap (by
// then SetDynamicAuth has run too); afterPublish
// after the swap and afterSweep after the sweep. Errors from enter,
// afterPublish and afterSweep are ignored: nothing may come between a
// swap and its sweep. Watch calls beforeRecord and afterRecord around
// recording a fingerprint as handled.
//
// The type shares its name with Edge's OnReload field; they are unrelated.
type reloadHooks struct {
	enter, afterRead, beforePublish, afterPublish, afterSweep func(id uint64) error
	beforeRecord, afterRecord                                 func(fp string)
}

// RunOption configures the Edge that Run/RunWithActivator* builds, before it
// serves anything. Variadic rather than another positional parameter: the
// composing caller (internal/host's agent role) hands host-owned state DOWN
// into this package, and every existing call site keeps compiling unchanged.
type RunOption func(*Edge)

// WithIssuerGate hands the edge the deployment's certificate-issuer gate —
// the housekeeper's, in the agent role. Without it the edge issues exactly
// as it always has. See IssuerGate (certsync.go).
func WithIssuerGate(g IssuerGate) RunOption { return func(e *Edge) { e.issuer = g } }

// WithIssuerContender tells the edge whether this box CONTENDS in the
// deployment's issuer election at all — a different question from holding
// it right now (the gate above answers that, moment to moment). The cert
// backfill (certsync.go, #318) is allowed exactly on contenders: an
// agent-run box whose housekeeper mode is "never" (a fleet box grandfathered
// with the bucket env) carries a gate func that can never be held, and its
// disk holds a customer's certs — not this deployment's to replicate. nil —
// no agent handed one down — reads as "does not contend".
func WithIssuerContender(c func() bool) RunOption { return func(e *Edge) { e.contends = c } }

// WithBoxLabel hands the edge this box's own label, the one its edges file is
// published under (internal/host's metricsBoxLabel — the same call the edges
// publisher makes, so the two can never disagree about which file is ours).
// Without it the home map excludes nothing and therefore offers nothing: an
// edge that cannot recognise its own hosts must not hand out dial targets.
// See homemap.go.
func WithBoxLabel(label string) RunOption {
	return func(e *Edge) { e.box = label; setAnswerBox(label) }
}

// WithChangeWatch hands the edge the agent's change-index watch (#336) as a
// function, called on every cert-mirror and home-map poll. A function and
// not the watch itself, because the agent may arm its watch after the edge
// has started (armChangeIndex runs on a goroutine on some boxes), and an
// edge holding a nil captured at start would stay disarmed for the life of
// the process. One watch per process, the agent's: the edge never arms one
// of its own, so CARLOS_CHANGE_INDEX and the fleet-box exclusion stay
// decided in one place. The function, or the watch it returns, nil keeps
// both loops on today's full reads.
func WithChangeWatch(w func() *release.ChangeWatch) RunOption {
	return func(e *Edge) { e.changeWatch = w }
}

// WithEdgeDoor asks for the edge-local door (door.go, #175 P7) on the unix
// socket at path, presenting publicAddr, the box's public address, as the
// address of every door request. The door opens once the home map and the
// door-key mirror are armed, and only with a deployment store, a release
// public key and a public address; otherwise the edge logs why it is off.
func WithEdgeDoor(path, publicAddr string) RunOption {
	return func(e *Edge) { e.doorPath, e.doorAddr = path, publicAddr }
}

// WithEdgeDoorLookup is WithEdgeDoor with the public address found by
// lookup once the edge serves, not before the bind (#1734): off EC2, or
// with IMDS slow, the lookup can block for its whole timeout. lookup
// answers "" (or anything that is not a public address) when it cannot
// tell; it is asked again, with backoff, until it can.
func WithEdgeDoorLookup(path string, lookup func() string) RunOption {
	return func(e *Edge) { e.doorPath, e.doorLookup = path, lookup }
}

// upstream is one served host: the handler for its backend, plus — when the
// activator manages it — the route itself, so a request can trigger the wake.
type upstream struct {
	regionalClaim    registry.RegionalDomain
	regionalConflict bool
	demoAPIProxy     http.Handler
	proxy            http.Handler
	route            registry.Route
	// hibernating marks an activator-managed instance: the edge itself knows
	// whether its process is live (it's the edge's child), so "dead backend"
	// detection is the activator's state table, not a failed dial.
	hibernating bool
	// viaTunnel marks a host THIS box proxies over a reverse channel (a
	// Tunnel-backed or fleet-placed route with a hub to carry it). It is the
	// build-time decision, not the row's columns: the fleet box that serves
	// the app carries the same fleet placement on its row and serves it from
	// the socket, and must file what it sees (emitEdgeError).
	viaTunnel bool
	// handoff is an ArmReplica entry's replaced forward row, while it is
	// still authoritative (replicaHandoff, R23); nil otherwise. Reload
	// reads it from the map it replaces to carry it to the next.
	handoff *replicaHandoff
	// alias marks an entry mapped in from route_aliases: it shares the
	// primary's proxy/route/hibernating verbatim (so hibernation wakes the
	// primary's actEntry and #152's per-primary prober state applies), and
	// the flag exists so wildcard parent derivation (currentHosts) never
	// treats a customer hostname as a platform host.
	alias bool
	// platformAlias marks a platform alias resolved to its instance's entry
	// (platformalias.go). It is an alias like the above, but its own host is
	// a platform host, so currentHosts keeps it in the wildcard parent set.
	platformAlias bool
	// staticApex marks a platform alias folded from a minted static row
	// (#1760: a gated static app's apex served with its owner's entry). On
	// main that row was its own entry, a real route, so the regional fold
	// still treats it as one: a regional name colliding with it is denied.
	staticApex bool
	// paths, when non-nil, splits this hostname's traffic by leading URL
	// segment: a bare first segment ("paulca") mapped to the HOSTNAME of the
	// route that serves it, resolved against the same live map at request
	// time. Nil for every host that does not use prefix routing, which is
	// every host on the platform until a claim publishes a map — the nil
	// check in pathMatch is the entire cost this feature imposes on
	// everyone else.
	//
	// Hostnames rather than resolved upstreams, deliberately: an upstream
	// captured here would be a stale copy of the target's entry the moment
	// the target's route changed within the same map build.
	paths map[string]string
	// front, on a case 3 path target only (selectAcross: a front this box
	// does not serve), names the front route it was checked against. Never
	// set in the map; nil on every other selection.
	front *frontMark
	// refusedUnder, on a one-label catch-all entry ("*.<parent>") only, names
	// the hosts directly under parent that Reload refused (refusedHosts):
	// lookupIn never resolves one of them through this catch-all. Nil on
	// every other entry, and on a catch-all with no refused host under it.
	refusedUnder map[string]bool
	// genManaged marks an activator-managed instance proxied through
	// appSocketProxy (generations on). Its cacheable responses are stored
	// only when tagged with the generation that served them (cache.go).
	genManaged bool
	// rate is the instance owner's rate-limit settings from the row's
	// rate_limit column, parsed once per reload (parseRateSettings). An alias
	// copies it with the rest of the primary's entry.
	rate ratelimit.Settings
	// regional marks an entry built from a regional_domains row (#447,
	// regional.go): regionalServe (the bound target's entry, no path map) or
	// regionalDeny (zero route, nil proxy). regionalGate decides on it before
	// any arm can leave the box. regionalKey is the row's host, the bounded
	// key the gate logs under.
	regional    regionalMode
	regionalKey string
	// localBackend marks an entry whose backend is on this box: a Unix
	// socket (ArmSocket) or an instance the activator starts here. Set by
	// Reload; never set on an entry served through a tunnel. The only entries
	// a link pin may select (selectUpstream).
	localBackend bool
	// tenancy is what this host is served under when it goes through a
	// tunnel (upgrades.go): set by Reload for ArmForward, ArmFleet,
	// ArmReplica, ArmLink and ArmTunnel, zero for every other arm, copied by the alias folds with
	// the rest of the entry. An open upgrade stays only while the current
	// map still serves its host with the tenancy it was admitted under.
	tenancy tenancy
	// rules is the route's app's compiled edge rules (edgerules.go, #1689)
	// and rulesPending says an armed edge has no row for that app yet. Set
	// by Reload only when edge rules are armed, on every route with an app
	// but a status route; both zero otherwise. The alias, path and regional
	// folds copy them with the rest of the entry, so a request is always
	// checked against the rules of the app that serves it. rulesUnconfirmed
	// says the app's row is unconfirmed: enforced, never held (#1689 R3).
	rules                          *edgerules.Matcher
	rulesPending, rulesUnconfirmed bool
}

// New builds an Edge over reg and performs the startup reload. act may be nil
// (no hibernation).
func New(reg *registry.Registry, act Activator) (*Edge, error) {
	return newEdge(reg, act, defaultLocalHold())
}

// newEdge is New with the local-upstream hold settings given, so a test can
// shorten or turn off a hold on its own Edge without touching a global.
func newEdge(reg *registry.Registry, act Activator, hold localHold) (*Edge, error) {
	demoAPI, err := parseDemoAPIAliasConfig(os.Getenv)
	if err != nil {
		return nil, err
	}
	e := &Edge{demoAPIAlias: demoAPI, demoReportOrigin: os.Getenv("CARLOS_DEMO_CONSOLE_URL"), demoTermsURL: demoTermsURLFromEnv(os.Getenv), demo: demoEdgeConfig(), reg: reg, act: act, hold: hold, gate: gate.New(), probers: newProberSet(hold), gzipOn: gzipEnabled(), guard: guardModeFromEnv(os.Getenv), steeringHost: steeringProbeHostFromEnv(), appsDomain: appsDomainFromEnv(),
		lbHealth: lbHealthFromEnv(os.Getenv, act), rateMode: rateModeFromEnv(), rateLimiter: ratelimit.NewLimiter(time.Now, 100_000),
		planLimiter: ratelimit.NewLimiter(time.Now, 100_000), burst: newBurstLimiter(time.Now), notices: newBurstNotices(),
		held: newHeldSet(DefaultHeldConfig), warm: newFleetWarm(time.Now)}
	e.geo = geo.NewSwappable()
	e.geoLookup = e.geo.Lookup
	e.withConsoleFleet(productionConsoleFleet())
	e.guardMint = e.mintRef
	// Generations (zero-downtime spec §7.2), before the startup Reload so
	// its first table build already proxies through them.
	if gs, ok := act.(GenSource); ok && gs.GenerationsOn() {
		e.gens, e.genPools = gs, NewGenPools()
		gs.OnGenRetired(e.genPools.Retire)
	}
	// The activator refuses a request it fails before any app read for a
	// copy this edge retired (#511 R28 review round 2), so it is handed
	// the edge's retired-copy check before the first Reload.
	if rs, ok := act.(interface{ SetRetiringCopy(func(string) bool) }); ok {
		rs.SetRetiringCopy(e.retired.retiring)
	}
	if err := e.Reload(); err != nil {
		return nil, err
	}
	return e, nil
}

// EnableStatic turns on the static serving class: routes with Kind=="static"
// resolve their app's channel pointer against store (verified with pub) and
// serve the extracted tree from cacheDir. Call Reload afterwards so existing
// static routes pick up real handlers; without EnableStatic they 404.
//
// Its background reads (the static cache's sweep, the release follow and the
// sign-in revocation mirror) start once the edge serves, not before. An edge
// the caller serves from its own HTTP server must say so with MarkServing,
// or they never start.
//
// Kind=="status" routes (statusHandlerFor, status.go) share this same store
// handle rather than getting their own EnableXxx entry point: it's the same
// deployment bucket, just a fixed unsigned three-key menu (status/index.html,
// status/fleet.json, status/status.css — see internal/status's PublishFleet)
// instead of a signed, versioned app tree. pub and cacheDir are meaningless
// to the status class (no signature to verify, nothing to extract to disk),
// so it only ever reads e.staticStore off this call.
func (e *Edge) EnableStatic(store release.Store, pub ed25519.PublicKey, cacheDir string) {
	e.staticStore = store
	e.staticPub = pub
	e.staticCacheDir = cacheDir
	e.staticRecheck = staticRecheck
	// The sign-in revocation mirror (spec §6.3), running from when the edge
	// serves, for the process's life: a sign-in target admits nobody on an
	// edge without it.
	e.startSigninMirror(store, pub)
	e.staticLive = nil
	// Before any static handler exists: the cache's lock, held shared for
	// the process's life, and whether this is the only edge using it
	// (static_sweep_unix.go). The startup sweep's enumeration and set-aside
	// of old trees run once the edge serves (#1734), then again after every
	// swap and every hour, for the process's life.
	if cacheDir != "" && e.staticTrees == nil {
		e.staticTrees = openStaticCache(cacheDir)
		e.staticLock = e.staticTrees.lock
		trees := e.staticTrees
		e.OnServing(func() { trees.run(staticSweepEvery, staticSweepSettle) })
		// Like the sweep, for the life of the process.
		e.OnServing(func() { e.followStaticMoves(context.Background(), staticFollowEvery, staticPollAge) })
	}
	e.armStoreDoor()
}

// EnableCache wires a response cache into the edge. Called once at startup
// (RunWithActivator or Run); nil is a valid no-op, matching the package's
// existing nil-means-disabled convention for Activator.
func (e *Edge) EnableCache(cache *Cache) {
	e.cache = cache
	// The control socket is handed the Cache, not the Edge: this is how its
	// purges reach the page index (purgeBridge).
	if cache != nil {
		cache.setBridge(e)
	}
	// The generation guard (spec §7.2), only with generations on: e.gens is
	// nil otherwise and the cache stays untagged, exactly as before.
	if cache != nil && e.gens != nil {
		cache.SetGenerations(e.gens.CacheGen)
	}
}

// EnableTunnels wires the reverse-channel hub in: the edge answers hub.Host()
// itself (registration) and routes with Tunnel set proxy over their named
// channel. Call before Reload, same contract as EnableStatic — without a
// Reload afterwards, tunnel routes stay skipped from the last table build.
// It also gives the hub this edge (hub.edge), whose registry of open
// upgrades the hub's transport reserves in (#471 spec §4.6.2): a hub never
// passed to EnableTunnels refuses every upgrade.
//
// Enabling a hub also marks every link disconnected in the registry
// (ResetLinkSeen, linked deployments spec §5.4): no link connection
// outlives the process that held it, and this hub records its own from here
// (TunnelHub.watchLink).
func (e *Edge) EnableTunnels(hub *TunnelHub) {
	e.tunnels = hub
	if hub != nil {
		hub.edge = e
		hub.warm = e.warm
		if e.reg != nil {
			if err := e.reg.ResetLinkSeen(); err != nil {
				log.Printf("edge: reset link connection records: %v", err)
			}
		}
	}
	e.armStoreDoor()
}

// EnableUsage arms per-route request/byte metering. Called by the agent
// role after construction (mirroring how tunnelLoop attaches via the ready
// hook); the bare `carlos edge` role never calls it, so pure-proxy edges
// meter nothing. Safe to call after serving has started (atomic).
func (e *Edge) EnableUsage(m *UsageMeter) { e.usageMeter.Store(m) }

// ErrorSink is where the edge files an error it observed on the serving
// path. apperr.Sink satisfies it; the interface lives here so this package
// depends on the contract, not the buffer.
type ErrorSink interface {
	Add(acct, app string, r apperr.Record)
}

type errorSinkRef struct{ ErrorSink }

// EnableErrors wires the error sink in. Called once at startup by the
// agent; nil is a valid no-op.
func (e *Edge) EnableErrors(s ErrorSink) {
	if s == nil {
		e.errSink.Store(nil)
		return
	}
	e.errSink.Store(&errorSinkRef{s})
}

// emitEdgeError files one edge-observed 5xx for rt. The path is sanitised
// (query and token segments off) before it goes on the record. A 502, 503
// or 504 is filed under Availability (apperr/availability.go): named and
// so fingerprinted by status and cause, never by path, with the path kept
// only as the occurrence's sample. cause is what a proxy ErrorHandler
// noted; none means the upstream wrote the status itself. A failure whose
// client had already gone is not filed at all.
//
// When this box proxied the request over a reverse channel (viaTunnel),
// the upstream is not the app: it is another box's edge (the agent's, the
// only tunnel client), which files what it observes serving the app —
// including deciding NOT to file a wake 503 its activator answered
// (MarkAnswered). So this box files only what it noted itself, the hop
// failing; a status that merely passed through would be the same failure
// filed twice, and a 502/503 labelled "the app answered it itself" when the
// app never saw the request. The box at the far end serves the same route
// from its socket (viaTunnel false) and files everything as usual.
func (e *Edge) emitEdgeError(rt registry.Route, viaTunnel bool, r *http.Request, status int, cause string) {
	ref := e.errSink.Load()
	if ref == nil || e.demoUnrecorded(rt, r) || cause == causeClientGone || (viaTunnel && cause == "") {
		return
	}
	path := apperr.SanitizePath(r.URL.Path)
	rec := apperr.Record{
		Host:    rt.Host,
		Source:  apperr.SourceEdge,
		Kind:    apperr.KindHTTP,
		Name:    fmt.Sprintf("%d %s %s", status, r.Method, path),
		Path:    path,
		Status:  status,
		Release: rt.Version,
	}
	if apperr.UnavailableStatus(status) {
		if cause == "" {
			cause = apperr.CauseUpstream
		}
		rec.Kind, rec.Cause, rec.Name = apperr.KindUnavailable, cause, apperr.AvailabilityName(status, cause)
	}
	ref.Add(release.RouteAccount(rt), rt.App, rec)
}

// proxyCause classifies why a proxy could not get an answer for r. The
// client's own context is checked before the error itself: a client that
// left surfaces as a canceled dial or read whatever the instance was doing.
// Leaving soon after asking is the client's business and is not filed;
// leaving after clientGoneGrace means the instance kept it waiting, and is.
func proxyCause(r *http.Request, err error) string {
	if r.Context().Err() != nil {
		if waited(r) >= clientGoneGrace {
			return apperr.CauseAbandoned
		}
		return causeClientGone
	}
	var ne net.Error
	switch {
	case errors.Is(err, syscall.ECONNREFUSED), errors.Is(err, syscall.ENOENT):
		return apperr.CauseRefused
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return apperr.CauseTimeout
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF),
		errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE):
		return apperr.CauseReset
	}
	return apperr.CauseProxy
}

// tunnelCause is proxyCause for a proxy whose far side is a fleet box's
// tunnel: every failure but the client's own leaving is the hop's, not
// the instance's.
func tunnelCause(r *http.Request, err error) string {
	if c := proxyCause(r, err); c == causeClientGone || c == apperr.CauseAbandoned {
		return c
	}
	return apperr.CauseTunnel
}

// defaultProxyError is httputil.ReverseProxy's own default ErrorHandler —
// the same log line, the same bare 502 — plus the cause note, for the
// proxies that had no handler of their own.
func defaultProxyError(classify func(*http.Request, error) string) func(http.ResponseWriter, *http.Request, error) {
	return func(w http.ResponseWriter, r *http.Request, err error) {
		noteCause(r, classify(r, err))
		log.Printf("http: proxy error: %v", err)
		// A local hold the edge's shutdown ended (#1388): answered now, not
		// at the hold's 13 s deadline, which outlasted the drain's bound.
		if errors.Is(err, errShutdownHold) {
			var nr *appNotReachedError
			if errors.As(err, &nr) {
				// Proven never delivered (appDelivery): safe to send
				// elsewhere or to ask the client to try again.
				if RefuseBeforeApp(r, false) {
					return
				}
				answerWithoutBody(w, r, func() { AdmissionUnavailableResponse(w, r) })
				return
			}
			// Delivery not proven (a redial after a pooled connection may
			// follow bytes the app read): today's 502, only sooner, and
			// never offered to another copy (#1943).
			answerWithoutBody(w, r, func() { w.WriteHeader(http.StatusBadGateway) })
			return
		}
		w.WriteHeader(http.StatusBadGateway)
	}
}

// armStoreDoor builds (or clears) the fleet store door from whatever is
// configured now. Called from both EnableStatic and EnableTunnels because the
// door needs one thing from each and the two are wired in either order at
// startup (enableStaticFromEnv runs first today, but a caller composing an
// Edge by hand — every test does — must not have to know that). A deployment
// with no release pubkey configured therefore has no store handle and so no
// door: /store/ then reaches the hub, which 404s it, byte-identically.
func (e *Edge) armStoreDoor() {
	if e.tunnels == nil || e.staticStore == nil {
		e.door = nil
		return
	}
	e.door = &storeDoor{hub: e.tunnels, store: e.staticStore, fleetAccount: e.fleetAccount}
}

// fleetAccount resolves an authenticated fleet name to its owning account's
// sqid from the last reload's snapshot. A fleet the snapshot does not carry
// (created since the last reload, or deleted) has no tenancy, so the door
// answers it nothing — the same convergence bound as its channel credentials,
// which come from the same pass.
func (e *Edge) fleetAccount(fleet string) (string, bool) {
	m := e.fleetAccounts.Load()
	if m == nil {
		return "", false
	}
	sqid, ok := (*m)[fleet]
	if !ok || sqid == "" {
		return "", false
	}
	return sqid, true
}

// SetStaticRecheck tunes how long a static route trusts a resolved channel
// pointer before re-reading it (default 60s; 0 = every request). Call after
// EnableStatic and before Reload; handlers built on the next reload use it.
func (e *Edge) SetStaticRecheck(d time.Duration) { e.staticRecheck, e.staticLive = d, nil }

// LargestStaticTree is the byte count of the largest extracted static tree
// this edge keeps on disk, 0 when it serves none. The disk alert leaves
// room for two more above the cold-wake floor (internal/host).
func (e *Edge) LargestStaticTree() int64 { return e.staticTrees.Largest() }

// staticHandlerFor builds the handler for one static route: the real serving
// class when EnableStatic has configured it, else the pre-config 404 (the
// route exists — and its cert can be minted — before the bytes can flow).
func (e *Edge) staticHandlerFor(rt registry.Route) http.Handler {
	// Devbox mode (localstatic.go): a local spool answers every static route,
	// with no store, key or cache directory involved.
	if e.localStaticRoot != "" {
		return newLocalStaticHandler(rt, e.localStaticRoot)
	}
	if e.staticStore == nil || len(e.staticPub) == 0 || rt.App == "" {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "static serving not configured", http.StatusNotFound)
		})
	}
	h := newStaticHandler(rt, e.staticStore, e.staticPub, e.staticCacheDir)
	ss, ok := h.(*staticSite)
	if !ok {
		return h
	}
	key := [3]string{ss.acct, ss.app, ss.channel}
	if live := e.staticLive[key].Value(); live != nil {
		live.recheckNow()
		return live
	}
	ss.recheck = e.staticRecheck
	ss.ratchet = e.staticRatchet
	ss.trees = e.staticTrees
	ss.watch = e.staticWatch
	e.staticTrees.register(ss)
	if e.staticLive == nil {
		e.staticLive = map[[3]string]weak.Pointer[staticSite]{}
	}
	if len(e.staticLive)%64 == 63 {
		maps.DeleteFunc(e.staticLive, func(_ [3]string, w weak.Pointer[staticSite]) bool { return w.Value() == nil })
	}
	e.staticLive[key] = weak.Make(ss)
	return ss
}

// statusHandlerFor builds the handler for one status route: the real
// bucket-backed handler (status.go) once EnableStatic has wired a store, else
// the pre-config 404 — same cert-first shape as staticHandlerFor, so a
// status route's cert can be minted before the store config lands.
func (e *Edge) statusHandlerFor(rt registry.Route) http.Handler {
	if e.staticStore == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "status serving not configured", http.StatusNotFound)
		})
	}
	return newStatusHandler(e.staticStore)
}

// fleetChannelSets is Reload's first registry read with tunnels on: the
// fleet channel credentials (FleetChannelAuth) merged with the well-formed
// link channels, and, read right after them, FleetChannelsHeld (managed
// fleets 2c-lite Task 1): the managed boxes the unlabelled fallback skips,
// installed with the credentials in one SetFleetAuth. Either read failing
// fails the reload, as before.
func (e *Edge) fleetChannelSets(linkAuth map[string]string) (map[string]string, map[string]int64, error) {
	fleetAuth, err := e.reg.FleetChannelAuth()
	if err != nil {
		return nil, nil, err
	}
	held, err := e.reg.FleetChannelsHeld()
	if err != nil {
		return nil, nil, err
	}
	channelAuth := make(map[string]string, len(fleetAuth)+len(linkAuth))
	maps.Copy(channelAuth, fleetAuth)
	for name, hash := range linkAuth {
		// Only a well-formed link channel name, which no fleet name
		// can collide with (its ':' is outside the fleet alphabet).
		if _, ok := registry.LinkOfChannel(name); ok {
			channelAuth[name] = hash
		}
	}
	return channelAuth, held, nil
}

// Reload rebuilds the host→backend map from the registry and swaps it in
// atomically. Safe to call while serving.
//
// Reloads run one at a time, under e.reloadMu (#471 spec §4.6.1), so each
// reads the registry after the previous one published and maps are
// published in the order they were read. Every caller (New, EnableStatic,
// enableTunnelsFromEnv, Watch, SIGHUP, the agent's layout pass) takes the
// lock by calling Reload. Right after the swap, sweepUpgrades closes every
// open upgrade the new map no longer serves for its tenancy.
func (e *Edge) Reload() (err error) {
	var id uint64
	if h := e.hooks; h != nil {
		id = e.reloadSeq.Add(1)
		if h.enter != nil {
			_ = h.enter(id)
		}
	}
	e.reloadMu.Lock()
	defer e.reloadMu.Unlock()
	// A failed reload on an armed edge owes one that Watch makes on its next
	// tick, whatever the fingerprint (edgerules.go); a successful one pays it.
	defer func() { e.noteReloadDone(err) }()
	e.loadDemoMoved()
	// Link credentials first, and applied at once (SetLinkAuth): a link's
	// revocation or rotation (linked deployments spec §5.3, §6.2) closes
	// the home connection on the old hash and refuses it as soon as this
	// read succeeds, never behind the rest of the reload, whose later
	// failure would otherwise keep it connected and served until a reload
	// completes. Admitting a new hash early is harmless: a connection
	// carries only what the map, published below, routes to it. The same
	// read is merged into the whole set further down.
	var linkAuth map[string]string
	if e.tunnels != nil {
		var err error
		if linkAuth, err = e.reg.LinkChannelAuth(); err != nil {
			return err
		}
		e.tunnels.SetLinkAuth(linkAuth)
	}
	routes, err := e.reg.List()
	if err != nil {
		return err
	}
	m := make(map[string]upstream, len(routes))
	// prevMap is the map this reload replaces: only Reload publishes, under
	// reloadMu, so it is the one requests are being served from. A replica
	// set's handoff (R23) is judged against the host's entry in it.
	prevMap := e.current()
	// The hosts the activator should manage after this reload — feeds both the
	// per-upstream gate and the retire pass below.
	managed := make(map[string]bool)
	// The probing jobs this reload's route set implies — one entry per addr
	// route that carries a health config, fed to proberSet.Sync below. Hosts
	// absent from it have their probers stopped, exactly as RetireExcept
	// retires activator children for hosts absent from `managed`.
	probeSpecs := make(map[string]probeSpec)
	var replicaRoutes []registry.Route
	// Fleet channel auth and the fleets table, read BEFORE the routes loop
	// (fleet public routes spec §4.4): the loop's fleet arm asks
	// FleetServeEligible, which needs each fleet's owning account. Both are
	// registry-backed, so they refresh on the SAME poll that rebuilds routes:
	// Task 1's Fingerprint moves on every fleet mutation (including token
	// rotation), and the edge's existing 2s Watch->Reload loop (below, Watch)
	// is the whole convergence bound for a rotated or detached box. No hub
	// configured (e.tunnels == nil, the vast majority of boxes today) means no
	// fleet channels either: same nil-means-disabled convention as
	// act/cache/staticStore. Errors here abort the WHOLE reload (routes
	// included), matching e.reg.List() above: a transient registry read
	// failure must leave both tables exactly as they were, not blank out
	// fleet auth while routes move on. Both are applied after the loop and
	// the folds, at the point they always were.
	//
	// The store door's tenancy map comes from the SAME pass: a box's
	// credentials and the account its reads are scoped to must never come
	// from two different reads of the registry. FleetOwners (ListFleets)
	// goes over a fresh connection (like FleetChannelAuth), so a fleet the
	// console created moments ago is visible here rather than stuck behind a
	// stale WAL snapshot on the long-lived handle. The same map is the
	// owners map the eligibility rule reads, folded as the hub's forward
	// phase folds it.
	//
	// hub is the one hub test (HubArmed, shared with the agent's bindings
	// pass and the edges-file writer) on a box whose tunnels are enabled.
	//
	// Links (linked deployments spec §6.2) ride the same pass: each active
	// link's channel hash (LinkChannelAuth, read and applied at the top of
	// the reload) is merged into the set the hub authenticates by, so the
	// swap below keeps it, and its owner (LinkOwners) is what the verdict
	// judges a link-placed forward row by. Link owners never enter the door's
	// fleet snapshot.
	var channelAuth map[string]string
	// heldChannels (managed fleets 2c-lite Task 1) is FleetChannelsHeld,
	// read right after FleetChannelAuth and installed with it in one
	// SetFleetAuth: the managed boxes the unlabelled fallback skips.
	var heldChannels map[string]int64
	var owners ForwardOwners
	hub := false
	// verdict is FleetArmVerdict over this listing, the one decision the
	// edges-file writer and the alias pass also make: every host the fleet
	// arm refuses (an ineligible forward row, a forward row that is not
	// ready, a fleet-placed row FleetServeEligible refused, a platform alias
	// of a refused source). A refusal is not just a missing entry: the loop
	// builds none, the alias fold folds nothing onto one, and after every
	// fold refusedHosts takes each name out of the map and out of its
	// catch-all, so no attached hostname, regional row or "*.<parent>"
	// fallback of another route serves the refused name.
	if e.tunnels != nil {
		if channelAuth, heldChannels, err = e.fleetChannelSets(linkAuth); err != nil {
			return err
		}
		owners.Fleets, err = e.reg.FleetOwners()
		if err != nil {
			return err
		}
		owners.Links, err = e.reg.LinkOwners()
		if err != nil {
			return err
		}
		hub = HubArmed(os.Getenv)
	}
	e.hubArmed.Store(hub)
	verdict := FleetArmVerdict(routes, owners, hub, e.tunnels != nil)
	// App edge rules (edgerules.go, #1689), read only when armed: each
	// route's upstream below takes its app's rules, or is pending when its
	// app has no row. A failed read aborts the reload like every other
	// registry read here, so the old map, rules included, keeps serving.
	// Unarmed, rulesByApp stays nil and no upstream carries rules.
	rulesArm := e.edgeRules.Load()
	var rulesByApp map[string]loadedRules
	rulesPending := map[edgeRulesPair]bool{}
	if rulesArm != nil {
		rows, err := e.reg.ListEdgeRules()
		if err != nil {
			return err
		}
		rulesByApp = loadEdgeRules(rows)
	}
	for _, t := range routes {
		// A sidecar is a member that serves nothing: it binds no socket, and
		// nothing — inside the box or outside it — may ever dial it. Refused
		// here on KIND, as the first act of the loop and ahead of every other
		// check, rather than left to fall through the dispatch switch for want
		// of a Socket/Addr/Tunnel.
		//
		// That omission is not a guarantee. The fleet arm below binds on
		// placement alone (`isFleetPlaced && e.tunnels != nil`, no kind, no
		// backend column), and a provisioned Eleven sidecar IS fleet-placed
		// (region "fleet/<name>") — so the row this feature creates reaches a
		// working internet-facing proxy by shape. This refusal is the
		// structural guarantee that survives a future arm, column or
		// placement finding the row: no map entry, so no proxy; and no map
		// entry means Allowed says no, so no ACME issuance either.
		if t.IsSidecar() || !e.demoRouteOK(t.Host, t) {
			continue
		}
		// Only serve ready routes: a 'creating'/'failed' entry has no working
		// backend, so proxying it would just stall → 502 — AND, since Allowed
		// is the autocert HostPolicy, serving it would burn an ACME issuance
		// on a host that can't answer yet.
		if t.Status != "ready" {
			continue
		}
		if why, refused := verdict.Refused[t.Host]; refused {
			e.logThrottled("fleet-refused "+t.Host, fmt.Sprintf("route %s is not served: %s", t.Host, why))
			continue
		}
		var proxy http.Handler
		// viaTunnel: this host's bytes leave the box over a reverse channel,
		// which is what disqualifies it from hibernation below.
		viaTunnel := false
		// genManaged: an activator-managed instance reached through its
		// current generation (appSocketProxy), generations on only.
		genManaged := false
		// ten: the tenancy of a host served through a tunnel (upgrades.go),
		// from the same value that picks the arm's destination below.
		var ten tenancy
		// handoff: an ArmReplica entry's replaced forward row (R23).
		var handoff *replicaHandoff
		// replicaP: an ArmReplica entry's replica proxy, whose transport
		// and error handler its body admission waits and refuses with.
		var replicaP *httputil.ReverseProxy
		// served is the fleet arm's answer for this row (FleetArmVerdict's
		// Arm): the fleet cases below take their fleet from it, and nothing
		// else reaches a fleet's tunnel. The arm itself is DispatchArm, the
		// one statement of this switch's order, which FleetArmVerdict also
		// asks to know which rows have an entry before the platform-alias
		// fold below (its Served, the destination after that fold, is what
		// the console's held-host reason FPR-C08 reads).
		served, viaFleet := verdict.Arm[t.Host]
		arm := DispatchArm(t, viaFleet, e.tunnels != nil)
		switch arm {
		// Sets select only live assigned copies, before legacy fleet fallback.
		case ArmReplica:
			prober := e.replicaProberForRouting()
			prevUp, had := prevMap[t.Host]
			handoff = replicaHandoffFor(t, served, prevUp, had, prober)
			p := replicaProxy(t.Host, served.Fleet, prober, e.tunnels)
			p.Transport.(*replicaTransport).handoff = handoff
			p.Transport.(*replicaTransport).warm = e.warm
			p.ModifyResponse = classifyMoveStreams(e.boxResponseModifier(t))
			proxy, viaTunnel, replicaP = p, true, p
			ten = tenancy{Arm: ArmReplica, Account: served.Account, App: served.App, Fleet: served.Fleet}
			replicaRoutes = append(replicaRoutes, t)
		// A forward row (fleet public routes spec §4.2) is the hub's row for
		// an app placed on a fleet: it runs nothing here, and the only way it
		// is ever served is through its fleet's tunnel. FIRST, ahead of the
		// Tunnel, socket and addr arms, so a forward row that carries a stray
		// backend column can never reach one of them: an eligible row takes
		// fleetProxy, an ineligible one was refused above (verdict) and gets
		// no map entry (so Allowed is false and no certificate is ordered for
		// it) and never falls through. Eligibility is FleetServeEligible, the
		// one rule: the hub only, inert, on a fleet in this box's fleets
		// table, its raw account the fleet's owner. An admitted forward row
		// is always in Arm; one that is not is ArmNone, never another arm.
		case ArmForward:
			box, authoritative := fleetBoxOf(t)
			p := fleetProxy(served.Fleet, box, authoritative, e.tunnels, e.warm)
			p.ModifyResponse = classifyMoveStreams(e.boxResponseModifier(t))
			proxy = p
			viaTunnel = true
			ten = tenancy{Arm: ArmForward, Account: served.Account, App: served.App, Fleet: served.Fleet}
		// A link-placed forward row (linked deployments spec §6.2) is the
		// hub's row for an app published from a home deployment: like a
		// fleet forward row it runs nothing here and is served only down
		// its link's own channel, "link:<id>/home", whose home is told which
		// publication the request is for (Carlos-Link-App, the app's name
		// here). Eligibility is the same verdict: the hub only, inert, the
		// row's raw account the link's owner. The link comes from Arm, the
		// verdict's answer, and nothing else reaches a link's channel.
		case ArmLink:
			p := linkProxy(served.Link, served.App, e.tunnels)
			p.ModifyResponse = classifyMoveStreams(e.boxResponseModifier(t))
			proxy = p
			viaTunnel = true
			ten = tenancy{Arm: ArmLink, Account: served.Account, App: served.App, Link: served.Link}
		// Both reverse proxies get the Carlos-Purge response hook
		// (purge_header.go): the app declares its own cache invalidations on
		// the response it is already returning, and the edge applies them and
		// strips the header before any client sees it. The hook closes over e
		// rather than e.cache, because EnableCache runs AFTER New's startup
		// Reload — capturing e.cache here would capture nil and the channel
		// would be permanently inert.
		//
		// The whole ROUTE goes in, not just its host: Carlos-Purge-Host lets a
		// response redirect its declaration at a sibling route, and the edge
		// validates that against this route's App and Account. Those two are
		// captured (the tenancy the edge resolved this request to); the sibling
		// lookup is not — it re-reads e.current() per response, so a route
		// added after this proxy was built still validates.
		//
		// Static and status routes get no hook: their responses are the
		// edge's own, built from bucket bytes by static.go/status.go, with no
		// upstream in a position to declare anything.
		//
		// The tunnel case comes FIRST, ahead of socket/addr, because a route
		// can carry both: `carlos route -tunnel` is a narrow UPDATE that does
		// not clear socket/addr, so an operator moving a local app onto a
		// remote host leaves the old column set — and the binding they just
		// typed is the one they meant. It is guarded on e.tunnels rather than
		// skipping unconditionally so that an edge with no hub configured
		// keeps serving such a route from its old socket/addr (degrade to the
		// previous backend, never take the host off the air); a tunnel-only
		// route on such an edge matches nothing and falls to
		// `default: continue`, un-served and un-certed, until the hub lands.
		//
		// That degrade path only covers a HUB-LESS edge (e.tunnels == nil).
		// A hub-configured edge whose client set doesn't (yet) include this
		// route's channel name still takes this branch — e.tunnels != nil is
		// all this case checks — and the built proxy 502s every request, even
		// though t.Addr may hold a perfectly working backend. Deliberate: once
		// a hub exists, a `-tunnel` binding is the newest operator intent and
		// wins outright rather than silently falling back to a stale Addr.
		case ArmTunnel:
			p := tunnelProxy(t.Tunnel, e.tunnels)
			p.ModifyResponse = classifyMoveStreams(e.responseModifier(t))
			proxy = p
			viaTunnel = true
			ten = tenancy{Arm: ArmTunnel, Account: t.Account, App: t.App, Tunnel: t.Tunnel}
		// Fleet placement (Region == "fleet/<name>", registry.FleetPlacement) is
		// a customer-fleet route: its bytes leave the box over the SAME reverse
		// channel a `-tunnel` binding uses, just resolved dynamically per
		// request rather than to one fixed name — see fleetProxy. Guarded on
		// e.tunnels for the identical reason the Tunnel case above is: a
		// fleet-placed route on a hub-less edge degrades to its old Socket/Addr
		// (or goes unserved) rather than the box silently going dark for a
		// config gap that isn't its fault. viaTunnel is shared with the Tunnel
		// case on purpose — a fleet-served instance is exactly as un-wakeable
		// locally as a `-tunnel`-bound one; see the hibernation comment below.
		//
		// The tenancy rule is FleetServeEligible's: a row whose raw account is
		// not the fleet's owner (or is not a valid account) is refused, no map
		// entry, rather than degraded to its socket, because the hub is where
		// its traffic would go. An accountless row is the pre-account
		// compatibility case: served, and logged.
		//
		// Arm holds exactly the fleet-placed rows with no Tunnel, ready and
		// not refused, on an edge whose tunnels are on: the rows this case
		// has always taken.
		case ArmFleet:
			if why, noted := verdict.Noted[t.Host]; noted {
				e.logThrottled("fleet-accountless "+t.Host, fmt.Sprintf("route %s: %s", t.Host, why))
			}
			box, authoritative := fleetBoxOf(t)
			p := fleetProxy(served.Fleet, box, authoritative, e.tunnels, e.warm)
			p.ModifyResponse = classifyMoveStreams(e.boxResponseModifier(t))
			proxy = p
			viaTunnel = true
			ten = tenancy{Arm: ArmFleet, Account: served.Account, App: served.App, Fleet: served.Fleet}
		case ArmSocket:
			// An activator-managed instance's process binds a generation
			// socket, not t.Socket, once generations are on (spec §7.1):
			// every new connection asks the activator for the current one.
			// t.ActivatorOwned() is the activator-managed test below
			// (hib); viaTunnel is false in this arm by construction.
			var p *httputil.ReverseProxy
			if e.gens != nil && t.ActivatorOwned() {
				p, genManaged = appSocketProxyFor(t.Host, e.gens, e.genPools, ManyCopies(t), e.retired.retiring), true
			} else {
				p = unixProxy(t.Socket)
			}
			p.ModifyResponse = classifyMoveStreams(e.responseModifier(t))
			proxy = p
		// TCP upstreams. The gate is AddrList (registry), not t.Addr, so a
		// multi-upstream route — which writes the Addrs column and leaves the
		// legacy Addr empty — is served at all; AddrList folds the legacy
		// single Addr into a one-element list, so nothing about the old shape
		// moves. Position in the dispatch order is unchanged (tunnel > socket >
		// addrs > static > status).
		//
		// Health is what selects the proxy, not the addr COUNT:
		//
		//   - no health config → tcpProxy, byte-identical to the pre-#152
		//     path. An operator who never asked for probing gets exactly the
		//     behavior they had, including the stdlib 502 on a dead backend.
		//   - health config → multiProxy, whether the route names one upstream
		//     or five. A single PROBED upstream is on the dashboard and answers
		//     503 + Retry-After when it is down, which is the point of asking
		//     for a probe on a one-box route.
		//
		// A route with several addrs but no health config takes the unprobed
		// path on addrs[0]: without a probe there is no live set to balance
		// over, and inventing one would mean load-balancing onto upstreams
		// nothing is checking. It is a config gap, not a serving failure —
		// mint always writes both columns together (provision), so this is
		// only reachable via a hand-written row.
		case ArmAddrs:
			addrs := t.AddrList()
			var p *httputil.ReverseProxy
			switch {
			case t.Health == "":
				p = tcpProxy(addrs[0], e.hold)
			default:
				var h provision.Health
				if err := json.Unmarshal([]byte(t.Health), &h); err != nil {
					// Never a dead route: a health column we cannot parse costs
					// the route its probing, not its service. Logged rather
					// than swallowed — it is a config error someone has to fix,
					// and a route silently losing its HA is worse than a log
					// line — but throttled, because a bad row is a STANDING
					// condition that would otherwise print on every reload for
					// as long as it exists.
					e.logThrottled("health-parse "+t.Host, fmt.Sprintf(
						"route %s: unparseable health config (%v) — serving %s unprobed", t.Host, err, addrs[0]))
					p = tcpProxy(addrs[0], e.hold)
					break
				}
				// Raw parse, deliberately un-normalized: Sync runs every spec
				// through Health.WithDefaults itself, and normalizing here too
				// would just be a second place to keep in step with it.
				probeSpecs[t.Host] = probeSpec{Host: t.Host, Addrs: addrs, Health: h}
				p = multiProxy(t.Host, e.probers, e.hold)
			}
			p.ModifyResponse = classifyMoveStreams(e.responseModifier(t))
			proxy = p
		case ArmStatic:
			proxy = e.staticHandlerFor(t)
		case ArmStatus:
			proxy = e.statusHandlerFor(t)
		default:
			continue // no backend to reach
		}
		// The deploy watch's proof and the human "verify with the binary you
		// built" tell (carlos-deploy spec §7): the version this route is
		// serving, from the row the adopt pass stamps AFTER the restart.
		// Server:-header-grade disclosure, ruled public 2026-08-08.
		//
		// Freshness contract: on every UNCACHED response, this is live —
		// Reload rebuilds these handlers on every registry change, and
		// Fingerprint is content-accurate since #15 closed, so an uncached
		// header can't go stale. A CACHE HIT bypasses this handler entirely
		// (ServeHTTP's GetFor/writeCached path, ahead of the wrapped proxy)
		// and replays whatever header maybeStore froze at store time, so it
		// can lag a promote by up to the cache's TTL (clamped to
		// DefaultCacheMaxTTL, 5 minutes) or until a Carlos-Purge evicts the
		// entry — Reload never purges e.cache. That lag is one-directional
		// and fails safe for the watch: a stale entry only ever carries the
		// OLD version, so it can read as "not yet" but never false-positive
		// as the new one. A watcher that needs the fresh answer within the
		// TTL window must bust the cache (e.g. a unique query string).

		// Static and status routes are excluded structurally, not because a
		// Version is expected on them today (nothing adopts either, so the
		// column is empty): the static handler stamps its OWN per-request
		// version and must be the only voice on that header, and both classes
		// have exits that are deliberately unstamped — static's "never
		// resolved" 502 and its pre-EnableStatic 404. A stale row Version
		// wrapping those would put a version on a response that is serving
		// none, which is exactly the false "verified" the header exists to
		// prevent.
		//
		// A genManaged route is excluded too: its header comes from the
		// generation that served the request (genRoundTripper, spec §7.2),
		// and the registry's Version names only what is installed.
		// The asset cache's vocabulary never reaches a client from an app
		// (design §5.3). responseModifier strips it from a final response;
		// an informational one (103) is written from the proxy's trace
		// callback, past ModifyResponse, so every reverse proxy built above
		// writes through assetInformationalScrub, which strips it there.
		// Wrapping the handler covers each way the proxy is reached: the
		// ordinary path, the upgrade branch, the activator and a fill.
		var demoAPIProxy http.Handler
		if p, ok := proxy.(*httputil.ReverseProxy); ok {
			if e.demoAPIAlias.ConsoleOrigin == "https://"+t.Host && demoAPIConsoleEligible(t.Host, upstream{route: t, viaTunnel: viaTunnel}) {
				demoAPIProxy = newDemoAPIProxy(p, t.Version)
			}
			if t.IsDemo() {
				p = e.demoProxy(p, t)
			}
			if e.devbox {
				socketPath := ""
				if arm == ArmSocket {
					socketPath = t.Socket
				}
				configureDevboxProxy(p, socketPath)
			}
			proxy = assetScrubbedProxy{p}
		}
		// A replica set may send a body to a second copy, so it takes the
		// body whole first, through bufferBody's bounds, before the proxy
		// (replicaBodyProxy): the transport never reads the client itself.
		// While the edge warms up it first waits for a copy (the request's
		// one hold), so a held request has none of its body read.
		if arm == ArmReplica {
			proxy = newReplicaBodyProxy(e, proxy, replicaP)
		}
		if t.Version != "" && t.Kind != "static" && t.Kind != "status" && !genManaged {
			proxy = versionHeader(t.Version, proxy)
		}
		// Hibernation is per-host: only an instance the activator owns (its
		// route carries the hibernate flag, or a runtime: a resident rootfs
		// instance never sleeps but is the activator's all the same,
		// registry.Route.ActivatorOwned) is activator-managed; unflagged
		// binary instances and sibling services are proxied straight. With an activator wired but no route
		// flagged, the edge therefore behaves exactly as it does without one —
		// so the binary + env can ship fleet-wide first, and the flag flips
		// one instance at a time.
		//
		// A tunnel-served host is never activator-managed, however it is
		// flagged: the process lives on the far side of the channel and this
		// edge cannot start it, so waking would mean launching a SECOND,
		// local copy of the app beside the remote one. Leaving such a host out
		// of `managed` is also what retires the local child a repointed route
		// left running (RetireExcept, below) — the app moved to the remote
		// host, so the process it left behind here should go. A fleet-placed
		// route is the identical case (viaTunnel is set for both): whichever
		// fleet box ends up serving it wakes its OWN local instance — that
		// box's own activator, a separate process on a separate machine — so
		// this platform edge must never manage it either. The lease race is
		// the backstop if the fallback rule (fleetProxy) ever routes two
		// requests to two different boxes for the same route in a gap.
		hib := e.act != nil && t.ActivatorOwned() && !viaTunnel
		if hib {
			managed[t.Host] = true
		}
		// A hibernate-flagged instance route on a box with no activator has
		// nothing on this box that would ever spawn its process: the row is
		// real and the socket path is derived, but only an armed activator
		// starts the child that binds it, so a request that reaches this
		// route here falls into unixProxy's dial and comes back as the
		// stdlib ReverseProxy's bare, bodiless 502 — a status that reads as
		// "your backend is broken" about a backend nothing here will start.
		//
		// Diagnostic only, and deliberately careful about what it claims. It
		// says what this box knows — an eligible route, no activator — and
		// not that every request 502s, because it cannot see whether
		// something else is answering: a process started outside the
		// platform could be bound to that socket already. The one deployment
		// shape it was written for is a box whose /etc/carlos/host.env was
		// hand-assembled and never given CARLOS_HIBERNATE_BUCKET, which the
		// region-host bring-up docs make easy to do.
		//
		// The advice names both roles rather than guessing which one is
		// running, because the fix differs and only one of them has one:
		// `carlos edge` standalone passes a nil activator regardless of the
		// environment (RunWithActivator), so an unconditional "set this
		// variable" would send that operator after something that cannot
		// help them. Saying both costs one clause and is true either way.
		//
		// Throttled: a standing condition, true on every reload for as long
		// as the row and the missing activator both exist. Keyed per host —
		// a value the box itself controls, per logThrottled's rule. Not a
		// refusal to serve: dropping the route would only trade a 502 for a
		// 404, and the row may yet be served once an activator arms.
		if e.act == nil && t.ActivatorOwned() && !viaTunnel {
			e.logThrottled("no-activator "+t.Host, fmt.Sprintf(
				"route %s is a hibernating instance but this box has no activator, so nothing here will create %s or start its process. If this box runs `carlos agent`, set CARLOS_HIBERNATE_BUCKET in /etc/carlos/host.env and restart carlos-edge; `carlos edge` on its own never runs instances.",
				t.Host, t.Socket))
		}
		up := upstream{demoAPIProxy: demoAPIProxy, proxy: proxy, route: t, hibernating: hib, viaTunnel: viaTunnel, genManaged: genManaged, handoff: handoff,
			rate: e.parseRateSettings(t), tenancy: ten, localBackend: !viaTunnel && (arm == ArmSocket || hib)}
		edgeRulesFor(&up, t, rulesByApp, rulesPending)
		m[t.Host] = up
	}
	// Path routes, folded BEFORE aliases so an alias of a prefix-routed
	// hostname inherits its map along with everything else it copies, by
	// default: an alias routes as its primary does unless its own claim
	// publishes a map, which then replaces the inherited one after the
	// attached-hostname fold (attachAliasPaths, #1722). Rows for hosts this
	// box does not serve are kept for the
	// remote map, built after every fold (attachPaths, pathremote.go). The
	// read stays here, in Reload's body, for TestReloadAppliesLinkAuthFirst.
	paths, err := e.pathRows.load(e.reg.PathsGeneration, func() ([]registry.RoutePath, error) { return e.reg.ListPaths() })
	if err != nil {
		return err
	}
	attachPaths(m, paths)
	// Platform aliases (#338 follow-up, platformalias.go): an alias that
	// shares one ready same-tenant route's socket resolves to that route's
	// OWN entry, as an attached hostname does below, so a request to it
	// wakes the instance through the instance's own wake path, fence and
	// lease. Before the attached-hostname fold so a hostname attached to the
	// alias inherits the result. The alias keeps its OWN prefix map (none
	// for a minted apex) and never inherits the instance's: the edges file
	// publishes a hostname's owner from its own path rows (servedOwners),
	// so an inherited map would let a door caller of one app reach another
	// app's target through the alias (Astra r2 P1). A refused alias, or one
	// whose instance has no entry here, is not served: never a direct proxy
	// around the instance.
	//
	// The fold is foldPlatformAliases, the same one FleetArmVerdict applies
	// to its destinations, so its Served names where these entries go.
	for _, host := range foldPlatformAliases(m, routes, platformAliasEntry) {
		e.logThrottled("platform-alias-refused "+host, fmt.Sprintf(
			"platform alias %s is not served: its socket is not one ready route of its own account and app", host))
	}
	// Attached hostnames (#151): each alias resolves to the primary's OWN
	// entry — same proxy value, same route (so activator keying, version
	// header, and purge tenancy are all the primary's). Routes always win
	// a collision; an alias whose primary isn't in m (not ready, not
	// local) is skipped — never a 502 route to nowhere. Errors abort the
	// reload like every other registry read here: a transient failure must
	// leave the old table serving.
	aliases, err := e.reg.ListAliases()
	if err != nil {
		return err
	}
	for _, a := range aliases {
		if _, taken := m[a.Alias]; taken {
			log.Printf("edge: alias %s shadowed by a real route — skipped", a.Alias)
			continue
		}
		// An alias of a refused row is not served, even where the refused
		// name is itself attached to another route earlier in this loop: m
		// holds that alias by now, and resolving through it would serve the
		// refused row's own attached names with another row's entry.
		if _, refused := verdict.Refused[a.Host]; refused {
			continue
		}
		up, ok := m[a.Host]
		if !ok {
			continue
		}
		// An attached hostname is never a platform host, even when its
		// primary is a platform alias resolved above.
		up.alias, up.platformAlias = true, false
		m[a.Alias] = up
	}
	// An attached hostname's OWN path rows replace the map it inherited
	// (attachAliasPaths, #1722).
	attachAliasPaths(m, aliases, paths)
	// Regional names (#447, regional.go): after the alias fold, so a
	// regional row replaces any alias of the same key, and over a real route
	// at its own key too (ruling 5b): every row becomes a serve or a deny
	// entry, judged against the same routes slice this reload built m from.
	// An error aborts the reload like every registry read here.
	regionalRows, err := e.reg.ListRegional()
	if err != nil {
		return err
	}
	// The last registry read: nothing has been applied yet but the link
	// credentials (SetLinkAuth, at the top).
	if h := e.hooks; h != nil && h.afterRead != nil {
		if err := h.afterRead(id); err != nil {
			return err
		}
	}
	e.foldRegional(m, routes, regionalRows)
	folded, regional := foldedNames(m)
	demoNames := demoRefusalNames(m, routes, aliases)
	e.filterDemoRoutes(m, routes)
	// Refusals hold through every fold above: last, so nothing re-adds them.
	refusedHosts(m, verdict.Refused)
	remote := buildRemotePaths(m, paths, forwardHostsOf(routes), regional, e.heldNames(routes, verdict.Refused, demoNames, folded, m), e.demoReserved)
	// Fleet channel auth and the door's tenancy map, read before the routes
	// loop (above), applied here as they always were. The link half of the
	// set is the map SetLinkAuth already applied at the top, so for links
	// this swap changes and closes nothing. The held set goes in with the
	// credentials, in the same critical section.
	if e.tunnels != nil {
		e.tunnels.SetFleetAuth(channelAuth, heldChannels)
		e.fleetAccounts.Store(&owners.Fleets)
	}
	// Probers BEFORE the map swap — the opposite order to RetireExcept below,
	// and deliberately so. multiProxy answers 503 + Retry-After when the
	// prober has nothing live for its host, and a prober this Sync has not
	// installed yet is indistinguishable from one whose upstreams are all
	// down. Swapping first would therefore open a window — however short —
	// in which a request for a newly added (or newly re-specced) multi-upstream
	// route reaches a handler whose live set is empty and gets a 503 for a
	// perfectly healthy fleet. Syncing first cannot cause the mirror-image
	// problem, because a prober is optimistic at birth (prober.go rule 1): the
	// new host's upstreams are all live the instant Sync returns, before any
	// request can reach the handler that reads them.
	//
	// The reverse case — a route REMOVED by this reload — loses its prober
	// before its handler, so a request landing in that window sees an empty
	// live set and gets 503 instead of proxying a route that is about to stop
	// existing. That is the trade, and it is the right way round: a 503 for a
	// host being deleted is a moment early, a 503 for a host being added is
	// simply wrong.
	e.probers.Sync(probeSpecs)
	// Only surviving source entries may create jobs; aliases share their source.
	replicaRoutes = slices.DeleteFunc(replicaRoutes, func(rt registry.Route) bool {
		up, ok := m[rt.Host]
		return !ok || up.route.Host != rt.Host || up.tenancy.Arm != ArmReplica
	})
	e.syncReplicaProbes(replicaRoutes)
	if h := e.hooks; h != nil && h.beforePublish != nil {
		if err := h.beforePublish(id); err != nil {
			return err
		}
	}
	// The one publication of the map (guarded by TestReloadIsTheOnlyPublisher),
	// then at once the sweep: every open upgrade is judged against the map
	// just published, under reloadMu, so no older map can replace it first.
	blockedIngress := map[string]bool{}
	for _, rt := range routes {
		if rt.Status != "ready" || rt.HoldOp != "" || rt.ImportGate != "" || rt.IsSidecar() {
			blockedIngress[rt.Host] = true
		}
	}
	for host := range verdict.Refused {
		blockedIngress[host] = true
	}
	e.haIngressBlocked.Store(&blockedIngress)
	e.demoNames.Store(&demoNames)
	// Before the publication: a request that misses a retiring copy's host
	// in m must already find it retiring (R28).
	e.noteRetiredCopies(prevMap, m)
	e.upstreams.Store(&routeTable{hosts: m, remote: remote, rules: rulesByApp})
	if h := e.hooks; h != nil && h.afterPublish != nil {
		_ = h.afterPublish(id)
	}
	e.sweepUpgrades()
	if h := e.hooks; h != nil && h.afterSweep != nil {
		_ = h.afterSweep(id)
	}
	// Reconcile the activator with the new route set: a host un-flagged (or
	// removed) since the last reload may still have a live child holding its
	// socket and lease — retire it so a systemd unit can take over cleanly.
	// After the map swap above, so no new request re-enters the activator for
	// a host being retired.
	if e.act != nil {
		e.act.RetireExcept(managed)
	}
	// Edge-held streams (spec 2026-10-28 §3.4): a host this edge no longer
	// holds streams for (removed, moved, made always-on, repointed to a
	// tunnel or fleet box) has its held streams closed, after the swap, so
	// each browser reconnects and is routed by the new map. So does a host
	// whose app's edge rules changed (edgeRulesSame): a held stream opens
	// each leg from the request admitted under the old rules.
	if e.held != nil {
		for _, h := range e.held.hosts() {
			if u, ok := m[h]; !ok || !u.hibernating || !u.route.Hibernate || !edgeRulesSame(prevMap[h], u) {
				e.held.closeHost(h)
			}
		}
	}
	e.pageRoutes, e.pageRoutesRead = routes, true
	// Apps the map holds pending (no edge-rules row): logged, and handed to
	// the host's hook to read at once. reportMissing calls the hook on its
	// own goroutine, never under reloadMu.
	if rulesArm != nil {
		e.reportMissing(rulesArm.missing, rulesPending)
	}
	e.runReloadHooks()
	return nil
}

// OnReload registers fn to run after every successful Reload — after the new
// route set is swapped in, so fn sees the post-reload table via current().
// Additive: every registered hook runs, in registration order. It was a
// single slot until the cert warm needed it beside the wildcard manager
// (#386), and a second registration silently dropping the first is exactly
// the failure that would leave one of them deaf.
func (e *Edge) OnReload(fn func()) {
	for {
		old := e.reloadHooks.Load()
		var next []func()
		if old != nil {
			next = append(next, (*old)...)
		}
		next = append(next, fn)
		if e.reloadHooks.CompareAndSwap(old, &next) {
			return
		}
	}
}

func (e *Edge) runReloadHooks() {
	if hooks := e.reloadHooks.Load(); hooks != nil {
		for _, fn := range *hooks {
			fn()
		}
	}
}

// logThrottled logs msg the first time key occurs and every 300th time after
// that — the same first-then-every-300th shape as the registry watcher below,
// generalized out of logPurgeIssue (purge_header.go) when Reload gained a
// second line with the same problem.
//
// The problem both share: the condition is a STANDING one, not an event. A
// malformed Carlos-Purge header repeats on every response the app writes; an
// unparseable health column repeats on every reload for as long as the row
// exists. Either would fill a journal with the same sentence. The first
// occurrence is always logged, so nothing is silently swallowed, and the
// running count travels with each line so the rate stays visible.
//
// Keys must be built from values the box itself controls (a route's own host,
// a complaint class) — never from remote input, or the map becomes a memory
// growth vector.
func (e *Edge) logThrottled(key, msg string) {
	e.logMu.Lock()
	if e.logN == nil {
		e.logN = make(map[string]int)
	}
	e.logN[key]++
	n := e.logN[key]
	e.logMu.Unlock()
	if n == 1 || n%300 == 0 {
		log.Printf("edge: %s (occurrence #%d)", msg, n)
	}
}

// current is the published snapshot's hosts; nil before the first Reload.
func (e *Edge) current() map[string]upstream {
	if t := e.upstreams.Load(); t != nil {
		return t.hosts
	}
	return nil
}

// currentHosts lists the hosts of platform-minted routes — rows the console
// minted directly (Platform) or the provisioning reconciler minted from a
// bucket record (Provisioned) — the wildcard manager's view of the route
// table for parent derivation. Not every served host: parents are derived
// from these hosts, and if a custom domain shaped like x.y.<apps-domain>
// ever entered the route table by some other path, it would mint a wildcard
// parent and burn a Let's Encrypt issuance on something the wildcard was
// never meant to cover. Provisioned rows are admitted since 2026-08-24: a
// box whose routes are ALL records-provisioned (every multi-region edge, and
// any new account on a single box) derived no parents at all and could not
// serve a single mirrored wildcard — found on the first three-region
// flagship roll. A provisioned CUSTOM domain (a static record like
// story.carlosframework.com) is harmless here: parentsFor only mints a
// parent for hosts exactly two labels under the apps domain, and custom
// domains under the apps domain are refused at the console. Static parents
// (e.g. tito's go.tito.io) come from CARLOS_WILDCARD_DOMAINS via env, so
// they are unaffected by this filter.
//
// Attached hostnames (#151) are excluded by the !up.alias half: an alias
// entry carries the PRIMARY's route row verbatim, Platform flag included, so
// without the flag a customer domain would inherit its platform primary's
// trust and mint a parent for a zone the platform doesn't own.
func (e *Edge) currentHosts() []string {
	m := e.current()
	out := make([]string, 0, len(m))
	for h, up := range m {
		if (up.route.Platform || up.route.Provisioned) && !up.alias || up.platformAlias {
			out = append(out, h)
		}
	}
	return out
}

// deploymentHosts is currentHosts plus every exact platform-class name the
// home map says another box homes — the input the wildcard manager's parent
// set is built from (#300). Both halves apply the same class bound (the
// publisher marks what currentHosts would admit); a box with no home map
// (no deployment store) is its own deployment and gets currentHosts alone.
// Not to be confused with deploymentHost (singular): that is the cert
// gates' admission predicate and admits more (aliases, the tunnel host).
func (e *Edge) deploymentHosts() []string {
	own := e.currentHosts()
	hm := e.homes.Load()
	if hm == nil {
		return own
	}
	seen := make(map[string]bool, len(own))
	for _, h := range own {
		seen[h] = true
	}
	for _, h := range hm.Hosts() {
		if !seen[h] {
			seen[h] = true
			own = append(own, h)
		}
	}
	return own
}

// UpstreamStates is the probe table as the rest of the process may see it:
// route host -> each upstream's current state, in the route's addr order,
// for probed (multi-upstream) routes only. A route with no health config
// holds no prober and is absent, as is every host on an edge that probes
// nothing at all — the common shape, which reports an empty map.
//
// The agent's status heartbeat is the caller (internal/host wires this in from
// the edge-ready callback, the same seam tunnelLoop arrives through) and it
// calls this once per tick, taking the WHOLE table each time rather than
// diffing: everything returned is a copy proberSet.State built under the
// per-host lock, so serializing it while probes keep running is safe, and a
// route that stopped being probed is simply gone from the next call rather
// than lingering as a stale entry someone has to remember to evict.
func (e *Edge) UpstreamStates() map[string][]UpstreamState {
	return e.probers.State()
}

// Allowed reports whether host is configured — used as the autocert
// HostPolicy, so a certificate is only ever requested for a host we serve.
func (e *Edge) Allowed(host string) bool {
	// Never certable directly: refuse the wildcard label itself rather than
	// resting on autocert's own IDN rejection of "*" to keep the bounded set.
	if strings.HasPrefix(host, "*.") {
		return false
	}
	// The reserved tunnel hostname is not a registry route, but remote hosts
	// dial it over TLS on this same 443 listener — so it must be Allowed, and
	// autocert will mint for it. That is intended: it is a hostname the
	// operator configured on this box, not a stranger-supplied SNI.
	if e.tunnels != nil && host == e.tunnels.Host() {
		return true
	}
	// Deliberately the EXACT map only — not lookupUpstream's wildcard
	// fallback. A catch-all alias ("*.<domain>") is a bounded, registry-backed
	// name; autocert's per-host HostPolicy gates a NEW per-host ACME order,
	// which is unbounded (labels are attacker-chosen) and shared across every
	// tenant on the box (one ACME account, one rate-limit bucket). Coverage
	// for a one-label host under a catch-all comes from the WILDCARD cert
	// (wrapGetCertificate calls certFor before ever reaching autocert); this
	// exact check only decides per-host HTTP-01 fallback for ROUTED hosts —
	// widening it to the wildcard fallback would let a stranger's SNI
	// <anything>.<domain> drive a fresh order and exhaust the box's shared
	// ACME quota for every tenant on it.
	_, ok := e.current()[host]
	return ok
}

// deploymentHost reports whether host is served HERE (Allowed) or is exactly
// named by another box's edges file (homeMap.KnownHost) — the admission bound
// for the three cert-adjacent gates in certsync.go: issuerHostPolicy's order
// gate and the HTTP-01 and tls-alpn-01 read-throughs.
//
// The widening exists because Allowed alone was the wrong bound the moment a
// deployment grew a second edge (#277): DNS for a home-boxed route can point
// at any edge, the backhaul then dials the home box with the real SNI, the
// home box orders — and the CA validates against whichever edge DNS names,
// which refused every challenge for a host outside its OWN registry. Five
// such failures burn the name's Let's Encrypt per-hostname budget in minutes
// while the route is down. Both halves are registry-backed and
// deployment-controlled: the home map is folded from control/edges/<box>.json,
// which each box writes from its own registry (internal/host's edgesFilePass),
// so a stranger cannot add a name to it without a control-bucket write.
//
// EXACT only, on both halves: Allowed refuses the wildcard key and consults
// the exact route map, KnownHost refuses "*." and skips Home()'s one-label
// fallback. That is PR #180's rule, unchanged and merely widened from "this
// box's routes" to "this deployment's exactly-named routes" — an
// attacker-chosen label under a catch-all must never drive an ACME order or a
// bucket read.
//
// Both halves take the same normalized form: serverName/requestHost lowercase
// and punycode into the shape registry rows, and therefore edges files, are
// written in. e.homes may hold nil before the map arms; KnownHost is
// nil-receiver-safe, matching Home's pattern.
func (e *Edge) deploymentHost(host string) bool {
	return e.Allowed(host) || e.homes.Load().KnownHost(host)
}

// lookupIn resolves host to its upstream entry within a given map — the
// HOST half of the request-routing lookup (NOT Allowed's autocert HostPolicy
// — see the comment there). ServeHTTP does not call it directly: it calls
// selectUpstream, whose pathMatch wraps this and then resolves a leading path
// segment for the hostnames that carry a prefix map. An exact match (a real route, or a plain #151
// alias landed in the same map) always wins; on a miss, a one-label wildcard
// key folds in: "*.<parent>" is the shape Task 3's reconcile pass derives
// from a claim's catch-all row, and it lands in the SAME map as every other
// alias (up.alias = true, primary's route + proxy verbatim) so this fallback
// resolves to the primary's own entry — the identical map value the
// #151/#152 agreed rule requires, not a value that merely behaves the same.
// A wildcard matches exactly one label, mirroring the TLS cert: host[i:]
// keeps the LEADING dot of the FIRST label only, so a two-label host
// (a.b.woodstar.app) composes "*.b.woodstar.app" and misses, and the apex
// itself (woodstar.app) composes "*.app" — never its own "*.woodstar.app" —
// so it can never match its own wildcard.
func lookupIn(m map[string]upstream, host string) (upstream, bool) {
	if up, ok := m[host]; ok {
		return up, true
	}
	if i := strings.IndexByte(host, '.'); i > 0 {
		if up, ok := m["*"+host[i:]]; ok && !up.refusedUnder[host] {
			return up, true
		}
	}
	return upstream{}, false
}

// refusedHosts makes each refused host resolve to nothing in m (fleet public
// routes spec §4.4: a refused row is in no map, so Allowed is false and no
// request reaches a tunnel or the cache under its name). Called once, after
// every fold: the alias fold checks only m for a collision, and the regional
// fold writes its own keys, so a host the routes loop left out could
// otherwise come back as another route's attached hostname or regional
// entry. Each refused host is deleted, and is named in refusedUnder on its
// one-label catch-all ("*.<parent>"), which lookupIn consults, so the
// catch-all keeps serving every other name under parent. The catch-all's
// entry is a copy (map values), so marking it touches no other key.
func refusedHosts(m map[string]upstream, refused map[string]string) {
	for h := range refused {
		delete(m, h)
		i := strings.IndexByte(h, '.')
		if i <= 0 {
			continue
		}
		wk := "*" + h[i:]
		w, ok := m[wk]
		if !ok {
			continue
		}
		under := make(map[string]bool, len(w.refusedUnder)+1)
		for k := range w.refusedUnder {
			under[k] = true
		}
		under[h] = true
		w.refusedUnder = under
		m[wk] = w
	}
}

// lookupUpstream resolves a hostname alone. Kept as the primitive because not
// every caller is answering "where does this REQUEST go" — the :80->:443
// routability check in httpFallbackHandler asks only whether this box serves
// the hostname at all, and giving that question a path would make a
// hostname's routability depend on which URL happened to ask.
// servesExactly reports whether this box's table has host as an exact key,
// as opposed to answering it only through a "*.<parent>" fallback.
func (e *Edge) servesExactly(host string) bool {
	_, ok := e.current()[host]
	return ok
}

func (e *Edge) lookupUpstream(host string) (upstream, bool) {
	return e.lookupDemoAware(e.current(), host)
}

// LinkedTarget is what a home deployment's link handler (internal/host,
// linked deployments spec §6.3) pins a request to: the published app's
// home route Host, its home Account and App, and PublicHost, the name the
// visitor asked for on the serving side (the hub's X-Forwarded-Host).
type LinkedTarget struct {
	Host, Account, App, PublicHost string
}

type linkPinKey struct{}

// withLinkPin puts want on ctx: the request is a linked one, pinned to it.
func withLinkPin(ctx context.Context, want LinkedTarget) context.Context {
	return context.WithValue(ctx, linkPinKey{}, want)
}

// linkPinFrom reads the pin withLinkPin put on ctx. Nothing but ServeLinked
// sets it.
func linkPinFrom(ctx context.Context) (LinkedTarget, bool) {
	want, ok := ctx.Value(linkPinKey{}).(LinkedTarget)
	return want, ok
}

// linkedRequest reports whether ctx's request is a linked one. The HA front
// forwards never send one to another box, as they never send a request a
// tunnel delivered (which, from the link loop, it also is).
func linkedRequest(ctx context.Context) bool {
	_, ok := linkPinFrom(ctx)
	return ok
}

// ServeLinked serves a request a link channel delivered for a published
// app (linked deployments spec §6.3, Paul's ruling 2 on the slice 1 plan):
// the edge's NORMAL pipeline, ServeHTTP, with r.Host set to want.Host and
// want pinned on the request. Every stage a tailnet request to that host
// passes runs unchanged: admission, the import gate and its header strip,
// plan-disabled, the password gate, upgrade tracking, the activator. The
// pin changes only this:
//
//   - Selection (selectUpstream): only the exact map entry for want.Host,
//     and only when it is want.Account's want.App, an instance, served from
//     this box. No wildcard, alias, regional or path-map target. Anything
//     else is a 502 (serveLinkNotHere), never another app.
//   - The edge's own handlers in ServeHTTP are skipped: HA control, demo
//     handling, the steering probe, the tunnel hub, hop acceptance, the
//     burst notice, the demo API alias and the replica probe. The request
//     reaches a stage's refusal or the pinned app, nothing else.
//   - The public origin: the password gate's Origin check compares against
//     want.PublicHost (gate.WithPublicHost), and the app is sent
//     Host and X-Forwarded-Host want.PublicHost with X-Forwarded-Proto
//     https (linkedBackend, setForwarded).
//   - The visitor: when the hub's X-Forwarded-For is well formed
//     (hubVisitor: every entry an IP), the chain goes to the app
//     (setForwarded) and the gate's attempt limiter keys on its last entry,
//     the client the hub observed (gate.WithClientAddr), not on the
//     tunnel's address every visitor shares. A malformed or missing header
//     changes nothing: the app and the limiter see the connection peer.
//   - No caching at home in either direction: the response LRU, the page
//     cache and the asset catch are skipped, so an answer made for one
//     origin is never replayed to the other. A Carlos-Purge-Host naming
//     want.PublicHost is the route's own (resolvePurgeOwnersIn).
//   - Never another box: no backhaul and no HA front forward
//     (linkedRequest). One box serves a link (spec §6.2).
//
// want comes from the home's own registry (the published set), never from
// the request.
func (e *Edge) ServeLinked(w http.ResponseWriter, r *http.Request, want LinkedTarget) {
	// A linked caller is another app, never a CDN: no address claim, the
	// CDN pair included (clientip.go, #1791).
	stripLocalClaims(r)
	ctx := gate.WithPublicHost(withLinkPin(r.Context(), want), want.PublicHost)
	if visitor, _, ok := hubVisitor(r.Header); ok {
		ctx = gate.WithClientAddr(ctx, visitor)
	}
	r = r.WithContext(ctx)
	r.Host = want.Host
	e.ServeHTTP(w, r)
}

// acceptIngress is ServeHTTP's hop acceptance and its tunnel visitor. A
// linked request (pinned) is never a hop: its hop vocabulary is dropped
// unread, as acceptHop drops a client's. Any other request goes through
// acceptHop. Then a request a tunnel delivered is keyed by the gate's
// attempt limiter on the client the hub observed, not on the tunnel's
// address every visitor shares (#1348), as ServeLinked keys a linked one.
func (e *Edge) acceptIngress(r *http.Request, host string, pinned bool) (*http.Request, bool) {
	if pinned {
		dropHopHeaders(r)
		return r, false
	}
	r, hopped := e.acceptHop(r, host)
	if fromTunnel(r.Context()) {
		if visitor, _, ok := hubVisitor(r.Header); ok {
			r = r.WithContext(gate.WithClientAddr(r.Context(), visitor))
		}
	}
	return r, hopped
}

// hubVisitor is the visitor of a request a hub delivered over a tunnel, a
// linked one included: the last X-Forwarded-For entry, the client address
// the hub observed (the hub writes the chain itself in tunnelRewrite and
// never passes a client's own X-Forwarded-For on), and the whole chain,
// normalized. Only a tunnelled request is read this way (ServeLinked,
// ServeHTTP's gate key, setForwarded; #1348), and a verified backhaul hop's
// for the gate's key alone (acceptHop, hunt H5-M11): on every other ingress
// the header is the client's to forge. It accepts the header
// only when every entry, on every line, is an IP address; anything else
// (no header, an empty one, an empty or malformed entry anywhere) is false,
// and the request keeps the connection peer as its client, as any request
// does.
func hubVisitor(h http.Header) (visitor, chain string, ok bool) {
	lines := h.Values("X-Forwarded-For")
	if len(lines) == 0 {
		return "", "", false
	}
	var ips []string
	for _, line := range lines {
		for _, entry := range strings.Split(line, ",") {
			ip := net.ParseIP(strings.TrimSpace(entry))
			if ip == nil {
				return "", "", false
			}
			ips = append(ips, ip.String())
		}
	}
	return ips[len(ips)-1], strings.Join(ips, ", "), true
}

// pinnedUpstream is a linked request's upstream: the exact entry for
// want.Host, admitted only while its own route is that host's row (no
// alias, platform alias or regional entry, which carry another row) for
// want.Account's want.App, an instance, not a forward or demo row, and
// served from this box (a local socket or an instance the activator runs
// here). Its path map is dropped, so no prefix can select another app, and
// its proxy is wrapped so the app sees the public host (linkedBackend).
// A miss is false: the caller answers 502.
func (e *Edge) pinnedUpstream(want LinkedTarget) (*upstream, bool) {
	up, ok := e.current()[want.Host]
	if !ok {
		return nil, false
	}
	rt := up.route
	if rt.Host != want.Host || up.alias || up.platformAlias || up.regional != regionalNone ||
		up.viaTunnel || up.tenancy.Arm != ArmNone || !up.localBackend || up.proxy == nil ||
		rt.Kind != "instance" || rt.IsForward() || rt.IsDemo() || rt.IsSidecar() ||
		registry.EffectiveAccount(rt.Account) != want.Account || rt.App != want.App {
		return nil, false
	}
	up.paths = nil
	up.proxy = linkedBackend{next: up.proxy, publicHost: want.PublicHost}
	return &up, true
}

// linkedBackend is a pinned upstream's proxy: it hands the backend the
// request with Host set to the public host, so the reverse proxy's Rewrite
// sends Host and X-Forwarded-Host as the visitor asked and signs the
// forwarded chain for that host (setForwarded). The request the edge's
// stages saw keeps the home host.
type linkedBackend struct {
	next       http.Handler
	publicHost string
}

func (b linkedBackend) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	r = r.WithContext(r.Context())
	r.Host = b.publicHost
	b.next.ServeHTTP(w, r)
}

// serveLinkNotHere is a linked request's answer when its pin selects
// nothing on this box (LD-C51).
func serveLinkNotHere(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, copyLD51, http.StatusBadGateway)
}

// firstSegment returns the first path segment of an absolute URL path,
// without slashes, splitting the path EXACTLY as it arrived:
// "/paulca/awesomeconf" -> "paulca". "" for "/", for the empty string, and
// for anything not starting with "/".
//
// Returning the segment rather than testing a string prefix is what makes
// matching segment-bounded: "/paulcarson" yields "paulcarson", which is not
// equal to "paulca", so a longer account name can never be dragged across a
// migration by a shorter one.
//
// This is the RAW half of the matcher. See matchPrefix (pathselect.go) for
// why both halves exist and why neither is safe alone.
func firstSegment(p string) string {
	if p == "" || p[0] != '/' {
		return ""
	}
	p = p[1:]
	if i := strings.IndexByte(p, '/'); i >= 0 {
		p = p[:i]
	}
	return p
}

// firstSegmentClean is firstSegment over the path.Clean'd path, so leading
// empty segments and dot segments resolve before the split:
//
//	"//paulca/foo"   -> "paulca"   (leading empty segments collapse)
//	"/./paulca"      -> "paulca"   (dot segment collapses)
//	"/paulca/../bob" -> "bob"      (".." resolves)
//	"/paulca/.."     -> ""         (resolves to "/", the host's own root)
//	"/paulca/"       -> "paulca"   (a trailing slash is not a second segment)
//
// This is the CLEANED half of the matcher; the raw half is firstSegment.
func firstSegmentClean(p string) string {
	if p == "" || p[0] != '/' {
		return ""
	}
	// Clean of a rooted path is rooted, and is "/" when everything resolves
	// away — so the slice below is always safe and yields "" for the root.
	return firstSegment(path.Clean(p))
}

// withDeclaredBodyEnd gives an HTTP/1 request with a declared
// Content-Length a body that answers EOF itself once those bytes have been
// read (#1032).
//
// After a proxy's transport has sent the declared bytes upstream, it reads
// the body once more to confirm EOF before it counts the request as
// written. On HTTP/1.1 net/http may close the server's request body when it
// flushes the response head, so an upstream that answers the moment it has
// the body (a forwarded db read streams at once) can make that read land on
// a closed body. The read fails ("invalid Read on closed Body"), the
// transport closes the upstream connection, and the streamed answer is cut
// after its first bytes. With the end answered here, the confirming read
// never reaches the server's body. On HTTP/1 the server's framing has
// already ended the body at that length, so the EOF is the one it would
// give.
//
// HTTP/2 is left alone: there the declared bytes arriving do not end the
// stream (trailers, a reset or excess DATA come on a later read), and the
// server never closes the body under a handler, so the race does not exist.
//
// Full duplex (ResponseController.EnableFullDuplex) would also keep the
// body open, but then a transport goroutine still reading the body after
// the handler returns races the server's read of the next request on the
// same connection, which net/http answers with a panic.
func withDeclaredBodyEnd(r *http.Request) *http.Request {
	if r.ProtoMajor != 1 || r.ContentLength <= 0 || r.Body == nil || r.Body == http.NoBody {
		return r
	}
	out := r.WithContext(r.Context())
	out.Body = &declaredBody{ReadCloser: r.Body, left: r.ContentLength}
	return out
}

// declaredBody is a request body that ends after its declared length.
//
// Reads are serialised, as net/http's own body serialises them: the
// transport and an early answer's cleanup (finishEarlyAnswer) may read at
// the same time, and left must count both. Close does not take mu, so it
// reaches the body under a pending read exactly as it did before.
type declaredBody struct {
	io.ReadCloser
	mu   sync.Mutex
	left int64
}

func (b *declaredBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.left <= 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.ReadCloser.Read(p)
	b.left -= int64(n)
	if b.left <= 0 && err == nil {
		err = io.EOF
	}
	return n, err
}

// serveReservedFirst is ServeHTTP's first dispatch, run on every request
// before anything else reads it, in this order; true means it answered.
// Extracted from ServeHTTP for the code-health ratchet, order unchanged.
func (e *Edge) serveReservedFirst(w http.ResponseWriter, r *http.Request, pinned bool) bool {
	// A managed box's readiness probe (fleetprobe.go), ahead of demo
	// handling, route lookup and tenant admission: a joining box with no
	// routes answers it. Only a box with a responder takes the branch; a
	// linked request never does (it reaches its pinned app or a refusal).
	if !pinned && e.managedProbe != nil && r.URL.Path == managedProbePath {
		e.serveManagedProbe(w, r)
		return true
	}
	// The managed hold (2c-lite, rule 21) rides the probe's path and guards.
	if !pinned && e.managedProbe != nil && r.URL.Path == managedHoldPath {
		e.serveManagedHold(w, r)
		return true
	}
	// The managed probe's marker and the hub's channel attestation are the
	// hub's to send (fleetprobe.go), never a client's, on any arm. Deleted
	// here, right after the one branch that reads the marker and before
	// every other dispatch, so no later path (the replica console, the HA
	// control paths, the hub's own doors, any upstream) sees a client's value.
	// r's header map is the caller's: ServeHTTP's request loses them too.
	r.Header.Del(tunnelclient.ManagedProbeHeader)
	r.Header.Del(fleetProbeChannelHeader)
	// The planned-handover control paths (hadrain.go, region HA §25.7) are
	// reserved on every ingress and answered first: a client's request for
	// either is refused here and never forwarded or handed to an app.
	if !pinned && haControlPath(r.URL.Path) {
		e.serveHAControl(w, r)
		return true
	}
	return false
}

// serveHub is the tunnel hostname's last arm in ServeHTTP, after the store
// door and the replica console. Extracted from ServeHTTP for the
// code-health ratchet, order unchanged.
func (e *Edge) serveHub(w http.ResponseWriter, r *http.Request) {
	// The console's managed box probe (fleetprobe.go): a POST to the
	// exact path; anything else keeps the hub's 404.
	if r.Method == http.MethodPost && r.URL.RawPath == "" && r.URL.Path == fleetProbePath {
		e.serveFleetProbe(w, r)
		return
	}
	// The console's managed hold (2c-lite, rule 21): forwarded only.
	if r.Method == http.MethodPost && r.URL.RawPath == "" && r.URL.Path == fleetHoldPath {
		e.serveFleetHold(w, r)
		return
	}
	e.tunnels.ServeHTTP(w, r)
}

// lowerRequestHost folds ASCII case at ingress, keeping the port and any
// trailing dot. Check the entire authority first: Unicode lowercasing could
// otherwise turn a different name (e.g. the Kelvin sign) into an ASCII route.
func lowerRequestHost(host string) string {
	for i := 0; i < len(host); i++ {
		if host[i] >= 0x80 {
			return host
		}
	}
	return strings.ToLower(host)
}

func (e *Edge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	r.Host = lowerRequestHost(r.Host)
	// A linked request (ServeLinked) is pinned to one published app: every
	// handler below that is the edge's own, rather than a stage on the way
	// to an app, is skipped for it, and its upstream is the pin's
	// (selectUpstream) or a 502.
	_, pinned := linkPinFrom(r.Context())
	// First, on every request (serveReservedFirst): a managed box's
	// readiness probe, then the probe markers deleted, then the
	// planned-handover control paths. Nothing above reads a header.
	if e.serveReservedFirst(w, r, pinned) {
		return
	}
	// Counted for the drain's connection drain (§25.4 step 4): a request in
	// flight here is one the drain waits for, and ends at its bound.
	// After the drain's final barrier a new request is refused at once
	// through the bounded exit, with today's answer: never forwarded.
	// The tracked request's body ends at its declared length
	// (withDeclaredBodyEnd, #1032): everything below may proxy it.
	//
	// Client address claims (#1791, clientip.go) leave the request first,
	// before any branch below reads or forwards it, on every path in. The
	// CDN pair waits in the context for edgeRulesAdmit to decide.
	//
	// So is the cache-bypass mark (noteArrivingBypass, one-platform P15),
	// recorded before any branch can forward the request or strip the door
	// header.
	r, untrack, admitted := e.conns.track(w, withDeclaredBodyEnd(noteArrivingBypass(stripArrivingClaims(r))))
	// The shutdown signal rides on the request, for the local holds
	// (retryLocalDial, dialGenUntil): once the shutdown has begun a held
	// dial ends at once rather than at its deadline (#1388).
	r = r.WithContext(withRequestStop(r.Context(), e.holdsDone(), e.holdWaiting))
	if !admitted {
		handoverExit(w, r, answerHolderUnreachable)
		return
	}
	defer untrack()
	if !pinned && e.handleDemoRequest(w, r, true) {
		return
	}
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	// Edge-held streams (spec 2026-10-28 §3.1, §3.8): whether the request as
	// it arrived carried carlos_hold=1, recorded once, here, before any
	// branch below can forward it or strip the marker. The shared cache and
	// the asset catch read this mark (markedRequest), never the query. An
	// unmarked request gets no context value.
	if _, marked := stripHoldMarker(r.URL.RawQuery); marked {
		r = r.WithContext(context.WithValue(r.Context(), heldMarkKey{}, true))
	}
	// GeoIP step 1 (geoip spec §8.1): capture and strip every geo header
	// before ANY branch. Nothing trusts the captured values until step 3,
	// after acceptHop and the tunnel mark have said whether the transport is
	// one we believe. hopPresent is read here because acceptHop deletes the
	// hop header: a request that ARRIVED claiming to be a hop and was not
	// verified must get no geo at all (its RemoteAddr is the sending edge).
	capturedGeo := geoip.Capture(r.Header)
	hopPresent := r.Header.Get(hopHeader) != ""
	// The edge-local door's mark (door.go), read before anything answers. A
	// door caller never reaches the steering probe, the tunnel hub or the
	// store door: those names are unknown hosts to it in any spelling, and
	// the two branches below are skipped for it outright. Only serveDoor on
	// this box sets the mark. A hop carries only the fact of a door call, for
	// the rate limit (hopDoorFrom), never this mark.
	door, isDoor := doorCallerFrom(r.Context())
	if isDoor && e.doorReservedHost(host) {
		e.unknownHost(w, r)
		return
	}
	// The deployment's steering health check (steeringprobe.go), answered
	// FIRST — ahead of the tunnel hub, the hop, routing and, decisively, the
	// unknown-host fallback. A -fallback edge redirects an unknown host with
	// a 302, which Route53 scores as healthy: reached in that order, the one
	// mechanism that withdraws a dead edge would report every edge alive
	// forever. Inert (one comparison against "") unless this deployment
	// steers.
	if !isDoor && !pinned && e.steeringProbe(w, r, host) {
		return
	}
	// The reserved tunnel hostname is answered by the hub itself — before the
	// route lookup, so registration cannot be intercepted by a route, and
	// after the host:port split, so a dialer sending "tunnel.host:443" still
	// lands here. It wins over a registry route of the same name: the operator
	// owns both names, and a shadowed route is visible (its host stops
	// answering) where a shadowed hub would be a locked-out fleet.
	//
	// Being ahead of the cache path is load-bearing too, not just tidy: the
	// hub ends its handshake in a hijack, so it must be handed the REAL
	// ResponseWriter, never a recordingResponseWriter wrapping it.
	if !isDoor && !pinned && e.tunnels != nil && host == e.tunnels.Host() {
		// The fleet store door (storedoor.go) shares this hostname, under
		// /store/ — the same host gate as registration, which is the whole
		// reason it is reachable at all: it is not a registry route, so no
		// other host can ever reach it. /register and everything else stay
		// the hub's. Ahead of the hub rather than behind it because the hub
		// 404s any path that is not /register.
		if e.door != nil && strings.HasPrefix(r.URL.Path, storeDoorPrefix) {
			e.door.ServeHTTP(w, r)
			return
		}
		if consolefleet.BoxDoor(r) {
			e.serveReplicaConsole(w, r)
			return
		}
		// The console's managed box probe, then the hub (serveHub).
		e.serveHub(w, r)
		return
	}
	// Backhaul hop acceptance (homemap.go). Deliberately placed HERE — after
	// the reserved tunnel hostname's branch above, which stays byte-for-byte
	// what it was (that hostname is not a registry route, so it can never
	// appear in any box's edges file and can never be a hop's target), and
	// before the route lookup, so that a verified hop naming a host we do not
	// serve is answered by the stale-map refusal rather than the ordinary
	// unknown-host answer.
	//
	// On a request carrying no X-Carlos-Hop this is one Header.Get and
	// nothing else.
	// The selected API has no unsigned-hop rollout fallback. Inspect shape
	// before acceptHop scrubs the headers, without changing ordinary hops.
	demoHopPresent, demoHopWellFormed := hopPresent, true
	if e.demoAPIAlias.Origin != "" {
		markers, proofs := r.Header.Values(hopHeader), r.Header.Values(hopAuthHeader)
		demoHopPresent = len(markers) != 0 || len(proofs) != 0
		demoHopWellFormed = !demoHopPresent || (len(markers) == 1 && markers[0] == "1" && len(proofs) == 1 && proofs[0] != "")
	}
	r, hopped := e.acceptIngress(r, host, pinned)
	// A probe-burst notice from another edge (burst_notice.go) is answered
	// here, ahead of every route, so it never reaches a tenant's app. Only a
	// POST to its path carrying its header is one: anything else, that path
	// included, goes on as before. A door caller is an app on this box, not
	// an edge, and is never one.
	if !isDoor && !pinned && e.serveBurstNotice(w, r) {
		return
	}
	// The asset cache's fill vocabulary (assetcatch.go, design §5.3) is this
	// edge's to send, never a client's: a far edge's assertion is honoured
	// only on a verified hop, where the home's fill hook consumes it, and no
	// inbound request may carry an acknowledgement or an expiry. Deleted here,
	// before every branch below, so neither an app nor a home box is ever
	// handed a value a client made up.
	r.Header.Del(assetAckHeader)
	r.Header.Del(assetExpiresHeader)
	if !hopped {
		r.Header.Del(assetFillHeader)
	}
	// The replay mark (handover.go, region HA §25.5) is the platform's: read
	// once, here, from a verified hop only, and removed from every request,
	// so no client can set it and no app ever sees it.
	if r.Header.Get(ReplayableHeader) != "" {
		if hopped && r.Header.Get(ReplayableHeader) == "1" {
			r = r.WithContext(context.WithValue(r.Context(), replayableKey{}, true))
		}
		r.Header.Del(ReplayableHeader)
	}
	// The tunnel's upgrade marker (tunnelclient.UpgradeHeader, #471 §4.4)
	// is this hub's to send, and only on a stream its upgrade branch
	// admitted: never a client's, on any arm. The link publication header
	// (tunnelclient.LinkAppHeader, linked deployments spec §6.3) is this
	// hub's too, set only by linkProxy: never a client's, on any arm.
	r.Header.Del(tunnelclient.UpgradeHeader)
	r.Header.Del(tunnelclient.LinkAppHeader)
	replicaProbe := replicaProbeAuthenticated(r) && !isDoor && !hopPresent
	r.Header.Del(tunnelclient.ReplicaProbeHeader)
	if !pinned && e.serveDemoAPIAlias(w, r, host, hopped && demoHopWellFormed, demoHopPresent) {
		return
	}
	// A case 3 target (a front not served here) is the up every check below
	// sees; a Remote selection is dispatched after the regional gate.
	sel := e.selectUpstream(r, host, r.URL.Path)
	up, ok := sel.Up, sel.OK
	// A pin that selects nothing here is answered here: never the backhaul,
	// the far asset catch or the unknown-host fallback below.
	if pinned && !ok {
		serveLinkNotHere(w, r)
		return
	}
	// The sign-in point (signin_legs.go): a sign-in target's legs and closed
	// names, answered by the box holding the host by exact key.
	if e.serveSignin(w, r, host, up, sel) {
		return
	}
	// Recheck the selected row: reload may have published since entry, and
	// no marked route may enter ordinary dispatch even outside the demo zone.
	if ok && up.route.IsDemo() {
		e.serveDemoTraffic(w, r, up)
		return
	}

	if ok && e.admissionRefuses(w, r, up.route, up.tenancy.Arm) {
		return
	}
	if !pinned && r.URL.Path == replicaProbePath {
		e.serveReplicaProbe(w, r, host, up.route, replicaProbe)
		return
	}
	// A host this box no longer serves because its replica copy just
	// retired (#511 R28): the hub may still send it requests until it
	// drops the copy, so they are refused unprocessed for the hub to serve
	// from another copy, never answered as an unknown host. After the
	// probe's branch, so the hub's probe still fails and keeps the copy out.
	if !ok && !pinned && e.refuseRetiredCopy(r, host) {
		return
	}
	// GeoIP steps 3-4 (geoip spec §8.1, §8.2): decide once, keep it on the
	// context for setGeo and analytics, and expose the app-visible headers on
	// r.Header so the cache's Vary matching sees exactly what the app will
	// get. Before every branch below: backhaul, door scope, gate, upgrade,
	// cache.
	geoAns := e.decideGeo(r, capturedGeo, hopPresent, hopped, isDoor)
	r = r.WithContext(context.WithValue(r.Context(), geoResultKey{}, geoAns))
	geoAns.WriteApp(r.Header)
	// The forwarded-for proof's key (forwardproof.go), after the hop has
	// settled which X-Forwarded-For this edge will send on.
	r = e.withForwardKey(r)

	// Regional names (#447, regional.go): a regional name is never served
	// from, or backhauled to, another region. Decided here, on the Host's own
	// entry, before every arm below that can leave the box: the exact-home
	// backhaul and far asset catch, and the miss arm's door dial, far asset
	// catch and backhaul. Door callers pass through this same line.
	if e.regionalGate(w, r, host, up, ok, hopped) {
		return
	}
	// A prefix selected a target on another box (#186 spec §5.5): one hop
	// to it, before any front HA step, the ownership block, the far asset
	// catch or the miss arm. Never a verified hop, door call or pin.
	if sel.Remote != nil && e.servePathRemote(w, r, host, sel.Remote) {
		return
	}
	if e.routeHAIngress(w, r, host, sel.haRouteName(host), up, ok) {
		return
	}
	// Resolve local aliases and catch-alls against peer ownership before
	// serving (serveNameOwner, pathhop.go). A linked request's upstream is
	// never an alias or a catch-all (pinnedUpstream), and it is never
	// backhauled: skipped outright, so a reload between the selection and
	// servesExactly cannot send it to another box.
	if ok && !pinned && e.serveNameOwner(w, r, host, sel, hopped, isDoor) {
		return
	}

	// A regional deny entry has no local proxy. Refuse it if the legacy
	// exact-home arm kept the local answer (hop, door, or no mesh key).
	if ok && up.regional == regionalDeny {
		e.regionalRefuse(w, up, "no bound target on this box")
		return
	}
	if !ok {
		if hopped {
			// A PROVEN hop from a sibling edge, for a host that has moved (or
			// never lived) here: its map is stale. 503 + Retry-After: 2, and
			// this return is the structural half of "one hop, ever" — the
			// backhaul dial below lives further down this same branch, so an
			// accepted hop physically cannot reach it. (e.backhaul opens with
			// the same refusal anyway, so moving this branch cannot open a
			// forwarding loop either — see its doc.)
			e.homes.Load().staleHopRefusal(w, host)
			return
		}
		// A door caller can backhaul only to its own app. Carry the checked
		// name, class and target through every holder or fallback choice;
		// a snapshot refresh must not change the owner of the signed call.
		if isDoor {
			if owner, ok := e.homes.Load().Owner(host); ok && owner.Account == door.Account && owner.App == door.App {
				if e.backhaulTo(w, r, host, owner.Dial, owner.Box, backhaulOwnerOf(owner)) {
					return
				}
			}
			e.unknownHost(w, r)
			return
		}
		// Nothing here serves this host — but another box in the deployment
		// may (backhaul, below). It answers false when no box homes the host,
		// or when nothing could prove the hop, and today's unknown-host answer
		// then follows exactly as it always has.
		//
		// First the far asset catch (assetcatch.go, design §5.1): a declared
		// asset path of a host another box homes is answered from this box's
		// store, or filled from the home by a signed backhaul. Below the two
		// returns above, so a verified hop and a door caller never reach it;
		// it excludes upgrades itself, since the upgrade branch is further on.
		if e.serveAssetFar(w, r, host) || e.backhaul(w, r, host) {
			return
		}
		// The hub forwarded a host this box has not routed yet (fleetunrouted.go).
		if e.fleetUnrouted(w, r, host) {
			return
		}
		e.unknownHost(w, r)
		return
	}

	// Region HA forwarding (forwardha.go): a visitor's request for a born-HA
	// host whose lease another box in this region holds goes to that box
	// HERE, before any per-request step below runs on this box, so the
	// holder runs each of them once. After the lookup and its !ok branch,
	// which a forward never needs, and before the login POST reads the body
	// (the hop proxies it). A verified hop, a door call and a tunnel
	// delivery are never forwarded; nor is a regional name.
	// The handover decision (handover.go, region HA H1 as ruled): for an HA
	// route this box serves, right before the front forward and every
	// per-request step below. A host that is not moving here goes on as
	// today, carrying its admission ticket while it is in this handler.
	var answered bool
	if up.route.HA && up.hibernating {
		if r, answered = e.moveGate(w, r, host, up.route, true, up.regional == regionalNone && !isDoor && !fromTunnel(r.Context()) && !pinned); answered {
			return
		}
		defer ReleaseMoveTicket(r)
	}
	if r, answered = e.frontForwardHA(w, r, host, up, hopped, isDoor); answered {
		return
	}
	if movePauseHook != nil && up.route.HA {
		movePauseHook("local", up.route.Host)
	}

	// Edge-held streams: classification (spec 2026-10-28 §3.1, §3.8 step
	// 2), on the upstream this box will serve, before the login POST
	// handling, the gate or anything else can answer the request. After the
	// HA forward above, which only proxies to the lease holder: that box
	// classifies, as a tunnel's box does (frontForwardHA decides a marked
	// request's forward from memory alone). See classifyHold.
	//
	// A login POST re-resolves its upstream by `next` below, so it is
	// classified again once that settles (T6 review finding 1): a marked
	// login POST whose `next` lands on a hibernating route is answered 400
	// there rather than given the gate's redirect. Its marker is stripped
	// only on that second pass, so a login passed down a tunnel keeps it.
	//
	// up.hibernating is false on every viaTunnel entry and whenever this
	// edge has no activator (Reload), so the hold branch is unreachable on
	// `carlos edge`.
	isLogin := r.Method == http.MethodPost && r.URL.Path == gate.LoginPath
	r, held, answered := classifyHold(w, r, up, !isLogin, e.holdableRules(up))
	if answered {
		return
	}

	// A login POST re-resolves its upstream by the path in `next`, not by
	// its own (spec §4.2). On a hostname that routes by path prefix,
	// selection keys on the first segment; "/.carlos/gate" has no
	// segment that can ever be a prefix, so a login POST falls through to
	// the FRONT host's route — the password would be judged by the wrong
	// row (or proxied to an app that never asked for it, which the
	// ungated-route branch below then refuses), and the cookie would be
	// signed for the wrong host. `next` is the path the visitor was refused
	// on, so resolving by it lands on the route that put up the page. On a
	// host with no prefix map it resolves to the same route either way.
	//
	// Placed AFTER the lookup above and its !ok branch, which stay
	// byte-for-byte what they were, because this reads the request BODY: a
	// host this box does not serve may be backhauled to the box that homes
	// it (e.backhaul, above), and that reverse-proxies this very request —
	// draining its body here would send the home box a ContentLength it
	// cannot fill, and the hop would 502. Nothing is read here until the
	// host is known to be ours; a backhauled or HA-forwarded login's body is
	// read by the sender (bufferBody), which hands it on whole with its
	// length set.
	// Placed before the meter so every step below, billing included, sees
	// one settled up.
	//
	// A body that will not parse — over gate.MaxFormBody, or malformed — is
	// answered 413 here and never reaches Admit, so it spends no limiter
	// token and no bcrypt comparison. Refusing junk must not cost a real
	// visitor their attempts.
	//
	// A forward host is never a login POST here (fleet public routes spec
	// §4.8): the hub does no gate work for it. Its row has no gate; the fleet
	// edge holds the app's gate on its own row, renders the form and judges
	// the password. So the body is not bounded, parsed or drained, the
	// upstream is not re-resolved by `next` (a forward host has no path map
	// here anyway), and the ungated-route 404 below does not fire: the POST
	// reaches the fleet edge with its body and Content-Length intact.
	//
	// An UNGATED static -tunnel row is different (#471 spec §4.5): its gate,
	// if it has one, is its box's, so a login for that row goes down the
	// tunnel. But such a row keeps its prefix map here, and a prefix may
	// select another app, whose gate rendered the form. So the login is
	// resolved by `next` first, like any other, and passed down the tunnel
	// only when `next` selects the -tunnel row itself (loginPassesThrough):
	// a login reaches the route whose gate rendered its form. Its bounded
	// body is kept for that, and handed on intact.
	loginPost := r.Method == http.MethodPost && r.URL.Path == gate.LoginPath &&
		!up.route.IsForward()
	if loginPost {
		var answered bool
		if up, loginPost, answered = e.settleLoginPost(w, r, host, up); answered {
			return
		}
	}

	// The door's scope, checked against the FINAL upstream: after the login
	// re-resolution above, so a login POST whose next names another app's
	// prefix is refused before the gate judges its password, and before the
	// meter, the gate, the cache and the dispatch below, which all use this
	// same up.
	// The second classification of a login POST, on the upstream its
	// `next` settled on (see the first, above).
	if isLogin {
		if r, held, answered = classifyHold(w, r, up, true, e.holdableRules(up)); answered {
			return
		}
	}
	if isDoor && !doorOwnsRoute(door, up.route) {
		// A marked request gets the plain unknown-host 404, never the
		// fallback redirect, which a client would follow unmarked (T6
		// review finding 2).
		if markedRequest(r) {
			http.Error(w, "unknown host", http.StatusNotFound)
			return
		}
		e.unknownHost(w, r)
		return
	}
	// The import gate (importgate.go): after the door's scope, before the
	// meter, the password gate, the cache and the activator.
	if !e.importGateAdmit(w, r, host, up.route) {
		return
	}
	// A route or host a lapse turned off (plandisabled.go): the same place,
	// so it is not metered, gated, cached or woken either.
	//
	// Then app edge rules (edgerules.go, #1689), on the final upstream's
	// app: a pending app's 503, a private path's 404, and the app's
	// reserved headers and trailers deleted. Here because everything that
	// decides who serves the request has run (the forwards, the login
	// re-resolution, the door's scope, the import gate, a lapse's page),
	// and ahead of the meter, the guard, the password gate, held streams,
	// the upgrade branch, the caches, the rate limit, the activator and the
	// proxy. A door caller is checked like any visitor.
	if !e.planDisabledAdmit(w, r, host, up.route) || !e.edgeRulesAdmit(w, r, up) {
		return
	}
	// The visitor's country for the site's own pages (geoanswer.go,
	// discussion #962), answered by the box that serves the route, from the
	// geo answer decided above. Here because everything that decides WHO
	// serves the host has run: the backhaul and HA forwards (whose hop
	// carries the ingress's answer), the door's scope, the import gate and a
	// lapse's disabled page. And before everything that would treat it as
	// the site's traffic: the meter and the observer (it is never billed,
	// counted in analytics or filed as a request record, like the other
	// answers the edge makes itself), the guard and the password gate (it
	// says nothing about the site), and the asset catch, the page cache and
	// the LRU, which never see it. A linked request is the pinned app's
	// alone (ServeLinked) and goes on to it.
	if !pinned && isGeoPath(r.URL.Path) {
		serveGeoAnswer(w, r)
		return
	}
	// Every proxied request to an instance route carries a page mark holder
	// (pagemark.go), whatever its method: here, once the final upstream is
	// settled (the login re-resolution, the door's scope), and before every
	// branch below that proxies (the hop's asset fill, the hold branch, the
	// upgrade branch, the local asset catch, the activator and the plain
	// proxy). The response hook records the app's Carlos-Page-Cache in it,
	// and a marked response never enters the LRU (maybeStore). Every
	// context below derives from this request's, so the holder rides each
	// proxied request; a held stream's legs, which may overlap, get one
	// each (legRequest).
	if up.route.Kind == "instance" {
		r = withPageMarkHolder(r)
	}

	// Observe every route this box serves except the platform's own status
	// host (not billable, and not a member's app) — wrapping w here, once,
	// before the upgrade/cache branching below, is what makes all three
	// dispatch shapes (hibernating, cacheable, plain) plus the upgrade path
	// pass through this single site: the defer fires after whichever branch
	// actually served the request. Deliberately placed after the
	// tunnel-hostname and store-door returns above (edge.go:531-544) — that
	// hostname isn't a registry route, so up.route isn't defined yet there,
	// and neither one is billable traffic.
	//
	// The observing writer is installed UNCONDITIONALLY now (spec
	// 2026-09-07 §3.3) — the usage meter is one of its two consumers, the
	// errors sink the other — because a box that meters nothing still has
	// errors to file. Meter and sink are each nil-safe, so a pure-proxy
	// `carlos edge` pays one wrapper and no more.
	//
	// hopped is the ATTRIBUTION half of the backhaul egress ruling
	// (2026-08-24): a request that arrived over a verified hop is metered
	// here exactly once, as it always was, and additionally annotated into
	// the row's subset hop counters — so every backhauled byte is attributed
	// to the route, account and app that caused it, on the box that holds
	// the authoritative row. The sending edge stays meterless by design: it
	// has no route row for the host and so no identity to bill. Nothing
	// about the wrapper stack moves for this — recorder above the
	// compressor, this counter below it — because the annotation changes
	// WHAT is written at drain, never WHERE the bytes are counted.
	var bytes int64
	ob := &countingWriter{ResponseWriter: w, n: &bytes}
	w = ob
	var out *outcome
	if up.route.Kind != "status" {
		// The outcome rides the request so the two things only the inner
		// layers know reach this defer: the activator marks the wake-path
		// 503s it writes itself (MarkAnswered, answered.go) — already the
		// member's platform event, so not filed again (spec §3.2, "exactly
		// once") — and a proxy ErrorHandler notes WHY it answered 502/503
		// (noteCause), which is what groups Availability by cause.
		r, out = withOutcome(r)
		// The hard and probe checks (guard.go) run for every request this
		// box is the first to see. A door caller is the platform itself,
		// not a visitor, whether its door is on this box or on the box that
		// backhauled it here (hopDoorFrom, set only beside a verified hop,
		// as the rate limit reads it). A request a tunnel delivered was
		// checked, and is recorded, by the hub that forwarded it, so
		// checking it again here would answer or count it twice.
		if e.guard != guardOff && !isDoor && !hopDoorFrom(r.Context()) && !fromTunnel(r.Context()) {
			out.guard = e.newGuardState(up.route)
			out.guard.acct, out.guard.app = release.RouteAccount(up.route), up.route.App
		}
		// Late-bound: up and r as they are when the request ends.
		defer func() { e.observeServed(up, r, ob, out, hopped) }()
	}

	// The hard and probe checks (internal/edgeguard; edge protection spec
	// §5.3), once per request. Placed HERE for the gate's reasons below:
	// after the meter and the observer defer, so a block page bills and is
	// recorded like any answer; before the gate, so a probe on a gated
	// route meets the guard rather than the login page; before the upgrade
	// branch and the cache, so a stored answer is never served to a probe;
	// and before the activator, so a check never waits on a wake and a
	// blocked probe never wakes anything. The matcher allocates nothing for
	// an ordinary path.
	//
	// A static route this box serves itself checks only the hard tier here:
	// whether a probe-tier path is a probe depends on what the site holds,
	// which only the static handler knows, so it decides that tier itself.
	//
	// A catalogue request from a client in a probe-burst cool-down is
	// offered the burst rule first: refused in place of the block page when
	// the mode blocks it, and otherwise a verdict that any block below still
	// replaces (decideVerdict). A fleet app's request, whether a forward row
	// or another box's tunnel, is only ever recorded. A static site this box
	// serves is offered it by the static handler, hard tier included, once
	// the tree has said whether the path exists: the cool-down never refuses
	// a file the site has.
	if out != nil && out.guard != nil {
		if guardServed(w, r, up, out.guard, up.route.Kind == "static" && !up.viaTunnel) {
			return
		}
	}

	// The home side of a far edge's asset fill (assetcatch.go, design
	// §5.3): a verified hop carrying a valid fill assertion is answered from
	// this box's asset cache or filled from the app, acknowledged, and left
	// unbilled. After the observer defer, so only billing is skipped (plan 3
	// drift D9), and after the hard and probe checks above, so a probe meets
	// the guard before any stored answer; before the password gate, the
	// shared cache and the activator, none of which it touches (it never
	// answers a gated route).
	if hopped && e.serveAssetFillForHop(w, r, host, up) {
		return
	}

	// The password gate (internal/gate; spec 2026-09-07-password-gate-design
	// §4.1). Placed HERE and the neighbours are load-bearing: after the
	// meter, so the login page's bytes bill to the route that caused them;
	// before the upgrade branch, so a WebSocket handshake is gated; before
	// the cache check, so a cache hit is only ever served to a request that
	// already passed (the LRU keys on host and path, not on cookies); and
	// before the activator, so a stranger — a crawler, a scanner, a guessed
	// hostname — never wakes a sleeping instance. Admit strips the cookie
	// on the way through, so the app never sees it.
	//
	// A login POST that lands on an UNGATED route is a 404 and is never
	// proxied (spec §4.2): the form is only ever rendered by a gated route,
	// so this is a stray or a probe, and forwarding a field named
	// "password" to an app that never asked for it is the one outcome to
	// rule out. Every other method leaves the path ordinary.
	if loginPost && up.route.SignIn == "" && up.route.Gate == "" {
		http.NotFound(w, r)
		return
	}
	if !e.admitGate(w, r, up, sel) {
		return
	}

	// Image resizing (imageserve.go): on an armed box every request under its
	// prefix for a route this box serves is answered there, and never reaches
	// the app. So before the hold and upgrade branches, which would pass one
	// on whatever its path; after the password gate, like the asset catch.
	if !pinned && e.serveImageLocal(w, r, host, up) {
		return
	}

	// The hold branch (spec 2026-10-28 §3.8 step 4): a flagged held-stream
	// request goes no further than this. After the gate, so a stranger is
	// held only on an ungated route; before the upgrade branch, the local
	// asset catch, compression, the shared cache and the activator, none of
	// which it may reach. It passes the plan throttle and the rate limit
	// once each, as the ordinary path does; a refusal is answered as it is
	// there, never proxied. The rate slot comes back when the held
	// response's headers are written (slotWriter), not when the stream
	// ends: an open held stream is not in-flight work for the instance.
	if held {
		if !e.planThrottleAdmit(w, r, up) {
			return
		}
		release, ok := e.rateAdmit(w, r, up)
		if !ok {
			return
		}
		if release != nil {
			defer release()
			w = &slotWriter{ResponseWriter: w, release: release}
		}
		// An open held stream is not in-flight work for the instance: its
		// legs are admitted on their own (AdmitHeldLeg), so its admission
		// ticket ends here.
		ReleaseMoveTicket(r)
		// The page diagnostics (pagerecord.go), as at the LRU point.
		w = e.pageDiagnostics(r, host, up).wrap(w)
		e.serveHeld(w, r, up.route, up.proxy)
		return
	}

	// A Connection: Upgrade request (a WebSocket handshake, typically GET)
	// must reach the activator/proxy with a hijackable ResponseWriter,
	// completely untouched by caching: the stdlib reverse proxy's upgrade
	// path hijacks the ResponseWriter (through http.ResponseController) to
	// take over the raw connection, and once upgraded, the open WebSocket is
	// also what keeps a hibernating instance's idle clock from firing (the
	// activator's inflight counting — see internal/activator/activator.go's
	// actEntry.inflight doc comment). So this path skips caching and
	// compression entirely, rather than relying on recordingResponseWriter's
	// Hijack forwarding below; the only wrapper it gets is the rate limit's
	// slotWriter, which forwards Hijack and Unwrap.
	if isUpgradeRequest(r) {
		// The rate limit holds a slot until the instance answers the
		// handshake, as for any request (§4.2): the header is the client's
		// to send, so it must not buy a slow request out of the busy count.
		// slotWriter gives the slot back at the first final answer or at the
		// proxy's hijack on a 101, so an open WebSocket is not counted, and
		// it is itself an http.Hijacker (with Unwrap) for the proxy. A
		// refusal is written to the raw writer.
		var untrack func()
		r, untrack = e.trackUpgrade(r, up)
		defer untrack()
		if !e.planUpgradeAdmit(w, r, up) {
			return
		}
		release, ok := e.rateAdmit(w, r, up)
		if !ok {
			return
		}
		if release != nil {
			defer release()
			w = &slotWriter{ResponseWriter: w, release: release}
		}
		// The page diagnostics (pagerecord.go) for an upgrade answered with a
		// final status; a 101 passes untouched, and the hijack reaches the
		// writers beneath through Unwrap.
		w = e.pageDiagnostics(r, host, up).wrap(w)
		// The admission (#471 spec §4.4): a tunnel arm's upgrade carries
		// what this branch admitted it under, and the hub's transport sends
		// an upgrade down a channel only with it, re-checked against the map
		// when it reserves. Every other arm gets nothing.
		if up.tenancy.Arm != ArmNone {
			r = r.WithContext(withUpgradeAdmission(r.Context(), upgradeAdmission{Host: host, Path: r.URL.Path, Tenancy: up.tenancy}))
		}
		if up.hibernating {
			if e.act.ServeHTTP(w, r, up.route, up.proxy) {
				return
			}
		}
		up.proxy.ServeHTTP(w, r)
		return
	}

	// The local asset catch (assetcatch.go, design §5.1): a declared asset
	// path on a route this box holds is answered from the disk store or
	// filled from the app. After the upgrade branch, so an upgrade under a
	// prefix keeps its writer stack; before the gzip wrapper, because a
	// caught response writes its own representation, and before the shared
	// cache, which caught requests never read or fill. It passes the plan
	// throttle itself (a hit still spends bandwidth) and the rate limit for
	// what reaches the app.
	if !pinned && e.serveAssetLocal(w, r, host, up) {
		return
	}

	// Response compression (compress.go). Placed AFTER the upgrade branch, so
	// an upgrading request keeps the exact writer stack it has always had —
	// purge_header.go's contract records what wrapping the raw ResponseWriter
	// on that path has already cost this package — and BEFORE the cache check,
	// so a cache hit compresses on replay like any other delivery.
	//
	// The recorders constructed below wrap THIS writer, so they record
	// identity bytes and the cache keeps storing identity bodies; the usage
	// meter's countingWriter is below it, so the metered count is the
	// compressed one. This defer is registered after the meter's, so LIFO
	// closes the gzip stream — trailer included — before Record reads it.
	if e.gzipOn {
		if gw := newGzipWriter(w, r); gw != nil {
			w = gw
			defer gw.finish()
		}
	}

	// Cache check happens before the hibernation branch below — a hit must
	// never reach the activator, since avoiding pointless wakes for
	// bot/crawler/repeat traffic is the entire point of this cache.
	//
	// Kind=="status" is exempt from the shared cache in both directions: the
	// status host caches for itself (status.go's per-key store cache) and its
	// /ledgers/ objects carry a long immutable Cache-Control so browsers and
	// CDNs cache them. Admitting them HERE would be a different thing
	// entirely — this LRU is process-global and shared across every host, and
	// a public ledger chain is unbounded in length, so an anonymous walker
	// could evict every other tenant's cached responses at will. An evicted
	// entry for a hibernating route means the next request wakes the instance
	// instead of being answered from cache, which is the invariant this cache
	// exists to hold: the status host caches for itself; its responses never
	// enter the shared response cache.
	//
	// Kind=="static" is exempt in both directions too, whether this box serves
	// the tree or proxies the route to one that does (static-headers spec
	// section 4.4). A _headers max-age would otherwise make its answers
	// storable, and the cache is the wrong place for them:
	//   - a hit replays a stored 200 with no Age and no conditional handling,
	//     so a revalidation gets the whole file instead of a 304;
	//   - a hit replays the X-Carlos-Version frozen at store time, which the
	//     static deploy watch reads to know a deploy landed;
	//   - a static deploy does not purge it;
	//   - the tree is on a box's disk already, so a hit saves nothing.
	//
	// A gated row's verify request is exempt in both directions too: it must
	// reach the import rather than a response cached for the legacy route,
	// and the import's answer must not outlive a rollback.
	// The plan throttle (planthrottle.go) comes BEFORE the cache: a slowed
	// account is slowed whoever answers, and a cache hit still spends
	// bandwidth (Astra plans-4c finding 1). The per-instance rate limit
	// below stays after it, so it still never limits a hit.
	if !e.planThrottleAdmit(w, r, up) {
		return
	}
	// The page cache (pagecache.go): a hit is answered here, after the plan
	// throttle and before the LRU, the rate limit and the activator, so it
	// never wakes an instance. page is the request's page state (nil when
	// the route is not an instance); its writer goes on below.
	//
	// A linked request skips it in both directions: no lookup and no
	// recording (ServeLinked), so a page made for one origin is never
	// replayed to the other.
	var page *pageServe
	if !pinned {
		var pageHit bool
		page, pageHit = e.servePage(w, r, host, up)
		if pageHit {
			return
		}
	}
	// A forward row is never cached here (fleet public routes spec §4.8): the
	// hub cannot see the fleet edge's gate, so a gated page stored here would
	// be served without the cookie, and an app's Carlos-Purge stops at its
	// own box.
	//
	// A request that arrived carrying carlos_hold=1 is never cached, looked
	// up or stored, on any route and whatever happened to its query since
	// (edge-held streams spec §3.8, r2 P2-7): a hub or hop that stored a
	// finished stream would replay it instead of connecting the browser to
	// the edge that holds it.
	//
	// An instance opted into the page cache never uses the LRU, in either
	// direction, whatever this request, the route's eligibility or its inputs
	// (page cache design §5.3). This is the one place that rule is checked.
	//
	// A linked request is never cached, looked up or stored (ServeLinked),
	// as a forward row is not on the hub; nor is a case 3 target (pathLRUAllowed).
	//
	// Nor is a gated route, by password or by sign-in (sign-in gate spec §9).
	// The gate has admitted this request already, but the entry's identity
	// (servedIdentity) survives a gate change: what was cached open or under
	// one gate would answer visitors admitted by the next.
	//
	// Nor is door traffic, from this box's door, a hop's or a tunnel's
	// (lruBypassed, one-platform P15).
	cacheable := e.cache != nil && (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
		up.route.Kind != "status" && up.route.Kind != "static" && up.route.ImportGate == "" &&
		!up.route.IsForward() && !up.route.Gated() && !lruBypassed(r) && !e.pagesOptedIn(up) && !pinned && pathLRUAllowed(up)
	var key CacheKey
	if cacheable {
		key = cacheKeyFor(r, host)
		// GetFor, not get: the variant this request belongs to depends on the
		// response's Vary header, which doesn't exist yet — GetFor matches r
		// against the Vary names each stored variant recorded for itself, so
		// the entry it returns is one maybeStore stored under exactly these
		// request headers.
		if resp, hit := e.cache.GetForRoute(key, r, servedIdentity(up.route)); hit {
			writeCached(w, resp)
			return
		}
	}

	// The rate limit (ratelimit.go): after the cache, so a hit is never
	// limited, and before the activator and the proxy, so a refusal never
	// wakes an instance. The 429 is written here, beneath no recorder, so it
	// is never stored. An admitted request holds a slot until the instance
	// starts its answer (slotWriter), including while it waits on a wake;
	// the defer covers an answer that never wrote anything. A request that
	// holds no slot (off, exempt, not an instance) keeps its writer as it
	// was.
	release, admitted := e.rateAdmit(w, r, up)
	if !admitted {
		return
	}
	if release != nil {
		defer release()
		w = &slotWriter{ResponseWriter: w, release: release}
	}
	// The page writer (pagerecord.go): Carlos-Cache for opted-in and marked
	// responses, and the recorder of a storable miss, under every branch
	// below. end publishes or abandons the recording once they return.
	w = page.wrap(w)
	defer page.end()

	if up.hibernating {
		// Wake (or join an in-progress wake) before proxying; the activator
		// also stamps this request's activity for the idle clock. Note a bare
		// TLS handshake never wakes anything — only a proxied request does.
		// The response is always recorded (even when not cacheable, in which
		// case maybeStore is a no-op on rec.cacheable) so this branch stays a
		// single shape regardless of method.
		//
		// Each writer handed on below is wrapped in assetInformationalScrub
		// (as hopTo's is), outside the recorder so the recorder's Flush and
		// Hijack still find the writers beneath it: a 1xx the activator or
		// the proxy writes loses the client scrub vocabulary on every path.
		rec := &recordingResponseWriter{ResponseWriter: w, request: r, cacheable: cacheable, genManaged: up.genManaged, maxBody: e.cacheMaxBody(), served: servedIdentity(up.route)}
		if e.act.ServeHTTP(assetInformationalScrub{rec}, r, up.route, up.proxy) {
			e.maybeStore(key, rec)
			return
		}
		up.proxy.ServeHTTP(assetInformationalScrub{rec}, r)
		e.maybeStore(key, rec)
		return
	}

	if cacheable {
		rec := &recordingResponseWriter{ResponseWriter: w, request: r, cacheable: true, maxBody: e.cacheMaxBody(), served: servedIdentity(up.route)}
		up.proxy.ServeHTTP(assetInformationalScrub{rec}, r)
		e.maybeStore(key, rec)
		return
	}
	up.proxy.ServeHTTP(assetInformationalScrub{w}, r)
}

// observeServed is ServeHTTP's observer for a request it answered: the
// usage meter, the edge error, analytics, request records, the guard count
// and the probe-burst note, each once, when the request is done (a defer,
// so a panic through the handler is observed too). A request the activator
// relayed to its holder (#1815, out.relayed) is none of this box's: the
// holder observes the request it served, so nothing is done here.
func (e *Edge) observeServed(up upstream, r *http.Request, ob *countingWriter, out *outcome, hopped bool) {
	if out.relayed {
		return
	}
	bytes := *ob.n
	// An acknowledged home fill is billed by the far edge that delivers it
	// (assetcatch.go); every other observer below still sees it.
	if m := e.usageMeter.Load(); m != nil && !out.unbilled {
		m.Record(up.route, up.route.Host, 1, bytes, hopped)
	}
	if ob.status >= 500 && !out.answered {
		e.emitEdgeError(up.route, up.viaTunnel, r, ob.status, out.cause)
	}
	e.observeAnalytics(up.route, r, ob, bytes)
	e.observeRecords(up.route, up.viaTunnel, r, ob, out)
	// Protection counts follow the records: one per request the guard ran
	// for, beside the call that files its Match. Not under !out.unbilled:
	// an acknowledged home fill is checked and recorded here, so it is
	// counted here too.
	e.observeGuardCount(up.route, out)
	e.noteBurst(up.route, r, ob.status, out)
}

// isUpgradeRequest reports whether r is a protocol-upgrade request (e.g. a
// WebSocket handshake) per the Connection header's token list (RFC 7230
// §6.7: comma-separated, case-insensitive — "Upgrade", "keep-alive, Upgrade",
// etc. all qualify). Connection is list-valued (RFC 9110 §5.3), so this reads
// every line via joinHeader rather than r.Header.Get, which returns only the
// first — the same class of bug joinHeader's doc comment describes for Vary
// and Cache-Control, here on the request's Connection header instead.
func isUpgradeRequest(r *http.Request) bool {
	for _, token := range strings.Split(joinHeader(r.Header, "Connection"), ",") {
		if strings.EqualFold(strings.TrimSpace(token), "Upgrade") {
			return true
		}
	}
	return false
}

// heldMarkKey is the request-context key ServeHTTP sets, once, on a request
// that arrived carrying carlos_hold=1 (edge-held streams spec §3.1).
type heldMarkKey struct{}

// markedRequest reports whether r arrived carrying carlos_hold=1. It reads
// the mark ServeHTTP recorded before anything could strip the marker, so it
// stays true after the query has been cleaned.
func markedRequest(r *http.Request) bool {
	marked, _ := r.Context().Value(heldMarkKey{}).(bool)
	return marked
}

// lruBypassed reports whether r must never be looked up in, nor stored
// into, the response LRU, on any route: a request that arrived carrying
// carlos_hold=1 (markedRequest), and a door-originated one
// (doorOriginated). It is the one predicate every LRU read and write
// checks: ServeHTTP's cacheable, maybeStore, and Cache.GetFor and
// GetForRoute themselves. carryCacheBypass hands it on to the next edge.
//
// The door is a caller's own route to its app, and it names the host it
// wants. Tito sends a root-domain page for go.tito.io/<slug> to the door as
// Host <slug>.go.tito.io, GET /<slug> (one-platform P15): the same CacheKey
// as the account's own public /<slug> page on that host. A shared entry
// would hand the account's themed page to the root origin, or the root's
// render to the account's public visitors. Neither side may see the other's
// answer, so door traffic never touches the LRU.
func lruBypassed(r *http.Request) bool {
	return markedRequest(r) || doorOriginated(r)
}

// doorOriginated reports whether r is, or may be, door traffic: it came
// through this edge's door (doorCallerFrom), a verified hop vouched it came
// through another edge's door (hopDoorFrom), or it arrived with the bypass
// mark (arrivedBypassed). No shared edge cache on the way reads or stores
// for it: the LRU, the page cache, the asset catch (local and far, and the
// home side of a far fill) and the image variants
// (TestEverySharedCacheAsksDoorOriginated).
//
// The guarantee needs the receiving edge to run this release: an older one
// ignores cacheBypassHeader. Every edge must be upgraded before a door
// that serves root-domain pages is turned on (one-platform U3).
func doorOriginated(r *http.Request) bool {
	if _, door := doorCallerFrom(r.Context()); door {
		return true
	}
	return hopDoorFrom(r.Context()) || arrivedBypassed(r)
}

// cacheBypassHeader is how one edge tells the next that a request it hands
// on must not use a shared response cache (carryCacheBypass): the hub down
// a tunnel or a link to the box that runs the app, and a sending edge on a
// backhaul. The receiving edge's LRU and page cache would otherwise take a
// door request for an ordinary one (one-platform P15 R1).
const cacheBypassHeader = tunnelclient.CacheBypassHeader

// cacheBypassKey is the context mark noteArrivingBypass sets.
type cacheBypassKey struct{}

// noteArrivingBypass records, before any branch reads or strips them,
// whether r arrived carrying cacheBypassHeader or hopDoorHeader, in any
// value, and deletes cacheBypassHeader so no app sees it.
//
// The mark is believed from anyone, without a signature, because all it
// does is make this one request skip the shared caches: a client gains
// nothing by sending it that a fresh query string would not give it. That
// is also why hopDoorHeader counts unverified: a genuine door backhaul
// whose hop or door signature fails here (outside the skew window, or
// during a mesh-key disagreement) goes on as an ordinary request, but
// still never reads or fills the cache. It grants nothing else: the rate
// limit, the guard and every other door exemption read only the verified
// marks (doorCallerFrom, hopDoorFrom).
func noteArrivingBypass(r *http.Request) *http.Request {
	_, bypass := r.Header[cacheBypassHeader]
	_, hopDoor := r.Header[hopDoorHeader]
	if !bypass && !hopDoor {
		return r
	}
	r.Header.Del(cacheBypassHeader)
	return r.WithContext(context.WithValue(r.Context(), cacheBypassKey{}, true))
}

// arrivedBypassed reports whether noteArrivingBypass marked r.
func arrivedBypassed(r *http.Request) bool {
	v, _ := r.Context().Value(cacheBypassKey{}).(bool)
	return v
}

// carryCacheBypass sets cacheBypassHeader on a request this edge hands to
// another edge when lruBypassed holds for the request it arrived as, and
// deletes it otherwise. Every tunnel dispatcher (tunnelRewrite) and the
// backhaul call it.
func carryCacheBypass(pr *httputil.ProxyRequest) {
	if lruBypassed(pr.In) {
		pr.Out.Header.Set(cacheBypassHeader, "1")
		return
	}
	pr.Out.Header.Del(cacheBypassHeader)
}

// isHeldStreamRequest reports whether r is a held-stream request (spec
// §3.1): a GET whose Accept names text/event-stream, which every
// EventSource sends, and not an upgrade.
func isHeldStreamRequest(r *http.Request) bool {
	if r.Method != http.MethodGet || isUpgradeRequest(r) {
		return false
	}
	for _, mt := range strings.Split(joinHeader(r.Header, "Accept"), ",") {
		mt, _, _ = strings.Cut(mt, ";")
		if strings.EqualFold(strings.TrimSpace(mt), "text/event-stream") {
			return true
		}
	}
	return false
}

// classifyHold is the edge-held streams classification (spec 2026-10-28
// §3.1) of r against up, the upstream this box will serve it from. An
// unmarked request passes unchanged. A marked request to a hibernating
// route (up.hibernating && up.route.Hibernate) is either a held-stream
// request (held true, query untouched: serveHeld strips it per leg) or
// answered 400 here (answered true). To a route served over a tunnel or
// fleet channel it passes untouched, for the receiving edge to classify. To
// any other route its marker is stripped, when strip is set, and it is
// served as an ordinary request. It reads the mark ServeHTTP recorded
// (markedRequest), never the query, so it can run again after the query
// has been cleaned.
//
// An app whose edge rules are not confirmed empty (rulesEmpty false, from
// holdableRules) is never held, here or downstream (#1689 R3 I3): its
// marked request is served like one to any other route, through the
// activator and the proxy, and its marker is stripped even on a tunnel or
// fleet forward row, so no box past this one holds it either. A held
// stream replays the request admitted at its start, leg after leg, which
// no later rules change could reach.
func classifyHold(w http.ResponseWriter, r *http.Request, up upstream, strip, rulesEmpty bool) (_ *http.Request, held, answered bool) {
	if !markedRequest(r) {
		return r, false, false
	}
	switch {
	case !rulesEmpty:
	case up.hibernating && up.route.Hibernate:
		if !isHeldStreamRequest(r) {
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
			return r, false, true
		}
		return r, true, false
	case up.viaTunnel:
		return r, false, false
	}
	if strip {
		r = withoutHoldMarker(r)
	}
	return r, false, false
}

// withoutHoldMarker returns a shallow copy of r whose query has every
// carlos_hold=1 pair removed and the rest kept byte for byte. r and its URL
// are left as they were.
func withoutHoldMarker(r *http.Request) *http.Request {
	q, marked := stripHoldMarker(r.URL.RawQuery)
	if !marked {
		return r
	}
	r2 := r.WithContext(r.Context())
	u := *r.URL
	u.RawQuery = q
	r2.URL = &u
	return r2
}

// answerHeldRetry writes the held-stream over-cap answer (one retry event,
// spec §3.6) with this edge's write deadline.
func (e *Edge) answerHeldRetry(w http.ResponseWriter) {
	d := DefaultHeldConfig.WriteDeadline
	if e.held != nil {
		d = e.held.cfg.WriteDeadline
	}
	writeHeldRetry(w, d)
}

// writeHeldClosed answers a held-stream request this edge stopped holding
// before its stream began: an empty event stream, which the browser's
// EventSource reconnects from as it does from a held stream closed by a
// reload (§3.4), and the new map routes the reconnect.
func writeHeldClosed(w http.ResponseWriter, deadline time.Duration) {
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Now().Add(deadline))
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_ = rc.Flush()
	_ = rc.SetWriteDeadline(time.Time{})
}

// holdsHost reports whether the upstream map now published names host as a
// hibernating route this edge holds streams for. An edge that has published
// no map yet (a bare Edge in a unit test) does not judge: true.
func (e *Edge) holdsHost(host string) bool {
	t := e.table()
	if t == nil {
		return true
	}
	u, ok := t.hosts[host]
	return ok && u.hibernating && u.route.Hibernate
}

// HeldWake tells this edge's held streams for host that it may have become
// admissible (the activator's held wake hook, SetHeldWakeHook). It never
// blocks.
func (e *Edge) HeldWake(host string) {
	if e.held != nil {
		e.held.wake(host)
	}
}

// cacheMaxBody reports the body-size ceiling recordingResponseWriter should
// enforce, or 0 when caching is disabled (recordingResponseWriter is never
// constructed with cacheable=true in that case, so the value is unused).
func (e *Edge) cacheMaxBody() int {
	if e.cache == nil {
		return 0
	}
	return e.cache.maxBodyBytes
}

// maybeStore inspects a recorded response and caches it if it qualifies:
// 2xx status, a Cache-Control that names a positive shared-cache lifetime
// (s-maxage, else max-age — see parseMaxAge), and none of the per-visitor
// markers below. This cache is shared across every visitor of a
// host and caching is unconditional per route (not opt-in per app), so each
// refusal here is the only thing standing between one visitor's response and
// everyone else's:
//
//   - Cache-Control: private — the app itself saying "one visitor only".
//   - Set-Cookie — the response carries per-visitor state (a session id, a
//     CSRF token); replaying it would hand that cookie to later visitors.
//     As a trailer too (hasTrailerSetCookie): the cached header map replays
//     trailers on every hit.
//   - an Authorization header on the REQUEST — the response is presumed
//     private per RFC 9111 §3.5, unless Cache-Control explicitly says public,
//     which is the app asserting the response is safe to share.
//   - Vary: Cookie — varying by cookie would defeat correctness per-visitor.
//   - Vary: X-Carlos-Forwarded-Proof — the edge signs that header afresh for
//     every request, so no two visitors' values ever agree.
//   - Vary: * — RFC 9111 §4.1 / RFC 9110 §12.5.5: the response depends on
//     something request headers can't capture, so it is never reusable from
//     a shared cache.
//
// The stored TTL is clamped to DefaultCacheMaxTTL so a lost purge always
// self-heals within a bounded window.
//
// Two refusals are NOT made here because they have to be made earlier, where
// the route is still in hand: Kind=="status" and Kind=="static" responses
// are never admitted at all. See the cacheable computation in ServeHTTP for
// why.
func (e *Edge) maybeStore(key CacheKey, rec *recordingResponseWriter) {
	if e.cache == nil || !rec.cacheable || rec.truncated {
		return
	}
	// ServeHTTP's cacheable refuses these already; checked again here so a
	// store path that forgets cannot put a door answer in the LRU.
	if lruBypassed(rec.request) {
		return
	}
	// A response that opted into the page cache (Carlos-Page-Cache: on, read
	// by takePageMark) is the page cache's, never this LRU's: its lifetime
	// may be a year, and it is cleared by the page cache's rules, not by a
	// five-minute ceiling (page cache design §5.3).
	if m := pageMarkOf(rec.request); m != nil && m.Marked {
		return
	}
	if rec.status < 200 || rec.status >= 300 {
		return
	}
	// Another box's answer, relayed after this box's wake met its lease
	// (#1815): that box served it, and stores it if it may.
	if o := outcomeFrom(rec.request); o != nil && o.relayed {
		return
	}
	cc := joinHeader(rec.Header(), "Cache-Control")
	ttl, ok := parseMaxAge(cc)
	if !ok || ttl <= 0 {
		return
	}
	if len(rec.Header().Values("Set-Cookie")) > 0 || hasTrailerSetCookie(rec.Header()) {
		return
	}
	if len(rec.request.Header.Values("Authorization")) > 0 && !hasCCDirective(cc, "public") {
		return
	}
	if ttl > DefaultCacheMaxTTL {
		ttl = DefaultCacheMaxTTL
	}
	// The refusals below read the RAW joined field value, before any
	// canonicalization, and compare case-insensitively: whatever normalizing
	// happens downstream, "Vary: *" and "Vary: cookie" must be refused in every
	// spelling and on every line they can arrive in.
	vary := joinHeader(rec.Header(), "Vary")
	if vary != "" {
		for _, h := range strings.Split(vary, ",") {
			h = strings.TrimSpace(h)
			// The forwarded proof is signed afresh for every request
			// (forwardproof.go), so a response that varies on it is
			// one visitor's, every time, like Vary: Cookie.
			if h == "*" || strings.EqualFold(h, "Cookie") || strings.EqualFold(h, edgeproof.Header) {
				return
			}
		}
		// The same computation GetFor replays at lookup time — both call
		// varyValue, which canonicalizes the name list itself, so the store key
		// and the lookup key can never drift on either count.
		key.VaryValue = varyValue(rec.request, vary)
	}
	// vary is handed to Put as well as consumed here: Put canonicalizes it the
	// same way varyValue just did and stores it with the entry, as part of its
	// key, so a later GetFor can replay this exact selection against a later
	// request — and so a response that varies by different headers, or doesn't
	// vary at all, becomes a variant beside this one rather than a replacement
	// for it.
	resp := &CachedResponse{
		StatusCode: rec.status,
		Header:     rec.Header().Clone(),
		Body:       rec.body,
		StoredAt:   time.Now(),
		TTL:        ttl,
	}
	// Tagged with the resolved serving route and its generation (spec
	// §7.2). A managed response that no generation is recorded for (it
	// reached the process before any generation was current) is not stored:
	// nothing could later prove it current.
	if rec.genManaged {
		route, n, ok := servedGen(rec.request)
		if !ok {
			return
		}
		resp.Route, resp.Gen = route, n
	}
	resp.Served = rec.served
	e.cache.Put(key, vary, resp)
}

// servedIdentity is the selected route as the response LRU keys its hits
// (#1733): host, account and app. A prefix pointed at another route, or a
// hostname re-stamped to another tenant, makes earlier entries misses.
func servedIdentity(rt registry.Route) string {
	return rt.Host + "\x00" + release.RouteAccount(rt) + "\x00" + rt.App
}

// hasTrailerSetCookie reports whether h carries a Set-Cookie TRAILER. An
// undeclared trailer reaches the recorder under the raw key
// "Trailer:Set-Cookie" (httputil re-adds it with http.TrailerPrefix after the
// body), which the Set-Cookie check above never sees, and writeCached would
// replay it to every later visitor as a trailer. The key is not canonical
// (the colon stops CanonicalMIMEHeaderKey), so it is matched by hand.
func hasTrailerSetCookie(h http.Header) bool {
	for k, v := range h {
		if name, ok := strings.CutPrefix(k, http.TrailerPrefix); ok && strings.EqualFold(name, "Set-Cookie") && len(v) > 0 {
			return true
		}
	}
	return false
}

// joinHeader returns every line of one header field as a single comma-joined
// value. RFC 9110 §5.3: a field may legally appear on multiple lines and that
// is identical in meaning to one comma-joined line — which is exactly what
// http.Header.Add produces, and exactly how layered middleware emits
// list-valued fields (compression adds Vary: Accept-Encoding, the session
// layer separately adds Vary: Cookie; one handler sets Cache-Control:
// max-age=600 and an auth wrapper adds Cache-Control: private).
//
// Every Cache-Control and Vary question this file asks goes through here
// because http.Header.Get returns ONLY the first line: reading either field
// with Get made every later line invisible, so a second line saying "private"
// or "Cookie" silently failed to refuse the response. Joining with ", " keeps
// the result a well-formed field value for the comma-splitting parsers below.
func joinHeader(h http.Header, name string) string {
	return strings.Join(h.Values(name), ", ")
}

// canonicalVaryNames reduces a Vary field value to the set of header names it
// selects on, in one canonical form: split on commas (a Vary may be comma-
// joined from several lines — see joinHeader), trimmed, empty tokens dropped,
// case-canonicalized, deduplicated and sorted.
//
// Everything downstream — the Vary component of the cache key, the specificity
// count, and the order varyValue renders values in — is derived from THIS list
// rather than from the raw field value, so spellings that mean the same thing
// share one cache slot instead of splitting the URL's variant allowance into
// near-duplicates: "Vary: accept-encoding" and "Vary: Accept-Encoding" are one
// scheme, and so are "Vary: A, B" and "Vary: B, A" (RFC 9110 §5.1: field names
// are case-insensitive; §12.5.5 gives the Vary list no ordering meaning).
//
// A Vary of only separators ("Vary: , , ,") yields no names at all, which is
// exactly a response that selects on nothing: it canonicalizes to "", takes the
// no-Vary path through Put and matches(), and has specificity 0.
func canonicalVaryNames(vary string) []string {
	var names []string
	for _, h := range strings.Split(vary, ",") {
		h = strings.TrimSpace(h)
		if h == "" {
			continue
		}
		h = textproto.CanonicalMIMEHeaderKey(h)
		if slices.Contains(names, h) {
			continue
		}
		names = append(names, h)
	}
	slices.Sort(names)
	return names
}

// canonicalVary renders canonicalVaryNames back as a field value. This is the
// form stored in cacheFullKey.Vary, so key equality is spelling-independent.
func canonicalVary(vary string) string {
	return strings.Join(canonicalVaryNames(vary), ", ")
}

// varyValue concatenates r's values for each header the response's Vary list
// names, in canonical name order, so the same selecting headers with the same
// request values always produce the same bucket (standard HTTP Vary semantics;
// RFC 7234 §4.1). Both the store path (maybeStore) and the lookup path
// (cacheEntry.matches) render through this one function, so the two can never
// disagree about either the canonicalization or the rendering.
//
// Each value is LENGTH-PREFIXED — "Name=<len>:<value>;" — which is what makes
// the rendering injective for a given name list. Without the prefix the
// separators were forgeable from inside a header value: under Vary: A, B a
// request sending A: "u;B=v", B: "w" rendered "A=u;B=v;B=w;", byte-identical to
// A: "u", B: "v;B=w" — two different requests sharing one cache slot, so
// whichever stored first had its body served to the other. A length prefix
// cannot be forged from within the value it measures: the reader takes exactly
// len bytes, so no content can be mistaken for structure.
//
// The request side reads all of a header's lines (joinHeader), so two requests
// that differ only in how they split a varied-on header still land in the same
// bucket, which is what RFC 9110 §5.3 says they mean.
//
// A value is the one the BACKEND received, not the one the client sent: Vary
// names request headers as the origin saw them. For almost every header the
// two are the same bytes. The forwarding headers are the exception
// (forwardedVaryHeaders): every proxy here deletes the client's and writes
// its own in setForwarded, so two clients that both sent no X-Forwarded-For
// reach the backend with two different ones. Read from the inbound request,
// a backend's honest Vary: X-Forwarded-For selected nothing, and one
// client's answer was served to the next (hunt H5-M4). Those names are read
// from forwardedView instead, which runs setForwarded itself.
func varyValue(r *http.Request, vary string) string {
	var b strings.Builder
	var fwd http.Header // forwardedView(r), built on first need
	for _, h := range canonicalVaryNames(vary) {
		src := r.Header
		if forwardedVaryHeaders[h] {
			if fwd == nil {
				fwd = forwardedView(r)
			}
			src = fwd
		}
		v := joinHeader(src, h)
		b.WriteString(h)
		b.WriteByte('=')
		b.WriteString(strconv.Itoa(len(v)))
		b.WriteByte(':')
		b.WriteString(v)
		b.WriteByte(';')
	}
	return b.String()
}

// forwardedVaryHeaders are the request headers the edge's proxies rewrite
// rather than pass on (setForwarded; httputil.ReverseProxy's Rewrite path
// deletes all four before Rewrite runs). varyValue reads them from
// forwardedView. Canonical names, as canonicalVaryNames yields them.
var forwardedVaryHeaders = map[string]bool{
	"Forwarded":         true,
	"X-Forwarded-For":   true,
	"X-Forwarded-Host":  true,
	"X-Forwarded-Proto": true,
}

// forwardedView is the forwarding headers as the backend receives r: what
// setForwarded writes on a fresh outbound header, which is what every Rewrite
// in this package starts from, since ReverseProxy has already deleted the
// inbound ones. Running setForwarded itself, rather than restating it, keeps
// the cache's view and the proxy's from drifting: the verified hop's chain,
// the door's scheme and the linked request's public host all come out as
// the proxy would send them. The forwarded proof is left unsigned here (the
// key is masked): it is never a cache input, since maybeStore refuses a Vary
// that names it.
func forwardedView(r *http.Request) http.Header {
	in := r.WithContext(context.WithValue(r.Context(), forwardKeyCtx{}, []byte(nil)))
	out := &http.Request{Header: http.Header{}}
	setForwarded(&httputil.ProxyRequest{In: in, Out: out})
	return out.Header
}

// parseMaxAge extracts the freshness lifetime a SHARED cache should use from a
// Cache-Control header. Returns ok=false for "no-store", "no-cache", "private",
// or a missing/malformed lifetime — any of which mean "don't cache this in a
// shared cache."
//
// s-maxage wins over max-age when both are present (RFC 9111 §5.2.2.10: it
// overrides max-age for a shared cache, and a private cache ignores it). That
// is the only directive pair an origin has for telling the two caches apart,
// and it is what makes a purge effective end to end: "s-maxage=120, max-age=0"
// asks the edge to hold the response for two minutes and every browser to
// revalidate, so a purge here is not left with a client-side tail it cannot
// reach. Reading only max-age left an origin one number for both caches — a
// long one bought edge caching at the cost of stale browsers after a purge, a
// short one freshened browsers by giving up the traffic the cache exists to
// absorb, and the correct pair above read as max-age=0 and turned edge caching
// off entirely (issue #403; tito PRO-4758/PRO-4759).
//
// max-age alone still means exactly what it did. Nothing can have depended on
// s-maxage being ignored, because ignoring it is what made it unusable.
//
// The whole header is scanned before any lifetime is honored, so a
// "max-age=600, private" (directives in either order, and "private" in its
// field-name form private="Set-Cookie") is refused rather than cached because
// max-age happened to come first — and, for the same reason, the two spellings
// "s-maxage=120, max-age=0" and "max-age=0, s-maxage=120" mean the same thing.
// A malformed argument on EITHER directive refuses the response whichever order
// it arrives in, rather than falling back to the other one: an origin that
// cannot state its lifetime is not asking for a guess.
//
// s-maxage is deliberately NOT read as an override of the Authorization
// refusal in maybeStore, though RFC 9111 §3.5 permits that: making a response
// to an authenticated request shareable stays an explicit "public", because
// declining to cache is the safe direction and the origin already has the word
// for it.
func parseMaxAge(cc string) (time.Duration, bool) {
	var ttl, shared time.Duration
	found, sharedFound := false, false
	for name, arg := range ccDirectives(cc) {
		switch name {
		case "no-store", "no-cache", "private":
			return 0, false
		case "max-age":
			d, ok := parseDeltaSeconds(strings.TrimSpace(arg))
			if !ok {
				return 0, false
			}
			ttl, found = d, true
		case "s-maxage":
			d, ok := parseDeltaSeconds(strings.TrimSpace(arg))
			if !ok {
				return 0, false
			}
			shared, sharedFound = d, true
		}
	}
	if sharedFound {
		return shared, true
	}
	if !found {
		return 0, false
	}
	return ttl, true
}

// maxDeltaSeconds is the ceiling parseDeltaSeconds saturates to: a hundred
// years, far past any cap a caller applies (five minutes in the shared cache,
// 365 days for the asset cache) and far short of overflowing a Duration.
const maxDeltaSeconds = 100 * 365 * 24 * time.Hour

// parseDeltaSeconds reads a max-age or s-maxage argument. RFC 9111 1.2.2
// defines delta-seconds as 1*DIGIT: ASCII digits only, so no sign, no spaces,
// no suffix, no hex. Anything else is malformed and refuses the response.
// Syntax is checked before the number is, because strconv reports overflow
// without looking at the characters after it, so "99999999999999999999oops"
// must not reach the saturation below. A well-formed number too large for a
// Duration saturates to maxDeltaSeconds before it is multiplied, so a value
// like 18446744074 cannot wrap into a few hundred milliseconds; the caller's
// own cap then applies to the ceiling.
//
// parseMaxAge trims the argument first, because the edge has always tolerated
// whitespace around the "=" ("s-maxage = 120") and a test pins it; the number
// itself is strict.
func parseDeltaSeconds(arg string) (time.Duration, bool) {
	if arg == "" {
		return 0, false
	}
	for i := 0; i < len(arg); i++ {
		if arg[i] < '0' || arg[i] > '9' {
			return 0, false
		}
	}
	secs, err := strconv.ParseUint(arg, 10, 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return 0, false
	}
	if err != nil || secs > uint64(maxDeltaSeconds/time.Second) {
		return maxDeltaSeconds, true
	}
	return time.Duration(secs) * time.Second, true
}

// hasCCDirective reports whether cc carries the named directive.
func hasCCDirective(cc, want string) bool {
	for name := range ccDirectives(cc) {
		if name == want {
			return true
		}
	}
	return false
}

// ccDirectives iterates a Cache-Control header as (lowercased name, argument)
// pairs; the argument is "" for a bare directive. One parse shape for every
// directive question this file asks.
func ccDirectives(cc string) func(func(string, string) bool) {
	return func(yield func(string, string) bool) {
		for _, part := range strings.Split(cc, ",") {
			name, arg, _ := strings.Cut(strings.TrimSpace(part), "=")
			if !yield(strings.ToLower(strings.TrimSpace(name)), arg) {
				return
			}
		}
	}
}

// writeCached replays a cached response verbatim onto w.
func writeCached(w http.ResponseWriter, resp *CachedResponse) {
	h := w.Header()
	for k, v := range resp.Header {
		h[k] = v
	}
	w.WriteHeader(resp.StatusCode)
	w.Write(resp.Body)
}

// recordingResponseWriter captures a response as it's written so it can be
// cached afterward, while still passing bytes through to the real client
// immediately (no buffering delay for the requester). Recording stops
// (silently, not an error) once the body exceeds maxBody — that response is
// simply never cached, per maybeStore's rec.truncated check.
type recordingResponseWriter struct {
	http.ResponseWriter
	request   *http.Request
	cacheable bool
	// genManaged: the response came through appSocketProxy, so maybeStore
	// stores it only tagged with the generation that served it.
	genManaged bool
	// served is the selected route's identity (servedIdentity), stamped on
	// the stored response as it was when this request was dispatched, so a
	// write still in flight across a remap is tagged with the route that
	// produced it (#1733).
	served    string
	maxBody   int
	status    int
	body      []byte
	truncated bool
	wroteHdr  bool
}

func (r *recordingResponseWriter) WriteHeader(status int) {
	// 1xx responses (103 Early Hints, forwarded by httputil.ReverseProxy)
	// precede the final status; latching one would record it as THE status
	// and maybeStore's 2xx check would then refuse the real response that
	// follows. Pass them through and keep waiting for the final one.
	if status < 200 {
		r.ResponseWriter.WriteHeader(status)
		return
	}
	if !r.wroteHdr {
		r.status = status
		r.wroteHdr = true
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *recordingResponseWriter) Write(p []byte) (int, error) {
	if !r.wroteHdr {
		r.WriteHeader(http.StatusOK)
	}
	if r.cacheable && !r.truncated {
		if len(r.body)+len(p) > r.maxBody {
			r.truncated = true
			r.body = nil
		} else {
			r.body = append(r.body, p...)
		}
	}
	return r.ResponseWriter.Write(p)
}

// Hijack forwards to the underlying ResponseWriter's http.Hijacker, when it
// implements one — the same optional-interface pattern the stdlib itself
// uses. ServeHTTP special-cases upgrade requests before ever constructing a
// recordingResponseWriter (see isUpgradeRequest), so this method is not
// expected to be called on the hot path today; it exists so the wrapper type
// is never itself the reason a hijack fails, matching http.ResponseWriter
// wrapper conventions generally.
func (r *recordingResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hj, ok := r.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("edge: underlying ResponseWriter does not support http.Hijacker")
	}
	return hj.Hijack()
}

// Unwrap gives http.NewResponseController the writer below, so a deadline
// set through the recorder reaches the connection (answerWithoutBody,
// finishEarlyAnswer); Flush and Hijack stay the recorder's own.
func (r *recordingResponseWriter) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// Flush forwards to the underlying ResponseWriter's http.Flusher, when it
// implements one — needed so a recorded (non-upgrade) response can still
// stream incrementally to the real client, e.g. Server-Sent Events, instead
// of buffering until the handler returns.
func (r *recordingResponseWriter) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// unknownHost answers a request for a host we don't serve: a redirect to the
// fallback (302 — a typo'd host must not be cached as permanently moved), or
// the classic 404 when no fallback is configured.
//
// A host under one of this deployment's own domains is answered with the
// pending page instead (pending.go): it may be a host created a moment ago
// that this edge has not heard about yet, and a dead end for it strands the
// visitor where a retry would have worked.
func (e *Edge) unknownHost(w http.ResponseWriter, r *http.Request) {
	if e.refuseDemoRequest(w, r) {
		return
	}
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if e.underPlatformDomain(host) {
		e.pendingHost(w, r, host)
		return
	}
	if e.fallbackURL != "" {
		http.Redirect(w, r, e.fallbackURL, http.StatusFound)
		return
	}
	http.Error(w, "unknown host", http.StatusNotFound)
}

// httpFallbackHandler is the non-ACME :80 handler passed to
// autocert.Manager.HTTPHandler (RunWithActivatorReady): known hosts get the
// classic redirect to https (GET/HEAD only, 302); unknown hosts go to the
// fallback URL instead of a redirect into a doomed TLS handshake (no cert
// will ever exist for them).
//
// This gate uses lookupUpstream (and, since the backhaul, the home map), NOT
// Allowed: "does something answer this host on 443?" is a ROUTING question
// (lookupUpstream's job, including its one-label wildcard-alias fallback, plus
// the deployment's other edges), not an issuance question (Allowed's job,
// deliberately exact-only — see its own doc comment). A wildcard-alias
// host like paul.woodstar.app resolves fine on 443 via the wildcard cert, so
// plain http:// must redirect it rather than 404. This is safe to widen past
// Allowed's exact match because a redirect grants nothing: it's a 302 to the
// SAME host on 443, never a new ACME order — the attacker-supplied-label
// hazard that keeps Allowed narrow does not apply here.
//
// The ACME HTTP-01 challenge path is untouched by this: m.HTTPHandler (the
// caller) checks the /.well-known/acme-challenge/ prefix — and runs its OWN
// hostPolicy, which IS Allowed — before ever falling through to this
// handler, so a challenge request never reaches lookupUpstream at all.
func (e *Edge) httpFallbackHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = lowerRequestHost(r.Host)
		if e.redirectDemoRequest(w, r) {
			return
		}
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		// The load balancer's health check (region HA spec 2 §6, lbhealth.go):
		// any host, so it comes before every host-based branch. Inert with
		// region HA off.
		if e.lbHealthAnswer(w, r) {
			return
		}
		// The steering hostname answers here too (ServeHTTP's own first
		// branch, and the same reasoning): the health check is HTTPS today,
		// but a :80 probe — or an operator's curl — must not be handed this
		// edge's fallback redirect for a name that is deployment
		// infrastructure.
		if e.steeringProbe(w, r, host) {
			return
		}
		// The reserved tunnel hostname is answered by the hub itself on 443
		// (ServeHTTP, and Allowed's same check for issuance) but is not a
		// registry route, so lookupUpstream alone never sees it — without this,
		// plain http://<tunnel-host>/ fell through to unknownHost instead of
		// redirecting like every other routable host.
		routable := e.tunnels != nil && host == e.tunnels.Host()
		if !routable {
			_, routable = e.lookupUpstream(host)
		}
		if !routable {
			// A host this box does not serve but another box HOMES: 443
			// backhauls it (the hop, edge.go's backhaul), so :80 must send the
			// visitor there rather than 404 an app that is up — a first-time
			// visitor typing a bare hostname lands on whichever edge DNS
			// picked, which in a steered deployment is routinely not the home.
			// Home() is the same wildcard-capable lookup the dial uses, is
			// nil-safe (no deployment store ⇒ no answer), and excludes this
			// box's own hosts, so a single-box deployment is untouched.
			//
			// No hop logic here on purpose: the hop dials 443, so a verified
			// hop can never arrive on this handler at all.
			_, _, routable = e.homes.Load().Home(host)
		}
		if !routable {
			e.unknownHost(w, r)
			return
		}
		if r.Method != "GET" && r.Method != "HEAD" {
			http.Error(w, "Use HTTPS", http.StatusBadRequest)
			return
		}
		// Only a rooted path may follow the host: a rootless target
		// ("x:@evil.example/p", "*") would otherwise splice itself onto the
		// authority. Twin of console.redirectTarget (console imports edge).
		uri := r.URL.RequestURI()
		if !strings.HasPrefix(uri, "/") {
			uri = "/"
		}
		http.Redirect(w, r, "https://"+host+uri, http.StatusFound)
	})
}

// Watch polls the registry for writes from other processes (`carlos add`
// etc., without needing rights to signal us) every 2s and reloads on change.
// It polls a cheap fingerprint of the routes table rather than PRAGMA
// data_version: the pragma proved blind to cross-process commits on Eleven's
// production box (a modernc/sqlite WAL-visibility quirk under long-lived
// connections). registry.Fingerprint opens a FRESH connection per poll — a
// brand-new connection reads the latest committed state by construction
// (see registry.List's comment for the stale-WAL-snapshot history). Opening
// SQLite costs about a millisecond; at one poll every two seconds that is
// nothing. Returns when stop closes; SIGHUP-forced reloads live in Run.
func (e *Edge) Watch(stop <-chan struct{}) {
	log.Printf("edge: registry watcher armed (2s fingerprint poll)")
	// No baseline-only first tick: the first observed fingerprint also
	// triggers a reload, so a route added between the edge's startup reload
	// and this poll can't be silently baselined away. (Eleven's version has
	// that gap; one redundant reload at startup is the cost of closing it.)
	var last string
	errs := 0
	reloadErrs := 0
	tickC := e.watchTick // a test's ticks; nil in production
	if tickC == nil {
		tick := time.NewTicker(2 * time.Second)
		defer tick.Stop()
		tickC = tick.C
	}
	for {
		select {
		case <-stop:
			return
		case <-tickC:
		}
		fp, err := e.reg.Fingerprint()
		if err != nil {
			errs++
			if errs == 1 || errs%300 == 0 {
				log.Printf("edge: registry-watch poll error (#%d): %v", errs, err)
			}
			continue
		}
		errs = 0
		// The edge's own loop is alive, its routing table readable, and the
		// :443 path's shared lock free (region HA spec 2 §6, servingPathLive).
		// A wedged poll or a wedged request path stops beating.
		if e.lbHealth != nil && e.servingPathLive() {
			e.lbHealth.EdgeBeat(time.Now())
		}
		// A reload owed (noteReloadDone: an armed edge's failed reload,
		// whoever ran it) is made even when the fingerprint has not moved.
		changed := fp != last
		if !changed && !e.reloadOwed.Load() {
			continue
		}
		// last is baselined only on a SUCCESSFUL reload: a fleet detach is a
		// revocation, and if Reload fails on this tick, the fingerprint it
		// was meant to apply must not be discarded — baselining it here
		// (before Reload runs) would make the change invisible to every
		// later tick until some UNRELATED write moves the fingerprint again,
		// silently sitting on a revocation that never took effect. Leaving
		// last unchanged means the very next tick sees the same fp != last
		// and retries.
		if err := e.Reload(); err != nil {
			reloadErrs++
			if reloadErrs == 1 || reloadErrs%300 == 0 {
				log.Printf("edge: registry-watch reload failed (#%d): %v", reloadErrs, err)
			}
			continue
		}
		reloadErrs = 0
		// Reload returned nil, so it has swapped and swept (it holds
		// reloadMu to return), and fp was read before it took the lock: the
		// state fp names is never newer than the map it published.
		if h := e.hooks; h != nil && h.beforeRecord != nil {
			h.beforeRecord(fp)
		}
		last = fp
		if h := e.hooks; h != nil && h.afterRecord != nil {
			h.afterRecord(fp)
		}
		if changed {
			log.Printf("edge: registry changed — reloaded (%d route(s))", len(e.current()))
		} else {
			log.Printf("edge: retried a failed reload (registry unchanged), reloaded (%d route(s))", len(e.current()))
		}
	}
}

// versionHeader wraps next so every response also carries
// X-Carlos-Version: ver — the deploy watch's proof (carlos-deploy spec §7)
// that this route is serving the version it was told to. It wraps the
// finished handler rather than reaching inside it, so it never interferes
// with a ReverseProxy's ModifyResponse purge-header hook or the activator's
// dispatch — both already ran (or will run inside next) by the time this
// sets the header.
func versionHeader(ver string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Carlos-Version", ver)
		next.ServeHTTP(w, r)
	})
}

// UnixProxy is unixProxy for callers outside this package — the scheduled-work
// runner in internal/host, which delivers a tick to a route's own socket and
// must NOT take it through the edge's cache, compression or usage layers: a
// tick is platform traffic, not a visitor's request.
func UnixProxy(socketPath string) http.Handler { return unixProxy(socketPath) }

// unixProxy reverse-proxies to a backend listening on a unix socket,
// preserving the client's Host header (so the backend sees the real hostname)
// and passing WebSocket upgrades straight through.
func unixProxy(socketPath string) *httputil.ReverseProxy {
	dialer := &net.Dialer{}
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			setForwarded(pr)
			setGeo(pr, false) // geoip spec §8.3: after hop-header removal, from the request's one answer
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = "carlos" // placeholder; the unix dialer ignores it
			pr.Out.Host = pr.In.Host   // backend sees the real hostname
			scrubInboundPurgeHeader(pr)
		},
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialUnixWithRetry(ctx, dialer, socketPath)
			},
			// Bound idle keep-alives so proxies replaced on reload don't leak
			// their pooled connections + reader goroutines on the long-running
			// edge.
			MaxIdleConns:    32,
			IdleConnTimeout: 90 * time.Second,
		},
		ErrorHandler: defaultProxyError(proxyCause),
	}
}

// tcpProxy reverse-proxies to a TCP upstream at http://addr with the same
// Host preservation and idle bounds as unixProxy — this is what lets
// whole-app tenants sit behind the edge without unix-socket support.
//
// A loopback upstream is this box's own process, so a refused dial there is
// a restart in progress: the dial is retried for hold.dial (one deadline
// fixed per dial) instead of 502ing at once. hold.dial <= 0, or a remote
// addr, dials once. Either way the dial is tcpUpstreamDialer's (hold.dialer
// is nil in production), which refuses link-local and IMDS addresses and
// gives up on a connect after tcpUpstreamDialTimeout.
func tcpProxy(addr string, hold localHold) *httputil.ReverseProxy {
	dial := hold.dialer
	if dial == nil {
		dial = tcpUpstreamDialer().DialContext
	}
	tr := &http.Transport{
		MaxIdleConns:    32,
		IdleConnTimeout: 90 * time.Second,
		DialContext:     dial,
	}
	if hold.dial > 0 && isLocalUpstream(addr) {
		tr.DialContext = func(ctx context.Context, network, a string) (net.Conn, error) {
			return retryLocalDial(ctx, time.Now().Add(hold.dial), func(actx context.Context) (net.Conn, error) {
				return dial(actx, network, a)
			})
		}
	}
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			setForwarded(pr)
			setGeo(pr, false) // geoip spec §8.3: after hop-header removal, from the request's one answer
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = addr
			pr.Out.Host = pr.In.Host // backend sees the real hostname
			scrubInboundPurgeHeader(pr)
		},
		Transport:    tr,
		ErrorHandler: defaultProxyError(proxyCause),
	}
}

// errNoLiveUpstream is the sentinel multiProxy's dialer returns when a probed
// route has nothing left to try — an empty live set, or every live upstream
// refusing the dial inside this one request — or, for a route with a local
// upstream, when its D10b hold ends first. multiProxy's ErrorHandler turns
// it into 503 + Retry-After: 2, the same "nobody is home right now, come back
// shortly" answer errFleetDark gets, rather than the ReverseProxy default's
// 502 (which reads as "your backend is broken" and is what an UNPROBED addr
// route still correctly returns).
//
// It never escapes the route it came from: each multiProxy has its own
// ErrorHandler, and the only thing that can produce this error is that
// proxy's own DialContext.
var errNoLiveUpstream = errors.New("edge: no live upstream")

// multiDialHost is the placeholder authority multiProxy's Rewrite puts on the
// outbound URL. Nothing ever resolves it: DialContext ignores the address
// entirely and dials the live set instead. `.invalid` is the reserved TLD for
// exactly this (RFC 2606), so if it ever DID reach a resolver — a wiring
// mistake — it fails immediately and visibly rather than hitting somebody's
// wildcard DNS.
const multiDialHost = "multi.invalid"

// multiDialTimeout bounds ONE dial attempt. Per attempt, not per request: a
// route with three upstreams whose first two are black-holed must still reach
// the third, and a single request-wide budget would spend it all on the first
// dead box. Three seconds is long enough for a loaded box on a real network to
// complete a handshake and short enough that a fully dark route answers its
// 503 well inside any sane client timeout.
const multiDialTimeout = 3 * time.Second

// multiProxy reverse-proxies a probed addr route across its live upstreams
// (prober.go). Same Host preservation and purge-header discipline as tcpProxy;
// what it adds is where the bytes go.
//
// It takes the host and not the route's addr list because the addr list is not
// its input: the prober owns it (Reload hands the same list to Sync), and the
// only set this proxy may dial is the LIVE one. Closing over the configured
// addrs as well would create a second, staler copy of the route's upstreams
// and invite exactly the fallback the design forbids — dialing a box the probe
// has already declared dead.
//
// Selection happens in DialContext, not in Rewrite, and that is the whole
// design. A dial is the last moment at which NOTHING has been sent: the
// request body is untouched and no response has begun, so a refused upstream
// can be ejected and the next one tried inside the same request, with the
// client none the wiser. Retrying one layer up (at RoundTrip) would mean
// replaying a request that may already have had its body consumed, which is
// only safe for a subset of requests — this way it is safe for all of them.
//
// The live set is read PER REQUEST rather than captured, mirroring
// fleetProxy/tunnelProxy: an upstream that fails away (or rejoins) between two
// requests is picked up with no Reload needed.
//
// Keep-alives to upstreams are off, which is a real cost paid for two real
// properties. The stdlib pools connections by the outbound URL's authority,
// and every request through this proxy carries the same placeholder one — so a
// pooled connection would be reused regardless of WHICH upstream it goes to.
// That would (a) pin a route to whichever upstream happened to answer first,
// making the round-robin below decorative, and (b) survive an Eject: the
// upstream the prober just took out of rotation would keep serving traffic
// over the connection already in the pool. Correct failover is worth a TCP
// handshake per request to a backend that is, in every deployment this exists
// for, on the same network. The unprobed tcpProxy path keeps its pool
// untouched.
func multiProxy(host string, p *proberSet, hold localHold) *httputil.ReverseProxy {
	// Per-ROUTE cursor: closed over by this proxy alone, so two routes cannot
	// interleave their rotations (a global counter would make a two-upstream
	// route's balance depend on the request rate of every other route on the
	// box). Reload builds a new proxy, so the cursor resets with the route's
	// upstream set — which is what you want, since the set it was counting
	// over no longer exists.
	var cursor atomic.Uint64
	dial := hold.dialer
	if dial == nil {
		dial = upstreamDialer().DialContext // refuses link-local and IMDS
	}
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			setForwarded(pr)
			setGeo(pr, false) // geoip spec §8.3: after hop-header removal, from the request's one answer
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = multiDialHost // placeholder; the dialer below ignores it
			pr.Out.Host = pr.In.Host        // backend sees the real hostname
			scrubInboundPurgeHeader(pr)
		},
		Transport: &http.Transport{
			// The dialer works in passes (D10b, spec §3). A pass walks a fresh
			// Live snapshot once; a host with no local upstream gets one pass,
			// as before. A host with a local upstream, when a pass connects
			// nothing, waits 100ms and passes again until its hold ends: the
			// local upstream is restarting, and the prober will readmit it.
			// Only the live set is ever dialed, so a held request waits for
			// readmission; it never dials an ejected upstream itself.
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				holdFor, local := p.Hold(host)
				// One deadline, fixed on entry, bounds every attempt and
				// every wait between passes.
				var deadline time.Time
				if local {
					deadline = time.Now().Add(holdFor)
				}
				var (
					lastErr error
					tried   int
				)
				noLive := func() error {
					if tried == 0 {
						if local {
							return fmt.Errorf("%w for %s within its %v hold", errNoLiveUpstream, host, holdFor)
						}
						return errNoLiveUpstream
					}
					return fmt.Errorf("%w for %s: %d dial(s) refused, last: %v",
						errNoLiveUpstream, host, tried, lastErr)
				}
				for {
					live := p.Live(host)
					if len(live) > 0 {
						// Start where the last pass left off, then walk the
						// whole snapshot once. Snapshot rather than re-reading
						// Live per attempt: each Eject below shrinks the live
						// set, and re-reading would skip untried upstreams as
						// the list moved under us.
						//
						// The index arithmetic stays in uint64 all the way to
						// the modulo. Converting the counter to int first would
						// wrap NEGATIVE once it passed 2^31 on a 32-bit box
						// (the Pi fleet), and Go's modulo keeps the sign — so
						// the very next request after that wrap would index out
						// of range and panic the edge.
						start := cursor.Add(1) - 1
						n := uint64(len(live))
						for i := range live {
							if err := ctx.Err(); err != nil {
								// The client went away (or the request deadline
								// expired) mid-loop. Stop, and do NOT eject: a
								// dial we abandoned says nothing about the
								// upstream's health, and marking it down here
								// would take a healthy box out of rotation
								// because one user hit stop.
								return nil, err
							}
							addr := live[(start+uint64(i))%n]
							// Each attempt ends at the earlier of
							// multiDialTimeout and the hold's deadline.
							until := time.Now().Add(multiDialTimeout)
							if local && deadline.Before(until) {
								until = deadline
							}
							actx, cancel := context.WithDeadline(ctx, until)
							conn, err := dial(actx, network, addr)
							cancel()
							if err == nil {
								return conn, nil
							}
							lastErr = err
							tried++
							if ctx.Err() != nil {
								return nil, err // as above: our own cancellation, not the upstream's fault
							}
							if local && !time.Now().Before(deadline) {
								// The hold ran out mid-attempt: the budget is
								// spent, not the upstream. No Eject.
								return nil, noLive()
							}
							// The fast path the probe cadence cannot match: a
							// box that died since the last tick is out of
							// rotation now, for every other in-flight request
							// too, instead of collecting failures until
							// fail_after.
							p.Eject(host, addr)
						}
					}
					if !local {
						return nil, noLive()
					}
					left := time.Until(deadline)
					if left <= 0 {
						return nil, noLive()
					}
					select {
					case <-ctx.Done():
						return nil, ctx.Err()
					case <-time.After(min(localDialStep, left)):
					}
					if !time.Now().Before(deadline) {
						return nil, noLive()
					}
				}
			},
			// No MaxIdleConns/IdleConnTimeout twin of tcpProxy's: with
			// keep-alives off nothing is ever pooled, so the idle bounds that
			// stop a replaced proxy leaking pooled connections have nothing to
			// bound. Every connection this transport opens belongs to exactly
			// one request and closes with it.
			DisableKeepAlives: true, // see the pooling note above
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if errors.Is(err, errNoLiveUpstream) {
				noteCause(r, apperr.CauseNoUpstream)
				Unavailable(w, "no-healthy-upstream", "no healthy upstream", 2)
				return
			}
			// Anything else is a real proxy failure (upstream hung up
			// mid-response, malformed reply): same shape as
			// httputil.ReverseProxy's own default handler, log and 502.
			noteCause(r, proxyCause(r, err))
			log.Printf("edge: multi-upstream %s proxy error: %v", host, err)
			w.WriteHeader(http.StatusBadGateway)
		},
	}
}

// tunnelProxy reverse-proxies over a named reverse channel (TunnelHub).
// Same Host preservation and purge-header discipline as tcpProxy — a
// tunnel-backed host is exactly as untrusted as an addr-backed one. The
// scheme is https because the h2 ClientConn requires it; no dial happens
// (the channel already exists), so the value is otherwise inert. No channel
// is resolved here either: hub.transportFor looks it up per request, so a
// proxy built before a reconnect uses the fresh channel afterwards, and a
// disconnected one fails fast into the stdlib proxy's 502 rather than hanging.
func tunnelProxy(name string, hub *TunnelHub) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Rewrite:   tunnelRewrite,
		Transport: hub.transportFor(name),
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if tunnelUpgradeError(w, r, err, hub) {
				return
			}
			defaultProxyError(tunnelCause)(w, r, err)
		},
	}
}

// bodyTimeout bounds how long this edge waits for a request body it reads
// whole before handing the request on (readBoundedBody): a login POST it
// judges or sends to another box, and the replay copy of an HA forward or
// of a replica set. The
// read comes before any rate admission and the production listeners set
// only ReadHeaderTimeout, so without it a client that sends the headers and
// holds the body back would hold a handler (and whatever it holds in
// memory) for as long as it liked. The gate has no body timeout of its own
// to reuse. bodyReadTimeout is the value in force; a test shortens it.
const bodyTimeout = 10 * time.Second

var bodyReadTimeout = bodyTimeout

// bodyReadsPerClient is the most request bodies one client may have this
// edge waiting on at once (readBoundedBody). A real visitor sends a form or
// a small POST in the packets behind its headers, so it is waited on for
// milliseconds and holds one of these at most; only a client holding bodies
// back holds several. The same number as backhaulClientShare, the fair
// share of a hop. bodyReadsMaxKeys bounds the clients tracked, as
// backhaulSharesMaxKeys does; past it a new client is let through
// untracked, still under the time and size bounds.
const (
	bodyReadsPerClient = 8
	bodyReadsMaxKeys   = 10_000
)

// bodyReadHook is a test seam: called with the client key once a body
// read is admitted (its share held) and before its deadline is set. nil in
// production.
var bodyReadHook atomic.Pointer[func(key string)]

// isLoginPost reports whether r is a password gate's login POST.
func isLoginPost(r *http.Request) bool {
	return r.Method == http.MethodPost && r.URL.Path == gate.LoginPath
}

// readBoundedBody is the one way this edge reads a request body whole into
// memory before it judges the request or hands it to another box or hop
// (hunt H5-M5, O4 rounds 1 and 2). Every such read is bounded three ways:
//
//   - in size, by limit (a longer body is answered 413);
//   - in time, by bodyReadTimeout from when the read is admitted;
//   - per client, by bodyReadsPerClient reads waiting at once
//     (bodyClientKey), past which the rate limit's 429 answers at once.
//
// The copy grows as the bytes arrive (io.ReadAll), never sized up front
// from Content-Length, which is only the client's claim (O4 round 1).
//
// It reads the body or answers on w and reports false. A body that did not
// arrive whole in time, or broke off, is answered unreadable: 413 for a
// login (login true), as every unreadable login body has been; 408 for the
// rest. Its
// callers are readLoginBody, which ServeHTTP judges a login by, and
// bufferBody, which every hand-on that buffers goes through: a backhaul, a
// path hop, both HA forwards and a replica set. Nothing else in this
// package reads a client's body whole before sending it on: the replica
// transport replays bufferBody's copy and never reads the client itself.
//
// The deadline is cleared once the body is in, so a request passed on is
// not cut off while the box answers. A writer that cannot set deadlines
// (ErrNotSupported) reads as before: every listener this edge serves on is a
// net/http server, whose HTTP/1 and HTTP/2 writers both support it, and the
// wrappers in front of ServeHTTP (the ACME fallback, the door, a handover
// exit) hand that writer on; what is left is a writer with neither
// SetReadDeadline nor Unwrap, such as a test's httptest.ResponseRecorder.
// This per-request deadline is the bound, not a server-wide ReadTimeout,
// which would also cut long uploads (publicServers).
//
// On a failed read, and on a refusal before any read, the deadline is left
// in the past: net/http tries to drain an unread body before it writes the
// answer, and that drain must fail at once rather than wait on the client
// again. The connection is closed after the answer.
func (e *Edge) readBoundedBody(w http.ResponseWriter, r *http.Request, limit int64, login bool) ([]byte, bool) {
	rc := http.NewResponseController(w)
	key := bodyClientKey(r)
	if key != "" {
		release, ok := e.bodyReadShares().Acquire(key, true, bodyReadsPerClient)
		if !ok {
			_ = rc.SetReadDeadline(time.Now())
			w.Header().Set("Connection", "close")
			writeRateLimited(w, time.Second)
			return nil, false
		}
		defer release()
	}
	if h := bodyReadHook.Load(); h != nil {
		(*h)(key)
	}
	bounded := rc.SetReadDeadline(time.Now().Add(bodyReadTimeout)) == nil
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		_ = rc.SetReadDeadline(time.Now())
		w.Header().Set("Connection", "close")
		// Each answer is written with its constant code, so the #421
		// guard sees every status this read can write (none is a 503).
		var tooLarge *http.MaxBytesError
		if login || errors.As(err, &tooLarge) {
			http.Error(w, http.StatusText(http.StatusRequestEntityTooLarge), http.StatusRequestEntityTooLarge)
		} else {
			http.Error(w, http.StatusText(http.StatusRequestTimeout), http.StatusRequestTimeout)
		}
		return nil, false
	}
	if bounded {
		rc.SetReadDeadline(time.Time{})
	}
	return b, true
}

// readLoginBody is readBoundedBody for a login POST's form, which ServeHTTP
// judges: at most gate.MaxFormBody, and 413 for any body it cannot read.
func (e *Edge) readLoginBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	return e.readBoundedBody(w, r, gate.MaxFormBody, true)
}

// bufferBody is the body admission of every request this edge hands to
// another box or hop: whatever body it will hold in memory for that, it
// reads here, through readBoundedBody, before the hop is admitted and
// before anything is dialled, and puts back as a copy with its length
// known, so whatever sends it on sends it at once and never waits on the
// client. It buffers
//
//   - a login POST, always (readLoginBody's bounds): the receiving edge
//     judges it, and a client holding its body back must hold no slot
//     toward that box meanwhile;
//   - with replay, a body the HA forward copies whole to send again
//     (replayable: none, or a known length up to replayBodyLimit), under
//     its own Content-Length.
//
// Any other body is left to stream as it always has, and bufferBody answers
// nil. Otherwise it answers the copy (empty for no body), which replay
// sends from. ok is false when it answered on w.
//
// Its callers are every hand-on that may buffer: a backhaul and a path hop
// (backhaulRouteTo, replay false), both region HA forwards
// (forwardHAObserved: the front forward with replay on its first attempt,
// the draining box's streaming release without) and a replica set
// (replicaBodyProxy, replay on, its copy handed to the transport as
// GetBody).
func (e *Edge) bufferBody(w http.ResponseWriter, r *http.Request, replay bool) (*wholeBody, bool) {
	var b []byte
	switch {
	case isLoginPost(r):
		var ok bool
		if b, ok = e.readLoginBody(w, r); !ok {
			return nil, false
		}
	case !replay || !replayable(r):
		return nil, true
	case r.ContentLength == 0:
		return &wholeBody{}, true
	default:
		var ok bool
		if b, ok = e.readBoundedBody(w, r, r.ContentLength, false); !ok {
			return nil, false
		}
		if int64(len(b)) < r.ContentLength {
			// A body shorter than it said: it broke off.
			w.Header().Set("Connection", "close")
			http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
			return nil, false
		}
	}
	r.Body = io.NopCloser(bytes.NewReader(b))
	r.ContentLength = int64(len(b))
	r.TransferEncoding = nil
	r.Header.Del("Expect")
	return &wholeBody{b: b}, true
}

// bodyReadShares is e.bodyReads, built on first use.
func (e *Edge) bodyReadShares() *ratelimit.Shares {
	e.bodyReadsOnce.Do(func() { e.bodyReads = ratelimit.NewShares(bodyReadsMaxKeys) })
	return e.bodyReads
}

// bodyClientKey is the client readBoundedBody counts r under: the verified
// client (clientIP: a proven hop's forwarded client, else the connection's
// address) in ratelimit.ClientKey's form, an IPv6 client by its /64. ""
// counts nothing, as backhaulClientKey's "" does and for its reasons: a door
// caller is this box, and a request over a fleet tunnel carries the hub's
// address, shared by every visitor behind it.
func bodyClientKey(r *http.Request) string {
	if _, door := doorCallerFrom(r.Context()); door || fromTunnel(r.Context()) {
		return ""
	}
	if p, ok := ratelimit.ClientKey(clientIP(r)); ok {
		return p.String()
	}
	return ""
}

// admitGate is the password gate step of ServeHTTP: a gated route's Admit
// (which strips the gate cookie on the way through), and for a
// prefix-selected target served here with no gate, the cookie stripped
// anyway (#1722): one on this request belongs to the hostname's own gate
// (here, or a fleet edge's for a forward host), not to this app. A target
// reached over a reverse channel keeps it for the gate on the far edge. It
// reports whether the request goes on.
//
// The sign-in gate (#852, signin.go) comes first. A sign-in leg path is the
// plain 404 here, whatever the route and whatever arm it dispatches to
// (tunnel, customer fleet, link, share): the legs are answered only at the
// sign-in point, and never reach tenant code (spec §9, pre-flight F4). A
// sign-in target is told apart next: it never accepts carlos_gate, whatever
// its Gate holds (spec §5.1), and a row carrying signin with no Gate is
// never treated as ungated; it admits by pass (admitSignin). On every other
// route the two sign-in cookies are stripped before today's carlos_gate
// rule, which is unchanged.
func (e *Edge) admitGate(w http.ResponseWriter, r *http.Request, up upstream, sel requestSelection) bool {
	if signin.IsLegPath(r.URL.Path) {
		signinNotFound(w, r)
		return false
	}
	if up.route.SignIn != "" {
		return e.admitSignin(w, r, up)
	}
	// Judged before either strip, then carlos_gate's rule, then the strip:
	// in any other order one cookie's strip would drop the other's unread
	// twin from the header, and with it the refusal.
	cookies, ok := judgeSigninCookies(w, r)
	if !ok {
		return false
	}
	if up.route.Gate != "" {
		cookies.Strip(r)
		return e.gate.Admit(w, r, up.route.Host, up.route.Gate)
	}
	// LocalTarget alone, not with a non-empty Prefix: any selection of a
	// target here is the case, whatever its row's prefix (census check 3:
	// a hand-stored empty prefix selected without one).
	if sel.LocalTarget && !up.viaTunnel && !gate.StripCookie(r) {
		// A gate cookie the parser could not read is never handed to the
		// app (Paul, 2026-12-06: refuse up front); see gate.StripCookie.
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return false
	}
	cookies.Strip(r)
	return true
}

// settleLoginPost is ServeHTTP's login POST step (its long comment there
// says why it sits where it does): the body read whole and bounded, the
// form parsed, and the upstream re-resolved by the path of `next`. It
// returns the settled upstream, whether the request is still a login POST
// (false once passed down a -tunnel row whole, loginPassesThrough), and
// whether it answered.
func (e *Edge) settleLoginPost(w http.ResponseWriter, r *http.Request, host string, up upstream) (upstream, bool, bool) {
	front := up
	// Read whole, bounded in size and in time (readLoginBody), whoever
	// judges it. The time bound was once only on the -tunnel branch
	// below; every other login POST waited on its body for as long as
	// the client liked, and a backhauled one held a slot toward this
	// box while it did, so a few unfinished forms shut the hop for
	// every host this box serves (hunt H5-M5).
	b, ok := e.readLoginBody(w, r)
	if !ok {
		return up, true, true
	}
	var kept []byte
	if front.tenancy.Arm == ArmTunnel && front.route.SignIn == "" && front.route.Gate == "" {
		kept = b
	}
	r.Body = io.NopCloser(bytes.NewReader(b))
	if err := r.ParseForm(); err != nil {
		http.Error(w, http.StatusText(http.StatusRequestEntityTooLarge), http.StatusRequestEntityTooLarge)
		return up, true, true
	}
	// Resolve on the PATH of `next`, never on the raw string
	// (loginLookupPath). A prefix whose target is served on another box
	// is refused first (refuseLoginAcross, spec §7.3): never judged by
	// the front's gate.
	//
	// A miss cannot happen — SafeNext yields a path on this host, and
	// the worst case "/" resolves to the host's own route, the one
	// already in up — but keeping the first up is the honest answer if
	// the table changed underneath.
	loginSel := e.selectUpstream(r, host, loginLookupPath(r))
	if e.refuseLoginAcross(w, r, host, loginSel) {
		return up, true, true
	}
	if target, hit := loginSel.sameBox(); hit {
		up = target
		if e.admissionRefuses(w, r, up.route, up.tenancy.Arm) {
			return up, true, true
		}
	}
	if kept != nil && loginPassesThrough(front, up) {
		r.Body = io.NopCloser(bytes.NewReader(kept))
		r.ContentLength = int64(len(kept))
		r.Form, r.PostForm = nil, nil
		return up, false, false
	}
	return up, true, false
}

// loginPassesThrough reports whether a login POST that arrived on front, an
// ungated static -tunnel row, and whose `next` selected target, goes down
// front's tunnel to the box that holds the gate (#471 spec §4.5): only when
// target is front itself, the same row under the same tenancy, still
// ungated here. A prefix target (another app, gated or not) is never
// passed: its gate at the hub judges it, or it answers 404. The arm is
// the tenancy Reload gave the entry, the one shared decision.
func loginPassesThrough(front, target upstream) bool {
	return front.tenancy.Arm == ArmTunnel && !front.route.Gated() &&
		target.route.Host == front.route.Host && target.tenancy == front.tenancy && !target.route.Gated()
}

// tunnelUpgradeError answers the tunnel transport's upgrade refusals for
// tunnelProxy and fleetProxy (#471 spec §4.8, §4.9), and reports whether
// err was one:
//
//   - the channel at its cap: 503, Retry-After 5, cause tunnel_busy, the
//     TWS-C03 body;
//   - a box without the upgrade capability: 502, cause
//     tunnel_upgrade_unsupported, logged through logThrottled per channel;
//   - a stale tenancy or no admission: 502, cause tunnel.
func tunnelUpgradeError(w http.ResponseWriter, r *http.Request, err error, hub *TunnelHub) bool {
	switch {
	case errors.Is(err, errTunnelBusy):
		noteCause(r, apperr.CauseTunnelBusy)
		Unavailable(w, "tunnel-busy", tunnelBusyBody, 5)
	case errors.Is(err, errTunnelNoUpgrade):
		noteCause(r, apperr.CauseTunnelUpgradeUnsupported)
		var cr *channelRefusal
		if e := hub.edge; e != nil && errors.As(err, &cr) {
			e.logThrottled("tunnel-upgrade-unsupported "+cr.channel, fmt.Sprintf(
				"channel %s registered without %s: an upgrade to it answers 502", cr.channel, tunnelclient.CapUpgrade))
		}
		w.WriteHeader(http.StatusBadGateway)
	case errors.Is(err, errTenancyStale), errors.Is(err, errNoAdmission):
		noteCause(r, apperr.CauseTunnel)
		log.Printf("edge: tunnel upgrade refused: %v", err)
		w.WriteHeader(http.StatusBadGateway)
	default:
		return false
	}
	return true
}

// scrubTunnelMarkers deletes both of the tunnel's upgrade markers from a
// request bound for a tunnel (#471 spec §4.4): a stream carries
// Carlos-Tunnel-Upgrade only when the hub's upgrade branch admitted it, and
// the transport sets it after this Rewrite; Carlos-Tunnel-Upgraded is the
// box's answer, never part of a request. The link publication header goes
// too: linkProxy sets it after this, and no other arm sends one.
func scrubTunnelMarkers(pr *httputil.ProxyRequest) {
	pr.Out.Header.Del(tunnelclient.UpgradeHeader)
	pr.Out.Header.Del(tunnelclient.LinkAppHeader)
	pr.Out.Header.Del(tunnelclient.UpgradedHeader)
	pr.Out.Header.Del(tunnelclient.ReplicaProbeHeader)
	pr.Out.Header.Del(tunnelclient.ManagedProbeHeader)
	pr.Out.Header.Del(fleetProbeChannelHeader)
}

// errFleetDark is the sentinel fleetProxy's Transport returns when fleet has
// no connected channel at all — neither the route's bound box nor any
// fallback — or, for a labelled forward row, when its labelled box is not
// connected (fleetChannelFor's authoritative case). fleetProxy's
// ErrorHandler recognizes it and answers a clean 503 with Retry-After: 2
// instead of the ReverseProxy default (a 502 with a
// "context deadline exceeded"-flavored body that reads like a broken backend
// rather than "no box is home right now, try again shortly").
var errFleetDark = errors.New("edge: fleet has no connected channel")

// fleetChannelFor picks which channel name to dial for one request against a
// fleet-placed route, per the brief's binding/fallback rule:
//
//  1. boxLabel (the route's bound box, Route.FleetBox) if its channel
//     "<fleet>/<boxLabel>" is connected.
//  2. else the first name in ConnectedOfFleet(fleet)'s sorted order — ANY
//     connected box of the fleet — that is not held (firstUnheldOfFleet).
//     That box's own activator wakes its instance locally; a
//     bound-but-different box racing it awake is the lease's job to
//     arbitrate, not this edge's.
//  3. else "" — the fleet is dark.
//
// Held (managed fleets 2c-lite Task 1) is a managed fleet's box that is
// joining or being removed (registry.FleetChannelsHeld, installed with the
// credentials by SetFleetAuth). Labels are box-N, so a joining box-10 sorts
// before a ready box-2 and would otherwise take every unlabelled request. A
// managed fleet whose only connected boxes are held answers as a dark
// fleet. The connections and the held set are read under one lock. This is
// routing hygiene only (fewer failed late requests): a held box's own root
// refuses to start a workload whatever routes to it (rule 21).
//
// boxLabel may be "" (a route that wants a fleet but has no box assigned
// yet), which just skips straight to the fallback step.
//
// authoritative (managed fleets 1b, rule 3: a forward row whose FleetLabel
// is set) drops step 2: the labelled box is the only one that runs the
// instance, so another box's channel would start a second copy. Its channel
// or "", and "" answers 503 with Retry-After (errFleetDark) until the box
// reconnects or the console relabels the record.
func fleetChannelFor(fleet, boxLabel string, authoritative bool, hub *TunnelHub) string {
	// A channel that has ended or is draining (its box began shutting
	// down, #511 R24) is not connected for this choice (Fable M4): the
	// bound box's draining channel gives way to the fallback, and the
	// fallback never picks one.
	if boxLabel != "" {
		if bound := fleet + "/" + boxLabel; hub.serving(bound) {
			return bound
		}
	}
	if authoritative {
		return ""
	}
	return hub.firstUnheldOfFleet(fleet)
}

// fleetBoxOf is the box fleetProxy dials for t first, and whether that box
// is authoritative: a labelled forward row's FleetLabel (managed fleets 1b,
// rule 3), which no fallback replaces, else its FleetBox binding, which the
// fallback may.
func fleetBoxOf(t registry.Route) (string, bool) {
	if t.FleetLabel != "" {
		return t.FleetLabel, true
	}
	return t.FleetBox, false
}

// fleetProxy reverse-proxies a fleet-placed route (Region == "fleet/<fleet>",
// registry.FleetPlacement) over whichever channel fleetChannelFor picks —
// resolved PER REQUEST, mirroring tunnelProxy/transportFor above, so a bound
// box reconnecting (or a fallback box's channel dropping mid-outage) between
// two requests is picked up with no Reload needed. Same Host preservation
// and purge-header discipline as tunnelProxy; the only difference is the
// no-channel-at-all case, which answers 503 + Retry-After via ErrorHandler
// instead of falling into ReverseProxy's default 502 (see errFleetDark).
// authoritative is fleetChannelFor's: the route's FleetLabel is set, and
// boxLabel is that label (fleetBoxOf).
//
// While the edge warms up (warm, hub HA spec §3.4), a request that finds
// no channel is held, before any of its body is read, until one registers
// or the hold's bound, and then picks again; only a fleet still dark gets
// the 503.
func fleetProxy(fleet, boxLabel string, authoritative bool, hub *TunnelHub, warm *fleetWarm) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Rewrite: tunnelRewrite,
		Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			name := fleetChannelFor(fleet, boxLabel, authoritative, hub)
			if name == "" {
				warm.hold(req.Context(), req.Host, func() bool { return fleetChannelFor(fleet, boxLabel, authoritative, hub) != "" })
				name = fleetChannelFor(fleet, boxLabel, authoritative, hub)
			}
			if name == "" {
				return nil, errFleetDark
			}
			// replicaRoundTrip sends exactly as transportFor would. The body
			// goes through an attempt view, so a request the connection
			// refused before writing it keeps its body whole.
			var view *replicaAttemptBody
			attempt := req
			if req.Body != nil && req.Body != http.NoBody {
				view = &replicaAttemptBody{src: req.Body}
				attempt = req.Clone(req.Context())
				attempt.Body = view
			}
			resp, reach, err := hub.replicaRoundTrip(name, attempt)
			// A request that never reached a bound channel that has ended
			// or is draining (#511 R22, R24; review round 2) goes to
			// another connected box of the fleet when the row allows a
			// fallback (no label): the same rule 2 a dark bound box gets,
			// applied the moment the attempt proves the box never saw it,
			// before the ping reaps the channel. A request that may have
			// reached the box never falls back.
			if err != nil && reach == reachNotWritten && !authoritative && (view == nil || !view.read.Load()) && hub.replicaChannelLost(name) {
				if next := fleetChannelFor(fleet, boxLabel, authoritative, hub); next != "" && next != name {
					name = next
					if view != nil {
						view = &replicaAttemptBody{src: req.Body}
						attempt = req.Clone(req.Context())
						attempt.Body = view
					}
					resp, reach, err = hub.replicaRoundTrip(name, attempt)
				}
			}
			// A request that never reached a channel that has ended or is
			// draining (a GOAWAY, #511 R24), or that its box refused
			// unprocessed (R26, R27: the box is shutting down or its app
			// is down), with no box left to try, answers as a dark fleet
			// does, 503 with Retry-After, never the transport's bare 502:
			// the box used to answer such requests with its own 503.
			if err != nil && (reach == reachRefused || (reach == reachNotWritten && hub.replicaChannelLost(name))) {
				return nil, errFleetDark
			}
			return resp, err
		}),
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if errors.Is(err, errFleetDark) {
				noteCause(r, apperr.CauseFleetDark)
				answerWithoutBody(w, r, func() { Unavailable(w, "fleet-unreachable", "fleet unreachable: no connected box", 2) })
				return
			}
			if tunnelUpgradeError(w, r, err, hub) {
				return
			}
			// Any other transport failure (e.g. the picked channel died between
			// fleetChannelFor's check and the RoundTrip call) — same shape as
			// httputil.ReverseProxy's own default handler: log and 502.
			noteCause(r, tunnelCause(r, err))
			log.Printf("edge: fleet %s proxy error: %v", fleet, err)
			w.WriteHeader(http.StatusBadGateway)
		},
	}
}

// ---- backhaul: the SENDING half of one-hop edge-to-edge forwarding ----------
//
// homemap.go holds the map (which OTHER box homes a host) and the RECEIVING
// half (what proves an inbound hop, and what a stale one is answered with).
// This is the other end: a request that landed on this edge for a host homed
// elsewhere is forwarded to that box's edge — over ordinary, publicly-verified
// TLS, exactly once — instead of dead-ending in the unknown-host answer.
//
// Three things are deliberately NOT done here, and each is a decision rather
// than an omission:
//
//   - NO METERING. The one usage meter (ServeHTTP, above) sits BELOW a
//     successful lookupUpstream, so a backhauled request misses it here by
//     construction while the HOME edge — which does serve the route — records
//     the request and its bytes exactly once. A second Record at this site
//     would double-count every backhauled request against the tenant. What
//     that leaves genuinely open is EGRESS ATTRIBUTION: the bytes cross the
//     internet twice and the second leg is billed to this box's account while
//     the meter runs on the home box's route. That is a unit-economics
//     question — the plan's Task 7 ruling — and not one to guess at from
//     inside a proxy.
//
//   - NO CACHING AND NO COMPRESSION. This branch returns before ServeHTTP's
//     cache and gzip wrapping, so a backhauled response is neither stored nor
//     re-encoded here. That is load-bearing, not lazy: a tenant's Carlos-Purge
//     is honoured and stripped by the HOME edge's purgeModifier
//     (purge_header.go), so a copy cached on THIS box could never be
//     invalidated by the app that owns it. The home edge's own cache and
//     compression still apply and reach the client through the hop — as does
//     X-Carlos-Version, which the home edge stamps from the route's own row
//     (versionHeader is per-route, and this box has no row for the host), so
//     `carlos deploy`'s verification works through a backhaul with nothing
//     added here.
//
//   - NO RETRY, AND NO SECOND TARGET. Home() answers with one box or none.
//     A failed dial is a 502 (see backhaulProxy's ErrorHandler), not a
//     scan for somewhere else to try: the process backing a home-boxed route
//     exists on exactly ONE box, so there is no second copy a retry could
//     reach.
//
// Single-box inertness: with one platform box Home() never offers a target
// (own-box exclusion, homemap.go's foldHomes), so e.backhaul returns false on
// every request and this whole path is dead code until a second box publishes
// its edges file.

// backhaulMaxInflight is the containment ruling of 2026-08-24: at most this
// many backhauled request/response hops may be in flight toward any ONE home
// box at a time, counted on the SENDING edge. At the limit the sender answers
// 503 + Retry-After: 2 (backhaulAdmit, below) rather than dialling.
//
// Since #1535 it is one of TWO pools per destination box. An upgraded hop (a
// WebSocket) holds its slot for the life of the socket, so a few dozen
// dashboard tabs holding sockets open filled the old single cap of 64 and
// every ordinary request to that box got 503. Every hop is still admitted
// here, upgrade request or not, and one the home answers with a 101 moves to
// the stream pool (backhaulMaxStreams) at that moment (hopTo). So this pool
// holds no open sockets. Its default stays 64, the ruling's number: the
// split is the fix, not a larger cap. An operator who needs more raises
// either limit per sending edge, in its host.env or as a group parameter.
//
// A concurrency bound and not a rate: cross-region egress is (concurrent
// streams × per-stream bandwidth), so a request-rate cap would neither bound
// a handful of long-lived streams — a hop carries WebSockets and has no
// whole-body deadline by design — nor tolerate a legitimate burst. This
// degrades the other way round: short requests flow at full rate forever, and
// only slow, sustained streams pile into the cap.
//
// Sender-side because every backhauled byte traverses BOTH legs (home →
// sender, sender → client), so one cap here bounds both boxes' egress at
// once; the home box needs no twin, its inbound hops being bounded by the sum
// of its siblings' caps. With two pools that bound is the sum of both pools
// over every sibling: at most backhaulMaxInflight + backhaulMaxStreams hops
// from each sending edge toward any one box.
//
// A var, not a const, so a test can shorten it — the same reason backhaulPort
// is one. There is deliberately no "off" value: an unbounded cross-region
// path is the thing this closes.
//
// Atomic rather than a plain int because it is READ on the request path by
// every backhauling goroutine: it is written once today, before any listener
// binds, but a future env re-read (or a second Edge composed in one process)
// would turn a plain int into a real data race rather than a stale read.
var backhaulMaxInflight atomic.Int64

const defaultBackhaulMaxInflight = 64

// backhaulMaxStreams is the stream pool's cap: at most this many upgraded
// hops (WebSockets) may be open toward any one home box at a time, counted
// on the sending edge like backhaulMaxInflight and for the same egress
// ruling. A var and atomic for backhaulMaxInflight's reasons.
//
// The pool is chosen from the RESPONSE, as the home edge's own rate limit
// does (ServeHTTP's upgrade branch): the Upgrade header is the client's to
// send, so it must not buy a request out of the request pool. A hop is
// admitted on a request slot, and only when the home answers 101 does it
// take a stream slot (with the stream pool's own fair share, for the same
// client key) and give the request slot back (backhaulStreamAt101). A
// stream pool with no room fails the hop there: the backend connection is
// closed and the client gets 503 + Retry-After: 2, or the 429 for a share
// refusal. So a stream slot is only ever a real upgraded socket. An upgrade
// request toward a box whose stream pool is already full is refused the
// same way before it dials (hopTo), so retries against a full pool cost no
// request slot and never reach the app.
//
// What a socket costs, estimated and not measured: about 100 KB per upgraded
// hop on each of the two boxes, from the proxy's two 32 KiB copy buffers,
// the TLS state and three goroutines. A full default pool of 128 is about
// 13 MB on the home box per sending sibling. The sender pays the same per
// destination box, so its own worst case is that times the number of home
// boxes it forwards to. The home box carries that same cost for a visitor
// who opens the socket to it directly, and it has no cap on direct upgrades
// (planthrottle.go's refusal of a throttled account aside), so a relayed
// socket adds no exposure beyond the same visitors connecting directly. The
// sum over the home box's sending edges is its worst case. One aggregate
// budget on the receiving side, across every sender, is a follow-up.
//
// Not reclassified in this slice: a long-lived response to an ordinary
// request (server-sent events, a long poll) still holds a request-pool slot
// for its life. Moving those is a follow-up.
var backhaulMaxStreams atomic.Int64

const defaultBackhaulMaxStreams = 128

func init() {
	backhaulMaxInflight.Store(defaultBackhaulMaxInflight)
	backhaulMaxStreams.Store(defaultBackhaulMaxStreams)
}

// backhaulInflightFromEnv reads CARLOS_BACKHAUL_MAX_INFLIGHT. Unset,
// unparseable or ≤ 0 all mean the default: a typo'd knob must not silently
// uncap (or, worse, zero-cap) a deployment's backhaul.
func backhaulInflightFromEnv() int {
	return backhaulCapFromEnv("CARLOS_BACKHAUL_MAX_INFLIGHT", defaultBackhaulMaxInflight, "concurrent backhauled requests per home box")
}

// backhaulStreamsFromEnv reads CARLOS_BACKHAUL_MAX_STREAMS, by
// backhaulInflightFromEnv's rules.
func backhaulStreamsFromEnv() int {
	return backhaulCapFromEnv("CARLOS_BACKHAUL_MAX_STREAMS", defaultBackhaulMaxStreams, "open backhauled WebSockets per home box")
}

func backhaulCapFromEnv(name string, def int, what string) int {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		log.Printf("edge: %s=%q is not a positive integer; using the default of %d %s", name, raw, def, what)
		return def
	}
	return n
}

// backhaulClientShare is the most slots one client may hold toward a
// destination box while the box is at least half full. A fixed number, not a
// setting: the sending edge has no route row to read one from (#358). It is
// scaled down for a small cap (backhaulShare).
const backhaulClientShare = 8

// backhaulStreamClientShare is the same for the stream pool: the most open
// sockets one client may hold toward a box while that box's stream pool is
// at least half full. Larger than backhaulClientShare because a real
// visitor's browser holds several sockets for as long as its tabs are open,
// and no more than a quarter of any pool (backhaulShare), so one client
// cannot fill it: at the default cap of 128 the share is 32, and the whole
// 64 applies from a cap of 256.
const backhaulStreamClientShare = 64

// backhaulShare is a pool's per-client share at cap limit: the pool's
// constant, but never more than a quarter of the cap (and at least one), so
// an operator who lowers a cap does not leave one client able to fill it.
func backhaulShare(share int, limit int64) int {
	return int(min(int64(share), max(1, limit/4)))
}

// backhaulSharesMaxKeys bounds the clients tracked per destination box.
const backhaulSharesMaxKeys = 10_000

// backhaulClientKey is the fair-share key of the client behind r, or "" when
// r is not shared out: the limiter is off, a door caller (the box's own
// traffic), a request that came over a fleet tunnel (its address is the hub's,
// so every client would be one key), or an address with no usable prefix.
func (e *Edge) backhaulClientKey(r *http.Request) string {
	if e.rateMode == RateOff {
		return ""
	}
	if _, door := doorCallerFrom(r.Context()); door || fromTunnel(r.Context()) {
		return ""
	}
	p, ok := ratelimit.ClientKey(clientIP(r))
	if !ok {
		return ""
	}
	return p.String()
}

// backhaulPool is one of a box's two pools: where its counts live, its cap
// and fair share, and the names its log lines use.
type backhaulPool struct {
	inflight, shares *sync.Map
	limit            int64
	share            int
	logKey           string // throttle key prefix for a share refusal
	slots            string // what the log line calls the pool's slots
}

func (e *Edge) requestPool() backhaulPool {
	limit := backhaulMaxInflight.Load()
	return backhaulPool{&e.backhaulInflight, &e.backhaulShares, limit, backhaulShare(backhaulClientShare, limit),
		"backhaul-share ", "slots"}
}

func (e *Edge) streamPool() backhaulPool {
	limit := backhaulMaxStreams.Load()
	return backhaulPool{&e.backhaulStreamInflight, &e.backhaulStreamShares, limit, backhaulShare(backhaulStreamClientShare, limit),
		"backhaul-streams-share ", "stream slots"}
}

// backhaulAcquire reserves one request-pool slot toward box, or reports why
// it cannot: saturation (ok and shed both false, the box's cap is spent) or a
// fair-share refusal (shed true). releaseSlot must be called exactly once
// when the hop's ServeHTTP returns — a streaming response holds its slot for
// the life of the stream, deliberately: a long-lived stream IS sustained
// cross-region egress, which is the thing being bounded.
//
// The fair share is the home edge's rule over the sending edge's slots: while
// the box's slots are at least half taken, a client that already holds
// backhaulClientShare of them is refused, so one client cannot fill the hop
// and push everyone else to 503 while the instance is quiet. clientKey ""
// takes no part in it. In observe mode the refusal is logged and the request
// takes its slot and share anyway.
//
// The counter is per home BOX and the map is never keyed by anything a
// stranger controls (backhaulInflight's own doc). The count is incremented
// FIRST and rolled back on refusal, so the cap can never be exceeded: two
// requests racing at the limit both see the excess and both refuse, and a
// request arriving inside another's rollback window can be refused while a
// slot is in fact free. Both errors are in the safe direction — a refusal is
// a 503 the client retries in two seconds, where an over-admission would be
// cross-region bytes the cap exists to prevent. A fair-share refusal rolls
// the count back the same way.
func (e *Edge) backhaulAcquire(box, clientKey string) (releaseSlot func(), ok bool, shed bool) {
	return e.acquirePoolSlot(e.requestPool(), box, clientKey)
}

// backhaulAcquireStream is backhaulAcquire over the stream pool, for a hop
// the home has answered with a 101: its own counts, its own cap
// (backhaulMaxStreams) and its own fair share (backhaulStreamClientShare),
// with every rule above. An upgraded hop holds its slot for the life of the
// socket.
func (e *Edge) backhaulAcquireStream(box, clientKey string) (releaseSlot func(), ok bool, shed bool) {
	return e.acquirePoolSlot(e.streamPool(), box, clientKey)
}

func (e *Edge) acquirePoolSlot(p backhaulPool, box, clientKey string) (releaseSlot func(), ok bool, shed bool) {
	// Load first, like backhaulTransport: LoadOrStore would allocate a
	// counter per backhauled request just to throw it away on the hit path.
	v, hit := p.inflight.Load(box)
	if !hit {
		v, _ = p.inflight.LoadOrStore(box, new(atomic.Int64))
	}
	n := v.(*atomic.Int64)
	held := n.Add(1)
	if held > p.limit {
		n.Add(-1)
		return nil, false, false
	}
	// Once-guarded because a slot released twice would let the cap drift
	// upwards for the life of the process — the one failure mode of a
	// hand-released semaphore, and cheaper to make impossible than to audit.
	var once sync.Once
	var releaseShare func()
	if clientKey != "" && e.rateMode != RateOff {
		sv, hit := p.shares.Load(box)
		if !hit {
			sv, _ = p.shares.LoadOrStore(box, ratelimit.NewShares(backhaulSharesMaxKeys))
		}
		shares := sv.(*ratelimit.Shares)
		// Busy is the slots already taken, not counting this request.
		busy := held-1 >= p.limit/2
		rel, admitted := shares.Acquire(clientKey, busy, p.share)
		if !admitted {
			verb := "refused"
			if e.rateMode == RateObserve {
				verb = "would refuse"
			}
			e.logThrottled(p.logKey+box, fmt.Sprintf(
				"backhaul to %s is at least half full (%d of %d %s) and client %s holds %d of them; %s the request (fair share %d)",
				box, held-1, p.limit, p.slots, clientKey, shares.Held(clientKey), verb, p.share))
			if e.rateMode == RateEnforce {
				n.Add(-1)
				return nil, false, true
			}
			rel, _ = shares.Acquire(clientKey, false, p.share)
		}
		releaseShare = rel
	}
	return func() {
		once.Do(func() {
			if releaseShare != nil {
				releaseShare()
			}
			n.Add(-1)
		})
	}, true, false
}

// BackhaulSheds is how many hops this edge's backhaul has refused since it
// started, by kind: request-pool saturation and stream-pool saturation (both
// a 503) and fair-share refusals of either pool (a 429). Observe mode's
// "would refuse" is not a refusal and is not counted. The agent's metrics
// loop reads it once a tick: all three go into the metrics sample, and the
// two saturation kinds feed the backhaul_shed rule.
type BackhaulSheds struct {
	Requests  uint64
	Streams   uint64
	FairShare uint64
}

// BackhaulSheds reads the counters. In-process atomics only: no store read.
func (e *Edge) BackhaulSheds() BackhaulSheds {
	return BackhaulSheds{
		Requests:  e.backhaulShed.requests.Load(),
		Streams:   e.backhaulShed.streams.Load(),
		FairShare: e.backhaulShed.fairShare.Load(),
	}
}

// backhaulPort is the port a home edge answers on. Always 443 in production —
// an edges file publishes a bare EIP (Task 1) and every edge's front door is
// 443 — and a var only so a test can point the dial at an httptest server, the
// same reason homeMapInterval is one.
var backhaulPort = "443"

// backhaulRootCAs is the trust anchor set the hop's TLS handshake verifies the
// home edge's certificate against. nil — the system trust store, standard
// verification — is the production answer and the only one: the home edge
// presents the SAME publicly-trusted certificate it presents to any browser
// (Part 2's bucket-distributed certs), so a hop needs no private CA, no
// pinning, and above all no skipped verification. A var only so a test can
// trust a fake home edge's self-signed cert.
//
// The bootstrap window this implies is stated rather than papered over: a box
// that has just joined and whose cert for a host has not yet been distributed
// presents something the dialer will not verify, so the hop fails the
// handshake and the client gets a 502 until the cert mirror catches up. That
// is the correct failure — the alternative, dialing without verification,
// would make the hop's TLS decorative — and it heals on its own within a
// mirror poll.
var backhaulRootCAs *x509.CertPool

// The hop's timeouts, per the plan. Deliberately no whole-body deadline: a
// backhauled response may be a stream or an upgraded WebSocket that is
// supposed to stay open for hours (the fleetapi client's ruling, same
// reasoning), so the only bounds are on getting connected and on the home edge
// beginning to answer.
const (
	backhaulDialTimeout   = 5 * time.Second
	backhaulHeaderTimeout = 30 * time.Second
)

// backhaul forwards a request for a host this box does not serve to the box
// that does, and reports whether it answered. false means "not mine to
// forward" and the caller falls through to the unchanged unknown-host answer:
// either no box homes the host, or nothing could prove the hop.
//
// The hopVerified guard is FIRST, before the map is even consulted. ServeHTTP
// already refuses an arrived hop above this call (that is the structural half
// of "one hop, ever"), so this line is unreachable today — which is exactly
// why it is here: if this call is ever moved, or that branch reordered, a hop
// that arrived from a sibling edge fails closed with the stale-map refusal
// instead of being forwarded onward. A forwarding loop must take TWO mistakes,
// not one.
func (e *Edge) backhaul(w http.ResponseWriter, r *http.Request, host string) bool {
	m := e.homes.Load()
	if hopVerified(r.Context()) {
		m.staleHopRefusal(w, host)
		return true
	}
	resolved := m.resolveName(host, nil, false)
	if resolved.State == edgesfile.NameAbsent {
		return false
	}
	observeRegional("home", host)
	return e.backhaulTo(w, r, host, resolved.Serving.Dial, resolved.Serving.Box, backhaulOwnerOf(resolved.Authority))
}

// backhaulTo signs and forwards to the checked owner's box or a substitute
// with the same owner: backhaulRouteTo (pathhop.go) for a request whose wire
// Host and route are one name. The arrived-hop guard is that function's first.
func (e *Edge) backhaulTo(w http.ResponseWriter, r *http.Request, host, eip, box string, owner backhaulOwner) bool {
	return e.backhaulRouteTo(w, r, host, host, eip, box, owner)
}

// hopTo is the sign-admit-proxy core backhaulTo and a region HA forward
// (forwardHA) share: admit the hop toward box, sign it for host with key, and
// proxy r to eip over tr. It reports whether the hop was admitted; a refusal
// has been answered on w.
//
// onError, when non-nil, replaces backhaulProxy's error answer (the 502),
// and onResponse, when non-nil, sees each upstream response before
// backhaulProxy's own scrub. event is the regionalObserve test hook's name
// for the dial.
func (e *Edge) hopTo(w http.ResponseWriter, r *http.Request, host, eip, box string, key []byte, event string, tr http.RoundTripper,
	onError func(http.ResponseWriter, *http.Request, error), onResponse func(*http.Response)) bool {
	// Containment (the egress ruling, 2026-08-24), between the last guard and
	// the dial: backhaulAdmit answers a refused hop itself. Every hop starts
	// on a request slot, upgrade request or not (backhaulMaxStreams).
	//
	// An upgrade request toward a box whose stream pool is already full is
	// refused first, with no dial: it could only be refused at its 101, after
	// holding a request slot for the handshake and reaching the app. This is
	// advisory, and only ever refuses: the header admits nothing, and the
	// stream slot is still taken at the 101, which is refused there if
	// another socket took the last slot in between.
	if isUpgradeRequest(r) && e.backhaulStreamsFull(box) {
		e.refuseBackhaulStream(box, eip)
		answerBackhaulStreamsBusy(w)
		return false
	}
	clientKey := e.backhaulClientKey(r)
	releaseSlot, ok := e.backhaulAdmit(w, r, eip, box)
	if !ok {
		return false
	}
	// Held until the hop's ServeHTTP returns, which for a stream is the
	// life of the stream (backhaulAcquire). A 101 swaps it for a stream
	// slot (below) before the proxy hijacks the connection. The swap runs
	// in the proxy's ModifyResponse, on this goroutine, so slot needs no
	// lock.
	slot := releaseSlot
	defer func() { slot() }()
	// The MAC is over the CONCRETE request host — never the wildcard map key
	// that may have matched it — because the home edge verifies against its own
	// literal request host (hopMAC canonicalizes both, mesh.go).
	now := time.Now()
	auth := signHop(key, host, now)
	// A door call keeps its exemption from the home box's rate limit
	// (hopDoorKey, homemap.go). Only the fact crosses, never the caller.
	var doorAuth string
	if _, ok := doorCallerFrom(r.Context()); ok {
		doorAuth = signHopDoor(key, host, now)
	}
	p := backhaulProxy(host, eip, box, auth, doorAuth, false, tr, e.logThrottled)
	if onError != nil {
		p.ErrorHandler = onError
	}
	if onResponse != nil {
		scrub := p.ModifyResponse
		p.ModifyResponse = func(resp *http.Response) error {
			onResponse(resp)
			return scrub(resp)
		}
	}
	// A 101 is an open socket from here on: it takes a stream slot and gives
	// the request slot back, or the hop fails. A refusal returned from
	// ModifyResponse makes the proxy close the backend connection (the 101's
	// body) and call ErrorHandler, which answers it below, before any other
	// error handling (a retry must not take a refused upgrade elsewhere).
	// The destination did answer, and well: onResponse still sees its 101,
	// so a forward's health observation (forwardHAObserved) records a
	// success and not a destination failure. Only the scrub is skipped.
	modify := p.ModifyResponse
	p.ModifyResponse = func(resp *http.Response) error {
		if resp.StatusCode == http.StatusSwitchingProtocols {
			stream, err := e.backhaulStreamAt101(box, eip, clientKey)
			if err != nil {
				if onResponse != nil {
					onResponse(resp)
				}
				return err
			}
			request := slot
			slot = stream
			request()
		}
		if modify == nil {
			return nil
		}
		return modify(resp)
	}
	fail := p.ErrorHandler
	p.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		switch {
		case errors.Is(err, errBackhaulStreamShare):
			writeRateLimited(w, time.Second)
		case errors.Is(err, errBackhaulStreamsBusy):
			answerBackhaulStreamsBusy(w)
		case fail != nil:
			fail(w, r, err)
		default:
			w.WriteHeader(http.StatusBadGateway)
		}
	}
	// The client boundary for informational responses: a 1xx from the home
	// reaches w through the proxy's trace hook, past ModifyResponse, so the
	// asset vocabulary comes off it here (assetInformationalScrub).
	observeRegional(event, host)
	p.ServeHTTP(assetInformationalScrub{w}, r)
	return true
}

// backhaulAdmit takes one request-pool slot toward box for r's client
// (backhaulAcquire with backhaulClientKey), or answers the refusal on w and
// reports false. It is the one place a hop's admission refusals are written
// and counted (BackhaulSheds), for an ordinary hop (hopTo) and for a far
// asset fill (serveAssetFar). An upgrade request is admitted here like any
// other; its stream slot is taken at the 101 (backhaulStreamAt101).
//
// A saturated home box is answered here, with no dial and no bytes crossing
// a region. 503 + Retry-After: 2 is this package's established "come back
// shortly" (staleHopRefusal, fleetProxy) and is deliberately NOT the
// unknown-host answer — that is a 302 on a fallback edge, which would lie to
// a legitimate client about where its app lives. The log key is per home
// BOX, like "backhaul-error "+box in backhaulProxy and for the same
// bounded-key reason. A fair-share refusal is the 429 the home edge gives.
//
// The caller releases the slot exactly once, when its exchange with the home
// is over (backhaulAcquire).
func (e *Edge) backhaulAdmit(w http.ResponseWriter, r *http.Request, eip, box string) (releaseSlot func(), ok bool) {
	releaseSlot, ok, shed := e.backhaulAcquire(box, e.backhaulClientKey(r))
	if shed {
		// The fair share, not saturation: this client holds its share of a
		// busy hop. The same 429 the home edge gives (writeRateLimited).
		e.backhaulShed.fairShare.Add(1)
		writeRateLimited(w, time.Second)
		return nil, false
	}
	if !ok {
		e.backhaulShed.requests.Add(1)
		e.logThrottled("backhaul-saturated "+box,
			fmt.Sprintf("backhaul to %s (%s) is at its in-flight cap (%d); answering 503 with Retry-After: 2", box, eip, backhaulMaxInflight.Load()))
		Unavailable(w, "backhaul-busy", "temporarily busy", 2)
		return nil, false
	}
	return releaseSlot, true
}

// The refusals backhaulStreamAt101 returns, which hopTo's ErrorHandler
// answers: the stream pool's fair share (429) and its cap (503).
var (
	errBackhaulStreamShare = errors.New("backhaul: client holds its share of the stream pool")
	errBackhaulStreamsBusy = errors.New("backhaul: stream pool full")
)

// backhaulStreamAt101 takes a stream slot toward box for the client with
// clientKey, once the home has answered a hop with 101 Switching Protocols,
// or counts and logs the refusal and returns the error that fails the hop.
// The log key is per box, "backhaul-streams-saturated "+box, beside the
// request pool's "backhaul-saturated "+box.
func (e *Edge) backhaulStreamAt101(box, eip, clientKey string) (releaseSlot func(), err error) {
	releaseSlot, ok, shed := e.backhaulAcquireStream(box, clientKey)
	switch {
	case shed:
		e.backhaulShed.fairShare.Add(1)
		return nil, errBackhaulStreamShare
	case !ok:
		e.refuseBackhaulStream(box, eip)
		return nil, errBackhaulStreamsBusy
	}
	return releaseSlot, nil
}

// backhaulStreamsFull reports whether box's stream pool is at its cap now:
// hopTo's advisory refusal of an upgrade request before it dials. A read of
// the counter, so it can be stale either way; the 101 decides.
func (e *Edge) backhaulStreamsFull(box string) bool {
	v, ok := e.backhaulStreamInflight.Load(box)
	return ok && v.(*atomic.Int64).Load() >= backhaulMaxStreams.Load()
}

// refuseBackhaulStream counts and logs one stream-pool saturation, at
// admission or at the 101, under one per-box log key.
func (e *Edge) refuseBackhaulStream(box, eip string) {
	e.backhaulShed.streams.Add(1)
	e.logThrottled("backhaul-streams-saturated "+box,
		fmt.Sprintf("backhaul to %s (%s) is at its stream cap (%d open WebSockets); answering 503 with Retry-After: 2", box, eip, backhaulMaxStreams.Load()))
}

// answerBackhaulStreamsBusy is the stream pool's 503, the one place its
// site is named (each Unavailable site is one call site).
func answerBackhaulStreamsBusy(w http.ResponseWriter) {
	Unavailable(w, "backhaul-streams-busy", "temporarily busy", 2)
}

// backhaulTransport is the cached outbound transport for one home box. The
// TRANSPORT is what is cached and the ReverseProxy above is what is rebuilt
// per request: a proxy value is two closures, while a transport owns the
// connection pool, and a cross-region TCP+TLS handshake on every backhauled
// page is a real, visible cost.
//
// Keyed by EIP and NOT by host, which is both the cheaper and the safer half
// of that trade:
//
//   - Nothing about the connection is per-host. The dial goes to the box, and
//     the TLS ServerName is derived per request from the outbound URL's
//     authority — backhaulProxy sets it to the real hostname — so one
//     transport serves every host homed on one box while each still gets its
//     own SNI, its own certificate verification, and (the stdlib pools by that
//     same authority) its own pooled connections.
//   - Per host, this map would be unbounded. A catch-all row in another box's
//     edges file homes every subdomain under it, so a stranger asking for a
//     stream of invented hostnames would mint a transport apiece. Per box it
//     is bounded by the deployment, and the pooled connections inside it are
//     bounded by MaxIdleConns and IdleConnTimeout as usual.
//
// A host whose home MOVES therefore lands on the new box's transport, with the
// old box's pooled connections left to idle out — no equivalent of the pinning
// multiProxy pays DisableKeepAlives to avoid, because the authority a
// connection is pooled under names the host and the transport it lives in
// names the box.
//
// HTTP/2 is not attempted, and that is on purpose: ForceAttemptHTTP2 stays
// false (the stdlib disables the automatic upgrade anyway once TLSClientConfig
// or a custom dialer is set), so the hop speaks HTTP/1.1 and
// httputil.ReverseProxy's protocol-switch path — the one that carries a
// WebSocket through — works exactly as it does for every other proxy in this
// file.
func (e *Edge) backhaulTransport(eip string) *http.Transport {
	if tr, ok := e.backhaulTransports.Load(eip); ok {
		return tr.(*http.Transport)
	}
	dialer := &net.Dialer{Timeout: backhaulDialTimeout}
	// Read once, here: net/http can still be dialling after the request that
	// asked for the connection has returned, so the closure must not read
	// the package seam a test restores in its cleanup.
	port := backhaulPort
	tr := &http.Transport{
		// The address is ignored, multiProxy-style: it is the outbound URL's
		// authority, which is the HOST (for SNI, verification and pooling) and
		// never where the bytes go. The home edge is at its EIP.
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(eip, port))
			if err != nil {
				return nil, &forwardConnectError{err}
			}
			return conn, nil
		},
		// No ServerName: the stdlib fills it from the outbound URL's authority,
		// which is exactly the host being asked for. RootCAs nil is the system
		// trust store — standard verification, see backhaulRootCAs.
		TLSClientConfig: &tls.Config{
			RootCAs:    backhaulRootCAs,
			MinVersion: tls.VersionTLS12,
		},
		TLSHandshakeTimeout:   backhaulDialTimeout,
		ResponseHeaderTimeout: backhaulHeaderTimeout,
		// PER-HOST as well as in total, which is where this diverges from
		// unixProxy/tcpProxy's bare MaxIdleConns: their pool key is one constant
		// localhost authority, so the stdlib default of 2 idle conns per host is
		// really 2 per BACKEND. Here the key is the hostname, so the default
		// would cap each backhauled host at 2 — and the third concurrent request
		// to a busy host would pay the cross-region TCP+TLS handshake this cache
		// exists to avoid. Equal to MaxIdleConns so the total is the only bound.
		MaxIdleConns:        32,
		MaxIdleConnsPerHost: 32,
		IdleConnTimeout:     90 * time.Second,
	}
	// Two requests for a box nobody has dialled yet can both build one; the
	// loser's transport is simply dropped, having opened nothing and started no
	// goroutine.
	if existing, loaded := e.backhaulTransports.LoadOrStore(eip, tr); loaded {
		return existing.(*http.Transport)
	}
	return tr
}

// backhaulProxy is the hop itself: an ordinary reverse proxy to the home box,
// carrying the normalized Host through unchanged so the home edge routes on the
// real hostname, and carrying the two hop headers that make it a hop rather
// than an anonymous request from a stranger with a data-centre IP.
//
// The outbound URL names the HOST, not the EIP, and the transport's dialer is
// what turns that into bytes at the home box (backhaulTransport). The
// authority is therefore doing three jobs at once and all three want the
// hostname: the TLS ServerName the home edge selects a certificate by, the
// name that certificate is verified against, and the key the connection is
// pooled under.
//
// It takes the signature ready-made instead of minting one inside Rewrite, so
// that the "no key, no dial" decision (backhaul, above) and the signing happen
// at the SAME read of the mirror's key pair — a Rewrite that signed for itself
// could still reach for a key that had gone away since the guard.
//
// X-Forwarded-For is setForwarded's single-element chain and nothing more: the
// client that dialled THIS edge, with neither this edge's own address nor the
// home EIP appended. That is the contract homemap.go's setForwarded documents
// from the receiving end — the home edge restores this chain verbatim on a
// verified hop, so the app's last XFF element is the real client, exactly as
// it would be if the request had landed on the home box directly. (The restore
// branch cannot fire on THIS side: backhaul only runs when the request did not
// arrive as a verified hop.)
//
// logThrottled is e.logThrottled, threaded through rather than closed over
// directly: this is a free function (built fresh per request, unlike the
// cached backhaulTransport) so it takes no *Edge, and a dial failure is a
// STANDING condition for as long as a home box is unreachable — an
// unthrottled log.Printf here would fill the journal with one line per
// failed request for the whole outage. Keyed "backhaul-error "+box (per home
// box, not per host — a wildcard home behind one unreachable box would
// otherwise mint a fresh throttle bucket per invented hostname).
//
// assetFill is true only for a far edge's own asset fill (fillFromHome),
// whose response is read by this edge before any client sees it; every
// other hop passes false.
func backhaulProxy(host, eip, box, auth, doorAuth string, assetFill bool, tr http.RoundTripper, logThrottled func(key, msg string)) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			setForwarded(pr)
			setGeo(pr, true) // geoip spec §8.3: after hop-header removal, from the request's one answer
			// No forwarded-for proof across a hop. The proof is for the
			// upstream the home edge dials, and the home edge signs that
			// itself. An older home edge would pass this one through
			// untouched, and the console would take it as the sign that its
			// own edge signs, while its local traffic carried none
			// (edgeproof.go's rollout rule, in internal/console).
			pr.Out.Header.Del(edgeproof.Header)
			pr.Out.URL.Scheme = "https"
			pr.Out.URL.Host = host   // SNI + verification + pool key; the dial is the transport's
			pr.Out.Host = pr.In.Host // the home edge routes on the real hostname
			pr.Out.Header.Set(hopHeader, "1")
			pr.Out.Header.Set(hopAuthHeader, auth)
			if doorAuth != "" {
				pr.Out.Header.Set(hopDoorHeader, doorAuth)
			} else {
				pr.Out.Header.Del(hopDoorHeader)
			}
			// Unsigned, so a door call whose door mark the home edge cannot
			// verify still skips its shared caches (noteArrivingBypass).
			carryCacheBypass(pr)
			// The same discipline every other Rewrite here keeps, and needed for
			// the same reason one hop further along: the home edge scrubs it
			// again before the app, but a header this edge forwards is a header
			// this edge vouched for.
			scrubInboundPurgeHeader(pr)
		},
		Transport: tr,
		// The asset cache's vocabulary never reaches a client from a home box,
		// whatever the home's version (scrubBackhaulResponse). A far edge's
		// own fill (assetFill) keeps the home's acknowledgement and expiry for
		// fillFromHome to verify, which deletes them before the client.
		ModifyResponse: func(resp *http.Response) error {
			scrubBackhaulResponse(resp, assetFill)
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			// 502, not the 503 + Retry-After that multiProxy and fleetProxy
			// answer with: those two KNOW nobody is home (an empty live set, no
			// connected channel), while this one believed a specific box was
			// there and could not reach it. A failed dial, a TLS handshake
			// against a cert the mirror has not distributed yet, or a home edge
			// that hung up mid-response are all genuinely bad gateways — and the
			// cert case heals itself on the next mirror poll.
			logThrottled("backhaul-error "+box, fmt.Sprintf("backhaul %s → %s (%s): %v", host, box, eip, err))
			w.WriteHeader(http.StatusBadGateway)
		},
	}
}

// dialUnixWithRetry masks the brief gap during an instance restart: while the
// old process has exited and the new one hasn't rebound the socket, dials fail
// with ENOENT/ECONNREFUSED. Retry those for localDialHold so no in-flight
// request is dropped; any other error fails fast. The window must exceed a
// deploy's socket-absent gap — the instance drain (10s) plus rebind — so an
// in-flight request is never 502'd mid-deploy; a sustained-down backend hangs
// this long before 502 (rare: systemd Restart=always makes "down" transient).
func dialUnixWithRetry(ctx context.Context, d *net.Dialer, socketPath string) (net.Conn, error) {
	return dialUnixRetrying(ctx, d, func() (string, bool) { return socketPath, true })
}

func isRetryableDialErr(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ENOENT)
}

// Run is the `carlos edge` verb: the shared front door for every instance,
// sibling service, and static site on the box.
func Run(args []string) {
	RunWithActivator(args, nil, NewCache(DefaultCacheMaxEntries, DefaultCacheMaxBodyBytes))
}

// RunWithActivator is Run with an injected hibernation activator — the seam
// `carlos agent` (internal/host) uses to compose edge + activator in one
// process. act may be nil: pure proxy, exactly Run's behavior. cache may
// also be nil, disabling response caching entirely.
func RunWithActivator(args []string, act Activator, cache *Cache) {
	RunWithActivatorReady(args, act, cache, nil)
}

// RunWithActivatorReady is RunWithActivator plus a ready hook: ready (when
// non-nil) is called with the fully configured Edge — every EnableXxx done,
// tunnel hub armed if configured — immediately before the process blocks on
// its listeners. It is the seam an in-process caller uses to reach the live
// Edge (e.g. to read tunnel state for status reporting) without racing the
// configuration it needs. It runs on the calling goroutine, so a hook that
// blocks holds the front door shut: hand off to a goroutine and return.
//
// opts configure the Edge the moment it exists — before any EnableXxx, and
// long before the TLS listener — so a knob the composing caller owns
// (WithIssuerGate) is in place for the construction decisions that read it.
// The ready hook is the wrong home for those: it fires once, at the end, for
// state a caller wants to REACH.
func RunWithActivatorReady(args []string, act Activator, cache *Cache, ready func(*Edge), opts ...RunOption) {
	// Before anything here can start a child (TakeInheritedListeners). The
	// agent has normally taken them already at its own entry, and this
	// finds nothing.
	inherited := TakeInheritedListeners()
	dataDir := envOr("CARLOS_DATA_DIR", "/data")
	fs := flag.NewFlagSet("edge", flag.ExitOnError)
	registryPath := fs.String("registry", filepath.Join(dataDir, "registry.db"), "registry SQLite path (default $CARLOS_DATA_DIR/registry.db)")
	acmeCache := fs.String("acme-cache", filepath.Join(dataDir, "acme"), "autocert certificate cache dir (default $CARLOS_DATA_DIR/acme)")
	httpsAddr := fs.String("https", ":443", "HTTPS listen address")
	httpAddr := fs.String("http", ":80", "HTTP listen address (ACME HTTP-01 challenge + redirect to https; in --dev mode, the only listener)")
	fallbackURL := fs.String("fallback", "", "redirect requests for unknown hosts here, e.g. an apex marketing site; empty keeps the plain 404")
	dev := fs.Bool("dev", false, "plain-HTTP mode: serve routes on --http with no TLS/ACME (local development only)")
	fs.Usage = cliflag.Usage(fs, "")
	_ = fs.Parse(args)

	setupBegan := time.Now()
	reg, err := registry.Open(*registryPath)
	if err != nil {
		log.Fatalf("edge: open registry %s: %v", *registryPath, err)
	}

	// act is nil for `carlos edge` — the pure-proxy role; `carlos agent`
	// injects the hibernation activator (edge + activator in one process).
	e, err := New(reg, act)
	if err != nil {
		log.Fatalf("edge: initialize: %v", err)
	}
	defer e.stopReplicaProbes()
	for _, opt := range opts {
		opt(e)
	}
	e.preBind.record("registry and first reload", time.Since(setupBegan))
	e.fallbackURL = *fallbackURL
	e.armPendingFromEnv(os.Getenv)
	e.EnableCache(cache)

	// Static serving lights up when the environment carries a deployment
	// store and the release pubkey; otherwise static routes 404 until it does.
	endStep := e.preBind.step("static")
	if err := enableStaticFromEnv(e, dataDir); err != nil {
		log.Fatalf("edge: static serving: %v", err)
	}
	endStep()

	// Reverse channels light up when the environment names a reserved
	// hostname and at least one client; otherwise tunnel routes stay skipped.
	// Its Reload reads the local registry only.
	endStep = e.preBind.step("tunnels")
	if err := enableTunnelsFromEnv(e); err != nil {
		log.Fatalf("edge: tunnels: %v", err)
	}
	endStep()

	// The backhaul in-flight cap, read from the environment once here rather
	// than per request (backhaulMaxInflight). Inert on a single-box
	// deployment, where nothing is ever backhauled at all.
	backhaulMaxInflight.Store(int64(backhaulInflightFromEnv()))
	backhaulMaxStreams.Store(int64(backhaulStreamsFromEnv()))

	// GeoIP (geoip spec §5.1): a tunnel client takes the hub's answer and
	// mirrors nothing; an edge with the deployment store mirrors; anything
	// else has no database and only strips forged headers.
	switch {
	case e.geoTunnelClient:
		e.geoMode = "tunnel"
	case e.staticStore != nil:
		e.geoMode = "mirror"
		e.geoMirror = newGeoMirror(e.staticStore, filepath.Join(dataDir, "carlos", "geoip"), e.geo)
		endStep = e.preBind.step("geoip boot")
		e.geoMirror.Boot()
		endStep()
	default:
		e.geoMode = "none"
	}
	if e.geoMirror != nil {
		// Booted here, before ready(e) publishes the edge and before the
		// dev-mode return, so the heartbeat never reads a half-set geoMode
		// and a dev edge mirrors too (plan review R1-5). Its loop reads the
		// store, so it starts once the edge serves (#1734); dev mode serves
		// too.
		geo := e.geoMirror
		e.OnServing(func() { geo.run(make(chan struct{})) }) // process-lifetime, like the cert mirror
	}

	go e.Watch(make(chan struct{})) // process-lifetime; never stopped

	// Reload routes on SIGHUP too (an operator's explicit "now").
	sighup := make(chan os.Signal, 1)
	signal.Notify(sighup, syscall.SIGHUP)
	go func() {
		for range sighup {
			if err := e.Reload(); err != nil {
				log.Printf("edge: reload failed: %v", err)
				continue
			}
			log.Printf("edge: reloaded (%d route(s))", len(e.current()))
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)

	// PROXY protocol on the public listeners (proxyingress.go): armed only
	// by a non-empty CARLOS_INGRESS_PROXY_SOURCES, and never in dev mode.
	// The barrier file is read here, before either listener binds and
	// before the ready hook hands the Edge to the agent's socket.
	if !*dev {
		if err := e.loadProxyIngress(os.Getenv, dataDir); err != nil {
			log.Fatal(err)
		}
	}

	// The Edge is fully configured here — every EnableXxx applied and the
	// route table rebuilt behind them — and nothing is listening yet.
	if ready != nil {
		// Nothing listens until the hook returns: the listeners line names
		// it when it is slow (prebind.go).
		endStep = e.preBind.step("ready hook")
		ready(e)
		endStep()
	}

	if *dev {
		if e.doorPath != "" {
			log.Printf("edge: edge-local door off in dev mode")
		}
		// ReadHeaderTimeout and IdleTimeout as on the public servers, and
		// for their reasons (publicServers). No ReadTimeout/WriteTimeout —
		// those would break long-lived proxied WebSockets.
		srv := &http.Server{Addr: *httpAddr, Handler: e, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: publicIdleTimeout}
		// Bound here, on this goroutine, as ListenAndServe would; the line
		// below means the bind succeeded. Dev mode serves no inherited
		// listener: they are closed first, so one on the same port does
		// not hold it.
		ln, err := devListener(*httpAddr, inherited, e.inherited)
		if err != nil {
			log.Fatal(err)
		}
		ln, err = ConfigureGroupHairpin(srv, ln)
		if err != nil {
			log.Fatal(err)
		}
		log.Print(listenersLine(ln, *httpAddr, "bound itself", nil, "", "") + e.preBind.boundLine())
		e.warm.startServing(time.Now())
		go func() {
			log.Printf("edge: DEV MODE — plain HTTP, serving %d route(s) on %s (registry %s)",
				len(e.current()), *httpAddr, *registryPath)
			if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
				log.Fatalf("edge: http listener %s: %v", *httpAddr, err)
			}
		}()
		e.servingStarted()
		<-stop
		e.beginShutdown()
		log.Printf("edge: draining and shutting down")
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		return
	}

	certCache, err := newCertCache(*acmeCache)
	if err != nil {
		log.Fatalf("edge: %v", err)
	}
	// The RAW local cache, kept before the publishing wrapper goes on. The
	// mirror writes INWARDS through this handle and reads it as its last
	// serving resort; going through the wrapper instead would have the issuer
	// re-publishing its own material to the bucket on every poll.
	localCerts := certCache
	// Publish every issuance artifact to the control bucket, and gate
	// issuance on being the box that may write there (certsync.go): per-host
	// certs, the ACME account keys, HTTP-01 tokens, and — through the same
	// handle below — the DNS-01 wildcards. One call because it is one
	// decision: a box with no store to publish to also has no mirror to
	// serve from, so it stays ungated and keeps issuing for itself.
	certCache = e.armCertIssuance(certCache)

	// The other side of that decision (certsync.go): the mirror of
	// control/certs/, which is what makes the gate safe to shut. nil when
	// there is no deployment store — armCertIssuance has then cleared the
	// gate too, and this box issues and serves entirely for itself.
	//
	// The cert mirror is the one store reader moved off the road to the
	// bind (#1734): its first refresh is its loop's first pass, at once
	// when the edge serves (below). Until it lands a handshake is served
	// from this box's own cache on disk, which the mirror filled on every
	// earlier run (localCertificate; autocert's own on an ungated box); an
	// imported certificate is served only after a listing in this process
	// (wrapImported), so its host may fail TLS for those seconds.
	mirror := e.newCertMirror(localCerts)
	if mirror != nil {
		// No ACME order until the mirror's first pass (ordergate.go).
		e.orders = newOrderGate()
	}

	// The home map and the mesh keys (homemap.go), armed beside the cert
	// mirror: nil when there is no deployment store to mirror from, one
	// synchronous refresh before anything listens so the first request does
	// not meet an empty map, then the 30s loop. Stored before either
	// listener binds, so ServeHTTP never sees a half-armed edge. It stays
	// before the bind (#1734 ruling R14): ownership, hops and wildcard
	// parents are main's from the first request.
	endStep = e.preBind.step("home map refresh")
	if run := e.ArmHomeMap(); run != nil {
		go run(make(chan struct{})) // process-lifetime; never stopped, like the cert mirror's
	}
	endStep()

	// The edge-local door (door.go, #175 P7), armed once the edge serves:
	// the public-address lookup, its own key mirror's first refresh, its
	// loop, then the socket (armDoorAfterServing). Off, with the reason in
	// the journal, when there is no store, no release key or no public
	// address. Closed in the shutdown below, ahead of the public listeners.
	e.armDoorAfterServing()

	m := &autocert.Manager{
		Prompt: autocert.AcceptTOS,
		Cache:  certCache,
		// Registry membership AND the issuance gate — see issuerHostPolicy
		// (certsync.go) for why the gate cannot be relaxed for cached names,
		// and for why a transient double-holder is deliberately not fenced.
		HostPolicy: e.issuerHostPolicy(),
	}
	tlsCfg := m.TLSConfig()
	// The handshake chain, built inside out: autocert, then the mirror (which
	// also carries the direct local-cache last resort behind it), then the
	// wildcard. See certMirror.wrapGetCertificate for why the mirror sits in
	// FRONT of autocert rather than behind it.
	getCert := tlsCfg.GetCertificate
	if mirror != nil {
		getCert = mirror.wrapGetCertificate(getCert)
	}
	// The per-host path, captured before the wildcard wrap goes on top of it:
	// this is what the cert warm below calls. Calling the WRAPPED chain would
	// let the wildcard answer for a covered name and order nothing.
	perHostCert := getCert
	// Imported certificates (#1429, certimport.go): above the mirror, below
	// the wildcard, and after perHostCert is captured, so the warm never
	// sees an import and still orders CARLOS's own certificate. Served only
	// to a hello no usable CARLOS certificate suits, for a deployment host.
	// wm is read by the import layer only once handshakes start, after the
	// wildcard manager below is built.
	var wm *wildcardManager
	var importedHere func(string) bool
	if mirror != nil {
		wildcardFor := func(name string) *tls.Certificate {
			if wm == nil {
				return nil
			}
			return wm.certFor(name)
		}
		getCert = mirror.wrapImported(getCert, e.deploymentHost, wildcardFor)
		importedHere = func(name string) bool { return mirror.servesImport(name, e.deploymentHost) }
	}
	// Wildcard certs (wildcard.go, ACME DNS-01): covered names — one label
	// under a per-account or configured parent — are served the wildcard;
	// everything else (custom domains, canary hosts, parents not yet
	// obtained) stays on autocert's per-host HTTP-01 above. nil = not
	// configured = exactly the pre-wildcard edge.
	// Timed from before the manager is built: deriving the parents reads
	// the registry (#1734 R10).
	endStep = e.preBind.step("wildcard certs from disk")
	if w := newWildcardFromEnv(e, certCache); w != nil {
		wm = w
		// An exact name with a usable import is passed down to the import
		// layer, where the wildcard is one of its candidates (#1429).
		getCert = wrapGetCertificateImports(w, getCert, importedHere)
		e.OnReload(w.refresh)
		attachWildcardToMirror(mirror, w)
		// A remote box's edges file landing (or leaving) can add or drop a
		// parent (#300): re-derive on the home map's poll, not the 12h tick.
		e.homes.Load().setHostsWake(w.refresh)
		w.refresh()
		// Every current parent's wildcard from this box's cache on disk,
		// before the bind (#1734): its run's first pass would load them
		// too, after the first handshakes. Ordering stays the loop's, once
		// the edge serves, behind the order gate.
		w.loadCachedParents()
		w.orders = e.orders
		e.OnServing(w.run)
		log.Printf("edge: wildcard certs on (static %v, apps domain %q, delegation zone %q)",
			demoWildcardDomains(os.Getenv), os.Getenv("PLATFORM_APPS_DOMAIN"), w.delegationZone)
	}
	endStep()
	// Cert warm (#299 stage 3, certwarm.go): the platform ORDERS and RENEWS
	// custom domains' certs instead of waiting for a visitor's handshake.
	//
	// It calls perHostCert — the chain as it stood BEFORE the wildcard wrap —
	// because the warm's set already excludes every wildcard-covered name,
	// and a wrapped call would be answered by the wildcard and order nothing.
	//
	// Armed only with a deployment store: an agent-less `carlos edge` is
	// ungated (issuerGate nil means yes), and would otherwise start placing
	// proactive ACME orders on a hobbyist's box.
	if e.staticStore != nil {
		appsDomain := strings.ToLower(strings.TrimSpace(os.Getenv("PLATFORM_APPS_DOMAIN")))
		parents := func() []string { return nil }
		if wm != nil {
			parents = wm.currentParents
		}
		envIPs := splitDomains(os.Getenv("PLATFORM_EDGE_IPS"))
		store := e.staticStore
		edgeIPs := func() []string {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			return edgesfile.EdgeIPs(ctx, store, envIPs, time.Now())
		}
		// The set, the DNS gate and the wakes are newIssuerWarm's
		// (certwarm.go). Like every loop here that reads the store, it
		// starts once the edge serves (#1734).
		warm := e.newIssuerWarm(appsDomain, parents, perHostCert, warmResolver, edgeIPs, store)
		e.OnServing(func() { e.orders.Wait(); warm.run() })
		log.Printf("edge: cert warm on (%s pass) — custom domains are ordered and renewed proactively, not on first handshake", warmInterval)
		// Certificates before DNS moves (precert.go, #1293): attached names
		// in the operator's CARLOS_DNS01_ZONES are issued over DNS-01 from
		// the claim, before they point here. nil = not configured.
		if p := e.newPreIssuerFromEnv(certCache, mirror, wm); p != nil {
			e.OnServing(func() { e.orders.Wait(); p.run() })
			log.Printf("edge: certificates before DNS moves on for %v (DNS-01, %s pass, issuer only)", p.scope.Zones, preIssueInterval)
		}
		// Imported certificates (#1429, certimport.go): the issuer removes
		// every import whose claim binding no longer holds.
		if r := e.newImportReconciler(mirror); r != nil {
			e.OnServing(func() { e.orders.Wait(); r.run() })
		}
	}
	tlsCfg.GetCertificate = getCert
	if mirror != nil {
		// Started last, once the edge serves, with its first poll at once:
		// every field the loop reads (wake above) is in place.
		e.OnServing(func() {
			e.orders.start(mirror.firstDone)
			mirror.runFromStart(e.shutdownBegun()) // until the shutdown begins
		})
	}

	// The non-ACME :80 handler. See httpFallbackHandler's doc comment for the
	// Allowed-vs-lookupUpstream split.
	httpFallback := e.httpFallbackHandler()

	// :80's ACME path, outermost first: the mirror answers any edge's HTTP-01
	// challenge, autocert answers its own live orders, and everything else
	// falls through to the redirect handler.
	acmeAndFallback := m.HTTPHandler(httpFallback)
	if mirror != nil {
		acmeAndFallback = mirror.challengeHandler(acmeAndFallback)
	}

	// :80 is tracked for the ingress drain (publicServers, ingressdrain.go).
	httpsSrv, httpSrv := e.publicServers(e, acmeAndFallback, tlsCfg, *httpAddr, *httpsAddr)

	// Take both before serving either, on this goroutine, as ListenAndServe
	// and ListenAndServeTLS bind internally (empty flags become :http and
	// :https): from the unit's file-descriptor store when the previous
	// process left them there, bound here otherwise (S4, listeners.go).
	// The line below says which, and means both are ready.
	if e.inherited != nil {
		inherited = e.inherited
	}
	httpLn, httpsLn, listenersReady, err := PublicListeners(inherited, *httpAddr, *httpsAddr, storesListeners(TunnelsArmed(os.Getenv), e.tenantAdmission()))
	if err != nil {
		log.Fatal(err)
	}
	// Innermost, so SIGTERM's drain stops this process accepting under
	// every other wrapper (sigterm_drain.go).
	drain, gated := NewSigtermDrain([]*http.Server{httpsSrv, httpSrv}, httpsLn, httpLn)
	httpsLn, httpLn = gated[0], gated[1]
	httpLn, err = ConfigureGroupHairpin(httpSrv, httpLn)
	if err != nil {
		log.Fatal(err)
	}
	httpsLn, err = ConfigureGroupHairpin(httpsSrv, httpsLn)
	if err != nil {
		log.Fatal(err)
	}
	// Outermost, after the hairpin: hairpinListener.Accept still classifies
	// the raw socket and never waits on a header. Unarmed, a no-op.
	httpsLn, httpLn = e.wrapProxyIngress(httpsSrv, httpSrv, httpsLn, httpLn)
	// The fleet warm-up's window opens as serving starts (fleetwarm.go).
	e.warm.startServing(time.Now())
	e.conns.serve(httpsSrv, httpSrv)
	log.Print(listenersReady + e.preBind.boundLine())
	if p := e.proxy.Load(); p != nil {
		log.Print(p.armedLine())
		go e.runProxyJournal() // process-lifetime; never stopped
	}

	// :80 serves the ACME HTTP-01 challenge and redirects everything else.
	go func() {
		if err := httpSrv.Serve(httpLn); listenerFailed(err) {
			log.Fatalf("edge: http listener %s: %v", *httpAddr, err)
		}
	}()
	go func() {
		log.Printf("edge: serving %d route(s) on %s (registry %s, acme cache %s)",
			len(e.current()), *httpsAddr, *registryPath, *acmeCache)
		if err := httpsSrv.ServeTLS(httpsLn, "", ""); listenerFailed(err) {
			log.Fatalf("edge: https listener %s: %v", *httpsAddr, err)
		}
	}()
	// Both listeners are taken and served: what waits for that starts now
	// (OnServing).
	e.servingStarted()

	// Graceful shutdown on SIGTERM/SIGINT (e.g. an edge binary upgrade): stop
	// accepting and drain in-flight HTTP before exiting. Proxied WebSockets are
	// hijacked (not drained); they reconnect through the new edge.
	<-stop
	e.sigtermShutdown(drain)
}

// sigtermShutdown is the public servers' SIGTERM shutdown, once the
// signal arrived: tenant admission closes, the door closes, edge-held
// streams close, then drain (SigtermDrain) runs within 10 s.
func (e *Edge) sigtermShutdown(drain interface{ Shutdown(context.Context) }) {
	e.beginShutdown()
	log.Printf("edge: draining and shutting down")
	if e.closeDoor != nil {
		e.closeDoor()
	}
	// Edge-held SSE streams close at an event boundary BEFORE the 10 s
	// in-flight wait, so a long stream no longer holds the wait (and the
	// connections queued behind the restart, S4) for the whole 10 s.
	e.closeAllHeld()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// Stop accepting at once (the store keeps the sockets, so new
	// connections queue for the next process), let every connection
	// already accepted have its request read, then shut down; all within
	// the 10 s.
	drain.Shutdown(ctx)
}

// enableStaticFromEnv configures static serving when the environment names a
// deployment store (CARLOS_DEPLOYMENT_BUCKET for S3, else
// CARLOS_DEPLOYMENT_DIR for a directory) and CARLOS_RELEASE_PUBKEY. It
// deliberately duplicates the CLI's ten-line store-open helper — the edge
// can't import package main. Missing config is not an error: static routes
// simply keep answering 404, exactly the pre-A8 behavior.
func enableStaticFromEnv(e *Edge, dataDir string) error {
	pubB64 := os.Getenv("CARLOS_RELEASE_PUBKEY")
	bucket := os.Getenv("CARLOS_DEPLOYMENT_BUCKET")
	dir := os.Getenv("CARLOS_DEPLOYMENT_DIR")
	if pubB64 == "" || (bucket == "" && dir == "") {
		return nil
	}
	pub, err := release.ParsePublicKey(pubB64, "CARLOS_RELEASE_PUBKEY")
	if err != nil {
		return err
	}
	var store release.Store
	if bucket != "" {
		s, err := release.NewDeploymentS3Store(context.Background(), bucket)
		if err != nil {
			return err
		}
		store = s
	} else {
		ds := release.NewDirStore(dir)
		ds.EnableChangeIndex()
		store = ds
	}
	if wrapDeploymentStore != nil {
		store = wrapDeploymentStore(store)
	}
	e.EnableStatic(store, pub, filepath.Join(dataDir, "static"))
	// The process's one ratchet for this directory (Task 8): the agent's
	// adoption passes and this reader share it.
	e.staticRatchet = release.SharedDigestRatchet(release.EdgeRatchetDir(dataDir),
		[]string{release.RootRatchetDir(release.OptDir())}, release.RequirePointerDigest(os.Getenv))
	// Rebuild the route table so static routes that loaded as 404 stubs in
	// New's startup reload get real handlers.
	return e.Reload()
}

// enableTunnelsFromEnv arms the reverse-channel hub when the environment
// names a reserved hostname (CARLOS_TUNNEL_HOST); CARLOS_TUNNEL_CLIENTS
// ("name=token[,name=token]") names its STATIC authorized clients, which may
// legitimately be empty. No CARLOS_TUNNEL_HOST is not an error: the box
// simply serves no tunnels at all, and routes with Tunnel set keep whatever
// local backend they have (Reload's tunnel case is guarded on the hub) — no
// fleet channels either, since those need a hub to land on just as much as a
// static client does.
//
// A host with no static clients configured IS still valid, unlike before
// fleet channels existed: the hub also serves customer-fleet boxes, whose
// credentials come from the registry (Reload -> SetDynamicAuth), not this
// env var — a box that only ever hosts fleet channels legitimately runs with
// CARLOS_TUNNEL_CLIENTS unset. The registration endpoint this arms is not
// "no one can ever authenticate against" in that case; it is "no STATIC
// client can," which the operator chose on purpose.
//
// Static channel names are validated here, at the only place one enters the
// process from config: a name the CLI would refuse (registry.ValidTunnelName,
// what `carlos route -tunnel` enforces) can never match a route's Tunnel
// column, so such a client would authenticate, connect, and silently carry no
// traffic at all. Fail the boot instead, naming the entry. Dynamic (fleet)
// channel names are validated separately, at the registry writer
// (AddFleetBox) — they are never parsed from this env var.
func enableTunnelsFromEnv(e *Edge) error {
	if !TunnelsArmed(os.Getenv) {
		return nil
	}
	host := os.Getenv("CARLOS_TUNNEL_HOST")
	clients, err := parseTunnelClients(os.Getenv("CARLOS_TUNNEL_CLIENTS"))
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(clients)) {
		if !registry.ValidTunnelName(name) {
			return fmt.Errorf("CARLOS_TUNNEL_CLIENTS: %q is not a valid tunnel name — want [a-z0-9-]{1,32}, and it must match a route's --tunnel to carry anything", name)
		}
	}
	consoleAddr, err := parseReplicaConsoleAddr(os.Getenv(replicaConsoleAddrEnv))
	if err != nil {
		return err
	}
	if consoleAddr != "" {
		e.replicaConsole = newReplicaConsoleProxy(consoleAddr)
		log.Printf("edge: fleet replica calls go to the console at %s (%s)", consoleAddr, replicaConsoleAddrEnv)
	}
	e.EnableTunnels(NewTunnelHub(host, clients))
	// Rebuild the route table so tunnel-backed routes that were skipped (or
	// left on their old socket/addr) by the startup reload pick up the hub,
	// and so fleet channel auth (SetDynamicAuth) gets its first load.
	if err := e.Reload(); err != nil {
		return fmt.Errorf("reload after EnableTunnels: %w", err)
	}
	log.Printf("edge: tunnel hub armed on %s (%d static client(s))", host, len(clients))
	if len(clients) == 0 {
		// Zero static clients is legitimate (doc comment above), but it is
		// ALSO exactly what a typo'd CARLOS_TUNNEL_CLIENTS var name produces
		// (the env var silently reads empty rather than failing to parse) —
		// an operator staring at logs needs this distinguishable from "I
		// meant to run fleet-channels-only," not inferred from a client
		// count buried in the line above.
		log.Printf("edge: WARNING: no static tunnel clients configured — fleet channels only")
	}
	return nil
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// tunnelRewrite preserves the public host and the hub's trusted forwarding
// metadata for all tunnel dispatchers, after ReverseProxy removes hop headers.
func tunnelRewrite(pr *httputil.ProxyRequest) {
	setForwarded(pr)
	// No leg to another box carries the CDN pair, released or not: the
	// box past the tunnel would not release it (#1791 R3, clientip.go).
	clientip.Strip(pr.Out.Header, false)
	setGeo(pr, true)
	pr.Out.URL.Scheme = "https"
	pr.Out.URL.Host = pr.In.Host
	pr.Out.Host = pr.In.Host
	scrubInboundPurgeHeader(pr)
	scrubTunnelMarkers(pr)
	carryCacheBypass(pr)
}
