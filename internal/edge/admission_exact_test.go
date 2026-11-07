package edge

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

func TestAdmissionExactNameStopsPeerWildcard(t *testing.T) {
	for _, alias := range []bool{false, true} {
		nameClass := "route"
		if alias {
			nameClass = "alias"
		}
		for _, state := range []struct {
			name, role string
			admitted   bool
			closed     bool
		}{
			{"booting", "booting", false, true},
			{"not-admitted", "serve", false, true},
			{"drain", "drain", true, true},
			{"platform", "platform", true, true},
			{"admitted", "serve", true, false},
			{"legacy", "", false, false},
		} {
			t.Run(nameClass+"/"+state.name, func(t *testing.T) {
				const host = "a.example.com"
				primary := host
				if alias {
					primary = "shop.acct-a.example.net"
				}
				s := newBackhaulSceneWith(t, backhaulSceneExtra{
					certs: []string{host, "b.example.com"},
					homeRoutes: []registry.Route{{Host: primary, Account: "acct-a", App: "shop", Kind: "service", Status: "ready",
						Addr: e2eApp(t, "acct-a").Listener.Addr().String()}},
					farRoutes: []registry.Route{{Host: "*.example.com", Account: "acct-w", App: "shop", Kind: "service", Status: "ready",
						Addr: e2eApp(t, "acct-w").Listener.Addr().String()}},
				})
				if alias {
					if err := s.a.reg.UpsertAlias(registry.RouteAlias{Alias: host, Host: primary, Account: "acct-a", App: "shop"}); err != nil {
						t.Fatal(err)
					}
					if err := s.a.edge.Reload(); err != nil {
						t.Fatal(err)
					}
				}
				file := map[string]any{"v": 1, "box": "annie", "eip": s.aEIP, "hosts": map[string]any{
					host: map[string]any{"role": "home", "account": "acct-a", "app": "shop", "alias": alias, "target_host": primary},
				}}
				if state.role != "" {
					file["box_role"], file["admitted"], file["drained"] = state.role, state.admitted, false
				}
				body, err := json.Marshal(file)
				if err != nil {
					t.Fatal(err)
				}
				putJSON(t, s.seed, "control/edges/annie.json", string(body))
				putJSON(t, s.seed, "control/edges/betty.json", `{"v":1,"box":"betty","eip":"127.0.0.3","box_role":"serve","admitted":true,"drained":false,"hosts":{"*.example.com":{"role":"home","account":"acct-w","app":"shop"}}}`)
				s.converge(t)
				observer := newHomeMap(s.seed, "observer")
				refreshHomeMap(t, observer)
				for label, m := range map[string]*homeMap{"peer": s.b.homes, "observer": observer} {
					entry, held := m.lookupHome(host)
					eip, box, exact := m.ExactHome(host)
					owner, owned := m.Owner(host)
					acct := owner.Account
					if state.closed {
						if !held || entry.dial || entry.eip != "" || entry.box != "" {
							t.Errorf("%s lookupHome = %+v, %v; want held with no dial target", label, entry, held)
						}
						if !exact || eip != "" || box != "" {
							t.Errorf("%s ExactHome = %q/%q/%v; want held with no dial target", label, eip, box, exact)
						}
						if owned || acct != "" {
							t.Errorf("%s Owner = %q/%v; closed exact name must not resolve to another account", label, acct, owned)
						}
					} else if !held || !entry.dial || !exact || eip != s.aEIP || box != "annie" || !owned || acct != "acct-a" {
						t.Errorf("%s eligible exact home changed: %+v, %v; %s/%s/%v; %s/%v", label, entry, held, eip, box, exact, acct, owned)
					}
				}
				resp, got := rgDo(t, s.b, http.MethodGet, "https://"+host+"/", nil, nil)
				if state.closed {
					if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "10" ||
						resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get(holderHeader) != "" ||
						got != "This service is starting. Try again later.\n" {
						t.Errorf("peer response = %d %v %q; want admission refusal without holder identity", resp.StatusCode, resp.Header, got)
					}
					far, err := New(openReg(t), nil)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(far.probers.Stop)
					far.homes.Store(observer)
					tr := far.backhaulTransport("127.0.0.3")
					tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
						return (&net.Dialer{}).DialContext(ctx, network, s.b.tlsAddr)
					}
					t.Cleanup(tr.CloseIdleConnections)
					w := httptest.NewRecorder()
					w.Header().Set(holderHeader, "stale-holder")
					far.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://"+host+"/", nil))
					if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "10" ||
						w.Header().Get("Cache-Control") != "no-store" || w.Header().Get(holderHeader) != "" ||
						w.Body.String() != "This service is starting. Try again later.\n" {
						t.Errorf("far response = %d %v %q; want admission refusal without holder identity", w.Code, w.Header(), w.Body.String())
					}
					if calls := s.a.calls.Load(); calls != 0 {
						t.Errorf("closed home received %d calls; want no dial", calls)
					}
				} else if resp.StatusCode != http.StatusOK || !strings.HasPrefix(got, "acct-a|") {
					t.Errorf("eligible exact response = %d %q; want acct-a", resp.StatusCode, got)
				}
				resp, got = rgDo(t, s.b, http.MethodGet, "https://b.example.com/", nil, nil)
				if resp.StatusCode != http.StatusOK || !strings.HasPrefix(got, "acct-w|") {
					t.Errorf("unclaimed wildcard child = %d %q; want acct-w", resp.StatusCode, got)
				}
			})
		}
	}
}
