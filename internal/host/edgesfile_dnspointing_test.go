package host

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// #724: the edges file says, for every custom name it publishes, whether
// this box has seen the name's DNS point here. An alias is published only
// once it is pointing, so its mark is true. A route with a custom hostname
// (a first-route claim) is published at once, as it always was, with the
// mark false until the DNS sweep stamps it "pointing". Names under the apps
// domain and "*." rows carry no mark.
//
// The flip is the part that could silently not happen: dns_status is
// outside the registry fingerprint, so no change pass follows it. The next
// pass at all (the timer's) must still write the file, because the body
// differs from the one last written.
func TestEdgesFileMarksCustomNamesDNSPointing(t *testing.T) {
	t.Setenv("PLATFORM_APPS_DOMAIN", "apps.test")
	s := &putCountingStore{Store: release.NewDirStore(t.TempDir())}
	reg := edgesTestRegistry(t)
	if err := reg.Upsert(registry.Route{Host: "app.acct.apps.test", Kind: "service", Addr: "10.0.0.1:3000", Status: "ready", Platform: true}); err != nil {
		t.Fatal(err)
	}
	seedRoute(t, reg, "shop.example.com")
	seedRoute(t, reg, "*.catch.example.com")
	if err := reg.UpsertAlias(registry.RouteAlias{Alias: "www.example.org", Host: "app.acct.apps.test", Account: "acct", App: "app", DNSStatus: "pointing"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.UpsertAlias(registry.RouteAlias{Alias: "fresh.example.org", Host: "app.acct.apps.test", Account: "acct", App: "app"}); err != nil {
		t.Fatal(err)
	}
	var last []byte
	publish := func() map[string]map[string]json.RawMessage {
		t.Helper()
		if err := edgesFilePass(context.Background(), s, reg, edgesFile{Box: "annie"}, "1.2.3.4", &last); err != nil {
			t.Fatal(err)
		}
		body, _, err := s.Get(context.Background(), "control/edges/annie.json")
		if err != nil {
			t.Fatal(err)
		}
		var f struct {
			Hosts map[string]map[string]json.RawMessage `json:"hosts"`
		}
		if err := json.Unmarshal(body, &f); err != nil {
			t.Fatal(err)
		}
		return f.Hosts
	}
	mark := func(hosts map[string]map[string]json.RawMessage, host string) string {
		t.Helper()
		h, ok := hosts[host]
		if !ok {
			t.Fatalf("%s is not published", host)
		}
		if raw, ok := h["dns_pointing"]; ok {
			return string(raw)
		}
		return "absent"
	}

	hosts := publish()
	for host, want := range map[string]string{
		"www.example.org":     "true",   // a published alias is a pointing alias
		"shop.example.com":    "false",  // a custom route, not yet stamped
		"app.acct.apps.test":  "absent", // under the apps domain
		"*.catch.example.com": "absent", // a wildcard row
	} {
		if got := mark(hosts, host); got != want {
			t.Errorf("%s: dns_pointing %s, want %s", host, got, want)
		}
	}
	if _, ok := hosts["fresh.example.org"]; ok {
		t.Error("an alias that is not pointing was published")
	}
	if s.puts != 1 {
		t.Fatalf("first pass puts = %d, want 1", s.puts)
	}

	// The DNS sweep stamps the route. The fingerprint does not move, so it is
	// the gate's body comparison that has to carry the flip into the file.
	before, err := reg.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.SetDNSStatus("shop.example.com", "pointing", time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	if after, err := reg.Fingerprint(); err != nil || after != before {
		t.Fatalf("the registry fingerprint moved on a dns_status stamp (%v): this test's premise is gone, and the route flip now has a change pass of its own", err)
	}
	hosts = publish()
	if got := mark(hosts, "shop.example.com"); got != "true" {
		t.Errorf("shop.example.com after the stamp: dns_pointing %s, want true", got)
	}
	if s.puts != 2 {
		t.Fatalf("puts after the flip = %d, want 2: the flip to pointing must rewrite the file", s.puts)
	}
	publish()
	if s.puts != 2 {
		t.Fatalf("puts after an unchanged pass = %d, want still 2", s.puts)
	}

	// And back: a record the customer deleted stops reading as pointing.
	if err := reg.SetDNSStatus("shop.example.com", "", time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	if got := mark(publish(), "shop.example.com"); got != "false" {
		t.Errorf("shop.example.com after losing its record: dns_pointing %s, want false", got)
	}
}

// A box with no apps domain runs no DNS sweep, so nothing would ever stamp a
// name "pointing". It publishes no mark at all, which every reader takes as
// pointing: its file is byte for byte what it was before the mark existed.
func TestEdgesFileOmitsDNSPointingWithoutAnAppsDomain(t *testing.T) {
	t.Setenv("PLATFORM_APPS_DOMAIN", "")
	s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	seedRoute(t, reg, "shop.example.com")
	if err := reg.UpsertAlias(registry.RouteAlias{Alias: "www.example.org", Host: "shop.example.com", DNSStatus: "pointing"}); err != nil {
		t.Fatal(err)
	}
	var last []byte
	if err := edgesFilePass(context.Background(), s, reg, edgesFile{Box: "annie"}, "1.2.3.4", &last); err != nil {
		t.Fatal(err)
	}
	body, _, err := s.Get(context.Background(), "control/edges/annie.json")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"www.example.org"`) || strings.Contains(string(body), "dns_pointing") {
		t.Fatalf("want the alias published and no dns_pointing mark: %s", body)
	}
}

func TestDNSPointingMark(t *testing.T) {
	for _, tc := range []struct {
		apps, host string
		pointing   bool
		want       string
	}{
		{"apps.test", "shop.example.com", false, "false"},
		{"apps.test", "shop.example.com", true, "true"},
		{"apps.test", "Shop.Example.com", true, "true"},
		{"apps.test", "app.acct.apps.test", false, "absent"},
		{"apps.test", "App.Acct.Apps.Test", false, "absent"},
		{"apps.test", "apps.test", false, "absent"},
		{"apps.test", "notapps.test", false, "false"}, // a suffix, not a label under it
		{"apps.test", "*.catch.example.com", false, "absent"},
		{"", "shop.example.com", false, "absent"},
	} {
		got := "absent"
		if m := dnsPointingMark(tc.apps, tc.host, tc.pointing); m != nil {
			got = map[bool]string{true: "true", false: "false"}[*m]
		}
		if got != tc.want {
			t.Errorf("dnsPointingMark(%q, %q, %v) = %s, want %s", tc.apps, tc.host, tc.pointing, got, tc.want)
		}
	}
}
