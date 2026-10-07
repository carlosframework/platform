package main

import "testing"

func TestHostClaimFlagUsesTheFleetConvention(t *testing.T) {
	for _, raw := range []string{"1", "0", "on", " true "} {
		if !hostClaimEnabled(raw) {
			t.Errorf("hostClaimEnabled(%q) = false", raw)
		}
	}
	for _, raw := range []string{"", " ", "\t\n"} {
		if hostClaimEnabled(raw) {
			t.Errorf("hostClaimEnabled(%q) = true", raw)
		}
	}
}

func TestParseHostResolveAcceptsDocumentedInterspersedShape(t *testing.T) {
	o, err := parseHostResolve([]string{"resolve", "app.example.com", "--declare-lost", "box-1", "--yes", "--console", "https://console.example"})
	if err != nil {
		t.Fatal(err)
	}
	if o.Host != "app.example.com" || o.Action != "declare-lost" || o.Box != "box-1" || !o.Yes || o.Console != "https://console.example" {
		t.Fatalf("options = %+v", o)
	}
}

func TestParseHostResolveRefusesAmbiguousAction(t *testing.T) {
	if _, err := parseHostResolve([]string{"resolve", "app.example.com", "--declare-lost", "box-1", "--readmit", "box-1"}); err == nil {
		t.Fatal("accepted both actions")
	}
}
