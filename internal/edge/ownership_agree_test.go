package edge

// One ownership decision for a request and an upgrade (#186 Task 8 review,
// the request/upgrade ownership family). nameOwnerVerdict decides serve
// here / refuse / send elsewhere for a name, legacy no-key fallback
// included. ServeHTTP's ownership block acts on it, and an admitted
// upgrade's reservation and sweep keep only "serve here". These tests run
// each ownership situation through both and require them to agree: a
// request is served locally exactly when its upgrade is kept.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// ownPeerFile is the peer box's edges file publishing hosts (host -> entry
// JSON); aware makes the box admission-aware.
func ownPeerFile(aware bool, hosts map[string]string) string {
	head := `{"v":1,`
	if aware {
		head = `{"v":1,"box_role":"serve","admitted":true,"drained":false,`
	}
	body := ""
	for h, e := range hosts {
		if body != "" {
			body += ","
		}
		body += fmt.Sprintf("%q:%s", h, e)
	}
	return head + fmt.Sprintf(`"box":"peer","eip":"192.0.2.2","hosts":{%s}}`, body)
}

const ownOtherRoute = `{"role":"home","account":"xyz","app":"other"}`

func TestUpgradeOwnershipAgreesWithDispatch(t *testing.T) {
	const ticket = "tickets.example.com"
	for _, tc := range []struct {
		name    string
		primary string // the local route row's host
		alias   string // an attached alias of primary, if any
		case3   bool   // primary is a path target of hub.example.com, a front served elsewhere
		peer    map[string]string
		aware   bool // the peer box is admission-aware
		keyed   bool // a mesh key is mirrored
		host    string
		path    string
		want    bool // served here, and the upgrade kept
	}{
		{name: "local-exact", primary: ticket, peer: map[string]string{"elsewhere.example.org": ownOtherRoute}, keyed: true, host: ticket, want: true},
		{name: "catchall-aware-nokey", primary: "*.example.com", peer: map[string]string{ticket: ownOtherRoute}, aware: true, host: ticket},
		{name: "catchall-aware-keyed", primary: "*.example.com", peer: map[string]string{ticket: ownOtherRoute}, aware: true, keyed: true, host: ticket},
		{name: "catchall-legacy-nokey", primary: "*.example.com", peer: map[string]string{ticket: ownOtherRoute}, host: ticket, want: true},
		{name: "catchall-legacy-keyed", primary: "*.example.com", peer: map[string]string{ticket: ownOtherRoute}, keyed: true, host: ticket},
		{name: "alias-aware-nokey", primary: "shop.b.example.net", alias: ticket, peer: map[string]string{ticket: ownOtherRoute}, aware: true, host: ticket},
		{name: "alias-legacy-nokey", primary: "shop.b.example.net", alias: ticket, peer: map[string]string{ticket: ownOtherRoute}, host: ticket, want: true},
		// A legacy peer row with no stamp does not outrank the local alias
		// (TestGroupNamesLegacyLocalAnswers): resolved here, key or not.
		{name: "alias-legacy-keyed", primary: "shop.b.example.net", alias: ticket, peer: map[string]string{ticket: ownOtherRoute}, keyed: true, host: ticket, want: true},
		{name: "alias-aware-keyed", primary: "shop.b.example.net", alias: ticket, peer: map[string]string{ticket: ownOtherRoute}, aware: true, keyed: true, host: ticket},
		{name: "case3-front-legacy-nokey", primary: "tenant.example.com", case3: true, peer: map[string]string{"hub.example.com": frontRow("abc", "hub")}, host: "hub.example.com", path: "/acme/x", want: true},
		{name: "case3-front-aware-keyed", primary: "tenant.example.com", case3: true, peer: map[string]string{"hub.example.com": frontRow("abc", "hub")}, aware: true, keyed: true, host: "hub.example.com", path: "/acme/x", want: true},
		{name: "case3-front-prefix-miss", primary: "tenant.example.com", case3: true, peer: map[string]string{"hub.example.com": frontRow("abc", "hub")}, keyed: true, host: "hub.example.com", path: "/other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int64
			app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				hits.Add(1)
				_, _ = w.Write([]byte("local"))
			}))
			t.Cleanup(app.Close)
			reg := openReg(t)
			kind := "service"
			if tc.case3 {
				kind = "instance"
			}
			if err := reg.Upsert(registry.Route{Host: tc.primary, Account: "abc", App: "shop", Kind: kind, Status: "ready", Addr: app.Listener.Addr().String(), Incarnation: 1, ServingSeq: 1}); err != nil {
				t.Fatal(err)
			}
			if tc.alias != "" {
				if err := reg.UpsertAlias(registry.RouteAlias{Alias: tc.alias, Host: tc.primary, Account: "abc", App: "shop", DNSStatus: "pointing"}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.case3 {
				remotePathRow(t, reg, "hub.example.com", "acme", tc.primary, "abc", "hub")
			}
			e, err := New(reg, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(e.probers.Stop)
			s := release.NewDirStore(t.TempDir())
			if tc.keyed {
				if err := MintMeshKey(t.Context(), s); err != nil {
					t.Fatal(err)
				}
			}
			putJSON(t, s, "control/edges/peer.json", ownPeerFile(tc.aware, tc.peer))
			m := newHomeMap(s, "local")
			refreshHomeMap(t, m)
			e.homes.Store(m)
			peerHits := new(atomic.Int64)
			if tc.keyed {
				peer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					peerHits.Add(1)
					_, _ = w.Write([]byte("peer"))
				}))
				t.Cleanup(peer.Close)
				tr := peer.Client().Transport.(*http.Transport).Clone()
				tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, network, peer.Listener.Addr().String())
				}
				e.backhaulTransports.Store("192.0.2.2", tr)
				t.Cleanup(tr.CloseIdleConnections)
			}
			path := tc.path
			if path == "" {
				path = "/cable"
			}

			w := httptest.NewRecorder()
			e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://"+tc.host+path, nil))
			servedHere := hits.Load() == 1 && w.Code == http.StatusOK
			_, kept := e.upgradeSelection(context.Background(), tc.host, path)
			if servedHere != kept {
				t.Fatalf("dispatch served here = %v (%d %q), upgrade kept = %v: they must agree", servedHere, w.Code, w.Body.String(), kept)
			}
			if servedHere != tc.want {
				t.Fatalf("served here = %v (%d %q, peer hits %d), want %v", servedHere, w.Code, w.Body.String(), peerHits.Load(), tc.want)
			}
			if !servedHere && hits.Load() != 0 {
				t.Fatalf("the local app was reached (%d) though dispatch did not serve here", hits.Load())
			}
		})
	}
}

// Reservation and sweep for the decision's two sides on a tunnel route
// reached through a catch-all, while another box publishes the exact name:
// the legacy no-key fallback serves the name here, so its upgrade is
// reserved and kept; an admission-aware owner, or a mirrored key, sends the
// name elsewhere, so the upgrade is refused and an existing one is swept.
func TestUpgradeOwnershipReserveAndSweep(t *testing.T) {
	const name, target = "x.tunnel.example", "t.example.com"
	ten := tenancy{ArmTunnel, fwdOther, "blog", "", "t1", ""}
	adm := upgradeAdmission{Host: name, Path: "/cable", Tenancy: ten}
	scene := func(t *testing.T, keyed, aware bool) (*Edge, *tunnelConn, *homeMap) {
		_, hub, _ := forwardHubAndBox(t, []registry.Route{
			{Host: target, Kind: "instance", Status: "ready", Tunnel: "t1", Account: fwdOther, App: "blog"},
		}, nil, namedHandler("box-1"))
		if err := hub.reg.UpsertAlias(registry.RouteAlias{Alias: "*.tunnel.example", Host: target, Account: fwdOther, App: "blog"}); err != nil {
			t.Fatal(err)
		}
		if err := hub.Reload(); err != nil {
			t.Fatal(err)
		}
		s := meshTestStore(t)
		if keyed {
			if err := MintMeshKey(t.Context(), s); err != nil {
				t.Fatal(err)
			}
		}
		putJSON(t, s, "control/edges/peer.json", ownPeerFile(aware, map[string]string{name: ownOtherRoute}))
		m := newHomeMap(s, "annie")
		refreshHomeMap(t, m)
		hub.homes.Store(m)
		tc := hub.tunnels.channel("home/box-1")
		if tc == nil {
			t.Fatal("home/box-1 has no channel connection")
		}
		if up, ok := hub.lookupUpstreamPath(name, "/cable"); !ok || up.tenancy != ten {
			t.Fatalf("fixture: the catch-all does not serve %s with the target's tenancy", name)
		}
		return hub, tc, m
	}

	t.Run("legacy-nokey-kept", func(t *testing.T) {
		hub, tc, m := scene(t, false, false)
		r, _, err := hub.reserveUpgrade(context.Background(), adm, tc, 10)
		if err != nil {
			t.Fatalf("reserve: %v, want admitted (dispatch serves the name here)", err)
		}
		defer r.release(relBody)
		hub.sweepUpgrades()
		if n := heldFor(hub, name); n != 1 {
			t.Fatalf("after a sweep: %d held, want 1", n)
		}
		// The owner turns admission-aware: the name now belongs elsewhere.
		putJSON(t, m.s, "control/edges/peer.json", ownPeerFile(true, map[string]string{name: ownOtherRoute}))
		refreshHomeMap(t, m)
		hub.sweepUpgrades()
		if n := heldFor(hub, name); n != 0 {
			t.Fatalf("after the owner turned admission-aware: %d held, want 0", n)
		}
		if _, _, err := hub.reserveUpgrade(context.Background(), adm, tc, 10); !errors.Is(err, errTenancyStale) {
			t.Fatalf("reserve after: %v, want errTenancyStale", err)
		}
	})
	for _, v := range []struct {
		name         string
		keyed, aware bool
	}{{"aware-nokey-refused", false, true}, {"legacy-keyed-refused", true, false}, {"aware-keyed-refused", true, true}} {
		t.Run(v.name, func(t *testing.T) {
			hub, tc, _ := scene(t, v.keyed, v.aware)
			if _, _, err := hub.reserveUpgrade(context.Background(), adm, tc, 10); !errors.Is(err, errTenancyStale) {
				t.Fatalf("reserve: %v, want errTenancyStale (dispatch does not serve the name here)", err)
			}
		})
	}
}
