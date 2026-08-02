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
		if _, err := reg.EnsureAccount(m.Account); err != nil {
			log.Printf("domains: ensure account %q: %v", m.Account, err)
			continue
		}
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
	for _, rt := range routes {
		byHost[rt.Host] = true
	}
	for _, app := range candidateApps(routes) {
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
	// Removal: ONLY platform-minted followers of a canary channel whose
	// pointer is gone. A custom route on the same channel is untouched — the
	// platform flag, not the channel, is what grants removal authority.
	kept := routes[:0]
	for _, rt := range routes {
		if rt.Platform && strings.HasPrefix(rt.Channel, "canary/") && !canaryChannels[rt.App][rt.Channel] {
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
// domain, in first-seen (host) order: non-static, non-service-namespace
// (svc/*) apps with at least one route that is NOT itself platform-minted —
// an app whose only routes are minted ones has been removed by its operator,
// and re-minting from a mint would keep a ghost alive forever.
func candidateApps(routes []registry.Route) []string {
	seen := map[string]bool{}
	real := map[string]bool{} // has a non-platform route
	var order []string
	for _, rt := range routes {
		if rt.App == "" || rt.Kind == "static" || strings.HasPrefix(rt.App, "svc/") {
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

// accountSqid resolves an account name to its frozen sqid, creating the
// account row if needed (idempotent — the row is the sqid's anchor).
func accountSqid(reg *registry.Registry, name string) (string, error) {
	id, err := reg.EnsureAccount(name)
	if err != nil {
		return "", err
	}
	return Sqid(id), nil
}

// firstReadyUpstream picks the deterministic upstream a minted domain
// proxies to: the app's first ready route in host order (reg.List's order)
// that actually carries an upstream to copy (Socket or Addr) and is not
// itself a minted route — minting from a mint would be self-reference.
func firstReadyUpstream(routes []registry.Route, app string) *registry.Route {
	for i := range routes {
		rt := &routes[i]
		if rt.App == app && !rt.Platform && rt.Status == "ready" &&
			(rt.Socket != "" || rt.Addr != "") {
			return rt
		}
	}
	return nil
}

// mintedRoute is the platform route shape: same upstream trio
// (Socket/Addr/Backing) and Kind as the source, ready (the upstream is —
// that's how it was chosen), platform-flagged, account-stamped. Channel is
// deliberately NOT copied for the apex domain: the platform domain is an
// address for the app's primary backend, not a release-channel follower —
// and a copied canary channel would make the apex route removable when that
// canary retires.
func mintedRoute(host, app, account string, src registry.Route) registry.Route {
	return registry.Route{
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
