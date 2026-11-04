package edgesfile

import "testing"

func TestLegacyExactAliasIgnoresUnrelatedAwareWildcard(t *testing.T) {
	local := NameClaim{Name: "alias.custom.example.com", Class: NameAlias, Account: "owner", App: "app", TargetHost: "app.example.com", Stamp: 1, Eligible: true, Local: true, Box: "x"}
	peer := local
	peer.Local, peer.Box, peer.Dial, peer.Stamp = false, "y", "192.0.2.2:443", 2
	wildcard := NameClaim{Name: "*.custom.example.com", Class: NameRoute, Account: "other", App: "other", TargetHost: "other.example.com", Stamp: 3, Eligible: true, AdmissionAware: true, Box: "z", Dial: "192.0.2.3:443"}
	for _, peers := range [][]NameClaim{{peer}, {peer, wildcard}} {
		got := ResolveNameAuthority(local.Name, []NameClaim{local}, peers)
		if got.State != NameDialable || got.Serving != local || got.Authority != local || got.AdmissionAware {
			t.Fatalf("legacy exact alias changed by wildcard: %+v", got)
		}
	}
	peer.AdmissionAware = true
	got := ResolveNameAuthority(local.Name, []NameClaim{local}, []NameClaim{peer, wildcard})
	if !got.AdmissionAware || got.Serving.Box != "y" {
		t.Fatalf("deciding exact claim must retain admission-aware ordering: %+v", got)
	}
	got = ResolveNameAuthority("child.custom.example.com", nil, []NameClaim{wildcard})
	if !got.AdmissionAware || got.Serving != wildcard {
		t.Fatalf("deciding wildcard must retain admission awareness: %+v", got)
	}
}
