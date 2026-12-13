package registry

import (
	"context"
	"testing"
)

// SetPolicy with name tokens (#1732) keeps the addresses the row's tokens
// hold when it writes, not when the converge read the row: a resolution
// the names loop wrote in between survives.
func TestSetPolicyKeepsNameAddressesWrittenSinceTheRead(t *testing.T) {
	r := openTestRegistry(t)
	host := plainRow(t, r, nil)
	if err := r.SetPolicy(host, "10.0.40.96 red.example.com=", "", "", "1"); err != nil {
		t.Fatal(err)
	}
	// The names loop fills the token after the converge read the row.
	if ok, err := r.SetEgressAllowIf(context.Background(), host, "10.0.40.96 red.example.com=", "10.0.40.96 red.example.com=10.0.3.17"); err != nil || !ok {
		t.Fatalf("SetEgressAllowIf = %v, %v", ok, err)
	}
	// The converge writes what it computed from its older read.
	if err := r.SetPolicy(host, "10.0.40.96 red.example.com=", "large", "", "2"); err != nil {
		t.Fatal(err)
	}
	got := mustRoute(t, r, host)
	if got.EgressAllow != "10.0.40.96 red.example.com=10.0.3.17" || got.Size != "large" || got.PolicyExpiresAt != "2" {
		t.Fatalf("row = egress %q size %q expires %q", got.EgressAllow, got.Size, got.PolicyExpiresAt)
	}
	// A policy that drops the name drops its addresses.
	if err := r.SetPolicy(host, "10.0.40.96", "large", "", "3"); err != nil {
		t.Fatal(err)
	}
	if got := mustRoute(t, r, host); got.EgressAllow != "10.0.40.96" {
		t.Fatalf("egress %q after dropping the name", got.EgressAllow)
	}
	if err := r.SetPolicy("nope.example.com", "a.example.com=", "", "", "1"); err == nil {
		t.Fatal("SetPolicy on no row: nil error")
	}
}
