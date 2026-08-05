// The `carlos agent` verb — the single-box role: edge (TLS + host routing) +
// hibernation activator + hourly release adoption (plus a canary/*-only
// fast-adopt sweep every few seconds, canaryAdoptLoop) + the fleet status
// page's 5-minute self-report composed in one process. The composition is
// new here, but each part is a port: the edge from Eleven's router.go, the
// activator from lchat activator.go, the adopt loop is release.Pass (or,
// for canaries, release.PassFilter) on the cadence of Eleven's updater
// timer, and the status loop is internal/status's
// CollectBox/WriteBox/BuildFleet/PublishFleet run on a timer with one
// publisher elected via internal/lease.
//
// Fleet status page config surface (every env var any part of this file
// reads for it, gathered in one place since no single function owns the
// whole contract):
//
//   - CARLOS_STATUS_BUCKET / CARLOS_STATUS_PREFIX / CARLOS_STATUS_REGION —
//     read by statusLoop. CARLOS_STATUS_BUCKET names the S3 bucket each
//     box writes its own status/boxes/<label>.json snapshot to and (when
//     it wins the lease) publishes status/fleet.json + the viewer assets
//     to. When CARLOS_STATUS_BUCKET is unset, it DEFAULTS to whatever
//     CARLOS_DEPLOYMENT_BUCKET is set to (resolveStatusBucket) — the edge
//     and console both serve the fleet status page out of the same
//     deployment bucket adoptLoop already publishes releases to, so the
//     common single-bucket deployment needs to set only one env var; an
//     explicit CARLOS_STATUS_BUCKET still always wins, for the deployments
//     that deliberately want a second, independent bucket. Both unset ->
//     the loop never starts, logging one line and returning — the same
//     "inert until configured" convention adoptLoop uses for
//     CARLOS_DEPLOYMENT_BUCKET/_DIR, and litestream's own env-gated
//     replication before that. CARLOS_STATUS_REGION feeds lease.Acquire
//     (the single-writer election for the publish half of each tick); it
//     may be empty (falls back to the AWS default chain). CARLOS_STATUS_PREFIX
//     does double duty: it namespaces that same lease key (path.Join(prefix,
//     "status-lease")) AND, since Task 5 of the customer-fleets plan,
//     rebases every key statusLoop's AND metricsLoop's store touches
//     (release.NewPrefixStore) — a fleet box set to
//     CARLOS_STATUS_PREFIX=fleets/<name>/ writes its own status snapshot at
//     fleets/<name>/status/boxes/<label>.json and its metrics/alerts under
//     fleets/<name>/metrics/boxes/... and fleets/<name>/alerts/boxes/...
//     instead of the shared paths every platform box also writes — so
//     neither its status heartbeat nor its metrics/alerts ever collide with
//     (or leak into) the platform's own fleet.json, metrics view, or alert
//     webhook. Empty (every platform box today) is a pure passthrough. A
//     PUBLISHING box with a prefix set would relocate status/fleet.json
//     itself under that prefix too — moot today since nothing sets a prefix
//     on a publishing (non-fleet) box, and a fleet box never publishes at
//     all (CARLOS_FLEET's guard, below).
//   - CARLOS_FLEET — read by statusLoop (Task 5, customer-fleets plan). Set
//     (to the fleet's name — its value is otherwise unused here) marks this
//     agent as a fleet box: shouldSkipPublisherElection short-circuits
//     publish to false BEFORE lease.Acquire is ever called, so a fleet box
//     never contends for the cross-box publish lease and never runs
//     BuildFleet/PublishFleet — it still self-reports via statusTick's
//     unconditional WriteBox, just under its own CARLOS_STATUS_PREFIX.
//     HONEST LIMIT: the CARLOS_DEPLOYMENT_BUCKET fallback only ever
//     resolves to an S3 bucket. A deployment adopting from
//     CARLOS_DEPLOYMENT_DIR (a plain directory — tests, or a single-box
//     no-AWS deployment) has nothing for the fallback to resolve to, so
//     DIR-based deployments do not publish fleet status yet; give them
//     their own CARLOS_STATUS_BUCKET explicitly if they want the page.
//   - CARLOS_FLEET_BOX — this box's operator-chosen fleet_boxes.label (the
//     channel identity the edge dials, "<fleet>/<label>", NEVER the public
//     status page's hashed pseudonym). Optional: defaults to
//     CARLOS_TUNNEL_NAME with the "<fleet>/" prefix stripped, since a fleet
//     box's tunnel name already IS "<fleet>/<label>" (see
//     internal/host/tunnel_client.go). resolveFleetIdentity is the one
//     place both env vars are read and validated (registry.ValidTunnelName)
//     — an invalid result refuses to arm the wake-time/startup binding
//     publish (fleetbind.go) loudly, and degrades the heartbeat's label back
//     to the hashed pseudonym rather than disabling it outright.
//   - STATUS_BOX_REGION — an operator-set, coarse region word (e.g.
//     "EU · Ireland") carried into status.Probes.Region and published
//     verbatim on this box's snapshot; "" omits the field. Deliberately
//     free text chosen by the operator, never derived from cloud metadata —
//     the public commitment is a human-readable region, not a specific
//     datacenter.
//   - STATUS_HOST / STATUS_PUBLIC — NOT read anywhere in this file. They
//     gate whether ops/tofu fronts the bucket's published status/ prefix
//     with a public hostname; recorded here only so the fleet status
//     page's entire config surface is documented in one place rather than
//     split across this file and the tofu module.
//
// Domains config surface (read by domainsLoop / domainsTickConfig):
//
//   - PLATFORM_APPS_DOMAIN — the deployment's platform apps domain
//     (flagship: oncarlos.com). UNSET = the domains feature is inert: no
//     platform domains minted, no bucket manifests read, no health stamps —
//     zero behavior change, same litestream-convention gate as the loops
//     above.
//   - CARLOS_WILDCARD_DOMAINS — comma list of static wildcard-cert parent
//     domains for the edge (tito: go.tito.io); per-account parents under
//     PLATFORM_APPS_DOMAIN are derived automatically (edge wildcard.go)
//   - CARLOS_DNS_PROVIDER / CARLOS_DNSIMPLE_TOKEN — DNS-01 backend for
//     wildcard certs: unset/dnsimple needs the token (SSM → unit env),
//     route53 rides the box IAM role; nothing set = wildcards off,
//     per-host HTTP-01 only
//   - PLATFORM_EDGE_IPS — comma-separated edge IPs custom-domain DNS checks
//     compare against. Default: this box's public IPv4 from IMDS
//     (best-effort; if neither is knowable, DNS stamping stands down
//     entirely rather than guess "elsewhere" about every host).
package host

import (
	"context"
	"crypto/ecdh"
	"crypto/ed25519"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/caps"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
	"github.com/carlosframework/platform/internal/version"
)

// dataDir resolves the fleet data directory (CARLOS_DATA_DIR, default /data).
func dataDir() string {
	if d := os.Getenv("CARLOS_DATA_DIR"); d != "" {
		return d
	}
	return "/data"
}

// RunAgent runs edge + activator + adoption in one process. Flags are exactly
// edge.Run's (-registry, -dev, -http, -https, ...): the args pass through to
// edge.RunWithActivator, which owns the serving loop and blocks until
// SIGTERM/SIGINT.
func RunAgent(args []string) {
	dd := dataDir()
	regPath := peekRegistryPath(args, dd)
	// A second handle on the same registry file the edge opens — the registry
	// is designed for concurrent handles (fresh-connection reads), and this
	// one feeds the activator's due-time index and the adopt loop.
	reg, err := registry.Open(regPath)
	if err != nil {
		log.Fatalf("agent: open registry %s: %v", regPath, err)
	}

	// Constructed once here so the activator's ExecBackend (purges) and the
	// edge (reads + serves cached hits) share the very same store — see the
	// package doc comment above about caching applying before the
	// hibernation branch.
	cache := edge.NewCache(edge.DefaultCacheMaxEntries, edge.DefaultCacheMaxBodyBytes)

	cfg, err := activator.ConfigFromEnv()
	if err != nil {
		log.Fatalf("agent: %v", err)
	}

	// Fleet box identity (customer-fleets plan, Task 6 fix round — controller
	// ruling): resolved ONCE, here, before the activator is even constructed.
	// identErr is errNotFleetBox for the ordinary platform-box case
	// (CARLOS_FLEET unset — no log, nothing to arm) or names the specific
	// validation failure for a fleet box whose identity doesn't resolve to a
	// usable channel label, in which case the fleet machinery — OnWake and
	// the startup pass, both — stays disarmed (loud log) rather than run
	// with a label the edge could never dial. fleetStore is opened here too
	// (once) so it can be threaded into svc.OnWake BEFORE svc.Start() below —
	// assigning it after Start() would race the sweeper goroutine's own use
	// of the field.
	var fleetStore release.Store
	identity, identErr := resolveFleetIdentity(os.Getenv)
	switch {
	case errors.Is(identErr, errNotFleetBox):
		// Ordinary platform box; nothing to arm.
	case identErr != nil:
		log.Printf("agent: %v — refusing to arm fleet machinery", identErr)
	default:
		fs, err := openDeployStore(context.Background())
		if err != nil {
			log.Printf("agent: CARLOS_FLEET=%s set but deploy store unavailable: %v — fleet bindings disabled", identity.Fleet, err)
		} else {
			fleetStore = fs
		}
	}

	var act edge.Activator
	var svc *activator.Service
	if cfg != nil {
		// Exec children and carlos-app@ unit tenants share one state machine;
		// the split backend dispatches per route on Backing. Note the arming
		// gate is still the hibernate bucket env even though unit tenants
		// never touch the bucket — one opt-in switch for the whole activator.
		svc = activator.New(*cfg, &activator.SplitBackend{
			Exec: &activator.ExecBackend{
				Cfg:     *cfg,
				OptDir:  release.OptDir(),
				DataDir: dd,
				Cache:   cache,
			},
			Unit: &activator.UnitBackend{OptDir: release.OptDir()},
		}, reg) // the registry satisfies activator.DueStore directly
		if fleetStore != nil {
			// MUST be assigned before Start() below spawns the sweeper
			// goroutine, which reads svc.OnWake on every successful wake from
			// then on — setting it any later is a data race.
			svc.OnWake = fleetBindingHook(fleetStore, identity.Fleet, identity.Label)
		}
		svc.Start()
		act = svc
		log.Printf("agent: hibernation activator armed (bucket %s, idle %s)", cfg.Bucket, cfg.Idle)
	}

	// Fleet box binding publish, startup half (customer-fleets plan, Task 6):
	// a one-shot pass over every route already resident in this box's local
	// registry, covering an agent restart (activator.Service's in-memory
	// entries are gone, but an already-running child isn't) and routes that
	// never go through activator.wake at all. Non-authoritative
	// (publishResidentFleetBindings calls WriteFleetBinding with
	// takeover=false) — see fleetbind.go's doc comments for why a bare
	// "this box has this route resident" pass must never steal a binding a
	// wake-success write (lease-backed, authoritative) already holds for a
	// DIFFERENT box.
	if fleetStore != nil {
		if svc == nil {
			log.Printf("agent: CARLOS_FLEET=%s set but the hibernation activator is not armed — wake-time fleet bindings will never publish", identity.Fleet)
		}
		go publishResidentFleetBindings(fleetStore, identity.Fleet, identity.Label, reg)
	}

	go adoptLoop(reg)
	go canaryAdoptLoop(reg)
	go statusLoop(reg)
	go domainsLoop(reg, peekAcmeCache(args))
	go instancesLoop(reg)
	go metricsLoop()
	go configSyncLoop(reg, svc, dd)
	go configGenLoop(reg, svc, dd)
	go socketAdvisoryLoop(reg, svc)

	// The same serving loop as `carlos edge`, with the activator injected.
	// Caching applies here too: cached hits still avoid the activator, which
	// is the entire point of checking the cache before the hibernation branch.
	// The ready hook fires synchronously, just before the blocking serve, so
	// tunnelLoop is handed off to its own goroutine rather than called here —
	// calling it directly would block the front door forever.
	edge.RunWithActivatorReady(args, act, cache, func(e *edge.Edge) {
		go tunnelLoop(e)
	})

	// The edge has drained; take the children down too (they're this process's
	// children — orphaning them would strand their leases until TTL expiry).
	if svc != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		svc.Shutdown(ctx)
	}
}

// peekRegistryPath pre-parses the agent args for -registry (default
// <dataDir>/registry.db) without disturbing them — edge.RunWithActivator does
// the authoritative parse. The set mirrors edge.Run's flags so a full command
// line parses cleanly; an unknown flag just ends the peek early (the edge's
// own ExitOnError parse then reports it properly).
func peekRegistryPath(args []string, dd string) string {
	fs := flag.NewFlagSet("agent", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	regPath := fs.String("registry", filepath.Join(dd, "registry.db"), "")
	fs.String("acme-cache", "", "")
	fs.String("https", "", "")
	fs.String("http", "", "")
	fs.String("fallback", "", "")
	fs.Bool("dev", false, "")
	_ = fs.Parse(args)
	return *regPath
}

// adoptLoop runs a release-adoption pass roughly hourly (plus jitter, so a
// fleet never hits the store in the same second), forever. Missing deployment
// config disables the loop with one log line — an agent with no release store
// is a valid box (routes managed by hand, adopted by the timer unit, or not
// versioned at all).
func adoptLoop(reg *registry.Registry) {
	ctx := context.Background()
	store, err := openDeployStore(ctx)
	if err != nil {
		log.Printf("agent: adopt loop disabled: %v", err)
		return
	}
	pub, err := release.ParsePublicKey(os.Getenv("CARLOS_RELEASE_PUBKEY"), "CARLOS_RELEASE_PUBKEY")
	if err != nil {
		log.Printf("agent: adopt loop disabled: %v", err)
		return
	}
	optDir := release.OptDir()
	log.Printf("agent: adopt loop armed (hourly + jitter)")
	// First pass shortly after boot (Eleven's OnBootSec=5min, compressed —
	// the edge is already up by the time this fires), then hourly + jitter.
	delay := time.Minute
	for {
		time.Sleep(delay)
		delay = time.Hour + rand.N(10*time.Minute)
		// DO NOT add release.NagExpiredCanaries(...) to this call. This loop
		// runs hourly, but it is NOT "the hourly root adopt pass" the option's
		// own doc comment names — that's RunAdopt (carlos-adopt.service)
		// below, root-privileged and the one place config sync also runs. Two
		// hourly callers both nagging would double the log line every hour;
		// worse, if this loop's cadence ever changes, a nag wired here changes
		// frequency with it silently. One caller, one nag.
		//
		// DO NOT add release.WithCapabilities(...) to this call either, and
		// for a harder reason than the nag's: that option WRITES
		// /etc/systemd/system, and this loop runs inside carlos-edge.service,
		// which is ProtectSystem=strict with ReadWritePaths=/data /run/carlos.
		// It could not converge a drop-in if it tried; all it would produce is
		// a permission-denied line every hour. The capability converge belongs
		// to RunAdopt (carlos-adopt.service, root) alone — see below.
		if err := release.Pass(ctx, reg, store, pub, optDir, restartRoute, release.BakeDir(dataDir())); err != nil {
			log.Printf("agent: adopt pass: %v", err)
		}
	}
}

// configSyncLoop delivers app config to exec-backed routes: hourly (plus
// a first pass ~1min after boot, like adoptLoop), materialize every
// exec-syncable route's <dataDir>/<host>.config.env from the bucket and
// bounce running instances whose config changed. Runs IN-PROCESS on
// purpose — /data is inside this unit's sandbox and the exec children
// are this process's own, so it can both write the files and restart
// the readers; the root adopt path keeps the unit-backed half
// (/etc/carlos/apps needs root). Inert until CARLOS_SECRETS_KEY is set,
// the same convention as every other optional loop.
func configSyncLoop(reg *registry.Registry, svc *activator.Service, dd string) {
	raw := os.Getenv("CARLOS_SECRETS_KEY")
	if raw == "" {
		log.Printf("agent: config sync loop disabled: CARLOS_SECRETS_KEY not set")
		return
	}
	priv, err := appconfig.ParsePrivateKey(raw, "CARLOS_SECRETS_KEY")
	if err != nil {
		log.Printf("agent: config sync loop disabled: %v", err)
		return
	}
	ctx := context.Background()
	store, err := openDeployStore(ctx)
	if err != nil {
		log.Printf("agent: config sync loop disabled: %v", err)
		return
	}
	log.Printf("agent: config sync loop armed (hourly + jitter)")
	delay := time.Minute
	for {
		time.Sleep(delay)
		delay = time.Hour + rand.N(10*time.Minute)
		if err := syncExecSerialized(ctx, reg, store, priv, dd, svc); err != nil {
			log.Printf("agent: config sync: %v", err)
		}
	}
}

// configSyncMu serializes the two config loops' SyncExec passes against each
// other. They can genuinely overlap — hourly pass mid-flight when the 3s
// loop notices a fresh generation — and syncExecHost writes every route's
// file through a FIXED temp path (<host>.config.env.tmp, syncexec.go), so
// two interleaved passes could cross-rename each other's content: the loser
// lands STALE bytes after the winner's fresh ones, with the generation cache
// already advanced past the change, leaving nothing to re-fire until the
// next hourly pass. Serializing in-process closes that outright; the root
// adopt path is a different process writing a different namespace
// (/etc/carlos/apps) and is not this mutex's problem.
var configSyncMu sync.Mutex

// syncExecSerialized is the one way either config loop runs SyncExec — the
// mutex lives in a shared wrapper, not at the call sites, so a future third
// caller cannot forget it.
func syncExecSerialized(ctx context.Context, reg *registry.Registry, store release.Store, priv *ecdh.PrivateKey, dd string, svc *activator.Service) error {
	configSyncMu.Lock()
	defer configSyncMu.Unlock()
	return appconfig.SyncExec(ctx, reg, store, priv, dd, bounce(svc))
}

// bounce builds the restart callback SyncExec calls for a route whose
// rendered config actually changed. Shared by BOTH config loops (hourly
// configSyncLoop and the fast configGenLoop) rather than duplicated per
// loop, unlike the adopt pair: those two differ from each other (filter,
// nag) where these two must not — the delivery must be identical whichever
// loop happened to notice a change first, and a divergence would mean an
// app converges one way at 3s and another way on the hour. A nil svc (no
// activator armed) still returns a working no-op: the files converge for
// future spawns, there is simply nothing running to restart.
func bounce(svc *activator.Service) func(string) error {
	return func(host string) error {
		if svc == nil {
			return nil
		}
		if svc.Bounce(host) {
			log.Printf("agent: config changed, bounced %s", host)
		}
		return nil
	}
}

// genAbsent marks an app whose generation object was READ and found
// missing, distinguishing it from an app never seen at all — the two are
// different in the only way this loop cares about: a never-seen app must
// record silently (first sight), while a known-absent app that suddenly
// has a generation object is an app whose config was just written for the
// first time, which must sync. A real etag can never collide with it: no
// store produces one containing a NUL byte (S3 etags are hex/quoted,
// DirStore's is hex).
const genAbsent = "\x00absent"

// genPollPass is one tick of configGenLoop, split out for tests: read the
// generation etag of every app the box can converge — exec-config apps and
// unit-backed apps alike — and report which HALVES moved since the cache
// was built.
//
// Semantics, each of which is a deliberate choice:
//
//   - First sight of an app (no cache entry) records silently and does NOT
//     sync. Boot must not re-bounce the world — every app would look
//     "changed" on the first tick after a restart. configSyncLoop's ~1min
//     first pass owns boot convergence.
//   - An unchanged etag does nothing.
//   - Absent that stays absent does nothing, forever: an app last written
//     by a pre-generation CLI has no generation object and never will
//     until someone writes its config again. That is legal, not a fault.
//   - Any movement syncs: the etag changed, or absent -> present.
//     present -> absent shouldn't happen (generation objects are only ever
//     created and overwritten, never deleted), but it's treated as a change
//     too — one extra SyncExec pass is cheap, and pretending we didn't see
//     it would be a lie about the only thing this function reports.
//   - ONE bool PER HALF for the whole pass, however many apps moved: the
//     caller runs one SyncExec (which resolves every route itself) and asks
//     for at most one root config pass (which sweeps every unit route
//     itself). Per-app syncs would multiply bucket reads to deliver exactly
//     the same files, and per-app root requests would ask the same pass to
//     run several times over.
//   - The halves are independent: an app whose routes are all exec-backed
//     sets execChanged alone, an all-unit app sets unitChanged alone, and an
//     app holding both shapes at once sets both — off the SAME single read,
//     because its whole config lives in one generation object however its
//     routes are backed.
//   - Apps that vanish from the route set lose their cache entries, so a
//     re-added app is a first sight again rather than a comparison against
//     an etag remembered from before it left (a route being re-added gets
//     fresh config from the spawn path anyway).
//   - A read error that isn't "not found" leaves that app's cache entry
//     exactly as it was and keeps evaluating the rest: the errors come back
//     for the caller to aggregate into ONE log line per pass, never one per
//     app per tick. Clearing the entry instead would turn a recovered blip
//     into a bogus first sight or a bogus change.
//
// The cache is mutated in place — it lives across ticks in the loop, which
// is the whole point (there is nowhere else to remember what "changed"
// means).
func genPollPass(ctx context.Context, routes []registry.Route, store release.Store, cache map[[2]string]string) (execChanged, unitChanged bool, readErrs []error) {
	execApps := appconfig.ExecConfigApps(routes)
	unitApps := appconfig.UnitConfigApps(routes)
	// The poll set is the UNION, read once per app: the two sets overlap
	// whenever an app has both route shapes, and its config is one object
	// either way. inExec/inUnit then say which half a movement belongs to.
	inExec := make(map[[2]string]bool, len(execApps))
	for _, k := range execApps {
		inExec[k] = true
	}
	inUnit := make(map[[2]string]bool, len(unitApps))
	for _, k := range unitApps {
		inUnit[k] = true
	}
	apps := make([][2]string, 0, len(execApps)+len(unitApps))
	apps = append(apps, execApps...)
	for _, k := range unitApps {
		if !inExec[k] {
			apps = append(apps, k)
		}
	}
	live := make(map[[2]string]bool, len(apps))
	for _, k := range apps {
		live[k] = true
		_, etag, err := store.Get(ctx, appconfig.GenKey(k[0], k[1]))
		switch {
		case errors.Is(err, os.ErrNotExist):
			etag = genAbsent
		case err != nil:
			readErrs = append(readErrs, fmt.Errorf("%s/%s: %w", k[0], k[1], err))
			continue // cache entry untouched: this app is unknown this tick, not changed
		}
		prev, seen := cache[k]
		cache[k] = etag
		if seen && prev != etag {
			execChanged = execChanged || inExec[k]
			unitChanged = unitChanged || inUnit[k]
		}
	}
	for k := range cache {
		if !live[k] {
			delete(cache, k)
		}
	}
	return execChanged, unitChanged, readErrs
}

// configSyncMarker is the file configGenLoop touches to ask a root config
// pass to run now: carlos-adopt.path watches it (PathChanged) and starts
// carlos-config-sync.service (`carlos adopt -config-only`), which owns the
// unit half of config delivery (/etc/carlos/apps + try-restart) that this
// unprivileged process cannot — and only that half.
// It lives in the data dir, deliberately outside the *.config.env namespace
// reapConfigEnv sweeps — the reaper matches that suffix alone and must go
// on ignoring this.
const configSyncMarker = "config-sync-requested"

// requestRootSync touches the marker. The content is a timestamp only so an
// operator reading /data can see when the last request went out; systemd
// watches the path, not the bytes. Errors are the caller's to log and
// swallow: a request that cannot be written costs latency, not correctness,
// because carlos-adopt.timer's hourly pass is the floor underneath it.
func requestRootSync(dd string) error {
	return os.WriteFile(filepath.Join(dd, configSyncMarker),
		[]byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o644)
}

// configGenLoop is canaryAdoptLoop's shape applied to issue #44: a config
// set should converge like a canary adopts — seconds, not the next hour.
// Every ~3s it reads one small object per config-carrying app (the
// generation object every config write touches) and, on movement, delivers
// the halves it can: ONE SyncExec pass for the whole tick for exec-backed
// instances, and one touch of the root-sync marker for unit-backed ones.
// Spurious movement costs a pass that finds nothing to write: SyncExec (and
// the root pass's appconfig.Sync) bounces only routes whose rendered file
// actually changed, so a redundant touch can never cost a restart.
//
// Gated on CARLOS_SECRETS_KEY exactly as configSyncLoop is, for a reason
// beyond convention: without the key SyncExec cannot render an app's
// environment at all, so this loop would poll the bucket every 3 seconds
// forever to signal no one. openDeployStore failing is the same story with
// nothing to read. The gate covers the unit half too, which is an accepted
// asymmetry rather than a considered one: a box whose agent lacks the key
// gets no fast path for its unit apps either, even though the root pass
// that would run holds its own key. In practice both units read the same
// /etc/carlos/host.env, so the case is theoretical — and the hourly timer
// floor stands regardless.
//
// Cardinality: unlike canaryAdoptLoop, which is bounded to the deliberately
// rare canary/* routes, this watches EVERY config-carrying app on the box.
// That is accepted knowingly — one GET of the smallest object in the bucket
// per app per 3s, against the store canaryAdoptLoop already hits every 2s. What
// keeps it bounded is that the pass reads generation objects only: no
// manifests, no pointers, no per-environment resolution. All of that
// happens inside the SyncExec a real change triggers.
//
// Deliberately NOT done here:
//
//   - No fast first pass. The loop sleeps BEFORE its first tick and the
//     first sight of every app is silent (see genPollPass) — boot
//     convergence belongs to configSyncLoop's ~1min first pass, and a box
//     coming up must not bounce every instance it has because it has never
//     seen their etags before.
//   - No unit-backed rendering or restarting. This process still writes
//     nothing under /etc and restarts no unit (see RunAdopt): a unit app's
//     movement only touches <dataDir>/config-sync-requested, which
//     carlos-adopt.path relays into a root carlos-config-sync.service run
//     (`carlos adopt -config-only`) that does both. The relay reaches ONLY
//     the config half — never release adoption, never the canary-TTL nag,
//     which would otherwise fire off an unrelated app's config write
//     instead of hourly. The relay can drop an event that lands while that
//     service is mid-run — accepted: the next config write re-touches the
//     marker, and the timer floor delivers within the hour regardless.
//   - No hourly floor replaced. configSyncLoop stays exactly as it was: it
//     catches apps written by older CLIs (no generation object at all),
//     ticks this loop missed, and the boot-retry gap of issue #27.
//
// Thin and untested by convention, like adoptLoop/statusLoop — the tick's
// whole decision lives in genPollPass, which is tested.
func configGenLoop(reg *registry.Registry, svc *activator.Service, dd string) {
	raw := os.Getenv("CARLOS_SECRETS_KEY")
	if raw == "" {
		log.Printf("agent: config generation loop disabled: CARLOS_SECRETS_KEY not set")
		return
	}
	priv, err := appconfig.ParsePrivateKey(raw, "CARLOS_SECRETS_KEY")
	if err != nil {
		log.Printf("agent: config generation loop disabled: %v", err)
		return
	}
	ctx := context.Background()
	store, err := openDeployStore(ctx)
	if err != nil {
		log.Printf("agent: config generation loop disabled: %v", err)
		return
	}
	// One cache for the life of the process: what "changed" means is
	// exactly "differs from the last tick that could read it".
	cache := map[[2]string]string{}
	log.Printf("agent: config generation loop armed (3s + jitter, exec-config and unit-backed apps)")
	for {
		time.Sleep(3*time.Second + rand.N(time.Second))
		routes, err := reg.List()
		if err != nil {
			// The registry is a local file this process already holds open;
			// a failing List is a broken box, not a passing blip, so it is
			// worth a line even at this cadence (the same call is logged per
			// tick by statusLoop).
			log.Printf("agent: config generation poll: list routes: %v", err)
			continue
		}
		execChanged, unitChanged, readErrs := genPollPass(ctx, routes, store, cache)
		if len(readErrs) > 0 {
			// ONE line per pass, never one per app: a bucket having a bad
			// minute would otherwise flood the journal at 20 lines a minute
			// per app. The count carries the scale, the first error carries
			// the cause; they are the same cause in practice.
			log.Printf("agent: config generation poll: %d apps unreadable: %v", len(readErrs), readErrs[0])
		}
		if unitChanged {
			// Requested first and never fatal: the write is instant while
			// syncExecSerialized can block on a serialized pass, so the root
			// run gets to start alongside it rather than behind it. A failed
			// marker write costs those apps the wait until
			// carlos-adopt.timer's next hourly pass — never correctness.
			if err := requestRootSync(dd); err != nil {
				log.Printf("agent: request root config sync: %v", err)
			} else {
				log.Printf("agent: config changed for unit-backed app(s), requested root config sync pass")
			}
		}
		if !execChanged {
			continue
		}
		if err := syncExecSerialized(ctx, reg, store, priv, dd, svc); err != nil {
			log.Printf("agent: config generation sync: %v", err)
		}
	}
}

// canaryAdoptLoop mirrors adoptLoop but sweeps only routes following a
// canary/* channel, every few seconds instead of hourly — "I promoted a
// canary, why is my box still on the old version for the next 40 minutes"
// with a real fix instead of an operator forcing `carlos adopt` by hand.
// Bounded deliberately to canary/*: those channels are individually
// created and inherently low-cardinality (one deliberate rollout at a
// time, never the whole fleet — see release.PassFilter's doc comment and
// bake.go's "canary/* has no window"), so this can't grow into a
// fleet-wide poll storm the way sweeping every route this fast would.
// Stable/beta routes stay on adoptLoop's hourly cadence: they're
// bake-gated for a day or three regardless, so faster polling would buy
// nothing there.
func canaryAdoptLoop(reg *registry.Registry) {
	ctx := context.Background()
	store, err := openDeployStore(ctx)
	if err != nil {
		return // adoptLoop already logged this
	}
	pub, err := release.ParsePublicKey(os.Getenv("CARLOS_RELEASE_PUBKEY"), "CARLOS_RELEASE_PUBKEY")
	if err != nil {
		return // ditto
	}
	optDir := release.OptDir()
	log.Printf("agent: canary adopt loop armed (2s + jitter, canary/* routes only)")
	for {
		time.Sleep(2*time.Second + rand.N(time.Second))
		// DO NOT add release.NagExpiredCanaries(...) to this call, ever. This
		// is THE loop release.NagExpiredCanaries' doc comment warns about by
		// name: every 2-3 seconds, canary/* only. An expired canary sitting
		// still would nag on every single tick — a journal-flooding poll storm
		// out of what is supposed to be an hourly, easy-to-skim log line. The
		// nag belongs to RunAdopt (carlos-adopt.service) alone.
		//
		// DO NOT add release.WithCapabilities(...) to this call, ever. Same
		// sandbox as adoptLoop above (ProtectSystem=strict,
		// ReadWritePaths=/data /run/carlos), and this one ticks every 2-3
		// SECONDS: arming the converge here would write nothing and log a
		// permission denial forever. The accepted consequence, ruled on in
		// the 2026-08-03 review of the capability design: a freshly promoted
		// canary runs its new binary against the unit shape the previous
		// version left until the hourly root pass converges it — up to an
		// hour. release.adoptHost prints one line per such repoint so the
		// window is visible in the journal rather than silent.
		if err := release.PassFilter(ctx, reg, store, pub, optDir, restartRoute, isCanaryRoute, release.BakeDir(dataDir())); err != nil {
			log.Printf("agent: canary adopt pass: %v", err)
		}
	}
}

// isCanaryRoute reports whether rt follows a canary/* channel — the same
// two-segment convention bake.go's DefaultHolds wildcard matches (a bare
// "canary" with no slash is NOT covered, same as bake.go: it falls through
// to the unknown-channel default there, so it shouldn't fast-poll here
// either).
func isCanaryRoute(rt registry.Route) bool {
	return strings.HasPrefix(rt.Channel, "canary/")
}

// countExpiredCanaries counts routes (this box's own, platform aliases
// excluded — same convention as CollectBox) on a canary/* channel whose
// pointer has passed release.CanaryTTL, for the fleet status page's §5
// count (internal/status Probes.ExpiredCanaries). A canary route whose
// pointer can't be resolved at all — store unavailable, pubkey unusable, or
// the specific channel won't verify — nils the WHOLE count rather than
// undercounting: "we couldn't check" and "there are none" are different
// claims, and this function only ever makes the second one when it's sure.
// No canary routes at all is a confident, known 0 — it needs no store to
// answer "none" about routes that don't exist.
//
// Pointers are resolved at most once per distinct (account, app, channel)
// among the routes given (the local `cache` map below), mirroring adopt.go's
// Pass — this function is called once per 5-minute status tick
// (statusLoop), so N routes on this box following the same canary channel
// cost exactly ONE release.Channel() store read for that tick, not N
// (2026-08-03 review: confirmed and pinned by
// TestCountExpiredCanariesReadsEachChannelOnce). The cache is local to one
// call/one tick — nothing persists across ticks, which is fine at a
// 5-minute cadence.
func countExpiredCanaries(ctx context.Context, routes []registry.Route, store release.Store, pub ed25519.PublicKey, now time.Time) *int {
	type key struct{ acct, app, channel string }
	cache := map[key]*release.ChannelPointer{}
	n := 0
	for _, rt := range routes {
		if rt.Platform || !isCanaryRoute(rt) {
			continue
		}
		if store == nil || len(pub) != ed25519.PublicKeySize {
			return nil // a canary route exists but nothing here can resolve its pointer
		}
		k := key{release.RouteAccount(rt), rt.App, rt.Channel}
		ptr, cached := cache[k]
		if !cached {
			p, err := release.Channel(ctx, store, pub, k.acct, k.app, k.channel)
			if err != nil {
				return nil // this route's own pointer won't verify — unknown, not zero
			}
			ptr = p
			cache[k] = ptr
		}
		if release.CanaryExpired(ptr, now) {
			n++
		}
	}
	return &n
}

// peekAcmeCache pre-parses the agent args for -acme-cache the same way
// peekRegistryPath peeks -registry: the edge does the authoritative parse,
// this just lets the domains loop stamp cert expiry from the SAME cache dir
// the edge actually mints into when the operator moved it off the default.
// "" = flag not given; domainsTickConfig then derives the edge's own default
// ($CARLOS_DATA_DIR/acme).
func peekAcmeCache(args []string) string {
	fs := flag.NewFlagSet("agent", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.String("registry", "", "")
	acme := fs.String("acme-cache", "", "")
	fs.String("https", "", "")
	fs.String("http", "", "")
	fs.String("fallback", "", "")
	fs.Bool("dev", false, "")
	_ = fs.Parse(args)
	return *acme
}

// domainsTickConfig builds one reconcile pass's Config from the environment
// — pure (getenv + the already-read public IP injected) so the whole env
// contract is testable without t.Setenv. PLATFORM_APPS_DOMAIN unset returns
// the zero Config, on which Reconcile is inert by contract. When no edge IP
// is knowable at all (no PLATFORM_EDGE_IPS, no IMDS answer), Resolve stays
// nil so DNS stamping stands down: with nothing to compare a resolution
// against, "pointing" vs "elsewhere" would be a guess, and unknowns are
// never guessed.
//
// The error return is ADVISORY, never fatal: it is non-nil only when
// CARLOS_RELEASE_PUBKEY was SET but would not parse, and it exists so the
// caller can log the real cause. release.ParsePublicKey says the same sentence
// for an empty value as for a typo'd one, so an unset key is reported as nil
// error and a nil ReleasePub — the two are different operator problems and the
// one log line about them must not name the wrong one. The Config is fully
// usable either way; only the auto-purge is off.
func domainsTickConfig(getenv func(string) string, publicIP string) (domains.Config, error) {
	domain := strings.TrimSpace(getenv("PLATFORM_APPS_DOMAIN"))
	if domain == "" {
		return domains.Config{}, nil
	}
	var ips []string
	for _, ip := range strings.Split(getenv("PLATFORM_EDGE_IPS"), ",") {
		if ip = strings.TrimSpace(ip); ip != "" {
			ips = append(ips, ip)
		}
	}
	if len(ips) == 0 && publicIP != "" {
		ips = []string{publicIP}
	}
	dd := getenv("CARLOS_DATA_DIR")
	if dd == "" {
		dd = "/data"
	}
	cfg := domains.Config{
		AppsDomain: domain,
		EdgeIPs:    ips,
		// The same default the edge's -acme-cache flag carries
		// (edge.RunWithActivator): $CARLOS_DATA_DIR/acme. domainsLoop
		// overrides this when the flag was given explicitly.
		AcmeDir: filepath.Join(dd, "acme"),
		Now:     time.Now,
	}
	if len(ips) > 0 {
		cfg.Resolve = resolveHost
	}
	// The root release public key, same source and same parser as adoptLoop's.
	// Absence is TOLERATED and leaves ReleasePub nil, which switches the
	// auto-purge off: a box that cannot verify an app's production flag must
	// not destroy its objects. Everything else about the pass — including
	// hiding trashed apps, the reversible half — carries on regardless. A key
	// that is SET but unparseable is tolerated the same way, and RETURNED, so
	// the operator who typo'd it hears about the typo rather than being told
	// the variable is unset.
	if raw := strings.TrimSpace(getenv("CARLOS_RELEASE_PUBKEY")); raw != "" {
		pub, err := release.ParsePublicKey(raw, "CARLOS_RELEASE_PUBKEY")
		if err != nil {
			return cfg, err
		}
		cfg.ReleasePub = pub
	}
	return cfg, nil
}

// provisionTickConfig builds one instances reconcile pass's Config from the
// environment — pure (getenv-injected), mirroring domainsTickConfig's shape.
// Unlike domainsTickConfig, there is no inert zero-Config case: an unset
// CARLOS_REGION/CARLOS_POOLS is a LEGAL state, not a "feature not
// configured" one — see provision.Reconcile's doc comment — a box that
// hasn't been told its region/pools still serves only ""-scoped records,
// never someone else's residency promise. So this always returns a
// populated Config, and CARLOS_DATA_DIR is honored (default "/data")
// regardless of whether region/pools are set.
func provisionTickConfig(getenv func(string) string) provision.ReconcileConfig {
	region := strings.TrimSpace(getenv("CARLOS_REGION"))
	var pools []string
	for _, p := range strings.Split(getenv("CARLOS_POOLS"), ",") {
		if p = strings.TrimSpace(p); p != "" {
			pools = append(pools, p)
		}
	}
	dd := getenv("CARLOS_DATA_DIR")
	if dd == "" {
		dd = "/data"
	}
	return provision.ReconcileConfig{
		Region:  region,
		Pools:   pools,
		DataDir: dd,
		Now:     time.Now,
	}
}

// resolveHost is the production DNS seam: the default resolver with a hard
// 3s timeout, so one dead nameserver can't stall a whole reconcile pass.
func resolveHost(host string) ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return net.DefaultResolver.LookupHost(ctx, host)
}

// readPublicIP best-effort reads this box's public IPv4 from EC2 IMDSv2
// (token PUT, then the public-ipv4 leaf). Any failure — not on EC2, IMDS
// disabled, no public address — returns "", and the caller treats that as
// "unknown", never as an error: a box without a discoverable public IP is a
// valid deployment whose DNS checks simply stand down.
func readPublicIP() string {
	client := &http.Client{Timeout: 2 * time.Second}
	req, err := http.NewRequest(http.MethodPut, "http://169.254.169.254/latest/api/token", nil)
	if err != nil {
		return ""
	}
	req.Header.Set("X-aws-ec2-metadata-token-ttl-seconds", "60")
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	token, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	req, err = http.NewRequest(http.MethodGet, "http://169.254.169.254/latest/meta-data/public-ipv4", nil)
	if err != nil {
		return ""
	}
	req.Header.Set("X-aws-ec2-metadata-token", strings.TrimSpace(string(token)))
	resp, err = client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	ip := strings.TrimSpace(string(body))
	if net.ParseIP(ip) == nil {
		return ""
	}
	return ip
}

// domainsLoop runs the domains reconcile pass forever on the STATUS tick's
// cadence (5min + jitter), not the adopt loop's hour: the console's
// custom-domain guidance promises "Checks run every few minutes", and a DNS
// fix that takes up to an hour to turn green would read as broken. Thin and
// untested by convention (like adoptLoop/statusLoop) — everything with
// behavior lives in domainsTickConfig and domains.Reconcile. Missing config
// disables the loop with one log line, the same inert-until-configured
// shape as its siblings.
func domainsLoop(reg *registry.Registry, acmeCacheFlag string) {
	ctx := context.Background()
	// The inert gate is checked BEFORE readPublicIP: an unconfigured
	// deployment must make no IMDS call at all (a 2s link-local probe on
	// every agent start, on boxes that aren't even on EC2, for a feature
	// that is switched off). Inert means inert — no network, not just no
	// writes. domainsTickConfig re-checks the same variable; that's the
	// authoritative gate, this is the "don't pay for it first" one.
	if strings.TrimSpace(os.Getenv("PLATFORM_APPS_DOMAIN")) == "" {
		log.Printf("agent: domains loop disabled: PLATFORM_APPS_DOMAIN is not set")
		return
	}
	cfg, keyErr := domainsTickConfig(os.Getenv, readPublicIP())
	if cfg.AppsDomain == "" {
		log.Printf("agent: domains loop disabled: PLATFORM_APPS_DOMAIN is not set")
		return
	}
	if acmeCacheFlag != "" {
		cfg.AcmeDir = acmeCacheFlag
	}
	store, err := openDeployStore(ctx)
	if err != nil {
		log.Printf("agent: domains loop disabled: %v", err)
		return
	}
	log.Printf("agent: domains loop armed (5min + jitter), apps domain %s, edge IPs %v", cfg.AppsDomain, cfg.EdgeIPs)
	// One line, and it must name the REAL cause: a typo'd key and an absent
	// one are different problems with different fixes, and this is the only
	// place an operator learns that purging is not happening.
	if keyErr != nil {
		log.Printf("agent: domains loop auto-purge disabled: %v — trashed apps will be hidden but never destroyed", keyErr)
	} else if cfg.ReleasePub == nil {
		log.Printf("agent: domains loop auto-purge disabled: CARLOS_RELEASE_PUBKEY is not set — trashed apps will be hidden but never destroyed")
	}
	delay := time.Minute
	for {
		time.Sleep(delay)
		delay = 5*time.Minute + rand.N(time.Minute)
		if err := domains.Reconcile(ctx, store, reg, cfg); err != nil {
			log.Printf("agent: domains pass: %v", err)
		}
	}
}

// instancesLoop runs the instance-provisioning reconcile pass forever on the
// same cadence as domainsLoop (5min + jitter, first tick after 1 minute) —
// turning bucket instance records into registry routes for THIS agent's
// region/pool scope (provision.Reconcile). Unlike domainsLoop there is NO
// apps-domain-style inert gate: an unset CARLOS_REGION/CARLOS_POOLS is a
// legal, still-armed state (see provisionTickConfig and
// provision.Reconcile's doc comment — a box with no region deliberately
// still serves ""-scoped records), so this loop arms whenever the deploy
// store opens, full stop. Missing deployment config disables the loop with
// one log line, the same "inert until configured" shape adoptLoop and
// domainsLoop use for their own missing config. Per-pass errors are logged;
// the loop lives on.
//
// Also runs ReconcileFleetBindings (customer-fleets plan, Task 6) on the same
// cadence, platform boxes only: turns every fleet's published
// fleets/*/bindings/*.json object into this platform box's own
// registry.Route.FleetBox — see fleetbind.go's doc comment for the
// fleet-placement/corrupt-object contract. Deliberately homed HERE rather
// than domainsLoop (an earlier pass rode domainsLoop's ticker, since it
// already had a store+reg in scope) — that coupled binding materialization
// to PLATFORM_APPS_DOMAIN being set, which has nothing to do with fleets;
// this loop has no such gate and shares the same store already opened above.
func instancesLoop(reg *registry.Registry) {
	ctx := context.Background()
	store, err := openDeployStore(ctx)
	if err != nil {
		log.Printf("agent: instances loop disabled: %v", err)
		return
	}
	cfg := provisionTickConfig(os.Getenv)
	log.Printf("agent: instances loop armed (5min + jitter), region %q pools %v", cfg.Region, cfg.Pools)
	// Platform-only: a fleet box (CARLOS_FLEET set) never reads other
	// fleets' bindings — it only ever WRITES its own (fleetbind.go's
	// fleetBindingHook/publishResidentFleetBindings, wired in RunAgent).
	// Reusing shouldSkipPublisherElection rather than re-testing the env var
	// here: both questions are exactly "is this box a fleet box", so one
	// predicate, already covered by TestShouldSkipPublisherElection, answers
	// both.
	isFleetBox := shouldSkipPublisherElection(os.Getenv)
	delay := time.Minute
	for {
		time.Sleep(delay)
		delay = 5*time.Minute + rand.N(time.Minute)
		if err := provision.Reconcile(ctx, store, reg, cfg); err != nil {
			log.Printf("agent: instances pass: %v", err)
		}
		if !isFleetBox {
			if err := ReconcileFleetBindings(ctx, store, reg); err != nil {
				log.Printf("agent: fleet bindings reconcile: %v", err)
			}
		}
	}
}

// resolveStatusBucket applies the status/deployment bucket defaulting
// documented in this file's package comment: an explicit CARLOS_STATUS_BUCKET
// always wins, and when it's unset the status loop falls back to whatever
// CARLOS_DEPLOYMENT_BUCKET is set to, so the common single-bucket deployment
// is one env var instead of two that must be kept in sync by hand. Returns
// "" when neither is set — the loop stays disabled, same as before this fix.
// Deliberately does NOT fall back to CARLOS_DEPLOYMENT_DIR: the status page
// has no directory-store serving path (the edge/console read status/ out of
// an S3 bucket, not a local directory), so a DIR-based deployment simply
// doesn't get this fallback — see the "HONEST LIMIT" note in the package
// comment above.
//
// Takes a getenv func rather than reading os.Getenv itself so the defaulting
// logic is testable without mutating process-wide environment variables —
// t.Setenv serializes tests within a package and the host package already
// has other env-reading tests; a plain map/func seam avoids that coupling
// entirely.
func resolveStatusBucket(getenv func(string) string) string {
	return ResolveStatusBucket(getenv)
}

// ResolveStatusBucket is resolveStatusBucket for callers outside this package
// — `carlos status -live` reads the boxes an agent wrote, and it must land on
// the SAME bucket the agent's status loop writes to, including the
// CARLOS_DEPLOYMENT_BUCKET fallback. Exported as a second name over one
// implementation rather than renamed at every internal call site, so the
// defaulting rule documented above stays in exactly one function.
func ResolveStatusBucket(getenv func(string) string) string {
	if b := getenv("CARLOS_STATUS_BUCKET"); b != "" {
		return b
	}
	return getenv("CARLOS_DEPLOYMENT_BUCKET")
}

// shouldSkipPublisherElection reports whether this tick must never contend
// for the cross-box publish lease at all — true exactly when CARLOS_FLEET is
// set (Task 5, customer-fleets plan): a fleet box self-reports its own Box
// snapshot every tick (statusTick's WriteBox call is unconditional) but must
// never win — or even attempt — the election that would have it merge and
// publish status/fleet.json, which is the platform's own boxes' shared feed.
// Checked BEFORE lease.Acquire is ever called, not after: a fleet box never
// makes the network call, not merely one that's discarded on return.
func shouldSkipPublisherElection(getenv func(string) string) bool {
	return getenv("CARLOS_FLEET") != ""
}

// statusLoop runs the fleet status page's 5-minute tick, forever, once armed
// — see the package doc comment above for the full env contract. Missing
// CARLOS_STATUS_BUCKET disables the loop with one log line, the same
// "a box with no status store is still a valid deployment" shape adoptLoop
// uses for its own missing config.
//
// Each tick: gather fresh probes (small OS-reading funcs in probes.go, none
// of which this loop's own tests call — statusTick below takes a
// status.Probes value, so tests inject fixtures instead of touching /proc or
// a syscall), then contend for the cross-box status-lease. Acquire succeeding
// means this box is the one publisher for this tick: statusTick both writes
// this box's own snapshot AND merges+publishes the fleet-wide feed, and the
// lease is released again right after (held only for the publish, not across
// the 5-minute gap — the next tick, possibly on a different box, re-acquires
// fresh). A *lease.HeldError means another box already won this tick's
// election: completely normal contention, not a failure, so it's swallowed
// without a log line — every box hits this on every tick it doesn't win, and
// logging that every 5 minutes forever would bury the log in noise. Any
// OTHER acquire error (a real S3/credential problem) is logged, same as any
// other tick failure.
func statusLoop(reg *registry.Registry) {
	ctx := context.Background()
	bucket := resolveStatusBucket(os.Getenv)
	if bucket == "" {
		log.Printf("agent: status loop disabled: neither CARLOS_STATUS_BUCKET nor CARLOS_DEPLOYMENT_BUCKET is set (CARLOS_DEPLOYMENT_DIR deployments don't publish status yet — set CARLOS_STATUS_BUCKET explicitly)")
		return
	}
	prefix := os.Getenv("CARLOS_STATUS_PREFIX")
	region := os.Getenv("CARLOS_STATUS_REGION")
	boxRegion := os.Getenv("STATUS_BOX_REGION")
	skipElection := shouldSkipPublisherElection(os.Getenv)

	// Fleet boxes heartbeat under the operator-chosen channel label
	// (fleet_boxes.label — the identity the edge dials via
	// edge.fleetChannelFor), NEVER the public status page's hashed
	// pseudonym (status.Label(machineID)): that anonymization exists so a
	// customer's machine id is never recoverable from the PUBLIC
	// status/fleet.json feed, but a fleet box's own snapshot never reaches
	// that feed at all (skipElection, above) — it only ever lands at
	// fleets/<fleet>/status/boxes/<label>.json, an owner-facing path no
	// public page reads, so the anonymization rationale simply doesn't
	// apply here. An invalid identity degrades to the hashed label rather
	// than disabling the heartbeat outright (RunAgent already refuses,
	// loudly, to arm the binding-publish machinery that actually needs the
	// label to be dial-able).
	fleetLabel := ""
	if identity, err := resolveFleetIdentity(os.Getenv); err == nil {
		fleetLabel = identity.Label
	} else if !errors.Is(err, errNotFleetBox) {
		log.Printf("agent: %v — heartbeat will publish under the hashed pseudonym instead", err)
	}

	s, err := release.NewS3Store(ctx, bucket)
	if err != nil {
		log.Printf("agent: status loop disabled: %v", err)
		return
	}
	// store is what statusTick actually reads/writes through: identical to s
	// (a pure passthrough) unless CARLOS_STATUS_PREFIX is set, in which case
	// every key it touches is rebased under that prefix — see
	// release.NewPrefixStore and the package doc comment's
	// CARLOS_STATUS_PREFIX entry.
	store := release.NewPrefixStore(s, prefix)
	// The effective bucket is worth a log line on its own: it's easy to set
	// CARLOS_DEPLOYMENT_BUCKET and CARLOS_STATUS_BUCKET to different values
	// by accident (or on purpose) and end up with the agent writing status
	// to a bucket the edge/console never look at — this line is the one
	// place an operator can confirm which bucket actually won.
	log.Printf("agent: status loop armed (%s + jitter), publishing to bucket %s", status.SnapshotPeriod, bucket)

	// canaryStore/canaryPub resolve the release deployment config
	// countExpiredCanaries needs to answer §5's "how many canaries on this
	// box have expired" — the SAME env pair adoptLoop reads
	// (CARLOS_DEPLOYMENT_BUCKET/_DIR + CARLOS_RELEASE_PUBKEY), not
	// necessarily the status bucket above, which may deliberately be a
	// separate one. Either can come back unusable: no deployment store
	// configured, or no pubkey set. That is a normal, valid box shape (the
	// same "routes managed by hand" case adoptLoop's own doc comment
	// names) — it just means countExpiredCanaries can't answer and reports
	// nil, same as every other unmeasured probe in this loop. Resolved once
	// here, not re-read every tick, mirroring adoptLoop's own one-time
	// resolution.
	canaryStore, _ := openDeployStore(ctx)
	canaryPub, _ := release.ParsePublicKey(os.Getenv("CARLOS_RELEASE_PUBKEY"), "CARLOS_RELEASE_PUBKEY")

	// status.SnapshotPeriod IS this cadence — the const is named for the tick
	// below, and every reader that judges a box stale (the published boxes
	// table, the console's private host detail, `carlos status -live`) measures
	// against it, so changing it here must move them together rather than
	// leaving them judging a heartbeat that arrives on a different beat.
	// Jittered on the same shape as adoptLoop's delay: every box on the same
	// cadence would all hit the lease and the bucket in the same second
	// otherwise.
	delay := time.Minute
	for {
		time.Sleep(delay)
		delay = status.SnapshotPeriod + rand.N(time.Minute)

		// Routes are listed here (not left to statusTick's own reg.List())
		// because the Listening probe needs to know which sockets are
		// systemd-socket-activated BEFORE it's built — see
		// wrapListeningProbe's doc comment. statusTick lists again for
		// itself since it stays store/lease-agnostic and self-contained;
		// one extra List() per 5-minute tick is not worth threading routes
		// through the pure function's signature for.
		routes, err := reg.List()
		if err != nil {
			log.Printf("agent: status tick: list routes: %v", err)
			continue
		}

		memTotal, memAvail := readMemBytes()
		p := status.Probes{
			MachineID: readMachineID(),
			Region:    boxRegion,
			MemFrac:   readMemFrac(),
			DiskFrac:  readDiskFrac(),
			Listening: wrapListeningProbe(unitBackedSockets(routes), listeningProbe),
			// One systemctl call per 5-minute tick, asking the only question
			// that catches an enabled-but-never-armed adoption timer — the
			// flagship's silent no-adopt state, which nothing on any page
			// could see before this.
			AdoptRunning: adoptTimerActive(),
			// A second systemctl call per tick, asking the same question of
			// the config-sync trigger: an enabled-but-unstarted
			// carlos-adopt.path is a box whose unit-backed config silently
			// waits for the hourly timer (issue #44).
			ConfigPathRunning: configPathActive(),
			// ExpiredCanaries answers spec §5 for this box's own routes; see
			// countExpiredCanaries and the canaryStore/canaryPub comment above.
			ExpiredCanaries: countExpiredCanaries(ctx, routes, canaryStore, canaryPub, time.Now()),
			// LagSecs stays nil: litestream's per-DB replication lag isn't
			// surfaced up to the agent process anywhere yet — the
			// replication machinery (internal/lease's Replicator) lives
			// inside the activator, one level down, and doesn't currently
			// export a "seconds since last successful sync" reading this
			// loop could poll. Publishing a guess (0? the box's own clock
			// skew?) would be worse than the honest null CollectBox already
			// knows how to carry — wiring this up is a seam for later, not
			// a gap to paper over now.
			MemTotalBytes: memTotal,
			MemAvailBytes: memAvail,
			Load1:         readLoad1(),
			DiskFreeBytes: readDiskFreeBytes(),
			Release:       version.Build,
			Tunnel:        tunnelState(),
		}

		// A fleet box (CARLOS_FLEET set) never gets here as a contender: it
		// self-reports only, never attempting the election at all — no
		// lease.Acquire call, no BuildFleet, no PublishFleet. See
		// shouldSkipPublisherElection and the package doc comment's
		// CARLOS_FLEET entry.
		var held *lease.Held
		publish := false
		if !skipElection {
			// path.Join (an S3 key, not a filesystem path — matches
			// activator.go's Config.hibernatePrefix convention) rather than a
			// bare "+" concat: guards against a trailing-slash
			// CARLOS_STATUS_PREFIX producing a doubled "//status-lease" key.
			var acqErr error
			held, acqErr = lease.Acquire(ctx, bucket, path.Join(prefix, "status-lease"), region)
			publish = acqErr == nil
			if acqErr != nil {
				var heldErr *lease.HeldError
				if !errors.As(acqErr, &heldErr) {
					log.Printf("agent: status tick: lease acquire: %v", acqErr)
				}
			}
		}

		if err := statusTick(ctx, store, reg, p, publish, fleetLabel); err != nil {
			log.Printf("agent: status tick: %v", err)
		}

		if publish {
			if err := held.Release(ctx); err != nil {
				log.Printf("agent: status tick: lease release: %v", err)
			}
		}
	}
}

// statusTick is the fleet status page's pure per-tick work, extracted out of
// statusLoop so it needs no systemd, S3, or timers to test: given an
// already-built Store (DirStore in tests, the real S3Store in production)
// and an already-decided publish flag (statusLoop's lease result; a fixed
// true/false in tests), it does exactly what one tick does and nothing else.
// The box's own snapshot is written unconditionally — every box self-reports
// every tick regardless of who's publishing — and BuildFleet+PublishFleet
// only run when publish is true, which for a DirStore-backed dev/test caller
// with no lease in play at all just means "always true, no election needed"
// (a lone box is its own only publisher).
//
// labelOverride, when non-empty, replaces the box's hashed-pseudonym label
// (status.CollectBox derives one from p.MachineID by default) with the given
// value before WriteBox — statusLoop passes a fleet box's channel label
// (resolveFleetIdentity) here so its heartbeat lands at
// fleets/<fleet>/status/boxes/<label>.json under the SAME label the edge
// dials, not an opaque pseudonym only the public status page ever wanted.
// "" (every platform box) leaves CollectBox's own label untouched.
func statusTick(ctx context.Context, s release.Store, reg *registry.Registry, p status.Probes, publish bool, labelOverride string) error {
	routes, err := reg.List()
	if err != nil {
		return err
	}
	now := time.Now()

	box := status.CollectBox(routes, p, now)
	if labelOverride != "" {
		box.Label = labelOverride
	}
	if err := status.WriteBox(ctx, s, box); err != nil {
		return err
	}
	if !publish {
		return nil
	}

	// status.SnapshotPeriod is this loop's own tick cadence, named once in the
	// status package so the console's private host table and `carlos status
	// -live` measure staleness against the same period this publish does.
	fleet, err := status.BuildFleet(ctx, s, routes, now, status.SnapshotPeriod)
	if err != nil {
		return err
	}
	return status.PublishFleet(ctx, s, fleet)
}

// restartRoute cycles a route's process onto its freshly-repointed live
// symlink. Only systemd-managed routes need anything done here: hibernating
// hosts never reach this (release.Pass gives them the symlink-only path), and
// an awake activator child is converged by the sweep's ConvergeDecision — so
// for those returning nil is the signal. For unit-managed hosts, try-restart
// cycles the unit iff it's running, best-effort: a missing or stopped unit is
// not this pass's problem, and must not poison the build for other hosts.
func restartRoute(host string) error {
	out, err := exec.Command("systemctl", "try-restart", activator.UnitName(host)).CombinedOutput()
	if err != nil {
		log.Printf("adopt: try-restart carlos-app@%s: %v: %s (continuing)", host, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// openDeployStore opens the release store the box adopts from:
// CARLOS_DEPLOYMENT_BUCKET (S3) or CARLOS_DEPLOYMENT_DIR (a directory —
// tests and single-box no-AWS deployments). Mirrors cli.go's openStore, but
// returns the error instead of dying: the agent degrades, the CLI exits.
func openDeployStore(ctx context.Context) (release.Store, error) {
	if b := os.Getenv("CARLOS_DEPLOYMENT_BUCKET"); b != "" {
		return release.NewS3Store(ctx, b)
	}
	if d := os.Getenv("CARLOS_DEPLOYMENT_DIR"); d != "" {
		return release.NewDirStore(d), nil
	}
	return nil, errors.New("neither CARLOS_DEPLOYMENT_BUCKET nor CARLOS_DEPLOYMENT_DIR is set")
}

// RunAdopt is the `carlos adopt` verb: one immediate adoption pass — the
// carlos-adopt.timer unit's ExecStart, and an operator's "converge now".
// Runs as root (see carlos-adopt.service): this is the ONLY place the
// UNIT-BACKED half of config sync (appconfig.Sync) may run, because it
// writes /etc/carlos/apps and restarts units — the same filesystem-write
// shape release staging needs root for, and exactly what the sandboxed
// carlos-edge.service's in-process adopt loop (ProtectSystem=strict,
// ReadWritePaths=/data /run/carlos only) cannot do. The EXEC-BACKED half
// (appconfig.SyncExec) runs elsewhere, in the agent's in-process
// configSyncLoop: it needs neither root nor /etc access, because it only
// ever writes under /data and bounces its own children.
//
// -config-only runs the UNIT-BACKED CONFIG half ALONE: appconfig.Sync plus
// its restarts, no release.Pass, no canary nag, no backing advice. That is
// what carlos-config-sync.service execs, and it exists because the trigger
// behind it is a per-config-write path unit, not the hourly timer. Letting
// that trigger run a full adoption pass would mean one tenant's `carlos env
// set` could stage and cut over a DIFFERENT app's pending release within
// seconds of an unrelated write, and would fire the canary-TTL nag per
// config write instead of hourly — the "hourly root pass alone" split
// release/adopt.go and the nag comment below both depend on.
func RunAdopt(args []string) {
	fs := flag.NewFlagSet("adopt", flag.ExitOnError)
	regPath := fs.String("registry", filepath.Join(dataDir(), "registry.db"), "registry database")
	configOnly := fs.Bool("config-only", false, "sync unit-backed config and restart changed routes only: no release adoption, no canary nag")
	_ = fs.Parse(args)
	reg, err := registry.Open(*regPath)
	if err != nil {
		log.Fatalf("adopt: open registry %s: %v", *regPath, err)
	}
	ctx := context.Background()
	store, err := openDeployStore(ctx)
	if err != nil {
		log.Fatalf("adopt: %v", err)
	}
	// Parsed here, before config sync, exactly as the full pass always has
	// (a box with an unusable release key must die before it converges
	// anything), but SKIPPED entirely for -config-only: that mode never
	// verifies a signature, and making a config-sync trigger fatal on a
	// release-key problem would fail every config write on a box whose
	// releases were already going nowhere.
	var pub ed25519.PublicKey
	if !*configOnly {
		if pub, err = release.ParsePublicKey(os.Getenv("CARLOS_RELEASE_PUBKEY"), "CARLOS_RELEASE_PUBKEY"); err != nil {
			log.Fatalf("adopt: %v", err)
		}
	}
	// Config sync is optional — inert until CARLOS_SECRETS_KEY is set, the
	// same convention every other optional loop in this package follows. It
	// runs before release adoption so a newly adopted route's very first
	// start already sees its env file, and a pass carrying both a release
	// and a config change never starts the new binary against stale config.
	if raw := os.Getenv("CARLOS_SECRETS_KEY"); raw != "" {
		secretsPriv, err := appconfig.ParsePrivateKey(raw, "CARLOS_SECRETS_KEY")
		if err != nil {
			log.Printf("adopt: config sync disabled: %v", err)
		} else if err := appconfig.Sync(ctx, reg, store, secretsPriv, appconfig.DefaultEnvDir, restartRoute); err != nil {
			log.Printf("adopt: config sync: %v", err)
		}
	}
	if *configOnly {
		// Everything below is release adoption and its reporting — the half
		// carlos-config-sync.service must never reach, however often a
		// config write triggers it.
		return
	}

	// Step 2 (spec §4d): the grant-drift capability converge, BETWEEN config
	// sync and release adoption. Before release.Pass because it repairs the
	// shape of what is ALREADY live — a revoked grant, a deleted drop-in, a
	// socket unit nobody enabled — and a route that release.Pass then moves
	// to a new version converges again inside adoptHost, which is a no-op
	// when nothing about the shape changed: same bytes, no write, no reload,
	// no restart.
	//
	// The zero caps.Ops is the production one (real /etc/systemd/system, real
	// systemctl, real useradd), for the same reason WithCapabilities below is
	// only ever set here: this verb is root out of carlos-adopt.service, and
	// the in-process loops in this file cannot write unit configuration at
	// all.
	//
	// Never fatal. A failure here is the registry not listing; adoption of
	// releases is a separate job and must still run.
	if err := capabilityPass(reg, release.OptDir(), caps.Ops{}); err != nil {
		log.Printf("adopt: capability pass: %v", err)
	}

	// NagExpiredCanaries(os.Stdout) is set HERE ONLY (2026-08-03 review) — the
	// canary-TTL nag (spec §5) belongs to the hourly root pass
	// (carlos-adopt.service, this verb's ExecStart), the same split PR #9's
	// config sync above uses. adoptLoop and canaryAdoptLoop in this same
	// package call release.Pass/PassFilter without the nag option (they pass
	// BakeDir only), so an expired canary nags once an hour from here, never
	// every 2-3 seconds from the in-process fast loop.
	//
	// WithCapabilities(caps.Ops{}) is likewise set HERE ONLY, and the zero Ops
	// is the production one (real /etc/systemd/system, real systemctl, real
	// useradd). This verb runs as root out of carlos-adopt.service; the
	// in-process loops in this same file run inside carlos-edge.service's
	// ProtectSystem=strict sandbox and cannot write unit configuration at all,
	// which is why they call Pass/PassFilter with BakeDir only and why both
	// carry a comment saying never to add this one.
	if err := release.Pass(ctx, reg, store, pub, release.OptDir(), restartRoute, release.NagExpiredCanaries(os.Stdout), release.WithCapabilities(caps.Ops{}), release.BakeDir(dataDir())); err != nil {
		log.Fatalf("adopt: %v", err)
	}

	// Step 4: the advisories. The two capability advisories that fall out of
	// READING manifests (declared-but-ungranted, and capabilities on an
	// exec-backed route) are printed by capabilityPass above, where the
	// manifests are already in hand; this one needs the box's firewall and
	// its passwd database instead, so it lives here with the other
	// systemd-probing advisory.
	if routes, err := reg.List(); err == nil {
		adviseBackingMismatches(routes)
		adviseHostRoleGateMissing(routes, lookupUID, nftGateUIDs)
	}
}
