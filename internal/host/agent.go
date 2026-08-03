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
//     replication before that. CARLOS_STATUS_PREFIX and CARLOS_STATUS_REGION
//     feed lease.Acquire (the single-writer election for the publish half
//     of each tick); both may be empty (region falls back to the AWS
//     default chain).
//     HONEST LIMIT: the CARLOS_DEPLOYMENT_BUCKET fallback only ever
//     resolves to an S3 bucket. A deployment adopting from
//     CARLOS_DEPLOYMENT_DIR (a plain directory — tests, or a single-box
//     no-AWS deployment) has nothing for the fallback to resolve to, so
//     DIR-based deployments do not publish fleet status yet; give them
//     their own CARLOS_STATUS_BUCKET explicitly if they want the page.
//   - STATUS_BOX_REGION — an operator-set, coarse region word (e.g.
//     "EU · Ireland") carried into status.Probes.Region and published
//     verbatim on this box's snapshot; "" omits the field. Deliberately
//     free text chosen by the operator, never derived from cloud metadata —
//     the public commitment is a human-readable region, not a specific
//     datacenter.
//   - CARLOS_STATUS_LEDGER_APP — read by statusLoop, optional,
//     "<account-sqid>/<app>" (flagship: bab/platform). It names which app's
//     open ledgers are THIS deployment's own, stamped into the published
//     status/ledgers-index.json as "self" so the ledger pages' nav can mark
//     them; it does not decide which apps are indexed (every public app in
//     the bucket is, per its own manifest). Unset is a valid deployment
//     shape — the nav then offers a single "Ledgers" link instead of named
//     ledgers — and so, deliberately, is malformed: anything that isn't
//     exactly "<sqid>/<app>" gets one log line and is treated as unset
//     (parseLedgerApp), never published as a path readers would follow.
//     Hardcoding the flagship's own account in an asset that self-hosters
//     also ship is the alternative this env var exists to avoid.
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
//   - PLATFORM_EDGE_IPS — comma-separated edge IPs custom-domain DNS checks
//     compare against. Default: this box's public IPv4 from IMDS
//     (best-effort; if neither is knowable, DNS stamping stands down
//     entirely rather than guess "elsewhere" about every host).
package host

import (
	"context"
	"crypto/ed25519"
	"errors"
	"flag"
	"io"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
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
		svc.Start()
		act = svc
		log.Printf("agent: hibernation activator armed (bucket %s, idle %s)", cfg.Bucket, cfg.Idle)
	}

	go adoptLoop(reg)
	go canaryAdoptLoop(reg)
	go statusLoop(reg)
	go domainsLoop(reg, peekAcmeCache(args))
	go metricsLoop()
	go configSyncLoop(reg, svc, dd)
	go socketAdvisoryLoop(reg, svc)

	// The same serving loop as `carlos edge`, with the activator injected.
	// Caching applies here too: cached hits still avoid the activator, which
	// is the entire point of checking the cache before the hibernation branch.
	edge.RunWithActivator(args, act, cache)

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
	bounce := func(host string) error {
		if svc == nil {
			return nil // no activator: files still converge for future spawns
		}
		if svc.Bounce(host) {
			log.Printf("agent: config changed, bounced %s", host)
		}
		return nil
	}
	log.Printf("agent: config sync loop armed (hourly + jitter)")
	delay := time.Minute
	for {
		time.Sleep(delay)
		delay = time.Hour + rand.N(10*time.Minute)
		if err := appconfig.SyncExec(ctx, reg, store, priv, dd, bounce); err != nil {
			log.Printf("agent: config sync: %v", err)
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
func domainsTickConfig(getenv func(string) string, publicIP string) domains.Config {
	domain := strings.TrimSpace(getenv("PLATFORM_APPS_DOMAIN"))
	if domain == "" {
		return domains.Config{}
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
	return cfg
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
	cfg := domainsTickConfig(os.Getenv, readPublicIP())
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
	delay := time.Minute
	for {
		time.Sleep(delay)
		delay = 5*time.Minute + rand.N(time.Minute)
		if err := domains.Reconcile(ctx, store, reg, cfg); err != nil {
			log.Printf("agent: domains pass: %v", err)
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
	if b := getenv("CARLOS_STATUS_BUCKET"); b != "" {
		return b
	}
	return getenv("CARLOS_DEPLOYMENT_BUCKET")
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
	// Read once here rather than per tick: it is deployment config, and one
	// log line about a typo at startup is worth more than the same line every
	// five minutes forever.
	rawLedgerApp := os.Getenv("CARLOS_STATUS_LEDGER_APP")
	ledgerApp := parseLedgerApp(rawLedgerApp)
	if rawLedgerApp != "" && ledgerApp == "" {
		log.Printf("agent: CARLOS_STATUS_LEDGER_APP=%q is not \"<sqid>/<app>\"; treating it as unset (the ledger nav will offer a single Ledgers link)", rawLedgerApp)
	}

	s, err := release.NewS3Store(ctx, bucket)
	if err != nil {
		log.Printf("agent: status loop disabled: %v", err)
		return
	}
	// The effective bucket is worth a log line on its own: it's easy to set
	// CARLOS_DEPLOYMENT_BUCKET and CARLOS_STATUS_BUCKET to different values
	// by accident (or on purpose) and end up with the agent writing status
	// to a bucket the edge/console never look at — this line is the one
	// place an operator can confirm which bucket actually won.
	log.Printf("agent: status loop armed (5min + jitter), publishing to bucket %s", bucket)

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

	// Jittered on the same shape as adoptLoop's delay: every box on the same
	// 5-minute cadence would all hit the lease and the bucket in the same
	// second otherwise.
	delay := time.Minute
	for {
		time.Sleep(delay)
		delay = 5*time.Minute + rand.N(time.Minute)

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
		}

		// path.Join (an S3 key, not a filesystem path — matches
		// activator.go's Config.hibernatePrefix convention) rather than a
		// bare "+" concat: guards against a trailing-slash
		// CARLOS_STATUS_PREFIX producing a doubled "//status-lease" key.
		held, acqErr := lease.Acquire(ctx, bucket, path.Join(prefix, "status-lease"), region)
		publish := acqErr == nil
		if acqErr != nil {
			var heldErr *lease.HeldError
			if !errors.As(acqErr, &heldErr) {
				log.Printf("agent: status tick: lease acquire: %v", acqErr)
			}
		}

		if err := statusTick(ctx, s, reg, p, publish, ledgerApp); err != nil {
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
// ledgerApp is the operator's CARLOS_STATUS_LEDGER_APP, already parsed by
// statusLoop ("" when unset or malformed): it names which "<sqid>/<app>" is
// THIS deployment's own ledger publisher, stamped into the discovery index
// as "self" so the page's nav can mark it. It changes nothing about which
// apps get indexed — every public app in the bucket is listed either way.
func statusTick(ctx context.Context, s release.Store, reg *registry.Registry, p status.Probes, publish bool, ledgerApp string) error {
	routes, err := reg.List()
	if err != nil {
		return err
	}
	now := time.Now()

	box := status.CollectBox(routes, p, now)
	if err := status.WriteBox(ctx, s, box); err != nil {
		return err
	}
	if !publish {
		return nil
	}

	const fleetPeriod = 5 * time.Minute // matches statusLoop's own tick cadence
	fleet, err := status.BuildFleet(ctx, s, routes, now, fleetPeriod)
	if err != nil {
		return err
	}
	if err := status.PublishFleet(ctx, s, fleet); err != nil {
		return err
	}

	// The open-ledger viewer and its discovery index, published BESIDE the
	// fleet feed and strictly after it — never inside PublishFleet, whose
	// contract tests own what fleet.json contains. Failures here are logged,
	// not returned: the fleet page is the one this box exists to keep up, and
	// a bucket hiccup while indexing somebody's ledgers must not read to the
	// caller as "the status tick failed" or stop the next tick from trying
	// again. Both halves are bounded (delimiter-aware listing under explicit
	// caps — see status.BuildLedgerIndex).
	//
	// The caps bound the NUMBER of calls, not how long they take: a throttled
	// bucket can still stretch up to 513 listings plus 1024 Gets, all
	// sequential, and this loop's ctx is a context.Background() with no
	// deadline of its own — so a slow bucket here would push out the NEXT
	// tick's fleet publish, which is the one thing this box exists to do on
	// time. 60s is a fifth of the 5-minute cadence: long enough that a merely
	// slow bucket still finishes and publishes, short enough that a stuck one
	// costs a fifth of one tick and nothing more. Scoped to the ledger half
	// ONLY — the fleet path above keeps the caller's context untouched.
	ledgerCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	ix, err := status.BuildLedgerIndex(ledgerCtx, s, now, ledgerApp)
	if err != nil {
		log.Printf("agent: status tick: build ledger index: %v", err)
		return nil
	}
	if err := status.PublishLedgers(ledgerCtx, s, ix); err != nil {
		log.Printf("agent: status tick: publish ledgers: %v", err)
	}
	return nil
}

// parseLedgerApp validates CARLOS_STATUS_LEDGER_APP: exactly "<sqid>/<app>",
// each segment a plain name, or "" for unset. Malformed input is treated as
// unset by the caller (with one log line) rather than being stamped into a
// published object — an operator typo must not put a bogus path in front of
// every reader of the status site, and "no self" is a valid deployment shape
// that degrades to a single "Ledgers" nav link.
func parseLedgerApp(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	sqid, app, ok := strings.Cut(v, "/")
	if !ok || !ledgerAppSegRe.MatchString(sqid) || !ledgerAppSegRe.MatchString(app) {
		return ""
	}
	return sqid + "/" + app
}

// ledgerAppSegRe is the shape each half of CARLOS_STATUS_LEDGER_APP must
// have: account sqids are alphanumeric and app names are release.ValidApp's
// lowercase words, so this is a superset of both and admits nothing with a
// slash, a dot or a space in it.
var ledgerAppSegRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,63}$`)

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
func RunAdopt(args []string) {
	fs := flag.NewFlagSet("adopt", flag.ExitOnError)
	regPath := fs.String("registry", filepath.Join(dataDir(), "registry.db"), "registry database")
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
	pub, err := release.ParsePublicKey(os.Getenv("CARLOS_RELEASE_PUBKEY"), "CARLOS_RELEASE_PUBKEY")
	if err != nil {
		log.Fatalf("adopt: %v", err)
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

	// NagExpiredCanaries(os.Stdout) is set HERE ONLY (2026-08-03 review) — the
	// canary-TTL nag (spec §5) belongs to the hourly root pass
	// (carlos-adopt.service, this verb's ExecStart), the same split PR #9's
	// config sync above uses. adoptLoop and canaryAdoptLoop in this same
	// package call release.Pass/PassFilter without the nag option (they pass
	// BakeDir only), so an expired canary nags once an hour from here, never
	// every 2-3 seconds from the in-process fast loop.
	if err := release.Pass(ctx, reg, store, pub, release.OptDir(), restartRoute, release.NagExpiredCanaries(os.Stdout), release.BakeDir(dataDir())); err != nil {
		log.Fatalf("adopt: %v", err)
	}

	if routes, err := reg.List(); err == nil {
		adviseBackingMismatches(routes)
	}
}
