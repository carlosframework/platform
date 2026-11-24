package host

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// writeCertEntry writes an autocert-format entry (key block, then the leaf)
// for names into acmeDir under file, valid until notAfter; withKey false
// writes the certificate alone.
func writeCertEntry(t *testing.T, acmeDir, file string, names []string, notAfter time.Time, withKey bool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: names[0]}, DNSNames: names,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: notAfter}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if withKey {
		kder, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		_ = pem.Encode(&buf, &pem.Block{Type: "EC PRIVATE KEY", Bytes: kder})
	}
	_ = pem.Encode(&buf, &pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.MkdirAll(acmeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(acmeDir, file), buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

// #1293: an alias the operator has authorized for DNS-01 (CARLOS_DNS01_ZONES
// and CARLOS_DNS01_ACCOUNTS) that already holds a current certificate is
// published before its DNS points here, marked dns_pointing false, so every
// edge relays it to this box from the moment DNS switches. Everything else
// keeps waiting for the "pointing" stamp.
func TestEdgesFilePublishesPreIssuedAliasesBeforeDNS(t *testing.T) {
	withheldAliasSaid = sync.Map{}
	t.Setenv("PLATFORM_APPS_DOMAIN", "apps.test")
	t.Setenv("CARLOS_DNS01_ZONES", "example.com")
	t.Setenv("CARLOS_DNS01_ACCOUNTS", "acct")
	s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	if err := reg.Upsert(registry.Route{Host: "app.acct.apps.test", Kind: "service", Addr: "10.0.0.1:3000", Status: "ready", Platform: true}); err != nil {
		t.Fatal(err)
	}
	acme := filepath.Join(t.TempDir(), "acme")
	now := time.Now()
	future, past := now.Add(80*24*time.Hour), now.Add(-time.Minute)
	const (
		good = iota
		none
		expired
		wrongName
		certOnly
		symlink
	)
	for _, a := range []struct {
		alias, account, status string
		cert                   int
	}{
		{"billing.example.com", "acct", "elsewhere", good},        // the case: published, not pointing
		{"fresh.example.com", "acct", "", good},                   // no DNS record yet: same
		{"live.example.com", "acct", "pointing", good},            // pointing: published as before
		{"nocert.example.com", "acct", "elsewhere", none},         // no certificate yet
		{"expired.example.com", "acct", "elsewhere", expired},     // certificate expired
		{"wrongname.example.com", "acct", "elsewhere", wrongName}, // a file that names another host
		{"certonly.example.com", "acct", "elsewhere", certOnly},   // no private key
		{"link.example.com", "acct", "elsewhere", symlink},        // a symlink is not followed
		{"other.example.com", "zzz", "elsewhere", good},           // an account the operator did not name
		{"outside.example.org", "acct", "elsewhere", good},        // outside the zones
		{"badexample.com", "acct", "elsewhere", good},             // a suffix, not a subdomain
	} {
		if err := reg.UpsertAlias(registry.RouteAlias{Alias: a.alias, Host: "app.acct.apps.test", Account: a.account, App: "app", DNSStatus: a.status}); err != nil {
			t.Fatal(err)
		}
		switch a.cert {
		case good:
			writeCertEntry(t, acme, a.alias, []string{a.alias}, future, true)
		case expired:
			writeCertEntry(t, acme, a.alias, []string{a.alias}, past, true)
		case wrongName:
			writeCertEntry(t, acme, a.alias, []string{"someone.example.net"}, future, true)
		case certOnly:
			writeCertEntry(t, acme, a.alias, []string{a.alias}, future, false)
		case symlink:
			writeCertEntry(t, acme, "real-"+a.alias, []string{a.alias}, future, true)
			if err := os.Symlink(filepath.Join(acme, "real-"+a.alias), filepath.Join(acme, a.alias)); err != nil {
				t.Fatal(err)
			}
		}
	}
	type hostView struct {
		Role        string `json:"role"`
		Alias       bool   `json:"alias"`
		TargetHost  string `json:"target_host"`
		DNSPointing *bool  `json:"dns_pointing"`
	}
	publish := func() map[string]hostView {
		t.Helper()
		var last []byte
		if err := edgesFilePass(context.Background(), s, reg, edgesFile{Box: "annie", AcmeDir: acme}, "1.2.3.4", &last); err != nil {
			t.Fatal(err)
		}
		body, _, err := s.Get(context.Background(), "control/edges/annie.json")
		if err != nil {
			t.Fatal(err)
		}
		var f struct {
			Hosts map[string]hostView `json:"hosts"`
		}
		if err := json.Unmarshal(body, &f); err != nil {
			t.Fatal(err)
		}
		return f.Hosts
	}
	hosts := publish()
	for _, name := range []string{"billing.example.com", "fresh.example.com"} {
		h, ok := hosts[name]
		if !ok || h.Role != "home" || !h.Alias || h.DNSPointing == nil || *h.DNSPointing {
			t.Errorf("%s = %+v (published %v); want home, alias, dns_pointing false", name, h, ok)
		}
	}
	if h := hosts["live.example.com"]; h.DNSPointing == nil || !*h.DNSPointing {
		t.Errorf("live.example.com = %+v; want dns_pointing true", h)
	}
	for _, absent := range []string{"nocert.example.com", "expired.example.com", "wrongname.example.com", "certonly.example.com", "link.example.com", "other.example.com", "outside.example.org", "badexample.com"} {
		if _, ok := hosts[absent]; ok {
			t.Errorf("%s must not be published before it points here", absent)
		}
	}

	// The certificate going away takes the name back out on the next pass.
	if err := os.Remove(filepath.Join(acme, "billing.example.com")); err != nil {
		t.Fatal(err)
	}
	if _, ok := publish()["billing.example.com"]; ok {
		t.Error("billing.example.com still published after its certificate was removed")
	}
	writeCertEntry(t, acme, "billing.example.com", []string{"billing.example.com"}, future, true)

	// With the scope unset, only pointing aliases are published, as before.
	t.Setenv("CARLOS_DNS01_ZONES", "")
	hosts = publish()
	if _, ok := hosts["billing.example.com"]; ok {
		t.Error("scope off: billing.example.com must wait for the pointing stamp")
	}
	if _, ok := hosts["live.example.com"]; !ok {
		t.Error("scope off: a pointing alias must still be published")
	}
}

// A box with no apps domain never stamps DNS, so a pre-issued alias there must
// still carry an explicit false: an absent mark reads as pointing, which
// would put the name in the issuer's HTTP-01 warm set.
func TestEdgesFilePreIssuedAliasMarkWithoutAppsDomain(t *testing.T) {
	withheldAliasSaid = sync.Map{}
	t.Setenv("PLATFORM_APPS_DOMAIN", "")
	t.Setenv("CARLOS_DNS01_ZONES", "example.com")
	t.Setenv("CARLOS_DNS01_ACCOUNTS", "acct")
	s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	if err := reg.Upsert(registry.Route{Host: "app.example.net", Kind: "service", Addr: "10.0.0.1:3000", Status: "ready", Platform: true}); err != nil {
		t.Fatal(err)
	}
	if err := reg.UpsertAlias(registry.RouteAlias{Alias: "billing.example.com", Host: "app.example.net", Account: "acct", App: "app"}); err != nil {
		t.Fatal(err)
	}
	acme := filepath.Join(t.TempDir(), "acme")
	writeCertEntry(t, acme, "billing.example.com", []string{"billing.example.com"}, time.Now().Add(80*24*time.Hour), true)
	var last []byte
	if err := edgesFilePass(context.Background(), s, reg, edgesFile{Box: "annie", AcmeDir: acme}, "1.2.3.4", &last); err != nil {
		t.Fatal(err)
	}
	body, _, err := s.Get(context.Background(), "control/edges/annie.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Hosts map[string]struct {
			DNSPointing *bool `json:"dns_pointing"`
		} `json:"hosts"`
	}
	if err := json.Unmarshal(body, &f); err != nil {
		t.Fatal(err)
	}
	h, ok := f.Hosts["billing.example.com"]
	if !ok || h.DNSPointing == nil || *h.DNSPointing {
		t.Fatalf("billing.example.com = %+v (published %v); want an explicit dns_pointing false", h, ok)
	}
}

// The writer reads the cache the edge actually serves from: a certificate
// only in the default directory does not count when the edge was given
// another, and the one in the configured directory does (Astra R2 P2).
func TestEdgesFilePreIssuedAliasReadsTheConfiguredCache(t *testing.T) {
	withheldAliasSaid = sync.Map{}
	t.Setenv("PLATFORM_APPS_DOMAIN", "apps.test")
	t.Setenv("CARLOS_DNS01_ZONES", "example.com")
	t.Setenv("CARLOS_DNS01_ACCOUNTS", "acct")
	dataDir := t.TempDir()
	t.Setenv("CARLOS_DATA_DIR", dataDir)
	configured := filepath.Join(t.TempDir(), "edge-cache")
	future := time.Now().Add(80 * 24 * time.Hour)
	writeCertEntry(t, filepath.Join(dataDir, "acme"), "stale.example.com", []string{"stale.example.com"}, future, true)
	writeCertEntry(t, configured, "billing.example.com", []string{"billing.example.com"}, future, true)

	s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	if err := reg.Upsert(registry.Route{Host: "app.acct.apps.test", Kind: "service", Addr: "10.0.0.1:3000", Status: "ready", Platform: true}); err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{"billing.example.com", "stale.example.com"} {
		if err := reg.UpsertAlias(registry.RouteAlias{Alias: a, Host: "app.acct.apps.test", Account: "acct", App: "app", DNSStatus: "elsewhere"}); err != nil {
			t.Fatal(err)
		}
	}
	dir := edgeAcmeDir(os.Getenv, configured)
	if dir != configured {
		t.Fatalf("edgeAcmeDir with a flag = %q, want %q", dir, configured)
	}
	var last []byte
	if err := edgesFilePass(context.Background(), s, reg, edgesFile{Box: "annie", AcmeDir: dir}, "1.2.3.4", &last); err != nil {
		t.Fatal(err)
	}
	body, _, err := s.Get(context.Background(), "control/edges/annie.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Hosts map[string]json.RawMessage `json:"hosts"`
	}
	if err := json.Unmarshal(body, &f); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.Hosts["billing.example.com"]; !ok {
		t.Error("billing.example.com: its certificate is in the configured cache, want it published")
	}
	if _, ok := f.Hosts["stale.example.com"]; ok {
		t.Error("stale.example.com: its certificate is only in the default directory the edge is not using")
	}
}

// One derivation of the edge's cache for every agent reader: the domains
// sweep's default and the writer's must be the same directory.
func TestEdgeAcmeDirIsTheSweepsDefault(t *testing.T) {
	env := map[string]string{"PLATFORM_APPS_DOMAIN": "apps.test", "CARLOS_DATA_DIR": "/srv/carlos"}
	getenv := func(k string) string { return env[k] }
	cfg, _, _ := domainsTickConfig(getenv, "")
	if want := edgeAcmeDir(getenv, ""); cfg.AcmeDir != want || want != "/srv/carlos/acme" {
		t.Fatalf("sweep AcmeDir %q, edgeAcmeDir %q; want both /srv/carlos/acme", cfg.AcmeDir, want)
	}
	if got := edgeAcmeDir(func(string) string { return "" }, ""); got != "/data/acme" {
		t.Fatalf("edgeAcmeDir default = %q, want /data/acme", got)
	}
}
