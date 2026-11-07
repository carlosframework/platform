package edge

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"log"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/acme/autocert"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

func wildcardServeOnlyEnv(t *testing.T) {
	t.Helper()
	t.Setenv("CARLOS_WILDCARD_DOMAINS", "wildcard.example.test")
	t.Setenv("PLATFORM_APPS_DOMAIN", "")
	t.Setenv("CARLOS_DNS_PROVIDER", "")
	t.Setenv("CARLOS_DNSIMPLE_TOKEN", "")
	t.Setenv("CARLOS_ACME_DELEGATION_ZONE", "")
	t.Setenv("CARLOS_STEERING_ZONE_ID", "")
}

func TestWildcardNonIssuerWithoutDNSServesMirroredTLS(t *testing.T) {
	wildcardServeOnlyEnv(t)
	const parent = "wildcard.example.test"
	const host = "x." + parent
	store := release.NewDirStore(t.TempDir())
	rec := provision.Record{Schema: 1, Host: host, Slug: "x", App: "shop", Account: release.OpsAccount, Channel: "stable", Region: "uk", Pool: "ha", HA: true}
	if err := provision.PutManifest(t.Context(), store, rec.Account, rec.App, provision.Manifest{Schema: 1, App: rec.App, Domain: parent}); err != nil {
		t.Fatal(err)
	}
	if err := provision.CreateRecord(t.Context(), store, rec); err != nil {
		t.Fatal(err)
	}
	view := provision.NewRecordView(store, release.NewChangeWatch(store))
	if err := view.Rebuild(t.Context()); err != nil {
		t.Fatal(err)
	}
	routes, err := view.Snapshot().HAIngressRoutes("uk")
	if err != nil {
		t.Fatal(err)
	}
	route, ok := routes[host]
	if !ok {
		t.Fatal("record view did not produce the host route")
	}
	route.Hibernate = true
	route.Socket = "/run/carlos/" + host + ".sock"
	reg := openReg(t)
	if err := reg.Upsert(route); err != nil {
		t.Fatal(err)
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	e.staticStore = store
	WithIssuerGate(func() (context.Context, bool) { return nil, false })(e)
	if !e.Allowed(host) {
		t.Fatal("edge must admit the provisioned host")
	}
	local := autocert.DirCache(t.TempDir())
	cache := e.armCertIssuance(local)
	mirror := e.newCertMirror(local)
	cert, key := selfSignedWildcard(t, parent, time.Now().Add(60*24*time.Hour))
	raw, err := encodeWildcardPEM(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	putBucket(t, store, wildcardPEMKey(parent), raw)
	if err := mirror.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := local.Get(t.Context(), wildcardPEMKey(parent)); err != nil {
		t.Fatalf("mirror did not populate the local wildcard cache: %v", err)
	}
	get := mirror.wrapGetCertificate(offlineManager(t, cache, e.issuerHostPolicy()).TLSConfig().GetCertificate)
	if w := newWildcardFromEnv(e, cache); w != nil {
		get = wrapGetCertificate(w, get)
		e.OnReload(w.refresh)
		attachWildcardToMirror(mirror, w)
		w.refresh()
		w.pass()
	}
	server := httptest.NewUnstartedServer(e)
	server.TLS = &tls.Config{GetCertificate: get, MinVersion: tls.VersionTLS12}
	server.StartTLS()
	t.Cleanup(server.Close)
	roots := x509.NewCertPool()
	roots.AddCert(cert.Leaf)
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", server.Listener.Addr().String(), &tls.Config{ServerName: host, RootCAs: roots, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatalf("non-issuer without DNS must serve the mirrored wildcard for %s: %v", host, err)
	}
	defer conn.Close()
	if got := conn.ConnectionState().PeerCertificates[0].Subject.CommonName; got != "*."+parent {
		t.Fatalf("peer CN = %q, want %q", got, "*."+parent)
	}
}

func TestWildcardWithoutDNSNeverOrders(t *testing.T) {
	for _, held := range []bool{false, true} {
		name := "non-issuer"
		if held {
			name = "issuer"
		}
		t.Run(name, func(t *testing.T) {
			ca, requests := countingCA(t)
			cache := autocert.DirCache(t.TempDir())
			w := newWildcardManager([]string{"a.example.test", "b.example.test"}, "", func() []string { return nil }, nil, "", cache, nil)
			w.directory = ca.URL
			w.issuer = func() (context.Context, bool) { return context.Background(), held }
			w.refresh()
			var logs bytes.Buffer
			old := log.Writer()
			log.SetOutput(&logs)
			defer log.SetOutput(old)
			now := time.Now()
			clock := func() time.Time { return now }
			for i := 0; i < 3; i++ {
				if delay := w.passWithClock(clock); delay != time.Hour {
					t.Errorf("pass delay = %s, want 1h", delay)
				}
			}
			if n := requests.Load(); n != 0 {
				t.Errorf("CA received %d requests without a DNS provider", n)
			}
			if _, err := cache.Get(t.Context(), wildcardAccountKeyName); !errors.Is(err, autocert.ErrCacheMiss) {
				t.Errorf("obtain touched the ACME account key: %v", err)
			}
			for _, p := range w.currentParents() {
				if w.backingOff(p, time.Now()) {
					t.Errorf("stand-down armed the order failure backoff for %s", p)
				}
			}
			want := "no DNS provider"
			if held {
				want = "holds the issuer lease but cannot renew wildcards"
			}
			if got := strings.Count(logs.String(), want); got != 1 {
				t.Errorf("stand-down diagnostic count = %d, want 1 across parents and passes: %s", got, logs.String())
			}
			now = now.Add(time.Hour - time.Nanosecond)
			w.passWithClock(clock)
			if got := strings.Count(logs.String(), want); got != 1 {
				t.Errorf("stand-down repeated before the hourly window: %s", logs.String())
			}
			now = now.Add(time.Nanosecond)
			w.passWithClock(clock)
			if got := strings.Count(logs.String(), want); got != 2 {
				t.Errorf("stand-down diagnostic count = %d, want 2 after one hour: %s", got, logs.String())
			}
		})
	}
}

func TestWildcardUngatedWithoutDNSStaysOff(t *testing.T) {
	wildcardServeOnlyEnv(t)
	for _, noStore := range []bool{false, true} {
		e, err := New(openReg(t), nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(e.probers.Stop)
		cache := autocert.Cache(autocert.DirCache(t.TempDir()))
		if noStore {
			WithIssuerGate(func() (context.Context, bool) { return nil, false })(e)
			cache = e.armCertIssuance(cache)
		}
		if w := newWildcardFromEnv(e, cache); w != nil {
			t.Fatalf("ungated edge built a wildcard manager without DNS (no store: %v)", noStore)
		}
	}
}

func TestDevboxWithoutDNSStillRefuses(t *testing.T) {
	wildcardServeOnlyEnv(t)
	t.Setenv("CARLOS_CERT_CACHE", "")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	err := ServeDevbox(ctx, DevboxConfig{Registry: openReg(t), ListenAddr: "127.0.0.1:0", CertDir: t.TempDir(), SpoolRoot: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "devbox mode needs CARLOS_DNS_PROVIDER and its credential") || ctx.Err() != nil {
		t.Fatalf("devbox without DNS = %v (context %v), want immediate provider refusal", err, ctx.Err())
	}
}
