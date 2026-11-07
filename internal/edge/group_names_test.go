package edge

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func TestGroupNamesLegacyLocalAnswers(t *testing.T) {
	for _, tc := range []string{"alias-stamp", "alias-lifetime", "alias-admission-stamp", "alias-admission-lifetime", "catchall-hop", "catchall-door", "catchall-no-key", "catchall-backhaul"} {
		t.Run(tc, func(t *testing.T) {
			reg := openReg(t)
			app := e2eApp(t, "local")
			primary := "*.example.com"
			alias := strings.HasPrefix(tc, "alias")
			if alias {
				primary = "shop.b.example.net"
			}
			if err := reg.Upsert(registry.Route{Host: primary, Account: "abc", App: "shop", Kind: "service", Status: "ready", Addr: app.Listener.Addr().String(), Incarnation: 1, ServingSeq: 1}); err != nil {
				t.Fatal(err)
			}
			if tc == "alias-admission-stamp" {
				rt, err := reg.Get(primary)
				if err != nil {
					t.Fatal(err)
				}
				if err := reg.AdoptClaimRoute(t.Context(), *rt, registry.ClaimOwnership{ClaimIncarnation: "one", ClaimStamp: 7, ClaimOwner: "local", ClaimRowID: "one"}); err != nil {
					t.Fatal(err)
				}
			}
			if alias {
				if err := reg.UpsertAlias(registry.RouteAlias{Alias: "tickets.example.com", Host: primary, Account: "abc", App: "shop", DNSStatus: "pointing"}); err != nil {
					t.Fatal(err)
				}
			}
			e, err := New(reg, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(e.probers.Stop)
			peer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("peer")) }))
			defer peer.Close()
			s := release.NewDirStore(t.TempDir())
			host := "tickets.example.com"
			row := map[string]any{"role": "home", "alias": alias, "account": "abc", "app": "shop"}
			if alias {
				row["target_host"] = primary
			}
			if tc == "alias-stamp" || tc == "alias-admission-stamp" {
				row["stamp"] = 5
			}
			if tc == "alias-lifetime" {
				row["incarnation"], row["serving_seq"] = 2, 1
			}
			if tc == "alias-admission-lifetime" {
				row["incarnation"], row["serving_seq"] = 1, 0
			}
			body, _ := json.Marshal(map[string]any{"v": 1, "box": "peer", "eip": "192.0.2.2", "hosts": map[string]any{host: row}})
			if strings.Contains(tc, "admission") {
				body = append([]byte(`{"box_role":"serve","admitted":true,"drained":false,`), body[1:]...)
			}
			putJSON(t, s, edgesfile.Key("peer"), string(body))
			m := newHomeMap(s, "local")
			refreshHomeMap(t, m)
			e.homes.Store(m)
			req := httptest.NewRequest(http.MethodGet, "https://"+host+"/", nil)
			key := []byte("group-name-test-key-32-bytes-long!")
			if tc == "catchall-hop" {
				m.keyCurrent = key
				req.Header.Set(hopHeader, "1")
				req.Header.Set(hopAuthHeader, signHop(key, host, time.Now()))
			}
			if tc == "catchall-door" {
				req = req.WithContext(context.WithValue(req.Context(), doorCallerKey{}, doorCaller{Account: "abc", App: "shop"}))
			}
			if tc == "catchall-backhaul" {
				m.keyCurrent = key
				tr := peer.Client().Transport.(*http.Transport).Clone()
				tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, network, peer.Listener.Addr().String())
				}
				e.backhaulTransports.Store("192.0.2.2", tr)
				t.Cleanup(tr.CloseIdleConnections)
			}
			w := httptest.NewRecorder()
			e.ServeHTTP(w, req)
			want := "local|"
			if tc == "catchall-backhaul" {
				want = "peer"
			}
			if w.Code != 200 || !strings.HasPrefix(w.Body.String(), want) {
				t.Fatalf("legacy response = %d %q, want %s", w.Code, w.Body.String(), want)
			}
		})
	}
}

func TestGroupNamesClosedCatchallChildren(t *testing.T) {
	for _, alias := range []bool{false, true} {
		t.Run(fmt.Sprint(alias), func(t *testing.T) {
			e, err := New(openReg(t), nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(e.probers.Stop)
			s := release.NewDirStore(t.TempDir())
			body, _ := json.Marshal(map[string]any{"v": 1, "box": "closed", "eip": "192.0.2.1", "box_role": "booting", "admitted": false, "drained": false, "hosts": map[string]any{"*.example.com": map[string]any{"role": "home", "alias": alias, "wildcard": true, "account": "a", "app": "shop", "target_host": "shop.a.test"}}})
			putJSON(t, s, edgesfile.Key("closed"), string(body))
			m := newHomeMap(s, "local")
			refreshHomeMap(t, m)
			e.homes.Store(m)
			if got := m.resolveName("new.example.com", nil, false); got.State != edgesfile.NameHeld {
				t.Errorf("child = %+v, want held", got)
			}
			if _, ok := m.Owner("new.example.com"); ok {
				t.Error("closed child has dial owner")
			}
			w := httptest.NewRecorder()
			w.Header().Set(holderHeader, "old")
			e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://new.example.com/", nil))
			if w.Code != 503 || w.Header().Get("Retry-After") != "10" || w.Header().Get(holderHeader) != "" {
				t.Errorf("child response = %d %v", w.Code, w.Header())
			}
			putJSON(t, s, edgesfile.Key("exact"), `{"v":1,"box":"exact","eip":"192.0.2.2","hosts":{"new.example.com":{"role":"home","account":"b","app":"shop"}}}`)
			refreshHomeMap(t, m)
			if got := m.resolveName("new.example.com", nil, false); got.State != edgesfile.NameDialable || got.Serving.Box != "exact" {
				t.Errorf("exact did not win: %+v", got)
			}
		})
	}
}

func TestGroupNamesBeforeAdmission(t *testing.T) {
	for _, tc := range []struct {
		name, key, role             string
		alias, wildcard, localAlias bool
		want                        int
	}{
		{name: "closed route beats peer alias", key: "a.example.com", role: "home", want: 503},
		{name: "closed route beats local alias", key: "a.example.com", role: "home", localAlias: true, want: 503},
		{name: "held exact beats local catchall", key: "a.example.com", role: "home", alias: true, want: 503},
		{name: "cert only permits local catchall", key: "*.example.com", role: "wildcard", wildcard: true, want: 200},
		{name: "closed wildcard permits local catchall", key: "*.example.com", role: "home", wildcard: true, want: 200},
	} {
		for _, state := range []string{"booting", "drain", "platform", "unadmitted", "drained", "unknown", "malformed", "no-address", "partial-no-address", "stale"} {
			t.Run(tc.name+"/"+state, func(t *testing.T) {
				reg := openReg(t)
				app := e2eApp(t, "local-b")
				primary := "*.example.com"
				if tc.localAlias {
					primary = "local.other.net"
				}
				if err := reg.Upsert(registry.Route{Host: primary, Account: "b", App: "shop", Kind: "service", Status: "ready", Addr: app.Listener.Addr().String()}); err != nil {
					t.Fatal(err)
				}
				if tc.localAlias {
					if err := reg.UpsertAlias(registry.RouteAlias{Alias: "a.example.com", Host: primary, Account: "b", App: "shop", DNSStatus: "pointing"}); err != nil {
						t.Fatal(err)
					}
				}
				e, err := New(reg, nil)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(e.probers.Stop)
				s := release.NewDirStore(t.TempDir())
				f := map[string]any{"v": 1, "box": "a-closed", "eip": "192.0.2.1", "box_role": state, "admitted": false, "drained": false, "hosts": map[string]any{tc.key: map[string]any{"role": tc.role, "alias": tc.alias, "wildcard": tc.wildcard, "account": "a", "app": "shop", "target_host": "primary.a.net", "stamp": 99}}}
				switch state {
				case "unadmitted":
					f["box_role"] = "serve"
				case "malformed":
					f["admitted"] = "true"
				case "no-address":
					f["box_role"], f["admitted"], f["eip"] = "serve", true, ""
				case "partial-no-address":
					delete(f, "box_role")
					delete(f, "admitted")
					f["drained"], f["eip"] = true, ""
				case "drained":
					f["box_role"], f["admitted"], f["drained"] = "serve", true, true
				case "stale":
					f["box_role"] = "booting"
					f["generation"] = time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
				}
				b, _ := json.Marshal(f)
				putJSON(t, s, edgesfile.Key("a-closed"), string(b))
				if tc.name == "closed route beats peer alias" {
					putJSON(t, s, edgesfile.Key("z-alias"), `{"v":1,"box":"z-alias","eip":"192.0.2.2","hosts":{"a.example.com":{"role":"home","alias":true,"account":"b","app":"shop","target_host":"b.other.net"}}}`)
				}
				m := newHomeMap(s, "local")
				refreshHomeMap(t, m)
				e.homes.Store(m)
				if tc.wildcard && !slices.Contains(m.WildcardParents(), "example.com") {
					t.Error("closed certificate parent lost")
				}
				if tc.key == "a.example.com" {
					ip, box, ok := m.ExactHome(tc.key)
					if !ok || ip != "" || box != "" {
						t.Errorf("ExactHome = %q %q %v; want held", ip, box, ok)
					}
					if _, ok := m.Owner(tc.key); ok {
						t.Error("closed owner authorized a dial")
					}
					if _, ok := m.AssetsFor(tc.key, time.Now()); ok {
						t.Error("closed assets authorized")
					}
				}
				w := httptest.NewRecorder()
				w.Header().Set(holderHeader, "old")
				e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://a.example.com/", nil))
				if w.Code != tc.want {
					t.Errorf("ServeHTTP = %d %q; want %d", w.Code, w.Body.String(), tc.want)
				}
				if tc.want == 503 && (w.Header().Get("Retry-After") != "10" || w.Header().Get(holderHeader) != "") {
					t.Errorf("refusal headers %v", w.Header())
				}
				if tc.want == 200 && !strings.HasPrefix(w.Body.String(), "local-b|") {
					t.Errorf("wrong owner: %s", w.Body.String())
				}
				if tc.want == 503 {
					key := []byte("group-name-test-key-32-bytes-long!")
					m.keyCurrent = key
					req := httptest.NewRequest(http.MethodGet, "https://a.example.com/", nil)
					req.Header.Set(hopHeader, "1")
					req.Header.Set(hopAuthHeader, signHop(key, "a.example.com", time.Now()))
					hopped := httptest.NewRecorder()
					e.ServeHTTP(hopped, req)
					if hopped.Code != 503 || hopped.Header().Get(holderHeader) != "" || hopped.Header().Get("Retry-After") != "10" {
						t.Errorf("signed hop bypassed held ownership: %d %v", hopped.Code, hopped.Header())
					}
				}

			})
		}
	}
	for _, tc := range []struct {
		name, owner, target string
		alias               bool
		want                bool
	}{
		{name: "same owner supplies dial", owner: "a", want: true},
		{name: "unknown path owner cannot borrow dial", want: false},
		{name: "foreign owner cannot borrow dial", owner: "foreign", want: false},
		{name: "same alias target supplies dial", owner: "a", target: "primary.a.net", alias: true, want: true},
		{name: "different alias target cannot borrow dial", owner: "a", target: "other.a.net", alias: true, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := release.NewDirStore(t.TempDir())
			for _, box := range []string{"a-closed", "z-open"} {
				closed := box == "a-closed"
				account, target, stamp := "a", "primary.a.net", int64(1)
				if closed {
					account, target, stamp = tc.owner, tc.target, 99
					if !tc.alias {
						target = ""
					}
				} else if !tc.alias {
					target = ""
				}
				f := map[string]any{"v": 1, "box": box, "eip": "192.0.2.3", "box_role": "serve", "admitted": !closed, "drained": false,
					"hosts": map[string]any{"a.example.com": map[string]any{"role": "home", "account": account, "app": "shop", "alias": tc.alias, "target_host": target, "stamp": stamp}}}
				body, _ := json.Marshal(f)
				putJSON(t, s, edgesfile.Key(box), string(body))
			}
			m := newHomeMap(s, "observer")
			refreshHomeMap(t, m)
			ip, box, exact := m.ExactHome("a.example.com")
			if !exact || (ip != "") != tc.want || (tc.want && box != "z-open") {
				t.Fatalf("ExactHome %q %q %v", ip, box, exact)
			}
			_, owned := m.Owner("a.example.com")
			if owned != tc.want {
				t.Fatalf("Owner eligible=%v", owned)
			}
			snap, err := edgesfile.ReadSnapshot(t.Context(), s)
			if err != nil {
				t.Fatal(err)
			}
			won, _, err := edgesfile.ElectHomesForEveryReader(snap.Files)
			if err != nil || (won["a.example.com"].Box != "") != tc.want {
				t.Fatalf("console election %v %v", won, err)
			}
		})
	}
	t.Run("closed wildcard cannot mask a peer catchall", func(t *testing.T) {
		s := release.NewDirStore(t.TempDir())
		putJSON(t, s, edgesfile.Key("a-closed"), `{"v":1,"box":"a-closed","eip":"192.0.2.1","box_role":"booting","admitted":false,"drained":false,"hosts":{"*.example.com":{"role":"home","account":"a","app":"shop","stamp":99}}}`)
		putJSON(t, s, edgesfile.Key("z-open"), `{"v":1,"box":"z-open","eip":"192.0.2.2","hosts":{"*.example.com":{"role":"home","alias":true,"account":"b","app":"shop","target_host":"b.other.net"}}}`)
		m := newHomeMap(s, "observer")
		refreshHomeMap(t, m)
		owner, ok := m.Owner("new.example.com")
		acct, ip, box := owner.Account, owner.Dial, owner.Box
		if !ok || acct != "b" || ip != "192.0.2.2" || box != "z-open" {
			t.Fatalf("peer catchall %s %s %s %v", acct, ip, box, ok)
		}
	})

	t.Run("legacy local catchall keeps its answer", func(t *testing.T) {
		reg := openReg(t)
		app := e2eApp(t, "local-b")
		if err := reg.Upsert(registry.Route{Host: "*.example.com", Account: "b", App: "shop", Kind: "service", Status: "ready", Addr: app.Listener.Addr().String()}); err != nil {
			t.Fatal(err)
		}
		e, err := New(reg, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(e.probers.Stop)
		s := release.NewDirStore(t.TempDir())
		putJSON(t, s, edgesfile.Key("peer"), `{"v":1,"box":"peer","eip":"192.0.2.2","hosts":{"*.example.com":{"role":"home","account":"a","app":"shop","stamp":99}}}`)
		m := newHomeMap(s, "local")
		refreshHomeMap(t, m)
		e.homes.Store(m)
		w := httptest.NewRecorder()
		e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://a.example.com/", nil))
		if w.Code != 200 || !strings.HasPrefix(w.Body.String(), "local-b|") {
			t.Fatalf("legacy catchall: %d %s", w.Code, w.Body.String())
		}
	})

}
