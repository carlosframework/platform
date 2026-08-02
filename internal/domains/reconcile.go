package domains

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// Config is everything one reconcile pass reads its world through. Every
// field is a seam: the tests inject fixtures, the agent injects production
// values (internal/host wires it).
type Config struct {
	// AppsDomain is the deployment's platform apps domain (flagship:
	// "oncarlos.com"). "" makes the WHOLE pass inert — no minting, no
	// manifests read, zero registry writes — the litestream convention:
	// unconfigured means the feature does not exist.
	AppsDomain string
	// EdgeIPs are this deployment's edge addresses; a host resolving to any
	// of them is "pointing".
	EdgeIPs []string
	// Resolve is the DNS seam (net resolver in production, a fake in
	// tests); nil skips DNS stamping entirely.
	Resolve func(host string) ([]string, error)
	// AcmeDir is the edge's autocert DirCache directory; "" skips TLS
	// stamping entirely.
	AcmeDir string
	// Now is the clock seam; nil = time.Now.
	Now func() time.Time
}

// Reconcile runs the spec §3 steps in order, idempotently: bucket account
// manifests → registry accounts + route linkage, platform-domain minting,
// canary-host minting/removal, then DNS and TLS health stamps. Per-item
// failures are logged and skipped — one bad manifest or one unresolvable
// host must never take the pass down; only setup-level failures (listing the
// bucket or the registry) return an error.
//
// The one destructive move — removing a route — happens ONLY for routes with
// Platform set whose canary channel pointer is gone from the bucket. Custom
// domains are owner property; reconciliation never touches them.
func Reconcile(ctx context.Context, s release.Store, reg *registry.Registry, cfg Config) error {
	if cfg.AppsDomain == "" {
		return nil // inert until configured
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}

	// One bucket listing feeds both the manifest scan and the canary-pointer
	// scan below.
	keys, err := s.List(ctx, "apps/")
	if err != nil {
		return fmt.Errorf("domains: list bucket: %w", err)
	}
	routes, err := reg.List()
	if err != nil {
		return fmt.Errorf("domains: list routes: %w", err)
	}

	// --- 1. account materialization ------------------------------------------
	// The console originates account truth as apps/<app>/account.json in the
	// bucket; this is the only place it becomes registry state. A deployment
	// with no console has no manifests: everything stays under ops.
	accountOf := map[string]string{} // app -> manifest account name
	for _, key := range keys {
		app, ok := manifestApp(key)
		if !ok {
			continue
		}
		body, _, err := s.Get(ctx, key)
		if err != nil {
			log.Printf("domains: skipping %s: read failed: %v", key, err)
			continue
		}
		var m struct{ Account, Owner string }
		if err := json.Unmarshal(body, &m); err != nil || m.Account == "" {
			log.Printf("domains: skipping %s: malformed manifest: %v", key, err)
			continue
		}
		// NOTE (multi-account, task 1 of 8): the registry no longer assigns
		// account ids, so a manifest naming an account by NAME can no longer
		// materialize one — the id has to come from the bucket. Until task 4
		// replaces this whole block with the accounts/<sqid>/account.json
		// reader, a named account is only usable if it is already materialized;
		// anything else falls through to ops.
		accountOf[app] = m.Account
		for i := range routes {
			if routes[i].App != app || routes[i].Account == m.Account {
				continue
			}
			if err := reg.SetAccount(routes[i].Host, m.Account); err != nil {
				log.Printf("domains: stamp account on %s: %v", routes[i].Host, err)
				continue
			}
			routes[i].Account = m.Account
		}
	}

	// --- 2. platform-domain minting ------------------------------------------
	byHost := map[string]bool{}
	// hasApex tracks apps that already own a platform apex, under ANY
	// account. The guard is deliberately "already has one" rather than
	// "already has the account-correct one": minting is additive (nothing
	// here ever removes an apex), so keying on the expected host would mint
	// a SECOND apex the moment an app's account changed, leaving both live
	// forever with no rule for which is canonical. One app, one apex; moving
	// an app between accounts is a deliberate operator migration, not a
	// silent side effect of a manifest edit.
	hasApex := map[string]bool{}
	for _, rt := range routes {
		byHost[rt.Host] = true
		if rt.Platform && !rt.Canary {
			hasApex[rt.App] = true
		}
	}
	for _, app := range candidateApps(routes) {
		if hasApex[app] {
			continue
		}
		acct := appAccount(routes, accountOf, app)
		sq, err := accountSqid(reg, acct)
		if err != nil {
			log.Printf("domains: account id for %q: %v", acct, err)
			continue
		}
		host := fmt.Sprintf("%s.%s.%s", app, sq, cfg.AppsDomain)
		if byHost[host] {
			continue // already minted — idempotent
		}
		src := firstReadyUpstream(routes, app)
		if src == nil {
			continue // nothing serving to copy an upstream from; next pass
		}
		nr := mintedRoute(host, app, acct, *src)
		if err := reg.Upsert(nr); err != nil {
			log.Printf("domains: mint %s: %v", host, err)
			continue
		}
		log.Printf("domains: minted platform domain %s (upstream %s)", host, src.Host)
		routes = append(routes, nr)
		byHost[host] = true
		hasApex[app] = true
	}

	// --- 3. canary hosts: mint for hostless pointers, remove for retired ----
	canaryChannels := map[string]map[string]bool{} // app -> set of live canary/<name> channels
	for _, key := range keys {
		app, name, ok := canaryPointer(key)
		if !ok {
			continue
		}
		if canaryChannels[app] == nil {
			canaryChannels[app] = map[string]bool{}
		}
		channel := "canary/" + name
		canaryChannels[app][channel] = true
		followed := false
		for _, rt := range routes {
			if rt.App == app && rt.Channel == channel {
				followed = true
				break
			}
		}
		if followed {
			continue
		}
		acct := appAccount(routes, accountOf, app)
		sq, err := accountSqid(reg, acct)
		if err != nil {
			log.Printf("domains: account id for %q: %v", acct, err)
			continue
		}
		src := firstReadyUpstream(routes, app)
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
			log.Printf("domains: canary channel %s for app %s has no host: minting one needs a per-host canary instance (carlos canary), not an alias to stable — skipping", channel, app)
			continue
		}
		host := fmt.Sprintf("%s.%s.%s.%s", name, app, sq, cfg.AppsDomain)
		nr := mintedRoute(host, app, acct, *src)
		nr.Channel = channel
		nr.Canary = true
		if err := reg.Upsert(nr); err != nil {
			log.Printf("domains: mint canary %s: %v", host, err)
			continue
		}
		log.Printf("domains: minted canary domain %s (channel %s)", host, channel)
		routes = append(routes, nr)
		byHost[host] = true
	}
	// Removal: ONLY canary hosts this pass minted, whose pointer is now gone
	// from the bucket. Three conditions, each load-bearing: Platform (a
	// custom route on the same channel is owner property — the flag, not the
	// channel, grants removal authority), Canary (a STATIC app's apex mint
	// legitimately carries a canary channel too, since that's how it finds
	// its tar — removing it on retirement would delete the app's platform
	// domain and re-mint it next pass, forever), and the channel prefix.
	kept := routes[:0]
	for _, rt := range routes {
		if rt.Platform && rt.Canary && strings.HasPrefix(rt.Channel, "canary/") &&
			!canaryChannels[rt.App][rt.Channel] {
			if err := reg.Delete(rt.Host); err != nil {
				log.Printf("domains: remove retired canary route %s: %v", rt.Host, err)
				kept = append(kept, rt) // still there; stamp it honestly below
				continue
			}
			log.Printf("domains: removed retired canary route %s (channel %s)", rt.Host, rt.Channel)
			continue
		}
		kept = append(kept, rt)
	}
	routes = kept

	// --- 4. DNS health --------------------------------------------------------
	if cfg.Resolve != nil {
		edge := map[string]bool{}
		for _, ip := range cfg.EdgeIPs {
			edge[ip] = true
		}
		now := cfg.Now().Unix()
		for _, rt := range routes {
			status := "" // resolver failure is UNKNOWN, never a guess
			if ips, err := cfg.Resolve(rt.Host); err == nil {
				status = "elsewhere"
				for _, ip := range ips {
					if edge[ip] {
						status = "pointing"
						break
					}
				}
			}
			if err := reg.SetDNSStatus(rt.Host, status, now); err != nil {
				log.Printf("domains: stamp dns on %s: %v", rt.Host, err)
			}
		}
	}

	// --- 5. TLS health --------------------------------------------------------
	if cfg.AcmeDir != "" {
		for _, rt := range routes {
			at := certExpiry(filepath.Join(cfg.AcmeDir, rt.Host))
			if err := reg.SetCertExpiresAt(rt.Host, at); err != nil {
				log.Printf("domains: stamp cert expiry on %s: %v", rt.Host, err)
			}
		}
	}
	return nil
}

// manifestApp reports whether key is an account manifest (apps/<app>/
// account.json, exactly one path level deep) and which app it names.
func manifestApp(key string) (string, bool) {
	rest, ok := strings.CutPrefix(key, "apps/")
	if !ok {
		return "", false
	}
	app, ok := strings.CutSuffix(rest, "/account.json")
	if !ok || app == "" || strings.Contains(app, "/") {
		return "", false
	}
	return app, true
}

// canaryPointer reports whether key is a canary channel pointer
// (apps/<app>/channels/canary/<name>.json) and its app + canary name.
func canaryPointer(key string) (app, name string, ok bool) {
	rest, ok := strings.CutPrefix(key, "apps/")
	if !ok {
		return "", "", false
	}
	app, rest, ok = strings.Cut(rest, "/channels/canary/")
	if !ok || app == "" || strings.Contains(app, "/") {
		return "", "", false
	}
	name, ok = strings.CutSuffix(rest, ".json")
	if !ok || name == "" || strings.Contains(name, "/") {
		return "", "", false
	}
	return app, name, true
}

// candidateApps returns the distinct app names eligible for a platform
// domain, in first-seen (host) order: every app — static sites included, a
// shipped static tree deserves an addressable URL as much as an instance
// does — outside the platform-reserved svc/* namespace, with at least one
// route that is NOT itself platform-minted. An app whose only routes are
// minted ones has been removed by its operator, and re-minting from a mint
// would keep a ghost alive forever.
func candidateApps(routes []registry.Route) []string {
	seen := map[string]bool{}
	real := map[string]bool{} // has a non-platform route
	var order []string
	for _, rt := range routes {
		if rt.App == "" || strings.HasPrefix(rt.App, "svc/") {
			continue
		}
		if !seen[rt.App] {
			seen[rt.App] = true
			order = append(order, rt.App)
		}
		if !rt.Platform {
			real[rt.App] = true
		}
	}
	var out []string
	for _, app := range order {
		if real[app] {
			out = append(out, app)
		}
	}
	return out
}

// appAccount is the account an app's domains mint under: the bucket
// manifest's word first, else whatever the app's routes already carry, else
// the built-in ops — a deployment with no console lives entirely there.
func appAccount(routes []registry.Route, accountOf map[string]string, app string) string {
	if a := accountOf[app]; a != "" {
		return a
	}
	for _, rt := range routes {
		if rt.App == app && rt.Account != "" {
			return rt.Account
		}
	}
	return "ops"
}

// accountSqid resolves an account NAME to its frozen sqid by looking it up
// among the accounts the bucket has already materialized. It never creates a
// row: ids belong to the bucket (spec §1). An unknown name is an error, so
// nothing ever mints under a guessed identity.
//
// NOTE (multi-account, task 1 of 8): task 4 replaces name-keyed lookup
// entirely — the app→account linkage becomes the bucket key path, which
// carries the sqid directly.
func accountSqid(reg *registry.Registry, name string) (string, error) {
	accts, err := reg.Accounts()
	if err != nil {
		return "", err
	}
	for _, a := range accts {
		if a.Name == name {
			return a.Sqid, nil
		}
	}
	return "", fmt.Errorf("no account named %q is materialized", name)
}

// firstReadyUpstream picks the deterministic upstream a minted domain
// serves from: the app's first ready route in host order (reg.List's order)
// that has something to copy and is not itself a minted route — minting
// from a mint would be self-reference. "Something to copy" is a proxy
// upstream (Socket or Addr) for instances and services, or — for static
// routes — the release channel, since a static route's backend IS its
// channel pointer, not a socket.
func firstReadyUpstream(routes []registry.Route, app string) *registry.Route {
	for i := range routes {
		rt := &routes[i]
		if rt.App != app || rt.Platform || rt.Status != "ready" {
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
	}
	if src.Kind == "static" {
		rt.Channel = src.Channel
	}
	return rt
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
