package apppolicy

import (
	"crypto/ed25519"
	"crypto/rand"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
)

func TestDemoPolicyRoundTrip(t *testing.T) {
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	id, err := demo.NewIdentity(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	d := demo.Descriptor{ID: id.ID, Host: id.Name + ".example.com", Lifetime: "life", ExpiresAt: now.Add(time.Hour).Unix()}
	p := Policy{V: 1, Account: "shop", App: id.App, Revision: 1, SignedAt: now, Demo: &d, EgressMode: "deny-all", DefaultSize: "small"}
	wire, err := Sign(key, p)
	if err != nil {
		t.Fatal(err)
	}
	got, err := VerifyKey(pub, wire, now, p.Account, p.App)
	if err != nil || got.Demo == nil || *got.Demo != d {
		t.Fatalf("round trip: %+v %v", got, err)
	}
	for _, change := range []func(*Policy){func(p *Policy) { p.Demo = nil }, func(p *Policy) { p.EgressMode = "" }, func(p *Policy) { p.DefaultSize = "large" }, func(p *Policy) { p.EgressAllow = []string{"10.0.0.1"} }, func(p *Policy) { p.Demo = &demo.Descriptor{} }} {
		bad := p
		change(&bad)
		if _, err := Sign(key, bad); err == nil {
			t.Fatalf("signed unsafe demo: %+v", bad)
		}
	}
	p.Demo = nil
	p.EgressMode = ""
	p.DefaultSize = ""
	if _, err := Sign(key, p); err != nil {
		t.Fatal("ordinary policy changed", err)
	}
}
