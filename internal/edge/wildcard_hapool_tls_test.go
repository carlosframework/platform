package edge

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http/httptest"
	"testing"
	"time"

	"golang.org/x/crypto/acme/autocert"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// TestMemberWithoutDNSServesMirroredAppsWildcard (#1091, branch review): a
// region HA group member has no DNS provider and is never the issuer. With
// the apps domain it must still present the mirrored wildcard for its local
// HA pool route's account parent, a parent outside its static list. Without
// the apps domain (the state before #1091) it presents no such wildcard.
func TestMemberWithoutDNSServesMirroredAppsWildcard(t *testing.T) {
	s := domains.Sqid(2)
	parent := s + "." + haPoolApps
	host := "a." + parent
	for _, tc := range []struct {
		name, apps, static string
		serves             bool
	}{
		{"apps domain", haPoolApps, "wildcard.example.test", true},
		// Most members: no static parent at all, so the apps domain alone
		// must start the manager.
		{"apps domain, no static parent", haPoolApps, "", true},
		{"no apps domain", "", "wildcard.example.test", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wildcardServeOnlyEnv(t)
			t.Setenv("CARLOS_WILDCARD_DOMAINS", tc.static)
			t.Setenv("CARLOS_DEMO_DOMAIN", "")
			t.Setenv("PLATFORM_APPS_DOMAIN", tc.apps)
			reg := openReg(t)
			if err := reg.Upsert(registry.Route{Host: host, Kind: "instance", Socket: "/run/carlos/a.sock", Status: "ready",
				Account: s, App: "a", Pool: "ha", HA: true, Provisioned: true, Hibernate: true}); err != nil {
				t.Fatal(err)
			}
			e, err := New(reg, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(e.probers.Stop)
			e.admission = fleetAdmission{group: true}
			store := release.NewDirStore(t.TempDir())
			e.staticStore = store
			WithIssuerGate(func() (context.Context, bool) { return nil, false })(e)
			if _, ok := e.lookupUpstream(host); !ok {
				t.Fatalf("test bug: %s is not served locally", host)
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
			get := mirror.wrapGetCertificate(offlineManager(t, cache, e.issuerHostPolicy()).TLSConfig().GetCertificate)
			// The control keeps a manager through its static parent, so it
			// differs from the first case only in the apps domain.
			w := newWildcardFromEnv(e, cache)
			if w == nil {
				t.Fatal("want a manager")
			}
			get = wrapGetCertificate(w, get)
			e.OnReload(w.refresh)
			attachWildcardToMirror(mirror, w)
			w.refresh()
			w.pass()
			server := httptest.NewUnstartedServer(e)
			server.TLS = &tls.Config{GetCertificate: get, MinVersion: tls.VersionTLS12}
			server.StartTLS()
			t.Cleanup(server.Close)
			roots := x509.NewCertPool()
			roots.AddCert(cert.Leaf)
			conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", server.Listener.Addr().String(),
				&tls.Config{ServerName: host, RootCAs: roots, MinVersion: tls.VersionTLS12})
			if !tc.serves {
				if err == nil {
					cn := conn.ConnectionState().PeerCertificates[0].Subject.CommonName
					conn.Close()
					if cn == "*."+parent {
						t.Fatalf("without the apps domain the member presented %q", cn)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("member without DNS must serve the mirrored wildcard for %s: %v", host, err)
			}
			defer conn.Close()
			leaf := conn.ConnectionState().PeerCertificates[0]
			if leaf.Subject.CommonName != "*."+parent || len(leaf.DNSNames) == 0 || leaf.DNSNames[0] != "*."+parent {
				t.Fatalf("peer CN %q SAN %v; want the wildcard *.%s", leaf.Subject.CommonName, leaf.DNSNames, parent)
			}
		})
	}
}
