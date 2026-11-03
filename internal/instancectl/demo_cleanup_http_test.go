package instancectl

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/registry"
)

func TestDemoPurgeHTTP(t *testing.T) {
	d := demo.Descriptor{ID: "AAAAAAAAAAAAAAAAAAAAAA", Host: "bright-otter-42.example.com", Lifetime: "life", ExpiresAt: 1800000000}
	wire, _ := json.Marshal(DemoPurgeRequest{Demo: d})
	for _, tc := range []struct {
		name, body string
		guard      bool
		want       int
	}{
		{"missing-guard", string(wire), false, 409},
		{"nothing-present", string(wire), true, 204},
		{"unknown", `{"unexpected":1}`, true, 400},
		{"trailing", string(wire) + `{}`, true, 400},
		{"oversize", `{"jobs":["` + strings.Repeat("x", 17000) + `"]}`, true, 400},
		{"many-jobs", `{"jobs":["` + strings.Repeat(`x","`, 61) + `x"]}`, true, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			s := &Server{DemoBox: true, DemoConfig: demo.Config{Account: "shop", Fleet: "demo", Domain: "example.com"}, DataRoot: t.TempDir(), DemoRunRoot: t.TempDir(), CgroupRoot: t.TempDir(), HostDemo: func(string) (*registry.Route, error) { calls++; return nil, nil }}
			if tc.guard {
				s.DemoPurgeGuard = func(ctx context.Context, f func() error) error { return f() }
			}
			out := httptest.NewRecorder()
			s.Handler().ServeHTTP(out, httptest.NewRequest("POST", "/demo-purge", strings.NewReader(tc.body)))
			if out.Code != tc.want {
				t.Fatalf("status=%d: %s", out.Code, out.Body.String())
			}
			if tc.want != 204 && calls != 0 {
				t.Fatal("refused request reached registry")
			}
		})
	}
}

func TestDemoHeldStartHTTP(t *testing.T) {
	for _, status := range []string{"releasing", "ready", "absent"} {
		t.Run(status, func(t *testing.T) {
			next := false
			s := &Server{DemoBox: true, HostDemo: func(string) (*registry.Route, error) {
				if status == "absent" {
					return nil, nil
				}
				return &registry.Route{DemoID: "AAAAAAAAAAAAAAAAAAAAAA", Status: status, HoldOp: "demo-retire/AAAAAAAAAAAAAAAAAAAAAA"}, nil
			}}
			out := httptest.NewRecorder()
			s.demoHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { next = true; w.WriteHeader(204) })).ServeHTTP(out, httptest.NewRequest("POST", "/start?host=bright-otter-42.example.com", nil))
			if status != "ready" {
				out = httptest.NewRecorder()
				s.Handler().ServeHTTP(out, httptest.NewRequest("POST", "/start?host=bright-otter-42.example.com", nil))
			}
			if status == "ready" {
				if !next || out.Code != 204 {
					t.Fatal("ready route refused")
				}
			} else if next || out.Code != 409 {
				t.Fatal("held or absent route reached start")
			}
		})
	}
}
