package edge

import (
	"context"
	"crypto/tls"
	"net/http"
	"testing"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// #1293, end to end: the home box publishes a pre-issued alias before its
// DNS points here, marked dns_pointing false. A client whose DNS already
// lands on ANOTHER edge gets the pre-issued certificate there and the home
// app's answer through the backhaul, instead of 503 "Almost ready".
func TestBackhaulE2ERelaysAnAliasNotPointingYet(t *testing.T) {
	const alias = "billing.prepoint.test"
	s := newBackhaulSceneWith(t, backhaulSceneExtra{
		certs:       []string{alias},
		homeEntries: map[string]string{alias: `{"role":"home","alias":true,"target_host":"` + e2eHomedHost + `","dns_pointing":false}`},
	})
	// The home box serves the alias itself: its registry holds the row the
	// claim pass derives (whatever DNS says), so its edge maps the name.
	if err := s.a.reg.UpsertAlias(registry.RouteAlias{Alias: alias, Host: e2eHomedHost, Account: "acct", App: "app"}); err != nil {
		t.Fatal(err)
	}
	s.a.restart(t)
	s.converge(t)

	if s.b.edge.Allowed(alias) {
		t.Fatal("test bug: the sending edge must not hold the alias itself")
	}
	resp, body := s.get(t, s.b, "https://"+alias+"/", nil, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 through the home edge (body %q)", resp.StatusCode, body)
	}
	if got := resp.TLS.PeerCertificates[0]; !got.Equal(s.leaf[alias]) {
		t.Fatalf("the sending edge served %q, want the pre-issued certificate", got.Subject.CommonName)
	}
	if seen := e2eParseApp(t, body); seen.marker != e2eHomeMarker {
		t.Fatalf("marker = %q, want the home edge's app", seen.marker)
	}
}

// #1293 on the issuer, through the composed handshake chain (mirror over
// autocert, as RunWithActivatorReady builds it): a remote alias published
// only as not pointing is served from the mirror, and no hello (ECDSA,
// RSA-only, or one for a name with no certificate at all) reaches the CA or
// makes autocert load the entry.
func TestIssuerServesButNeverOrdersAnAliasNotPointingYet(t *testing.T) {
	e2eQuietLogs(t)
	const alias, bare = "billing.prepoint.test", "bare.prepoint.test"
	store := release.NewDirStore(t.TempDir())
	ca := newE2ECA(t)
	ca.publish(t, store, alias)
	putJSON(t, store, "control/edges/betty.json", `{"v":1,"box":"betty","eip":"2.2.2.2","hosts":{
		"app.acct.apps.test":{"role":"home","platform":true},
		"`+alias+`":{"role":"home","alias":true,"target_host":"app.acct.apps.test","dns_pointing":false},
		"`+bare+`":{"role":"home","alias":true,"target_host":"app.acct.apps.test","dns_pointing":false}}}`)

	e := testIssuerEdge("mine.example.com")
	e.staticStore = store
	e.issuer = func() (context.Context, bool) { return context.Background(), true }
	homes := newHomeMap(store, "annie")
	refreshHomeMap(t, homes)
	e.homes.Store(homes)

	local := newCountingCache(t)
	mirror := newCertMirror(store, local)
	issuing := true
	mirror.gated = func() bool { return !issuing }
	if err := mirror.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	fake := newFakeACME(t)
	mgr := &autocert.Manager{Prompt: autocert.AcceptTOS, Cache: local, HostPolicy: e.issuerHostPolicy(),
		Client: &acme.Client{DirectoryURL: fake.directoryURL()}}
	chain := mirror.wrapGetCertificate(mgr.GetCertificate)

	before := local.count(alias)
	if c, err := chain(ecdsaHello(alias)); err != nil || c == nil || c.Leaf.VerifyHostname(alias) != nil {
		t.Fatalf("ECDSA hello for %s: cert %v, err %v; want the mirrored certificate", alias, c != nil, err)
	}
	rsaOnly := &tls.ClientHelloInfo{ServerName: alias, CipherSuites: []uint16{tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256},
		SignatureSchemes: []tls.SignatureScheme{tls.PKCS1WithSHA256}}
	_, _ = chain(rsaOnly)
	if _, err := chain(ecdsaHello(bare)); err == nil {
		t.Fatalf("a name with no certificate anywhere completed a handshake")
	}
	if accounts, orders := fake.counts(); accounts+orders != 0 {
		t.Fatalf("the CA saw %d accounts and %d orders; a not-pointing alias must never reach it", accounts, orders)
	}
	// The mirror's last-resort local read may look; autocert's own load (the
	// one that arms a renewal timer) must not. autocert reads the entry under
	// the bare name before anything else, so any autocert load shows here as
	// more reads than the mirror's own fallback makes.
	if got := local.count(alias) - before; got > 0 {
		t.Fatalf("the local cache entry for %s was read %d time(s); the mirror's snapshot should have answered", alias, got)
	}
}
