package edge

import (
	"slices"
	"testing"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"
)

// edgeServerTLSConfig is the edge's real server TLS config, built outside
// Run so end-to-end tests can drive the whole handshake chain.
func TestEdgeServerTLSConfigWiresTheChain(t *testing.T) {
	// No wildcard parents from the environment: with them (and a DNS
	// provider) the wildcard manager would refresh against a nil registry.
	for _, k := range []string{"CARLOS_WILDCARD_DOMAINS", "CARLOS_DEMO_DOMAIN", "PLATFORM_APPS_DOMAIN"} {
		t.Setenv(k, "")
	}
	e := &Edge{}
	cache := autocert.DirCache(t.TempDir())
	dead := deadDirectory(t)

	tlsCfg, m := e.edgeServerTLSConfig(cache, cache, nil, &acme.Client{DirectoryURL: dead})

	if tlsCfg.GetCertificate == nil {
		t.Fatal("GetCertificate is nil: the handshake chain was not wired")
	}
	if !slices.Contains(tlsCfg.NextProtos, acme.ALPNProto) {
		t.Fatalf("NextProtos = %v, want it to carry %q", tlsCfg.NextProtos, acme.ALPNProto)
	}
	if m.Client == nil || m.Client.DirectoryURL != dead {
		t.Fatalf("manager client = %+v, want the directory %q", m.Client, dead)
	}
}
