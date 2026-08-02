package domains_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

var ctx = context.Background()

func dirStore(t *testing.T) *release.DirStore {
	t.Helper()
	return release.NewDirStore(t.TempDir())
}

func regWith(t *testing.T, routes ...registry.Route) *registry.Registry {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, rt := range routes {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	return reg
}

// manifest writes the console-shaped account manifest for app.
func manifest(t *testing.T, s release.Store, app, account, owner string) {
	t.Helper()
	body := []byte(`{"account":"` + account + `","owner":"` + owner + `"}`)
	if _, err := s.Put(ctx, "apps/"+app+"/account.json", body, ""); err != nil {
		t.Fatal(err)
	}
}

// cfg is the standard reconcile config: apps domain set, a fake resolver
// saying every host points at the edge, DNS/TLS seams otherwise defaulted.
func cfg(t *testing.T) domains.Config {
	t.Helper()
	return domains.Config{
		AppsDomain: "oncarlos.test",
		EdgeIPs:    []string{"203.0.113.7"},
		Resolve:    func(host string) ([]string, error) { return []string{"203.0.113.7"}, nil },
		Now:        func() time.Time { return time.Unix(1754000000, 0) },
	}
}

func mustGet(t *testing.T, reg *registry.Registry, host string) *registry.Route {
	t.Helper()
	rt, err := reg.Get(host)
	if err != nil {
		t.Fatal(err)
	}
	if rt == nil {
		t.Fatalf("route %s missing", host)
	}
	return rt
}

func routeCount(t *testing.T, reg *registry.Registry) int {
	t.Helper()
	routes, err := reg.List()
	if err != nil {
		t.Fatal(err)
	}
	return len(routes)
}

func TestReconcileMintsPlatformDomainUnderOps(t *testing.T) {
	s, reg := dirStore(t), regWith(t, registry.Route{Host: "kass.training", Kind: "instance",
		App: "kass", Status: "ready", Addr: "127.0.0.1:9000"})
	if err := domains.Reconcile(ctx, s, reg, cfg(t)); err != nil {
		t.Fatal(err)
	}
	// No manifest anywhere: the app lives under the built-in ops account
	// (id 1, Sqid "bab" — frozen).
	got := mustGet(t, reg, "kass.bab.oncarlos.test")
	if !got.Platform || got.Addr != "127.0.0.1:9000" || got.Account != "ops" || got.App != "kass" {
		t.Errorf("minted route = %+v", got)
	}
	n := routeCount(t, reg)
	if err := domains.Reconcile(ctx, s, reg, cfg(t)); err != nil {
		t.Fatal(err)
	}
	if routeCount(t, reg) != n {
		t.Errorf("second Reconcile changed the route count: %d -> %d", n, routeCount(t, reg))
	}
}

// The registry no longer invents account ids (multi-account spec §1: the
// bucket assigns, the registry materializes), so a manifest naming an account
// the bucket has never described mints NOTHING — a guessed sqid would be a
// platform domain nobody can ever reproduce after a rebuild. The source route
// is still stamped with what the manifest says.
//
// NOTE (task 1 of 8): task 4 replaces name-keyed manifests entirely with
// accounts/<sqid>/account.json + key-path linkage; this test goes with them.
func TestReconcileWillNotMintUnderAnUnmaterializedAccount(t *testing.T) {
	s, reg := dirStore(t), regWith(t, registry.Route{Host: "kass.training", Kind: "instance",
		App: "kass", Status: "ready", Addr: "127.0.0.1:9000"})
	manifest(t, s, "kass", "paul", "paul@keymail.dev")
	if err := domains.Reconcile(ctx, s, reg, cfg(t)); err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"kass.bab.oncarlos.test", "kass.bac.oncarlos.test"} {
		if rt, err := reg.Get(host); err != nil || rt != nil {
			t.Errorf("minted %s under a guessed identity: %+v %v", host, rt, err)
		}
	}
	if src := mustGet(t, reg, "kass.training"); src.Account != "paul" {
		t.Errorf("source route account not stamped from manifest: %+v", src)
	}
}

// A static app deserves an addressable URL as much as an instance does
// (platform-site is exactly that case). Its minted route must carry
// Kind=static AND the source route's Channel — the static handler resolves
// that channel pointer to find the tar, so a channel-less static route has
// nothing to serve.
func TestReconcileMintsStaticAppWithChannel(t *testing.T) {
	s, reg := dirStore(t), regWith(t, registry.Route{Host: "carlosframework.com", Kind: "static",
		App: "platform-site", Status: "ready", Channel: "stable"})
	if err := domains.Reconcile(ctx, s, reg, cfg(t)); err != nil {
		t.Fatal(err)
	}
	got := mustGet(t, reg, "platform-site.bab.oncarlos.test")
	if !got.Platform || got.Kind != "static" || got.Channel != "stable" || got.Account != "ops" {
		t.Errorf("minted static route = %+v, want platform static on channel stable", got)
	}
	// Idempotence with the channel copy in place: the minted route now
	// follows "stable" itself, which must not confuse a second pass into
	// minting again (nor into treating it as a canary follower).
	n := routeCount(t, reg)
	if err := domains.Reconcile(ctx, s, reg, cfg(t)); err != nil {
		t.Fatal(err)
	}
	if routeCount(t, reg) != n {
		t.Errorf("second Reconcile changed the route count: %d -> %d", n, routeCount(t, reg))
	}
	if got := mustGet(t, reg, "platform-site.bab.oncarlos.test"); got.Channel != "stable" {
		t.Errorf("second pass lost the minted route's channel: %+v", got)
	}
}

// A static app riding a canary channel mints an apex route ON that channel
// (it must, to serve anything) — and that route must NOT be swept away as a
// "retired canary follower" when the channel goes: only genuinely
// canary-minted hosts are removal candidates.
func TestReconcileKeepsStaticApexOnRetiredCanaryChannel(t *testing.T) {
	s, reg := dirStore(t), regWith(t,
		registry.Route{Host: "site.custom", Kind: "static", App: "site",
			Status: "ready", Channel: "canary/x"},
		registry.Route{Host: "site.bab.oncarlos.test", Kind: "static", App: "site",
			Status: "ready", Channel: "canary/x", Platform: true},
	)
	// No canary/x pointer exists in the bucket at all (retired).
	if err := domains.Reconcile(ctx, s, reg, cfg(t)); err != nil {
		t.Fatal(err)
	}
	mustGet(t, reg, "site.bab.oncarlos.test") // the apex mint survives
}

// Canary hosts are minted for STATIC apps only, where the copied channel
// genuinely is the backend (the static handler resolves the pointer to find
// the tar). See TestReconcileSkipsCanaryMintForInstanceApps for the other
// half of that rule and why it exists.
func TestReconcileMintsCanaryHost(t *testing.T) {
	s, reg := dirStore(t), regWith(t, registry.Route{Host: "kass.training", Kind: "static",
		App: "kass", Status: "ready", Channel: "stable"})
	// The pointer's existence is what reconcile reads — content is not its
	// business (the edge verifies signatures when serving).
	if _, err := s.Put(ctx, "apps/kass/channels/canary/pricing.json", []byte("{}"), ""); err != nil {
		t.Fatal(err)
	}
	if err := domains.Reconcile(ctx, s, reg, cfg(t)); err != nil {
		t.Fatal(err)
	}
	got := mustGet(t, reg, "pricing.kass.bab.oncarlos.test")
	if !got.Platform || got.Channel != "canary/pricing" || got.Kind != "static" || !got.Canary {
		t.Errorf("minted canary route = %+v", got)
	}
	// A followed canary never doubles up: the minted route follows the
	// channel now, so a second pass mints nothing new.
	n := routeCount(t, reg)
	if err := domains.Reconcile(ctx, s, reg, cfg(t)); err != nil {
		t.Fatal(err)
	}
	if routeCount(t, reg) != n {
		t.Errorf("second Reconcile changed the route count: %d -> %d", n, routeCount(t, reg))
	}
}

// An instance app's canary host would be a LIE: a minted route can only
// copy an existing upstream, and the only upstream available is the app's
// stable process — so the "canary" URL would proxy straight to stable while
// the console labeled it with the canary's version. Nothing here spawns a
// per-host canary instance; that gap belongs to the not-yet-built `carlos
// canary`. Minting nothing is the honest answer until then.
func TestReconcileSkipsCanaryMintForInstanceApps(t *testing.T) {
	s, reg := dirStore(t), regWith(t, registry.Route{Host: "kass.training", Kind: "instance",
		App: "kass", Status: "ready", Addr: "127.0.0.1:9000"})
	if _, err := s.Put(ctx, "apps/kass/channels/canary/pricing.json", []byte("{}"), ""); err != nil {
		t.Fatal(err)
	}
	if err := domains.Reconcile(ctx, s, reg, cfg(t)); err != nil {
		t.Fatal(err)
	}
	if rt, err := reg.Get("pricing.kass.bab.oncarlos.test"); err != nil || rt != nil {
		t.Errorf("minted a canary host for an instance app: %+v %v — it would serve stable, not the canary", rt, err)
	}
	// The app's ordinary apex still mints: only the canary host is withheld.
	mustGet(t, reg, "kass.bab.oncarlos.test")
}

// An account change (or any hand-edited account column) must never leave an
// app with two live apex domains: minting is additive — the pass never
// removes an apex — so the guard is "already has one", not "has the
// account-correct one".
func TestReconcileNeverMintsASecondApex(t *testing.T) {
	s, reg := dirStore(t), regWith(t,
		registry.Route{Host: "kass.training", Kind: "instance", App: "kass",
			Status: "ready", Addr: "127.0.0.1:9000"},
		registry.Route{Host: "kass.bab.oncarlos.test", Kind: "instance", App: "kass",
			Status: "ready", Addr: "127.0.0.1:9000", Platform: true, Account: "ops"},
	)
	// The app moves to paul's account (id 2, sqid "bac").
	manifest(t, s, "kass", "paul", "paul@keymail.dev")
	if err := domains.Reconcile(ctx, s, reg, cfg(t)); err != nil {
		t.Fatal(err)
	}
	if rt, err := reg.Get("kass.bac.oncarlos.test"); err != nil || rt != nil {
		t.Errorf("minted a second apex %+v %v — one app, one platform apex", rt, err)
	}
	mustGet(t, reg, "kass.bab.oncarlos.test") // the existing apex stays live
}

func TestReconcileRemovesRetiredCanaryHostOnly(t *testing.T) {
	// The canary/old pointer is GONE from the bucket; its platform-minted
	// follower must be removed, but the custom route following the same
	// channel is owner property — reconciliation never touches it.
	s, reg := dirStore(t), regWith(t,
		registry.Route{Host: "kass.training", Kind: "instance", App: "kass",
			Status: "ready", Addr: "127.0.0.1:9000"},
		registry.Route{Host: "old.kass.bab.oncarlos.test", Kind: "instance", App: "kass",
			Status: "ready", Addr: "127.0.0.1:9000", Channel: "canary/old", Platform: true, Canary: true},
		registry.Route{Host: "rc.kass.training", Kind: "instance", App: "kass",
			Status: "ready", Addr: "127.0.0.1:9000", Channel: "canary/old"},
	)
	if err := domains.Reconcile(ctx, s, reg, cfg(t)); err != nil {
		t.Fatal(err)
	}
	if rt, err := reg.Get("old.kass.bab.oncarlos.test"); err != nil || rt != nil {
		t.Errorf("retired canary's platform route still present: %+v %v", rt, err)
	}
	mustGet(t, reg, "rc.kass.training") // the custom follower survives
}

func TestReconcileNeverTouchesCustomDomains(t *testing.T) {
	// A custom route whose app is dead (nothing ready, nothing shipped):
	// reconciliation must leave it exactly alone — and mint nothing, since
	// there is no ready upstream to copy.
	s, reg := dirStore(t), regWith(t, registry.Route{Host: "kass.training", Kind: "instance",
		App: "kass", Status: "failed", Addr: "127.0.0.1:9000"})
	if err := domains.Reconcile(ctx, s, reg, cfg(t)); err != nil {
		t.Fatal(err)
	}
	mustGet(t, reg, "kass.training")
	if rt, err := reg.Get("kass.bab.oncarlos.test"); err != nil || rt != nil {
		t.Errorf("minted a platform route with no ready upstream: %+v %v", rt, err)
	}
}

func TestReconcileStampsDNS(t *testing.T) {
	s, reg := dirStore(t), regWith(t,
		registry.Route{Host: "points.test", Kind: "static", Status: "ready"},
		registry.Route{Host: "elsewhere.test", Kind: "static", Status: "ready"},
		registry.Route{Host: "broken.test", Kind: "static", Status: "ready"},
	)
	c := cfg(t)
	c.Resolve = func(host string) ([]string, error) {
		switch host {
		case "points.test":
			return []string{"198.51.100.9", "203.0.113.7"}, nil // edge IP among others
		case "elsewhere.test":
			return []string{"198.51.100.9"}, nil
		default:
			return nil, errors.New("NXDOMAIN or worse")
		}
	}
	if err := domains.Reconcile(ctx, s, reg, c); err != nil {
		t.Fatal(err)
	}
	now := c.Now().Unix()
	for host, want := range map[string]string{
		"points.test":    "pointing",
		"elsewhere.test": "elsewhere",
		"broken.test":    "", // resolver failure is UNKNOWN, never a guess
	} {
		got := mustGet(t, reg, host)
		if got.DNSStatus != want {
			t.Errorf("%s dns_status = %q, want %q", host, got.DNSStatus, want)
		}
		if got.DNSCheckedAt != now {
			t.Errorf("%s dns_checked_at = %d, want %d", host, got.DNSCheckedAt, now)
		}
	}
}

// writeCertBundle writes what autocert's cachePut writes under DirCache key
// <host>: the private key PEM block first, then the CERTIFICATE chain — so
// the parser is exercised on skipping the key block.
func writeCertBundle(t *testing.T, dir, host string, notAfter time.Time) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: host},
		DNSNames:     []string{host},
		NotBefore:    notAfter.Add(-24 * time.Hour),
		NotAfter:     notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := pem.Encode(&buf, &pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}); err != nil {
		t.Fatal(err)
	}
	if err := pem.Encode(&buf, &pem.Block{Type: "CERTIFICATE", Bytes: der}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, host), buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReconcileStampsCertExpiry(t *testing.T) {
	s, reg := dirStore(t), regWith(t,
		registry.Route{Host: "kass.training", Kind: "instance", App: "kass",
			Status: "ready", Addr: "127.0.0.1:9000"},
		registry.Route{Host: "junk.test", Kind: "static", Status: "ready"},
	)
	acmeDir := t.TempDir()
	notAfter := time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC)
	writeCertBundle(t, acmeDir, "kass.training", notAfter)
	// An unparseable cache entry is unknown, same as absent — never a crash,
	// never a guess.
	if err := os.WriteFile(filepath.Join(acmeDir, "junk.test"), []byte("not pem at all"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := cfg(t)
	c.AcmeDir = acmeDir
	if err := domains.Reconcile(ctx, s, reg, c); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, reg, "kass.training"); got.CertExpiresAt != notAfter.Unix() {
		t.Errorf("kass.training cert_expires_at = %d, want %d", got.CertExpiresAt, notAfter.Unix())
	}
	if got := mustGet(t, reg, "junk.test"); got.CertExpiresAt != 0 {
		t.Errorf("junk.test cert_expires_at = %d, want 0 (unparseable = unknown)", got.CertExpiresAt)
	}
	// The freshly minted platform route has no cached cert yet: 0.
	if got := mustGet(t, reg, "kass.bab.oncarlos.test"); got.CertExpiresAt != 0 {
		t.Errorf("minted route cert_expires_at = %d, want 0 (absent = unknown)", got.CertExpiresAt)
	}
}

func TestReconcileInertWithoutAppsDomain(t *testing.T) {
	s, reg := dirStore(t), regWith(t, registry.Route{Host: "kass.training", Kind: "instance",
		App: "kass", Status: "ready", Addr: "127.0.0.1:9000"})
	manifest(t, s, "kass", "paul", "paul@keymail.dev") // present but must not be read
	before, err := reg.List()
	if err != nil {
		t.Fatal(err)
	}
	c := cfg(t)
	c.AppsDomain = ""
	if err := domains.Reconcile(ctx, s, reg, c); err != nil {
		t.Fatal(err)
	}
	after, err := reg.List()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Errorf("unconfigured Reconcile changed the registry:\nbefore %+v\nafter  %+v", before, after)
	}
	if accts, _ := reg.Accounts(); len(accts) != 1 {
		t.Errorf("unconfigured Reconcile materialized accounts: %+v (want only ops)", accts)
	}
}

func TestReconcileSkipsMalformedManifest(t *testing.T) {
	s, reg := dirStore(t), regWith(t, registry.Route{Host: "kass.training", Kind: "instance",
		App: "kass", Status: "ready", Addr: "127.0.0.1:9000"})
	if _, err := s.Put(ctx, "apps/bad/account.json", []byte("{not json"), ""); err != nil {
		t.Fatal(err)
	}
	manifest(t, s, "kass", "paul", "paul@keymail.dev")
	if err := domains.Reconcile(ctx, s, reg, cfg(t)); err != nil {
		t.Fatalf("one bad manifest must not fail the pass: %v", err)
	}
	if src := mustGet(t, reg, "kass.training"); src.Account != "paul" {
		t.Errorf("good manifest not processed after the bad one: %+v", src)
	}
}
