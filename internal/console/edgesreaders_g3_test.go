package console

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
	"github.com/carlosframework/platform/internal/zonehost"
)

func putG3Edges(t *testing.T, st release.Store, box, ip, pool, host string, total int64, at time.Time) {
	t.Helper()
	hosts := map[string]any{}
	if host != "" {
		hosts[host] = map[string]any{"role": "home", "platform": true}
	}
	named := []string{}
	if pool != "" {
		named = append(named, pool)
	}
	body, err := json.Marshal(map[string]any{"v": 1, "box": box, "box_id": box, "region": "eu-west-1", "eip": ip, "serves_shared_pool": pool == "", "served_pools": []string{pool}, "named_pools": named, "accepts_inbound": true, "hosts": hosts, "box_mem_total_mib": total})
	if err != nil {
		t.Fatal(err)
	}
	putFixtureObject(t, st, edgesfile.Key(box), body)
	putSizeReport(t, st, box, "", at, nil)
}

func g3DNSWorld(t *testing.T, st release.Store, host string) {
	t.Helper()
	// A fixed box with a group-shaped label must remain an address source.
	putG3Edges(t, st, "g-aaaaaaaaaaaaaaaaaaaa", "192.0.2.10", "", host, 8192, time.Now())
	putG3Edges(t, st, "g-bbbbbbbbbbbbbbbbbbbb", "192.0.2.11", "hapair", host, 927, time.Now())
	putG3Edges(t, st, "g-cccccccccccccccccccc", "192.0.2.12", "hapair", host, 927, time.Now())
	putG3Edges(t, st, "g-dddddddddddddddddddd", "192.0.2.13", "hapair", host, 927, time.Now().Add(-time.Hour))
}

func TestG3DomainReadersExcludeMemberAddresses(t *testing.T) {
	for _, ingress := range []bool{false, true} {
		t.Run(map[bool]string{false: "without-ingress", true: "configured-ingress"}[ingress], func(t *testing.T) {
			fx, token, _ := rootfsDoorWorldToken(t, "g3-dns")
			fx.srv.cfg.EdgeIPs = nil
			fx.srv.cfg.HomeRegion, fx.srv.cfg.HARegions = "ie", []string{"ie"}
			g3DNSWorld(t, fx.rel, "route.example.net")
			attachShopClaim(t, fx, fx.sqid, "shop", "alias.example.com", "route.example.net")
			want := "192.0.2.10"
			if ingress {
				fx.srv.cfg.RegionIngress = []string{ingressIP}
				want = ingressIP
			}
			code, _, out := rawReq(t, http.MethodGet, domainGetURL(fx, fx.sqid, "shop", "alias.example.com"), token, "")
			if code != 200 || !strings.Contains(out, want) {
				t.Fatalf("guidance = %d %s", code, out)
			}
			for _, ip := range []string{"192.0.2.11", "192.0.2.12", "192.0.2.13"} {
				if strings.Contains(out, ip) {
					t.Errorf("guidance contains member %s: %s", ip, out)
				}
			}
			if !ingress {
				p := getPlacements(t, fx, token, "alias.example.com")
				var boxes []placementsBoxResp
				if err := json.Unmarshal(p.Placements[0].Boxes, &boxes); err != nil {
					t.Fatal(err)
				}
				for _, b := range boxes {
					if b.EIP != "" && b.EIP != want {
						t.Errorf("placement offers member address: %+v", b)
					}
				}
				if !p.Placements[0].Ready {
					t.Fatalf("fixed box no longer ready: %+v", p)
				}
			}
		})
	}
}

func TestG3BoughtZoneExcludesMemberAddresses(t *testing.T) {
	for _, ingress := range []bool{false, true} {
		t.Run(map[bool]string{false: "without-ingress", true: "configured-ingress"}[ingress], func(t *testing.T) {
			f := newPurchaseFixture(t)
			f.srv.cfg.EdgeIPs = nil
			f.srv.cfg.HomeRegion, f.srv.cfg.HARegions = "ie", []string{"ie"}
			g3DNSWorld(t, f.rel, "")
			want := "192.0.2.10"
			if ingress {
				f.srv.cfg.RegionIngress = []string{ingressIP}
				want = ingressIP
			}
			p := f.start(t)
			f.authorise(t, p)
			f.until(t, p.ID, PurchaseZoneReady)
			if got := f.zone.Managed[p.Domain].Apex; !reflect.DeepEqual(got, []zonehost.ApexTarget{{IP: want}}) {
				t.Fatalf("apex = %+v", got)
			}
		})
	}
}

func TestG3SizeDoorUsesRecordAndDefaultPools(t *testing.T) {
	for _, records := range []bool{false, true} {
		for _, pool := range []string{"", "hapair"} {
			name := map[bool]string{false: "default", true: "record"}[records] + "/" + pool
			t.Run(name, func(t *testing.T) {
				fx := newPolicyFx(t, "g3-size")
				if err := provision.PutManifest(context.Background(), fx.rel, fx.sqid, "shop", provision.Manifest{Schema: 1, App: "shop", Domain: "example.com", Pool: pool}); err != nil {
					t.Fatal(err)
				}
				if records {
					rec := provision.Record{Schema: 1, Host: shopHost, Slug: "shop-a", App: "shop", Account: fx.sqid, Pool: pool, Channel: "stable", CreatedAt: time.Now()}
					if err := provision.CreateRecord(context.Background(), fx.rel, rec); err != nil {
						t.Fatal(err)
					}
				}
				putG3Edges(t, fx.rel, "fixed", "192.0.2.10", "", "", 8192, time.Now())
				putG3Edges(t, fx.rel, "g-bbbbbbbbbbbbbbbbbbbb", "192.0.2.11", "hapair", "", 927, time.Now())
				code, _, out := fx.put(t, "shop", `{"default_size":"small"}`, policyCreate)
				if pool == "" {
					if code != 200 {
						t.Fatalf("shared size = %d %s", code, out)
					}
				} else if code != 409 || !strings.Contains(out, "g-bbbbbbbbbbbbbbbbbbbb (927 MiB)") {
					t.Fatalf("named size = %d %s", code, out)
				}
			})
		}
	}
}

func TestG3SizeDoorIgnoresStaleHostClaim(t *testing.T) {
	fx := newPolicyFx(t, "g3-size-stale")
	sizeRecord(t, fx.rel, fx.sqid, "shop", shopHost, "")
	putG3Edges(t, fx.rel, "fixed", "192.0.2.10", "", shopHost, 8192, time.Now())
	putG3Edges(t, fx.rel, "g-bbbbbbbbbbbbbbbbbbbb", "192.0.2.11", "hapair", shopHost, 927, time.Now().Add(-time.Hour))
	code, _, out := fx.put(t, "shop", `{"default_size":"small"}`, policyCreate)
	if code != 200 {
		t.Fatalf("stale claim bounded size: %d %s", code, out)
	}
}

func TestG3DNSExcludesProvenMemberServingSharedPool(t *testing.T) {
	fx, token, _ := rootfsDoorWorldToken(t, "g3-dns-proof")
	fx.srv.cfg.EdgeIPs = nil
	ref := haGroupReference(moveTestAccount, groupTestInstance)
	c := groupMemberCase{fx: fx, ref: ref}
	c.observe(t, groupTestInstance, time.Now(), nil)
	c.proven(t)
	putG3Edges(t, fx.rel, "fixed", "192.0.2.10", "", "route.example.net", 8192, time.Now())
	putG3Edges(t, fx.rel, ref, "192.0.2.11", "", "route.example.net", 927, time.Now())
	attachShopClaim(t, fx, fx.sqid, "shop", "alias.example.com", "route.example.net")
	code, _, out := rawReq(t, http.MethodGet, domainGetURL(fx, fx.sqid, "shop", "alias.example.com"), token, "")
	if code != 200 || !strings.Contains(out, "192.0.2.10") || strings.Contains(out, "192.0.2.11") {
		t.Fatalf("proven member guidance = %d %s", code, out)
	}
	p := getPlacements(t, fx, token, "alias.example.com")
	if strings.Contains(string(p.Placements[0].Boxes), "192.0.2.11") {
		t.Fatalf("proven member placement = %s", p.Placements[0].Boxes)
	}
}

func TestG3DNSClearsPreviouslyEligibleAddress(t *testing.T) {
	fx, token, _ := rootfsDoorWorldToken(t, "g3-dns-refresh")
	fx.srv.cfg.HomeRegion, fx.srv.cfg.HARegions = "ie", []string{"ie"}
	fx.srv.cfg.EdgeIPs = nil
	attachShopClaim(t, fx, fx.sqid, "shop", "alias.example.com", "route.example.net")
	get := func() string {
		code, _, out := rawReq(t, http.MethodGet, domainGetURL(fx, fx.sqid, "shop", "alias.example.com"), token, "")
		if code != 200 {
			t.Fatalf("get = %d %s", code, out)
		}
		return out
	}
	putG3Edges(t, fx.rel, "box", "192.0.2.11", "", "route.example.net", 927, time.Now())
	if !strings.Contains(get(), "192.0.2.11") {
		t.Fatal("initial address absent")
	}
	putG3Edges(t, fx.rel, "box", "192.0.2.11", "hapair", "route.example.net", 927, time.Now())
	fx.srv.edgeFold.mu.Lock()
	fx.srv.edgeFold.at = time.Now().Add(-edgeFoldTTL - time.Second)
	fx.srv.edgeFold.mu.Unlock()
	if out := get(); strings.Contains(out, "192.0.2.11") {
		t.Fatalf("excluded address retained: %s", out)
	}
}

func TestG3RegionalPlacementsExcludeMemberAddresses(t *testing.T) {
	w := newRegionalWorld(t, "g3-regional")
	w.putRegionalWorldClaim(t, time.Now())
	w.fx.srv.cfg.HomeRegion, w.fx.srv.cfg.HARegions = "ie", []string{"ie"}
	putG3Edges(t, w.fx.rel, "g-bbbbbbbbbbbbbbbbbbbb", "192.0.2.11", "hapair", rdIE, 927, time.Now())
	putSizeReport(t, w.fx.rel, "g-bbbbbbbbbbbbbbbbbbbb", "", time.Now(), &status.BoxMetrics{Release: rdFloor(), AliasesRead: true})
	code, _, out := rawReq(t, http.MethodGet, placementsURL(w.fx, "shop", rdHost), w.token, "")
	if code != 200 || !strings.Contains(out, "203.0.113.10") || strings.Contains(out, "192.0.2.11") {
		t.Fatalf("regional placements = %d %s", code, out)
	}
	// The write door returns the same view after updating the claim.
	code, out = w.put(t, rdHost, rdBoth())
	if code != 200 || strings.Contains(out, "192.0.2.11") {
		t.Fatalf("regional PUT = %d %s", code, out)
	}
}

func TestG3SizeDoorPreservesUnknownPoolAndFreshHostEvidence(t *testing.T) {
	for _, tc := range []struct{ name, evidence, host string }{
		{"absent", "", ""}, {"null", "null", ""}, {"malformed", `[null]`, ""},
		{"fresh-host", `["hapair"]`, shopHost},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newPolicyFx(t, "g3-size-evidence")
			sizeRecord(t, fx.rel, fx.sqid, "shop", shopHost, "")
			putG3Edges(t, fx.rel, "fixed", "192.0.2.10", "", "", 8192, time.Now())
			putG3Edges(t, fx.rel, "other", "192.0.2.11", "hapair", tc.host, 927, time.Now())
			body, _, err := fx.rel.Get(context.Background(), edgesfile.Key("other"))
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(body, &fields); err != nil {
				t.Fatal(err)
			}
			if tc.evidence == "" {
				delete(fields, "served_pools")
			} else {
				fields["served_pools"] = json.RawMessage(tc.evidence)
			}
			body, err = json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			putFixtureObject(t, fx.rel, edgesfile.Key("other"), body)
			code, _, out := fx.put(t, "shop", `{"default_size":"small"}`, policyCreate)
			if code != 409 || !strings.Contains(out, "other (927 MiB)") {
				t.Fatalf("unknown/host evidence dropped: %d %s", code, out)
			}
		})
	}
}

func TestG3DNSKeepsNamedPoolFixedBoxOutsideHA(t *testing.T) {
	fx, token, _ := rootfsDoorWorldToken(t, "g3-dns-non-ha")
	fx.srv.cfg.EdgeIPs = nil
	putG3Edges(t, fx.rel, "fixed", "192.0.2.10", "named", "route.example.net", 8192, time.Now())
	attachShopClaim(t, fx, fx.sqid, "shop", "alias.example.com", "route.example.net")
	code, _, out := rawReq(t, http.MethodGet, domainGetURL(fx, fx.sqid, "shop", "alias.example.com"), token, "")
	if code != 200 || !strings.Contains(out, "192.0.2.10") {
		t.Fatalf("non-HA guidance = %d %s", code, out)
	}
	p := getPlacements(t, fx, token, "alias.example.com")
	if !p.Placements[0].Ready || !strings.Contains(string(p.Placements[0].Boxes), "192.0.2.10") {
		t.Fatalf("non-HA placement = %+v", p)
	}
	f := newPurchaseFixture(t)
	f.srv.cfg.EdgeIPs = nil
	putG3Edges(t, f.rel, "fixed", "192.0.2.10", "named", "", 8192, time.Now())
	purchase := f.start(t)
	f.authorise(t, purchase)
	f.until(t, purchase.ID, PurchaseZoneReady)
	if got := f.zone.Managed[purchase.Domain].Apex; !reflect.DeepEqual(got, []zonehost.ApexTarget{{IP: "192.0.2.10"}}) {
		t.Fatalf("non-HA apex = %+v", got)
	}
}
