package domains

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// Config is everything one reconcile pass reads its world through. Every
// field is a seam: the tests inject fixtures, the agent injects production
// values (internal/host wires it).
type Config struct {
	HostClaim bool
	// AppsDomain is the deployment's platform apps domain (flagship:
	// "oncarlos.com"). "" makes the WHOLE pass inert — no minting, no
	// manifests read, zero registry writes — the litestream convention:
	// unconfigured means the feature does not exist.
	AppsDomain string
	// EdgeIPs answers this deployment's current edge addresses; a host
	// resolving to any of them is "pointing". A FUNC, not a slice: the set
	// moves at runtime as edges arm and retire, while the agent's config is
	// built once at loop arm — a boot-frozen list is exactly the bug this
	// replaced (a correctly-pointed domain steered to another region's edge
	// read as pointing elsewhere). nil, or a func returning nothing, leaves
	// DNS stamping standing down for that pass — see section 4.
	EdgeIPs func() []string
	// Resolve is the DNS seam (net resolver in production, a fake in
	// tests); nil skips DNS stamping entirely.
	Resolve func(host string) ([]string, error)
	// ResolveFresh asks without any cache (#724); see dnsVerdicts. nil
	// leaves every verdict to Resolve alone.
	ResolveFresh func(host string) ([]string, error)
	// ResolveUpgrade is the fresh look for a published name's upgrade: the
	// name's nearest zones first, then ResolveFresh's walk (FreshResolver's
	// ResolveUpgrade); nil uses ResolveFresh. Never used for a new name.
	ResolveUpgrade func(host string) ([]string, error)
	// FreshForget ends ResolveFresh's failure backoff for a host (the same
	// resolver's Forget); dnsVerdicts calls it when a name it looked at
	// fresh before publication is published. nil skips that.
	FreshForget func(host string)
	// FreshStrike is the same resolver's Strike: the two-strike rule for a
	// new name whose fresh look failed (see dnsVerdicts). nil takes the
	// cached look on the first failure.
	FreshStrike func(host string) (second bool)
	// FreshRetain is the same resolver's Retain: dnsVerdicts hands it the
	// pass's hostnames, so the resolver drops what it remembers about
	// names the deployment no longer carries. nil skips that.
	FreshRetain func(hosts []string)
	// AcmeDir is the edge's autocert DirCache directory; "" skips TLS
	// stamping entirely.
	AcmeDir string
	// Now is the clock seam; nil = time.Now.
	Now func() time.Time
	// ReleasePub verifies the production flag: before a trash marker is
	// allowed to drop an app's routes (§1c) and again before the auto-purge
	// pass destroys anything (§1d). nil disables purging entirely — a box
	// that cannot verify must not destroy — and leaves the route-drop
	// unguarded, which §1c explains and accepts.
	ReleasePub ed25519.PublicKey
	// Index is the apps/ index the pass keeps between passes (S3 polling 5
	// design §3.3); Watch answers the process's change watch. With both, a
	// usable watch and a store with ListTop, an idle pass reads its apps keys
	// from the index and lists no apps/; nil either way, every pass lists
	// apps/ flat as before.
	Index *AppIndex
	Watch func() *release.ChangeWatch
}

// Reconcile runs the spec §3 steps in order, idempotently: bucket account
// manifests → registry accounts + route linkage, platform-domain minting,
// canary-host minting/removal, then DNS and TLS health stamps. Per-item
// failures are logged and skipped; only setup-level failures (listing the
// bucket or the registry) return an error. A listed account manifest that
// can't be read or believed is neither: the other accounts are still
// materialized, and then the pass ends with no route changed, because
// everything after that reads a bucket key by which accounts exist
// (materializeAccounts). A failed route write ends the pass too, and so does
// one whose row is no longer as listed: the next pass starts from a fresh list.
// After a failed removal the other trash removals and the purge requests still
// run first. A pass that ends like this returns a *Stopped, which the caller counts.
//
// Removing a route happens on exactly two grounds. INFERRED: a route with
// Platform set whose canary channel pointer is gone from the bucket — and
// inference stops there, because custom domains are owner property.
// INSTRUCTED: every route of an app carrying a valid trash marker, custom
// domains included. The marker is not something this pass inferred; it is the
// owner saying stop serving this app, and a custom domain still serving a
// "deleted" app would be the worse betrayal (§1c) — unless the app is flagged
// production, which outranks the marker on any box that can verify the flag.
func Reconcile(ctx context.Context, s release.Store, reg *registry.Registry, cfg Config) error {
	if cfg.AppsDomain == "" {
		return nil // inert until configured
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}

	// One bucket listing feeds the app→account key-path scan and the
	// canary-pointer scan below; accounts/ is listed separately because it
	// must be read FIRST — the account set is what makes a key path
	// unambiguous.
	acctKeys, err := s.List(ctx, "accounts/")
	if err != nil {
		return fmt.Errorf("domains: list accounts: %w", err)
	}
	if w := indexWatch(s, cfg); w != nil {
		done, err := reconcileFromIndex(ctx, s, reg, cfg, w, acctKeys)
		if done || err != nil {
			return err
		}
	}
	keys, err := s.List(ctx, "apps/")
	if err != nil {
		return fmt.Errorf("domains: list bucket: %w", err)
	}
	routes, err := reg.List()
	if err != nil {
		return fmt.Errorf("domains: list routes: %w", err)
	}

	// --- 1. account materialization ------------------------------------------
	known, err := materializeAccounts(ctx, s, acctKeys, reg)
	if err != nil {
		return err // a *Stopped: no route changes on part of the accounts
	}
	logRoutesOutsideAccounts(known, routes)
	logOperatorRoutes(appOwners(keys, known), routes, cfg.AppsDomain)

	return reconcileApps(ctx, s, reg, cfg, keys, known, routes, release.RequestClaimAutoPurge)
}

// indexWatch is the change watch the pass may read the app index through:
// an index configured, a watch that is there and usable, and a store with
// ListTop. nil means the flat walk, as before the index.
func indexWatch(s release.Store, cfg Config) *release.ChangeWatch {
	if cfg.Index == nil || cfg.Watch == nil {
		return nil
	}
	w := cfg.Watch()
	if w == nil || !w.Usable() {
		return nil
	}
	if _, ok := release.AsTopLister(s); !ok {
		return nil
	}
	return w
}

// reconcileFromIndex is the apps steps over the app index. They run first as
// a plan over the index's keys; the index certifies only "nothing to do", so
// a plan with no mutation ends the pass (done). A plan with any mutation is
// discarded and the steps run live over a fresh flat apps/ listing, which
// also rebuilds the index: the live pass decides everything afresh. When the
// index cannot answer (done false, err nil), the caller walks flat.
func reconcileFromIndex(ctx context.Context, s release.Store, reg *registry.Registry, cfg Config, w *release.ChangeWatch, acctKeys []string) (done bool, err error) {
	now := cfg.Now()
	keys, built, err := cfg.Index.Keys(ctx, s, w, now, release.ChangeIndexBackstop)
	if err != nil {
		log.Printf("domains: app index: %v; listing the bucket this pass", err)
		return false, nil
	}
	if built {
		log.Printf("domains: index build (%d keys)", len(keys))
	}
	routes, err := reg.List()
	if err != nil {
		return true, fmt.Errorf("domains: list routes: %w", err)
	}

	// --- 1. account materialization (live, never planned) --------------------
	known, err := materializeAccounts(ctx, s, acctKeys, reg)
	if err != nil {
		return true, err // a *Stopped: no route changes on part of the accounts
	}
	logRoutesOutsideAccounts(known, routes)

	muts, stop, err := planApps(ctx, s, reg, cfg, keys, known, routes)
	if err != nil {
		return true, err
	}
	if len(muts) == 0 {
		logOperatorRoutes(appOwners(keys, known), routes, cfg.AppsDomain)
		return true, stop
	}
	log.Printf("domains: index plan has %d changes; reconciling from the bucket", len(muts))
	// Always a fresh listing, even right after this pass's own build: the
	// bucket may have moved while the plan ran.
	if keys, err = cfg.Index.rebuild(ctx, s, w, now); err != nil {
		return true, fmt.Errorf("domains: list bucket: %w", err)
	}
	log.Printf("domains: index build (%d keys)", len(keys))
	if routes, err = reg.List(); err != nil { // the plan's steps worked on a copy; read afresh anyway
		return true, fmt.Errorf("domains: list routes: %w", err)
	}
	logOperatorRoutes(appOwners(keys, known), routes, cfg.AppsDomain)
	return true, reconcileApps(ctx, s, reg, cfg, keys, known, routes, release.RequestClaimAutoPurge)
}

// reconcileApps is the part of a domains pass that depends on the apps
// listing: steps 1c, 1b, 1d, 2 and 3, over keys (the apps/ listing), known
// (the materialised accounts) and routes (the registry's rows, which the
// steps stamp and shrink in place). The §1d auto-purge request goes through
// purge (release.RequestClaimAutoPurge on the live pass). planApps runs the
// same code over a recordingRegistry; its log lines then say "plan".
func reconcileApps(ctx context.Context, s release.Store, reg appRegistry, cfg Config, keys []string, known map[string]bool, routes []registry.Route, purge func(ctx context.Context, s release.Store, acct, app string, now time.Time) error) error {
	if cfg.AppsDomain == "" {
		return nil // inert until configured
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	logf := log.Printf
	if _, plan := reg.(*recordingRegistry); plan {
		logf = func(format string, args ...any) {
			log.Printf("domains: plan: "+strings.TrimPrefix(format, "domains: "), args...)
		}
	}

	// --- 1c. trashed apps ----------------------------------------------------
	// A valid trash marker (apps/<sqid>/<app>/deleted.json) is the owner's
	// explicit instruction to stop serving the app. This extends the pass's
	// destructive-move charter deliberately: inference never destroys owner
	// property, but a marker is not inference — so ALL the app's routes go,
	// custom domains included. A custom domain that kept serving a "deleted"
	// app would be the worse betrayal. A marker that fails validation
	// (ReadAppTombstone) changes nothing: an instruction we cannot fully
	// believe must not destroy routes, so the app stays live and the log
	// says why, every pass, until someone fixes or removes the object.
	//
	// And a valid marker does NOT outrank the production flag. The marker is
	// unsigned by design — anything holding PutObject on the bucket can write
	// one — so without this check a writer with no signing key could park a
	// marker on a production app and take its routes down fleet-wide, on
	// every box, at the next tick. Dropping every route of a production app
	// is an outage, which is precisely what the flag exists to prevent, so
	// the same contradiction the purge path refuses (§1d) is refused here:
	// flag ON, or flag UNREADABLE, and the marker is not acted on at all.
	//
	// Collected before the linkage below purely so the set is complete when
	// the removal pass (right after 1b's stamping) reads it. The linkage
	// itself does NOT skip trashed apps — see the stamping loop for why.
	trashed := map[appKey]*release.AppTombstone{}
	for _, key := range keys {
		acct, app, prefix, ok := appKeyOwner(key, known)
		if !ok || key != prefix+"deleted.json" {
			continue
		}
		tomb, err := release.ReadAppTombstone(ctx, s, acct, app)
		if err != nil {
			logf("domains: ignoring trash marker for %s/%s: %v", acct, app, err)
			continue
		}
		if tomb == nil {
			continue
		}
		// A KEYLESS box acts on the marker, deliberately. It cannot verify a
		// flag, and the alternative — hold every trash forever wherever there
		// is no pubkey — would break hiding entirely on legitimately keyless
		// deployments, whose owners have no way to make the guard pass. The
		// guard is where it matters: every SERVING box carries the pubkey
		// already (adoption needs it), so production traffic is covered, and
		// the destructive half (§1d) refuses outright without a key.
		if cfg.ReleasePub != nil {
			flag, err := release.GetProduction(ctx, s, cfg.ReleasePub, acct, app)
			if err != nil {
				logf("domains: cannot read the production flag for %s/%s — refusing to act on the trash marker: %v", acct, app, err)
				continue
			}
			if flag != nil && flag.Production {
				logf("domains: trash marker on production app %s/%s — refusing to act on it; turn production off first", acct, app)
				continue
			}
		}
		trashed[appKey{acct, app}] = tomb
	}

	// --- 1b. app→account linkage, from the KEY PATH --------------------------
	// apps/<sqid>/<app>/… says the app belongs to that account. A legacy
	// unqualified apps/<app>/… key says nothing at all since the read-fallback
	// was retired — the runtime cannot read those objects, so they must not
	// mint a route or claim an app (appKeyOwner). The shapes are told apart by
	// whether the first segment is a KNOWN account sqid, which is why the
	// account set had to be read first.
	owners := appOwners(keys, known)
	// Trashed apps are stamped here like any other, deliberately: the stamp is
	// what makes the removal lookup below match. A route with an empty account
	// column resolves to ops until it is stamped, so skipping trashed apps here
	// would leave a customer's own platform address reading "ops" while its
	// marker sits under their sqid, and it would go on serving. Stamping a row
	// that is about to be deleted costs one write and buys "ALL of them".
	//
	// A host in the import journal is an import's for now, and nothing here
	// changes it: not its account (#2117: the import finds its record, its
	// build and its settings by it), and no mint creates or replaces a route
	// there. The writes refuse such a host themselves, so that holds for an
	// import that starts after the reading below too: it ends this pass, and
	// the next one reads it here. The reading also keeps an import's row from
	// being the one a mint copies. A journal that can't be read could hide any
	// host, so then this pass changes no route at all, and says so at its end.
	journaled, jerr := importJournalHosts(reg)
	if jerr != nil {
		logf("domains: the import journal could not be read: %v (this pass changes no route's account, creates no route, and removes no route of a trashed app)", jerr)
	}
	for i := range routes {
		if routes[i].App == "" {
			continue // an app-less route (status page, bare proxy) has no account
		}
		if routes[i].IsForward() {
			continue // the forward phase's own; no write here would land
		}
		if jerr != nil || journaled[routes[i].Host] {
			continue
		}
		acct := resolveRouteAccount(routes[i], owners[routes[i].App], cfg.AppsDomain)
		if acct == "" || routes[i].Account == acct {
			continue
		}
		changed, err := reg.SetAccountIfUnchanged(ctx, routes[i], acct)
		if err != nil && !errors.Is(err, registry.ErrImportUnderway) {
			// It can't say whether somebody else has written this route since,
			// so it's treated as if they had.
			logf("domains: stamp account on %s: %v; leaving the rest to the next pass", routes[i].Host, err)
			return &Stopped{At: routes[i].Host, Why: err.Error()}
		}
		if !changed {
			// Somebody else has written this route since the pass listed it.
			// Every step below decides from that list, so none of them runs.
			logf("domains: route %s changed since this pass listed it; leaving the rest to the next pass", routes[i].Host)
			return &Stopped{At: routes[i].Host, Why: rowChanged}
		}
		routes[i].Account = acct
	}

	// Trashed apps stop routing NOW: every route of a trashed (account, app)
	// is removed, and the shrunken slice is what minting sees, so nothing
	// below re-mints an apex or canary host for an app in the trash.
	//
	// Except a host in the import journal (seeded-instances spec §5.7): its
	// row is an uncommitted import's, and the journal owns it until the
	// rollback puts the original route back and retires the journal row.
	// Deleting it here would lose the import's gate and leave the rollback
	// no row to restore over. The provision pass skips these hosts for the
	// same reason. The row goes on a later pass, once the journal lets go.
	// A journal that cannot be read could hide any host, so then no trashed
	// route is removed this pass.
	//
	// The list is from the top of the pass, and this loop runs alongside
	// the provision pass. A rollback can put another owner's original row
	// back at a listed host and retire its journal row in between, so the
	// delete is conditional on the row still being the one listed
	// (DeleteIfUnchanged); a row that changed is left for the next pass.
	var stale *Stopped // a removal failed, or its row had changed: the list is out of date
	if len(trashed) > 0 {
		keptLive := routes[:0]
		for _, rt := range routes {
			// A forward row is retired by the hub's forward phase alone,
			// under its whole-scan, fresh-store and production rules (fleet
			// public routes spec §4.3); DeleteIfUnchanged would refuse it
			// anyway.
			if rt.IsForward() {
				keptLive = append(keptLive, rt)
				continue
			}
			if rt.App != "" && trashed[appKey{release.RouteAccount(rt), rt.App}] != nil {
				if jerr != nil || journaled[rt.Host] {
					if jerr == nil {
						logf("domains: not removing route %s of trashed app %s yet: an import on it is still journaled", rt.Host, rt.App)
					}
					keptLive = append(keptLive, rt)
					continue
				}
				deleted, err := reg.DeleteIfUnchanged(rt)
				if err != nil {
					logf("domains: remove route %s of trashed app %s: %v", rt.Host, rt.App, err)
					stale = &Stopped{At: rt.Host, Why: err.Error()}
					continue
				}
				if !deleted {
					logf("domains: not removing route %s of trashed app %s: the row changed since this pass listed it", rt.Host, rt.App)
					stale = &Stopped{At: rt.Host, Why: rowChanged}
					continue
				}
				logf("domains: removed route %s — app %s is in the trash", rt.Host, rt.App)
				continue
			}
			keptLive = append(keptLive, rt)
		}
		routes = keptLive
	}

	// --- 1d. auto-purge ------------------------------------------------------
	// A host-claim box asks for the purge of an app trashed longer than
	// TrashCooloff (the marker's own deleted_at is the clock); the claim's
	// purge operation does the destroying. A claims-off box purges nothing
	// from this release on (self-serve moves plan 1, Task 4): a box's
	// check-then-delete can always pause between the check and the delete,
	// so nothing on a box can fence its sweep against a successor of the
	// app's name, and the console's expiry pass owns the store-driven trash
	// sweep instead (console/lifetimes_purge.go).
	if cfg.HostClaim {
		for k, tomb := range trashed {
			if cfg.Now().Sub(tomb.DeletedAt) < release.TrashCooloff {
				continue
			}
			if err := purge(ctx, s, k.acct, k.app, cfg.Now()); err != nil {
				logf("domains: request auto-purge %s/%s: %v", k.acct, k.app, err)
			}
		}
	}

	// The steps below add and remove addresses on the word of the list. Once
	// a removal has shown it to be out of date, they wait for a fresh one.
	if stale != nil {
		logf("domains: a trashed app's route wasn't removed; leaving the rest to the next pass")
		return stale
	}
	// mint adds nr, copied from src, only while both hostnames are as listed.
	// An error ends the pass.
	mint := func(nr, src registry.Route) error {
		added, err := reg.AddPlatformRoute(nr, src)
		if err != nil && !errors.Is(err, registry.ErrImportUnderway) {
			logf("domains: mint %s: %v; leaving the rest to the next pass", nr.Host, err)
			return &Stopped{At: nr.Host, Why: err.Error()}
		}
		if !added {
			logf("domains: not minting %s: it or %s changed since this pass listed them; leaving the rest to the next pass", nr.Host, src.Host)
			return &Stopped{At: nr.Host, Why: rowChanged}
		}
		return nil
	}

	// A forward row with a field it mustn't have serves nobody. No step below
	// copies it or writes it, so it holds up nobody else's work. The rest of the
	// pass runs, and then says so. The row still counts as what its fields say
	// it is: as its app's platform address or as a canary's, it keeps that app
	// from getting one until the row is repaired.
	var damaged *Stopped
	for _, rt := range routes {
		if rt.IsForward() && !rt.InertForward() {
			logf("domains: route %s is a damaged forward row: it has fields that no such row may have, and nobody is served by it; it needs repair", rt.Host)
			damaged = &Stopped{At: rt.Host, Why: "its row is damaged: it should only forward to another box, and it has fields that no such row may have"}
		}
	}

	// --- 2. platform-domain minting ------------------------------------------
	byHost := map[string]bool{}
	// hasApex tracks the (ACCOUNT, app) pairs that already own a platform
	// apex. The account is part of the key because app names are unique per
	// account, never globally: two tenants can both run a "blog", and each
	// deserves its own apex.
	//
	// Within one account the guard is deliberately "already has one" rather
	// than "already has the account-correct one": minting is additive (nothing
	// here ever removes an apex), so keying on the expected host would mint a
	// SECOND apex the moment an app's account changed, leaving both live
	// forever with no rule for which is canonical. One app per account, one
	// apex; moving an app between accounts is a deliberate operator migration,
	// not a silent side effect.
	hasApex := map[appKey]bool{}
	for _, rt := range routes {
		byHost[rt.Host] = true
		if rt.Platform && !rt.Canary {
			hasApex[appKey{release.RouteAccount(rt), rt.App}] = true
		}
	}
	// An import's own row is no reason to mint and nothing to copy from: its
	// account hasn't been checked above, and a mint made on the strength of
	// it outlives the import. The app's other routes still count.
	settled := routes
	if len(journaled) > 0 {
		settled = nil
		for _, rt := range routes {
			if !journaled[rt.Host] {
				settled = append(settled, rt)
			}
		}
	}
	for _, k := range candidateApps(settled) {
		if jerr != nil {
			break // the journal could not be read: nothing is minted
		}
		if hasApex[k] {
			continue
		}
		if !known[k.acct] {
			continue // a route keeps an account that is unknown or over, and gets no new address in it
		}
		if trashed[k] != nil {
			continue // a route kept for its import (1c) is no reason for an address
		}
		host := fmt.Sprintf("%s.%s.%s", k.app, k.acct, cfg.AppsDomain)
		if byHost[host] {
			continue // already minted — idempotent
		}
		if journaled[host] {
			continue // an import has this name until it finishes
		}
		src := firstReadyUpstream(routes, settled, k)
		if src == nil {
			continue // nothing serving to copy an upstream from; next pass
		}
		nr := mintedRoute(host, k.app, k.acct, *src)
		if err := mint(nr, *src); err != nil {
			return err
		}
		logf("domains: minted platform domain %s (upstream %s)", host, src.Host)
		routes = append(routes, nr)
		byHost[host] = true
		hasApex[k] = true
	}

	// --- 3. canary hosts: mint for hostless pointers, remove for retired ----
	canaryChannels := map[appKey]map[string]bool{} // (account, app) -> live canary/<name> channels
	for _, key := range keys {
		acctOfKey, _, _, ok := appKeyOwner(key, known)
		if !ok {
			continue
		}
		app, name, ok := canaryPointer(key, known)
		if !ok {
			continue
		}
		k := appKey{acctOfKey, app}
		if trashed[k] != nil {
			continue // no canary host for an app in the trash
		}
		if canaryChannels[k] == nil {
			canaryChannels[k] = map[string]bool{}
		}
		channel := "canary/" + name
		canaryChannels[k][channel] = true
		followed := false
		for _, rt := range routes {
			if rt.App == app && release.RouteAccount(rt) == k.acct && rt.Channel == channel {
				followed = true
				break
			}
		}
		if followed || jerr != nil {
			continue
		}
		acct := k.acct
		src := firstReadyUpstream(routes, settled, k)
		if src == nil {
			continue // app has nothing serving yet; the pointer waits
		}
		// Static apps ONLY. A minted route can only copy an upstream that
		// already exists, and for an instance/service app the only one
		// available is the app's stable process — so a "canary" host here
		// would proxy straight to stable while the console labeled it with
		// the canary's version: a URL that lies about what it serves.
		// Spawning a real per-host canary instance is the not-yet-built
		// `carlos canary`'s job, not something reconciliation can fake. For
		// static apps the copied Channel genuinely IS the backend (the edge
		// resolves the pointer to find that channel's tar), so those mint
		// honestly.
		if src.Kind != "static" {
			logf("domains: canary channel %s for app %s has no host: minting one needs a per-host canary instance (carlos canary), not an alias to stable — skipping", channel, app)
			continue
		}
		host := fmt.Sprintf("%s.%s.%s.%s", name, app, acct, cfg.AppsDomain)
		if journaled[host] {
			continue // an import has this name until it finishes
		}
		at := slices.IndexFunc(routes, func(rt registry.Route) bool { return rt.Host == host })
		if at >= 0 && !(routes[at].Platform && routes[at].Canary && !routes[at].IsForward() && routes[at].App == app && routes[at].Account == acct) {
			// Somebody's route, which a mint never replaces. One of our own
			// that no longer follows its channel (above) is rebuilt.
			logf("domains: canary channel %s for app %s has no address: another route is at %s", channel, app, host)
			continue
		}
		nr := mintedRoute(host, app, acct, *src)
		nr.Channel = channel
		nr.Canary = true
		if err := mint(nr, *src); err != nil {
			return err
		}
		logf("domains: minted canary domain %s (channel %s)", host, channel)
		if at >= 0 {
			routes[at] = nr // not the old row too: that one could read as retired
		} else {
			routes = append(routes, nr)
		}
		byHost[host] = true
	}
	// Removal: ONLY canary hosts this pass minted, whose pointer is now gone
	// from the bucket. Three conditions, each load-bearing: Platform (a
	// custom route on the same channel is owner property — the flag, not the
	// channel, grants removal authority), Canary (a STATIC app's apex mint
	// legitimately carries a canary channel too, since that's how it finds
	// its tar — removing it on retirement would delete the app's platform
	// domain and re-mint it next pass, forever), and the channel prefix.
	//
	// And the route's account must be one this pass heard of, live or retired:
	// with an account it knows nothing about, its pointers were passed over
	// above, and their absence says nothing.
	for _, rt := range routes {
		_, heard := known[release.RouteAccount(rt)]
		if jerr == nil && !journaled[rt.Host] && heard && !rt.IsForward() && rt.Platform && rt.Canary && strings.HasPrefix(rt.Channel, "canary/") &&
			!canaryChannels[appKey{release.RouteAccount(rt), rt.App}][rt.Channel] {
			deleted, err := reg.DeleteIfUnchanged(rt)
			if err != nil {
				logf("domains: remove retired canary route %s: %v; leaving the rest to the next pass", rt.Host, err)
				return &Stopped{At: rt.Host, Why: err.Error()}
			}
			if !deleted {
				logf("domains: not removing retired canary route %s: the row changed since this pass listed it; leaving the rest to the next pass", rt.Host)
				return &Stopped{At: rt.Host, Why: rowChanged}
			}
			logf("domains: removed retired canary route %s (channel %s)", rt.Host, rt.Channel)
		}
	}

	// Sections 4 and 5 — the per-box health stamps — live in StampHealth
	// (#303): they write THIS box's registry and must run on every box, not
	// only on the housekeeper this pass is gated to. The agent runs it once
	// per tick after this pass, on every box; this pass does not, so the
	// housekeeper stamps once like everyone else.
	if jerr != nil {
		return &Stopped{At: "the import journal", Why: journalUnread} // copy: approved
	}
	if damaged != nil {
		return damaged
	}
	return nil
}

// StampHealth is the per-box half of the domains pass: DNS health (section
// 4, "pointing"/"elsewhere"/"" on routes and aliases) and TLS health
// (section 5, cert_expires_at). Both stamp the LOCAL registry from a local
// view — this box's resolver, this box's autocert cache — so they are
// every box's job on every tick, with no lease involved: gating them to
// the housekeeper (#289) froze every other box's stamps (#303), and the
// edges-file publisher's "pointing" bound (#287) needs the HOME box's own
// row stamped.
//
// Housekeeper or not, the stamps are what the console shows: a home box's
// status snapshot carries them, and a non-housekeeper home box would show
// every attached hostname as un-pointing forever (#303) — and the edges-file
// publisher's "pointing" bound (#287) reads the home box's own row.
//
// routes may be nil, in which case the registry is listed here. Inert with
// no AppsDomain, per Config's contract.
func StampHealth(ctx context.Context, reg *registry.Registry, cfg Config, routes []registry.Route) error {
	return stampHealth(ctx, reg, cfg, routes, nil)
}

// StampHealthHosts is StampHealth for the named aliases alone, run between
// the loop's ticks so a name the alias pass just derived is judged in
// seconds rather than at the next five-minute tick (#1516). Routes are not
// stamped, and neither is any other alias. The verdict rules are
// StampHealth's own (fresh-first for a name not yet pointing, the
// two-strike rule, the hold on our own failures), but the pass does not
// hand its names to cfg.FreshRetain: they are not every name the box
// carries, and retaining only them would drop the resolver's memory of
// every other name.
//
// An error after the stamp ran (re-reading the rows) comes with changed
// true, since the stamps may have moved; an error before it, with false.
//
// It answers which of hosts are settled: pointing with a certificate that
// has not expired, or no longer an alias row here at all. A watcher stops
// asking about those. changed is whether any named row's DNS verdict,
// certificate expiry or checked-at-all moved in this pass, which is what the
// status snapshot and the edges file need to hear about.
func StampHealthHosts(ctx context.Context, reg *registry.Registry, cfg Config, hosts []string) (settled []string, changed bool, err error) {
	if cfg.AppsDomain == "" || len(hosts) == 0 {
		return nil, false, nil
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	only := make(map[string]bool, len(hosts))
	for _, h := range hosts {
		only[stampKey(h)] = true
	}
	read := func() (map[string]registry.RouteAlias, error) {
		all, err := reg.ListAliases()
		if err != nil {
			return nil, fmt.Errorf("domains: list aliases: %w", err)
		}
		rows := map[string]registry.RouteAlias{}
		for _, a := range all {
			if only[stampKey(a.Alias)] {
				rows[stampKey(a.Alias)] = a
			}
		}
		return rows, nil
	}
	before, err := read()
	if err != nil {
		return nil, false, err
	}
	cfg.FreshRetain = nil
	if err := stampHealth(ctx, reg, cfg, []registry.Route{}, only); err != nil {
		return nil, false, err
	}
	after, err := read()
	if err != nil {
		// The stamps may have been written: say changed, so the caller
		// still wakes the publishers. On its retry the written rows are
		// the "before", and the change would not be seen again.
		return nil, true, err
	}
	now := cfg.Now().Unix()
	for _, h := range hosts {
		a, ok := after[stampKey(h)]
		if !ok {
			settled = append(settled, h)
			continue
		}
		b := before[stampKey(h)]
		// A first verdict that leaves the status "" (no record) is news
		// too: the console reads a row never checked as checking.
		if a.DNSStatus != b.DNSStatus || a.CertExpiresAt != b.CertExpiresAt ||
			(b.DNSCheckedAt == 0) != (a.DNSCheckedAt == 0) {
			changed = true
		}
		if a.DNSStatus == "pointing" && a.CertExpiresAt > now {
			settled = append(settled, h)
		}
	}
	return settled, changed, nil
}

// stampKey is how StampHealthHosts matches a name to its row.
func stampKey(host string) string { return strings.ToLower(strings.TrimSuffix(host, ".")) }

// stampHealth is StampHealth, limited to the aliases in only when only is
// not nil (StampHealthHosts).
func stampHealth(ctx context.Context, reg *registry.Registry, cfg Config, routes []registry.Route, only map[string]bool) error {
	if cfg.AppsDomain == "" {
		return nil
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if routes == nil {
		var err error
		if routes, err = reg.List(); err != nil {
			return fmt.Errorf("domains: list routes: %w", err)
		}
	}
	// aliases are the extra hostnames route_aliases holds (Task 2/#151),
	// health-stamped by sections 4 and 5 below exactly like the routes they
	// point at. Listed ONCE, above both sections, and guarded the same way
	// each section already guards itself — a box with neither Resolve nor
	// AcmeDir configured pays no aliases query at all.
	var aliases []registry.RouteAlias
	if cfg.Resolve != nil || cfg.AcmeDir != "" {
		var err error
		aliases, err = reg.ListAliases()
		if err != nil {
			return fmt.Errorf("domains: list aliases: %w", err)
		}
		if only != nil {
			kept := aliases[:0]
			for _, a := range aliases {
				if only[stampKey(a.Alias)] {
					kept = append(kept, a)
				}
			}
			aliases = kept
		}
	}
	// The account namespaces' derived rows (spec §4.4, §4.7) are not
	// DNS-stamped here: the alias pass keeps each "pointing"
	// (namespaceDNSStatus), since the apps wildcard answers the derived name
	// as it answers its sqid twin, whose route is published whatever its
	// stamp. Stamping them would unpublish them whenever an authoritative
	// not-found came back, which is what "_acme-challenge.<name>.<apps>"
	// causes while a wildcard order validates. TLS expiry is still stamped
	// below. If the held names cannot be read, every alias two or more labels
	// under the apps domain (where a derived row could be) is left unstamped
	// this pass, and everything else is stamped as usual.
	var dnsAliases []registry.RouteAlias
	if cfg.Resolve != nil && cfg.EdgeIPs != nil && len(aliases) > 0 {
		held, err := reg.ListAccountNamespaces()
		if err != nil {
			log.Printf("domains: list account namespaces: %v — aliases under %s are not DNS-stamped this pass", err, cfg.AppsDomain)
		}
		for _, a := range aliases {
			if err != nil {
				if _, _, under := SplitUnderApps(a.Alias, cfg.AppsDomain); under {
					continue
				}
			} else if isNamespaceDerived(a, held, cfg.AppsDomain) {
				continue
			}
			dnsAliases = append(dnsAliases, a)
		}
	}

	// --- 4. DNS health --------------------------------------------------------
	// The edge set is asked for ONCE PER PASS, not once per box start: under
	// latency steering a customer's correctly-pointed domain resolves to
	// whichever region's edge the resolver is nearest, so the comparison set
	// has to be the deployment's live one.
	if cfg.Resolve != nil && cfg.EdgeIPs != nil {
		edge := map[string]bool{}
		for _, ip := range cfg.EdgeIPs() {
			edge[ip] = true
		}
		// Load-bearing: stamping against an empty set would mark every host
		// in the deployment `elsewhere` at once — a fleet-wide lying red
		// raised by a bucket read that failed, not by anyone's DNS. Unknown
		// is not a verdict this pass is allowed to guess at, so it stands
		// down and leaves the previous stamps alone until it knows again.
		//
		// This is the SET-level case of the same rule the per-host loop
		// below applies: what we do not know, we do not stamp.
		if len(edge) == 0 {
			log.Printf("domains: no edge addresses known this pass — DNS stamping stands down rather than stamping every host elsewhere")
		} else {
			now := cfg.Now().Unix()
			// OUR failure never overwrites a verdict. "unresolved" means the
			// lookup itself failed (SERVFAIL, timeout, no resolver) — one bad
			// DNS tick must not flip a working domain, because the edges-file
			// publisher gates on "pointing" (#287), so that flip would
			// unpublish every alias fleet-wide for a cadence. The stamp time
			// is left alone too, so staleness stays visible (dns_checked_at
			// stops advancing) rather than being laundered into a fresh
			// unknown.
			//
			// An authoritative NXDOMAIN ("") is NOT that case and DOES stamp:
			// the resolver answered, and the answer is that the record is
			// gone. A customer who deletes their record must stop reading
			// "pointing" — refusing that news would be the same lie in the
			// opposite direction.
			routeStatus := make([]string, len(routes))
			aliasStatus := make([]string, len(dnsAliases))
			var candidates []freshCandidate
			for i, rt := range routes {
				candidates = append(candidates, freshCandidate{rt.Host, rt.DNSStatus, rt.DNSCheckedAt, &routeStatus[i]})
			}
			for i, a := range dnsAliases {
				candidates = append(candidates, freshCandidate{a.Alias, a.DNSStatus, a.DNSCheckedAt, &aliasStatus[i]})
			}
			dnsVerdicts(cfg, edge, candidates)
			for i, rt := range routes {
				status := routeStatus[i]
				if status == heldDNS || status == unresolvedDNS && rt.DNSStatus != "" {
					continue
				}
				if err := reg.SetDNSStatus(rt.Host, status, now); err != nil {
					log.Printf("domains: stamp dns on %s: %v", rt.Host, err)
				}
			}
			for i, a := range dnsAliases {
				status := aliasStatus[i]
				if status == heldDNS || status == unresolvedDNS && a.DNSStatus != "" {
					continue
				}
				if err := reg.SetAliasDNSStatus(a.Alias, status, now); err != nil {
					log.Printf("domains: stamp dns on alias %s: %v", a.Alias, err)
				}
			}
		}
	}

	// --- 5. TLS health --------------------------------------------------------
	if cfg.AcmeDir != "" {
		for _, rt := range routes {
			at := hostCertExpiry(cfg.AcmeDir, rt.Host, cfg.AppsDomain)
			if err := reg.SetCertExpiresAt(rt.Host, at); err != nil {
				log.Printf("domains: stamp cert expiry on %s: %v", rt.Host, err)
			}
		}
		for _, a := range aliases {
			at := hostCertExpiry(cfg.AcmeDir, a.Alias, cfg.AppsDomain)
			if err := reg.SetAliasCertExpiresAt(a.Alias, at); err != nil {
				log.Printf("domains: stamp cert expiry on alias %s: %v", a.Alias, err)
			}
		}
	}
	return nil
}

// unresolvedDNS is the stamp for "we could not look this up" as distinct
// from "the resolver says there is no such record". The distinction is the
// difference between blaming the customer and owning the outage.
const unresolvedDNS = "unresolved"

// heldDNS is not a stamp: it is dnsVerdicts saying "this pass decided
// nothing about this name, leave its stamp and check time alone" (a new
// name's first fresh failure, see hostVerdicts). Section 4 never writes it.
const heldDNS = "\x00held"

// dnsStatus resolves host and classifies the answer against edge. Three
// distinct unknowns, deliberately:
//
//   - "" — the resolver answered authoritatively that the name does not
//     exist. The customer has not created the record yet; guidance is right.
//   - unresolvedDNS — the lookup FAILED (SERVFAIL, timeout, no resolver).
//     That is OUR problem, and telling the customer their record is missing
//     would blame them for our outage. Section 4 never lets it overwrite an
//     existing verdict.
//   - "elsewhere"/"pointing" — a real answer, judged against the set.
//
// Shared by the route and alias loops in section 4 so the two verdicts can
// never drift apart.
func dnsStatus(resolve func(host string) ([]string, error), host string, edge map[string]bool) string {
	ips, err := resolve(host)
	return classifyDNS(ips, err, edge)
}

// classifyDNS is dnsStatus's verdict for one lookup's result.
func classifyDNS(ips []string, err error, edge map[string]bool) string {
	if err != nil {
		var dnsErr *net.DNSError
		if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
			return ""
		}
		return unresolvedDNS
	}
	for _, ip := range ips {
		if edge[ip] {
			return "pointing"
		}
	}
	return "elsewhere"
}

// freshCandidate is one name section 4 stamps: its stamp before this pass
// (prev) and when that was checked (0 = never), and where dnsVerdicts
// writes this pass's verdict.
type freshCandidate struct {
	host    string
	prev    string
	checked int64
	status  *string
}

// The per-pass bound on fresh lookups (#724). Each costs at most the
// FreshResolver's Timeout, and a deployment can carry any number of names
// that do not point here (abandoned attaches stay that way forever), so
// without a bound the pass would grow with them. Variables so tests can
// shrink them.
var (
	freshPassMax  = 64
	freshPassTime = 30 * time.Second
)

// dnsVerdicts sets each candidate's verdict for section 4, from the cached
// resolver (cfg.Resolve) and, for customer hostnames, an uncached look
// (cfg.ResolveFresh, #724).
//
// Each hostname is decided ONCE per pass, and the verdict goes to every row
// carrying it (a host can be both a route and an alias). Decided per row,
// the second row's fresh failure would count as the second strike inside
// the same pass and take the cached look the first had just held. A host is
// treated as published if any of its rows was "pointing", and as checked
// when its least recently checked row was.
//
// The pass's hostnames go to cfg.FreshRetain first: these are every route
// and alias the box carries, so whatever the resolver remembers about any
// other name (a failure backoff, a pending strike) belongs to a name that
// has been removed, and is dropped.
func dnsVerdicts(cfg Config, edge map[string]bool, candidates []freshCandidate) {
	key := func(host string) string { return strings.ToLower(strings.TrimSuffix(host, ".")) }
	var hosts []freshCandidate
	at := map[string]int{}
	for _, c := range candidates {
		i, ok := at[key(c.host)]
		if !ok {
			at[key(c.host)] = len(hosts)
			hosts = append(hosts, freshCandidate{c.host, c.prev, c.checked, new(string)})
			continue
		}
		if c.prev == "pointing" {
			hosts[i].prev = "pointing"
		}
		if c.checked < hosts[i].checked {
			hosts[i].checked = c.checked
		}
	}
	if cfg.FreshRetain != nil {
		names := make([]string, len(hosts))
		for i, h := range hosts {
			names[i] = h.host
		}
		cfg.FreshRetain(names)
	}
	hostVerdicts(cfg, edge, hosts)
	for _, c := range candidates {
		*c.status = *hosts[at[key(c.host)]].status
	}
}

// hostVerdicts is dnsVerdicts for candidates with distinct hostnames.
//
// A name that was NOT "pointing" before this pass is looked at fresh
// FIRST, and the cached resolver is not asked about it at all unless the
// fresh look fails twice in a row or the name is past the budget. The
// customer attaches a hostname and then adds the record (the order attach
// prints), so such a name may not exist yet, and a cached query for it
// would plant a negative entry in systemd-resolved and the VPC resolver
// behind it for the zone's SOA minimum. The cert issuer gates its orders on
// those same caches; if nothing of ours asks them about the name before it
// exists, its first lookup after the record goes live is a clean miss. The
// fresh verdicts are the cached path's: addresses including an edge are
// "pointing", other addresses "elsewhere", an authoritative not-found "".
// An authoritative "exists, no address record" (NODATA for A and for AAAA,
// each with the zone's SOA; an AAAA record is read and classified like any
// address) is "" too, with no cached query: the cache would keep a
// per-type negative entry for it just as it keeps a "no such name". A
// fresh FAILURE (no authority, backoff, timeout) follows the two-strike
// rule: the first in a row decides nothing (the stamp is held and the next
// pass asks fresh again), the second takes the cached look as before #724.
//
// A name that WAS "pointing" keeps the cached-first path: a positive cache
// entry is cheap and cannot be a primed miss. Its fresh look may only
// UPGRADE a cached "" or "elsewhere" to "pointing" (the cached answer can
// lag a moved record by its TTL); any other fresh result leaves the cached
// verdict as it was. So the fresh path can never unpublish a name: it
// decides the verdict only for names that were not "pointing" before this
// pass, and a published name stays decided by the cached path plus that
// upgrade, as before. The upgrade look is ResolveUpgrade: the name's
// nearest zones first, as on main, then top-down from the registrable
// domain if they give no answer. A cached lookup that FAILED is not
// upgraded either: that is our resolver's fault, handled by section 4's
// hold-last-verdict rule.
//
// Names under the apps domain are the platform's own zone, and names with
// no possible public zone (sidecar hosts under .internal) have nothing to
// ask; neither is eligible, so neither takes a share of the budget, and
// both are stamped by the cached path alone. Eligible names share one
// budget, published names' upgrades first (Astra R1 on the #724 follow-up:
// new names must not starve a published name's re-check and so unpublish
// it), in a random order; then new names, never-checked first and the
// longest since checked after them. The pass stops looking fresh after
// freshPassMax lookups or freshPassTime, so a large backlog is worked
// through across passes instead of stretching any one of them. A
// not-pointing name past the budget gets the cached look, as before #724.
func hostVerdicts(cfg Config, edge map[string]bool, candidates []freshCandidate) {
	apps := strings.ToLower(cfg.AppsDomain)
	eligible := func(host string) bool {
		h := strings.ToLower(strings.TrimSuffix(host, "."))
		return cfg.ResolveFresh != nil && freshPublicName(h) &&
			(apps == "" || (h != apps && !strings.HasSuffix(h, "."+apps)))
	}
	// Fresh-first names wait for the budget loop; everything else gets its
	// cached verdict now, and a published name the cache does not read as
	// pointing joins the loop for an upgrade. Upgrades go FIRST: a backlog
	// of new names must never spend the budget a published name needs to
	// stay published. Random order within each group.
	var upgrades, firsts []freshCandidate
	for _, c := range candidates {
		if !eligible(c.host) {
			*c.status = dnsStatus(cfg.Resolve, c.host, edge)
			continue
		}
		if c.prev != "pointing" {
			*c.status = unresolvedDNS
			firsts = append(firsts, c)
			continue
		}
		*c.status = dnsStatus(cfg.Resolve, c.host, edge)
		if *c.status == "" || *c.status == "elsewhere" {
			upgrades = append(upgrades, c)
		}
	}
	// INVARIANT (Astra R2 on #724): a fresh failure recorded while a name
	// was unpublished never suppresses a look after it is published. A
	// fresh-first name that ends this pass "pointing", by the fresh look or
	// the cached fallback, has its backoff cleared, so its next upgrade look
	// is really sent. A failure recorded while the name is published (an
	// upgrade look) still backs off as before.
	defer func() {
		if cfg.FreshForget == nil {
			return
		}
		for _, c := range firsts {
			if *c.status == "pointing" {
				cfg.FreshForget(c.host)
			}
		}
	}()
	rand.Shuffle(len(upgrades), func(i, j int) { upgrades[i], upgrades[j] = upgrades[j], upgrades[i] })
	// New names: never-checked first (a fresh attach is the case #724 is
	// for), then the longest since checked, so standing non-pointing names
	// cannot crowd a new one out of the budget (Fable R3 on #724).
	rand.Shuffle(len(firsts), func(i, j int) { firsts[i], firsts[j] = firsts[j], firsts[i] })
	sort.SliceStable(firsts, func(i, j int) bool { return firsts[i].checked < firsts[j].checked })
	pending := append(upgrades, firsts...)
	start := time.Now()
	spent := 0
	for n, c := range pending {
		if spent >= freshPassMax || time.Since(start) >= freshPassTime {
			// Out of budget: a fresh-first name falls back to the cached
			// look; an upgrade candidate keeps its cached verdict.
			for _, rest := range pending[n:] {
				if rest.prev != "pointing" {
					*rest.status = dnsStatus(cfg.Resolve, rest.host, edge)
				}
			}
			return
		}
		resolve := cfg.ResolveFresh
		if c.prev == "pointing" && cfg.ResolveUpgrade != nil {
			// Published, so it exists: the nearest-zone look cannot prime
			// anything. A new name NEVER takes this path.
			resolve = cfg.ResolveUpgrade
		}
		ips, err := resolve(c.host)
		if !errors.Is(err, errBackingOff) {
			spent++ // an answer from the backoff sent nothing
		}
		fresh := classifyDNS(ips, err, edge)
		switch {
		case c.prev == "pointing":
			if fresh == "pointing" {
				*c.status = "pointing"
			}
		case errors.Is(err, errNoData):
			// The name exists with no address record of either family. No
			// cached look: it would plant the negative #724 is about.
			*c.status = ""
		case fresh == unresolvedDNS:
			// Two strikes: the first failure in a row decides nothing and
			// asks nobody else (the resolver forgives it, so the next pass
			// asks fresh again); only the second takes the cached look.
			if cfg.FreshStrike != nil && !cfg.FreshStrike(c.host) {
				*c.status = heldDNS
			} else {
				*c.status = dnsStatus(cfg.Resolve, c.host, edge)
			}
		default:
			*c.status = fresh
		}
	}
}

// OpsSqid is the built-in ops account's frozen sqid (registry id 1). Every
// deployment has it, console or not.
var OpsSqid = Sqid(1)

// AccountManifestSqid reports whether key is an account manifest
// (accounts/<sqid>/account.json, exactly one path level deep) and which sqid
// its PATH claims.
//
// Exported because the console materializes accounts from the SAME objects
// this reconcile pass does. One parser, not two: if the two ever disagreed
// about what counts as a manifest, the console and the registry would hold
// different account sets on the same box — and the account set is what tells a
// qualified bucket key from a legacy one.
func AccountManifestSqid(key string) (string, bool) {
	rest, ok := strings.CutPrefix(key, "accounts/")
	if !ok {
		return "", false
	}
	sqid, ok := strings.CutSuffix(rest, "/account.json")
	if !ok || sqid == "" || strings.Contains(sqid, "/") {
		return "", false
	}
	return sqid, true
}

// materializeAccounts turns the deployment's account manifests into this
// box's registry account rows, and returns the set of sqids that exist: true
// for a live account, a false entry for a retired one, no entry for one the
// listing didn't hold.
//
// The error is a *Stopped when a listed manifest couldn't be read, or couldn't be
// believed. That account may exist, so the set can't be used to tell whose a
// key is, and the caller changes no route on it. Every other manifest has
// been materialized as usual.
//
// The return value is the point: known is what makes an apps/<sqid>/<app>/…
// key path unambiguous (appKeyOwner), so it drives the trash-marker scan,
// the app->account linkage and the canary-pointer scan — every part of the
// pass that reads a bucket key. It is a function rather than an inline loop
// so that invariant is reachable by a test; there is one vantage, and reg is
// never nil.
func materializeAccounts(ctx context.Context, s release.Store, acctKeys []string, reg *registry.Registry) (known map[string]bool, err error) {
	// The console originates account truth as accounts/<sqid>/account.json in
	// the bucket; this is the only place it becomes registry state, and the id
	// in the manifest is TAKEN AS GIVEN — never assigned here. That is the
	// whole durability property: a rebuilt registry, or a second box, ends up
	// with byte-identical account identity, so platform domains never re-home.
	// A deployment with no console has no manifests: everything stays under
	// the built-in ops account.
	known = map[string]bool{OpsSqid: true} // sqid -> live
	var unread []string
	for _, key := range acctKeys {
		sqid, ok := AccountManifestSqid(key)
		if !ok {
			continue
		}
		body, _, err := s.Get(ctx, key)
		if err != nil {
			log.Printf("domains: skipping %s: read failed: %v", key, err)
			unread = append(unread, key)
			continue
		}
		var m AccountManifest
		if err := json.Unmarshal(body, &m); err != nil || m.ID <= 0 || m.Sqid == "" {
			log.Printf("domains: skipping %s: malformed account manifest: %v", key, err)
			unread = append(unread, key)
			continue
		}
		// Three things must agree: the key path, the body's sqid, and the
		// frozen encoding of the body's id. A manifest that disagrees with
		// itself is a lie about identity — materializing it would put an
		// account at a domain that stops resolving the moment anything
		// recomputes the sqid — so it is skipped, loudly, never guessed at.
		if m.Sqid != sqid || Sqid(m.ID) != sqid {
			log.Printf("domains: skipping %s: sqid %q/%q is not Sqid(%d)=%q", key, sqid, m.Sqid, m.ID, Sqid(m.ID))
			unread = append(unread, key)
			continue
		}
		// A tombstoned manifest is materialized nowhere and, if this registry
		// still carries the account from before it was retired, un-materialized
		// here. Leaving the row would keep the account listed by `carlos
		// accounts list` on every box forever — a deletion that only ever took
		// effect in the console that performed it.
		if m.Deleted() {
			if sqid != OpsSqid { // built in, whatever a file says
				known[sqid] = false
			}
			if err := reg.DeleteAccount(m.Sqid); err != nil {
				log.Printf("domains: retire account %s: %v", sqid, err)
			}
			continue
		}
		// KNOWN FIRST, then the write. The manifest is the authority on
		// which accounts EXIST; the registry row is only this box's local
		// copy of that fact, and the two answer different questions. known
		// answers the first — it is what tells a qualified bucket key
		// (apps/<sqid>/<app>/…) from a legacy one, and nothing else.
		//
		// So a failed row-write must not un-know the account. If it did,
		// every one of that account's keys would read as legacy for the rest
		// of the pass (appKeyOwner returns !ok), and this box would silently
		// skip the account's trash markers, route linkage and canary
		// pointers — a transient SQLite error turning into "this tenant's
		// apps stop reconciling" until some later pass happens to write the
		// row. Staying known costs only a stale `carlos accounts list` row on
		// this one box, which the next pass fixes.
		known[sqid] = true
		if err := reg.PutAccount(m.ID, m.Sqid, m.Name); err != nil {
			log.Printf("domains: materialize account %s: %v", sqid, err)
			continue
		}
	}
	if len(unread) > 0 {
		log.Printf("domains: ACCOUNT MANIFEST NOT READ: %s. This pass changes no route, for any account: a trashed app keeps serving, "+
			"and a new platform or canary address waits. The next pass tries again. If this line repeats, that object needs repair: "+
			"it must be there, parse, and name its own account", strings.Join(unread, ", "))
		why := "this account record can't be read, or isn't valid"
		if n := len(unread) - 1; n > 0 {
			why += fmt.Sprintf(" (and %d more)", n)
		}
		return known, &Stopped{At: unread[0], Why: why}
	}
	return known, nil
}

// appKeyOwner reads the app→account linkage straight out of a bucket key:
// apps/<sqid>/<app>/… belongs to that account. known is the set of
// materialized account sqids, which is what makes a key path unambiguous —
// hence accounts being read first.
//
// A LEGACY unqualified apps/<app>/… key is not linkage. It used to be (it
// meant "ops, until this app is migrated"), but the read-fallback's
// retirement on 2026-08-03 made those objects unreadable to the runtime, and
// bytes nobody can serve say nothing about who owns an app. Acting on them
// here would be worse than useless: reconciliation would mint routes in front
// of builds no box can install, and a leftover copy under a migrated app
// would claim it back for ops. Nothing removes legacy objects, so this stays
// true for as long as they sit there.
//
// Keys with nothing after the app segment (apps/<sqid>/<app>) are not linkage
// either: an object sitting directly at the app prefix says nothing about
// ownership. It also returns the app's key prefix, so callers can parse what
// comes after it without rebuilding it.
//
// Requiring a KNOWN sqid also closes a latent bug the old legacy branch hid:
// a genuinely qualified key whose account had not materialized yet fell
// through to it and came back as (ops, "<sqid>") — the account's own sqid
// read as an app NAME, on any box whose account manifests reconcile had not
// reached. That minted apps out of account ids. Now it returns nothing and
// the next pass, with the account materialized, reads the key correctly.
func appKeyOwner(key string, known map[string]bool) (acct, app, prefix string, ok bool) {
	rest, ok := strings.CutPrefix(key, "apps/")
	if !ok {
		return "", "", "", false
	}
	acct, rest, ok = strings.Cut(rest, "/")
	if !ok || !known[acct] { // legacy apps/<app>/…, or an account we know nothing about
		return "", "", "", false
	}
	app, _, hasThird := strings.Cut(rest, "/")
	if !hasThird || app == "" {
		return "", "", "", false
	}
	// The one place the two namespaces can genuinely collide: an app whose
	// NAME happens to equal a materialized account sqid — a legacy key for an
	// app called "bab" is apps/bab/channels/…, which parses as ops's app
	// "channels". A qualified key's third segment is the app name; a legacy
	// key's second is always one of the release plane's own words, so those
	// two words are never an app here.
	if app == "channels" || app == "releases" {
		return "", "", "", false
	}
	return acct, app, "apps/" + acct + "/" + app + "/", true
}

// canaryPointer reports whether key is an account-qualified canary channel
// pointer (apps/<sqid>/<app>/channels/canary/<name>.json), and its app +
// canary name. A legacy unqualified pointer is not one: see appKeyOwner.
func canaryPointer(key string, known map[string]bool) (app, name string, ok bool) {
	_, app, prefix, ok := appKeyOwner(key, known)
	if !ok {
		return "", "", false
	}
	rest, ok := strings.CutPrefix(key, prefix+"channels/canary/")
	if !ok {
		return "", "", false
	}
	name, ok = strings.CutSuffix(rest, ".json")
	if !ok || name == "" || strings.Contains(name, "/") {
		return "", "", false
	}
	return app, name, true
}

// appKey is an app's identity: the account it belongs to plus its name. App
// names are unique WITHIN an account, never globally, so nothing about an app
// may be keyed on the name alone.
type appKey struct{ acct, app string }

// logRoutesOutsideAccounts names every route in an account this pass's
// listing didn't hold. No step moves such a route or gives it an address. Once
// a pass, over the pass's first list of routes, and not in the steps, which an
// indexed pass can run twice.
func logRoutesOutsideAccounts(known map[string]bool, routes []registry.Route) {
	for _, rt := range routes {
		if _, listed := known[rt.Account]; listed || rt.App == "" || rt.IsForward() || !CustomerRoute(rt) {
			continue
		}
		log.Printf("domains: route %s of app %s is in account %s, which wasn't in this pass's list of accounts: it stays there and gets no new platform address", rt.Host, rt.App, rt.Account)
	}
}

// CustomerRoute reports whether a route names an account other than the
// operator's own. ValidSqid and not ValidAccount: before accounts had sqids
// the column held a name ("ops", or an address), and such a row names nobody.
func CustomerRoute(rt registry.Route) bool {
	return rt.Account != OpsSqid && ValidSqid(rt.Account)
}

// appOwners is app name -> the accounts that hold objects for it. A LIST, not
// one account: the same app name legitimately exists in several accounts,
// and collapsing them to one would re-home every tenant's app onto
// whichever account the bucket listing happened to reach last.
func appOwners(keys []string, known map[string]bool) map[string][]string {
	owners := map[string][]string{}
	for _, key := range keys {
		acct, app, _, ok := appKeyOwner(key, known)
		if ok && !slices.Contains(owners[app], acct) {
			owners[app] = append(owners[app], acct)
		}
	}
	return owners
}

// resolveRouteAccount decides which account a route's app belongs to, given
// the accounts the BUCKET says hold objects under that app name. "" means
// leave the row alone.
//
// The rules, in order:
//   - the row names a customer's account: leave it alone, whatever the bucket
//     holds. An account that holds nothing under the name now is no evidence
//     that the route is somebody else's;
//   - the row is the operator's, and their account holds objects under the
//     name: it is right, keep it;
//   - the hostname names an account that holds them: it is that account's;
//   - only the operator holds them, or nobody does and the row is nobody's: it
//     is the operator's;
//   - anything else: leave it alone. App names are unique within an account
//     only, so holding the name doesn't say whose the route is. An operator
//     says it, with `carlos add` (logOperatorRoutes).
func resolveRouteAccount(rt registry.Route, owners []string, appsDomain string) string {
	if CustomerRoute(rt) {
		return ""
	}
	if len(owners) == 0 {
		if rt.Account == "" {
			return OpsSqid // nothing shipped yet: ops, like a console-less box
		}
		return ""
	}
	// A row that names one of the owners is right; keep it.
	if release.ValidAccount(rt.Account) && slices.Contains(owners, rt.Account) {
		return rt.Account
	}
	// The row names nothing (or something the bucket doesn't hold). Before
	// any fallback: a platform host literally names its owner in its own
	// labels — <name>.<sqid>.<apps domain>. #344 was the ops fallback
	// winning this tie (a stray pipeline.json under ops vs the tenant's
	// whole app), and the config sync then deleting the tenant's delivered
	// config for the mis-stamped account.
	if sq := release.HostAccountLabel(rt.Host, appsDomain); sq != "" && slices.Contains(owners, sq) {
		return sq
	}
	// Alone, and not ops-if-present: an unstamped row already reads as ops at
	// runtime, so stamping a tie buys nothing — and a wrong stamp is what
	// #344 cost.
	if len(owners) == 1 && owners[0] == OpsSqid {
		return OpsSqid
	}
	return ""
}

// logOperatorRoutes names the routes in no customer's account that an operator
// may have to settle by hand: one that nothing decides, and a platform address
// of the operator's own that is all they have left of an app, while a customer
// has one of that name. Once a pass, before the steps, over the list the pass
// decides from.
func logOperatorRoutes(owners map[string][]string, routes []registry.Route, appsDomain string) {
	stands := map[string]bool{} // the apps that a route the pass didn't make has, in no customer's account
	for _, rt := range routes {
		if !rt.Platform && !rt.IsForward() && !CustomerRoute(rt) {
			stands[rt.App] = true
		}
	}
	for _, rt := range routes {
		held := owners[rt.App]
		if rt.App == "" || rt.IsForward() || rt.Provisioned || CustomerRoute(rt) {
			continue
		}
		if !rt.Platform {
			if len(held) > 0 && resolveRouteAccount(rt, held, appsDomain) == "" {
				// copy: approved (log.waiting)
				log.Printf("domains: route %s of app %s is in no customer's account, and stays so. These accounts have files for an app of that name: %s. "+
					"If the route is for one of them, run: carlos add --app %s --account-id <account> %s", rt.Host, rt.App, strings.Join(held, ", "), rt.App, rt.Host)
			}
			continue
		}
		named := release.HostAccountLabel(rt.Host, appsDomain)
		if !rt.Canary && !stands[rt.App] && (named == "" || named == OpsSqid) && slices.ContainsFunc(held, func(a string) bool { return a != OpsSqid }) {
			// copy: approved (log.leftover)
			log.Printf("domains: %s is the operator's platform address for app %s, and the operator has no route of their own left for that app, so the address may no longer answer. "+
				"If the app's route was given to a customer, run: carlos remove %s", rt.Host, rt.App, rt.Host)
		}
	}
}

// candidateApps returns the (account, app) pairs eligible for a platform
// domain, in first-seen (host) order: every app — static sites included, a
// shipped static tree deserves an addressable URL as much as an instance
// does — outside the platform-reserved svc/* namespace, with at least one
// route that is NOT itself platform-minted. An app whose only routes are
// minted ones has been removed by its operator, and re-minting from a mint
// would keep a ghost alive forever.
//
// The account is the one on the route, which for a customer's route is the
// one it was given when it was made.
func candidateApps(routes []registry.Route) []appKey {
	seen := map[appKey]bool{}
	real := map[appKey]bool{} // has a non-platform route
	var order []appKey
	for _, rt := range routes {
		if rt.App == "" || strings.HasPrefix(rt.App, "svc/") {
			continue
		}
		k := appKey{release.RouteAccount(rt), rt.App}
		if !seen[k] {
			seen[k] = true
			order = append(order, k)
		}
		if !rt.Platform {
			real[k] = true
		}
	}
	var out []appKey
	for _, k := range order {
		if real[k] {
			out = append(out, k)
		}
	}
	return out
}

// firstReadyUpstream picks the deterministic upstream a minted domain
// serves from: the app's first ready route in host order (reg.List's order)
// that has something to copy and is not itself a minted route — minting
// from a mint would be self-reference. "Something to copy" is a proxy
// upstream (Socket or Addr) for instances and services, or — for static
// routes — the release channel, since a static route's backend IS its
// channel pointer, not a socket. Not a forward row, which has none of these
// unless it's damaged.
//
// It picks from routes. An app with a demo's route anywhere in all, an
// import's rows included, has nothing to copy.
func firstReadyUpstream(all, routes []registry.Route, k appKey) *registry.Route {
	for _, rt := range all {
		if rt.IsDemo() && rt.App == k.app && release.RouteAccount(rt) == k.acct {
			return nil
		}
	}
	for i := range routes {
		rt := &routes[i]
		if rt.App != k.app || release.RouteAccount(*rt) != k.acct || rt.Platform || rt.Status != "ready" || rt.IsForward() {
			continue
		}
		if rt.Socket != "" || rt.Addr != "" || (rt.Kind == "static" && rt.Channel != "") {
			return rt
		}
	}
	return nil
}

// mintedRoute is the platform route shape: same upstream trio
// (Socket/Addr/Backing) and Kind as the source, ready (the upstream is —
// that's how it was chosen), platform-flagged, account-stamped.
//
// Channel is copied for static routes and NOT for anything else, because
// the two serving classes reach their backend by different mechanisms. A
// proxied route (instance/service) reaches its backend through Socket/Addr,
// already copied above — the channel would be decoration, and a copied
// canary channel would make the apex route look like a canary follower, so
// retiring that canary would delete the app's platform domain. A static
// route has no socket at all: the edge's static handler resolves the app's
// CHANNEL POINTER to find the shipped tar, so a channel-less static mint
// would serve nothing. Hence the asymmetry — same field, opposite verdicts,
// for reasons that live one layer down in internal/edge.
//
// Environment is never set here, by design (2026-08-02-plan-environments.md
// Task 2): reconcile does not derive an environment binding for a minted
// route, so `carlos route -environment` is allowed on a plain Platform apex.
// It is NOT allowed on a Platform+Canary route (platformCanaryOwnedRow,
// cli.go) — not because this function derives Environment, but because if
// such a route is retired and its canary comes back, the row is made again
// from this function's values, without the binding.
//
// Region is copied from src (customer-fleets follow-up): a fleet-placed
// source's minted apex must carry the same "fleet/<name>" Region so the
// platform edge dispatches it through the fleet's channel rather than
// treating it as unconstrained. When src is fleet-placed
// (registry.FleetPlacement(src.Region)), Socket is deliberately left empty
// even though it was just copied above the src.Kind == "static" carve-out
// would otherwise leave it — a fleet-placed source's Socket is a path on
// the FLEET BOX, not this platform process, so copying it verbatim onto the
// minted apex would give it a dead local socket instead of letting it ride
// the fleet dispatch Region now enables.
func mintedRoute(host, app, account string, src registry.Route) registry.Route {
	rt := registry.Route{
		Host:     host,
		Kind:     src.Kind,
		Socket:   src.Socket,
		Addr:     src.Addr,
		Backing:  src.Backing,
		App:      app,
		Status:   "ready",
		Platform: true,
		Account:  account,
		Region:   src.Region,
	}
	if src.Kind == "static" {
		rt.Channel = src.Channel
	}
	if _, ok := registry.FleetPlacement(src.Region); ok {
		rt.Socket = ""
	}
	return rt
}

// hostCertExpiry resolves host's cert expiry from the acme cache dir as the
// LATER of the per-host autocert entry and the covering wildcard's PEM
// (wildcard-<parent>.pem). Two reasons a bare per-host lookup isn't enough: a
// wildcard-covered host never gets a per-host entry at all (without the
// wildcard fallback status would call it certless forever), and a host
// GRANDFATHERED onto a per-host cert from before its wildcard existed keeps
// that file on disk forever — autocert stops renewing it once the wildcard
// starts serving the host, so the stale file's expiry would shadow the
// wildcard's and status would cry "expiring" over a cert the edge no longer
// serves. The edge always serves whichever cert is actually valid, so the max
// of the two is the only truthful answer. 0 = unknown, never a guess.
//
// The wildcard parent is host's generic one-label strip, not an
// appsDomain-shaped derivation (appsDomain is otherwise unused here): one
// label folds into "*.", so any host's covering wildcard is its one-label
// parent's, whether that parent is an <acct>.<apps-domain> derivation, a
// static domain (go.tito.io), or a delegated customer domain (woodstar.app).
// Trying the read is cheaper than knowing which — a miss is a miss. An apex
// host's own strip lands one label short of the parent that names ITS
// covering wildcard file, so the apex never matches its own wildcard.
func hostCertExpiry(acmeDir, host, appsDomain string) int64 {
	perHost := certExpiry(filepath.Join(acmeDir, host))
	rsa := certExpiry(filepath.Join(acmeDir, host+"+rsa"))
	if rsa > perHost {
		perHost = rsa
	}
	wildcard := int64(0)
	if i := strings.IndexByte(host, '.'); i > 0 {
		parent := strings.ToLower(host[i+1:])
		wildcard = certExpiry(filepath.Join(acmeDir, "wildcard-"+parent+".pem"))
	}
	if wildcard > perHost {
		return wildcard
	}
	return perHost
}

// certExpiry reads the autocert DirCache entry at path (the PEM bundle
// cachePut writes: private key block first, then the cert chain) and returns
// the leaf's NotAfter as unix seconds. Anything short of a parseable
// certificate — no file, no CERTIFICATE block, a corrupt one — is 0:
// unknown, never a guess.
func certExpiry(path string) int64 {
	body, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	for len(body) > 0 {
		var block *pem.Block
		block, body = pem.Decode(body)
		if block == nil {
			return 0
		}
		if block.Type != "CERTIFICATE" {
			continue // the private-key block(s) come first in the bundle
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return 0
		}
		return cert.NotAfter.Unix()
	}
	return 0
}

// importJournalHosts is every host the registry's import journal holds. It
// reads the hosts alone, so a row whose original no longer parses holds its
// own host and no other.
func importJournalHosts(reg appRegistry) (map[string]bool, error) {
	listed, err := reg.ImportJournalHosts()
	if err != nil {
		return nil, err
	}
	hosts := make(map[string]bool, len(listed))
	for _, h := range listed {
		hosts[h] = true
	}
	return hosts, nil
}
