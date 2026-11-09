package host

import (
	"context"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

func TestParseExecSandboxHost(t *testing.T) {
	for _, mode := range []string{"", "auto", "systemd", "gvisor", "bad"} {
		c, e, err := execSandboxConfig(func(k string) string {
			if k == "CARLOS_EXEC_SANDBOX" {
				return mode
			}
			return ""
		})
		if mode == "bad" {
			if err == nil || !strings.Contains(err.Error(), "EXEC-SANDBOX-CONFIG") {
				t.Fatal(err)
			}
			continue
		}
		if mode == "gvisor" {
			if err != execsandbox.ErrUnsupported {
				t.Fatal(err)
			}
			if e != execsandbox.EffectiveGVisor {
				t.Fatal(e)
			}
		} else if e != execsandbox.EffectiveSystemd || err != nil {
			t.Fatalf("%s: %v", e, err)
		}
		if mode == "" && c != execsandbox.Auto {
			t.Fatal(c)
		}
	}
}

func TestSandboxIncompleteAdmissionControlEnvironment(t *testing.T) {
	raw, err := unitsFS.ReadFile("units/" + claimControlUnit)
	if err != nil {
		t.Fatal(err)
	}
	for _, cfg := range []claimUnitSettings{{}, {enabled: true, data: "/data", opt: "/opt/carlos"}, {demo: demo.Config{Account: "demo", Fleet: "dev", Domain: "demo.example"}}} {
		content := string(claimUnitContent(claimControlUnit, raw, cfg))
		if strings.Count(content, claimControlEnvironment) != 1 {
			t.Fatal(content)
		}
	}
}

func TestSandboxIncompleteAdmissionAgent(t *testing.T) {
	ctx := context.Background()
	called := 0
	next := func(context.Context, registry.Route) error { called++; return nil }
	for _, demoBox := range []bool{false, true} {
		env := map[string]string{"CARLOS_EXEC_SANDBOX": "invalid"}
		if demoBox {
			env["CARLOS_DEMO_BOX"] = "1"
			env["CARLOS_DEMO_ACCOUNT"] = "demo"
			env["CARLOS_DEMO_FLEET"] = "dev"
			env["CARLOS_DEMO_DOMAIN"] = "demo.example"
		}
		_, mode, err := execSandboxConfig(func(k string) string { return env[k] })
		env["CARLOS_EXEC_SANDBOX"] = "systemd"
		gate := sandboxRouteGate(mode, err, nil, next)
		if e := gate(ctx, registry.Route{}); e != execsandbox.ErrConfig {
			t.Fatal(e)
		}
		spawn := sandboxExecGate(mode, err, nil, gate, func(context.Context, string, string) error { called++; return nil })
		if e := spawn(ctx, "demo.example", "v1"); e != execsandbox.ErrConfig {
			t.Fatal(e)
		}
	}
	if called != 0 {
		t.Fatal("invalid config reached next gate")
	}
	if err := sandboxRouteGate(execsandbox.EffectiveGVisor, nil, nil, next)(ctx, registry.Route{}); err != execsandbox.ErrUnsupported {
		t.Fatal(err)
	}
	if err := sandboxRouteGate(execsandbox.EffectiveSystemd, nil, nil, next)(ctx, registry.Route{}); err != nil || called != 1 {
		t.Fatalf("systemd: %v %d", err, called)
	}
}

func TestSandboxIncompleteAdmissionClaimsConfig(t *testing.T) {
	env := map[string]string{"CARLOS_EXEC_SANDBOX": "gvisor", "CARLOS_DEMO_BOX": "1", "CARLOS_DEMO_ACCOUNT": "demo", "CARLOS_DEMO_FLEET": "dev", "CARLOS_DEMO_DOMAIN": "demo.example", "CARLOS_HOST_CLAIM": "1"}
	configured, effective, err := execSandboxConfig(func(k string) string { return env[k] })
	if configured != execsandbox.GVisor || effective != execsandbox.EffectiveGVisor || err != execsandbox.ErrClaims {
		t.Fatalf("%s %s %v", configured, effective, err)
	}
}

func TestAgentLaunchAllowedHostRoutes(t *testing.T) {
	facts := activator.LayoutInputs{DataDir: "/data"}
	base := registry.Route{Host: "demo.example", DemoID: "demo", Hibernate: true, DBPath: provision.NestedDBPath("/data", "demo.example"), Socket: "/run/carlos/instances/demo.example/app.sock"}
	calls := 0
	gate := sandboxRouteGate(execsandbox.EffectiveGVisor, nil, &facts, func(context.Context, registry.Route) error { calls++; return nil })
	for _, tc := range []struct {
		name    string
		change  func(*registry.Route)
		allowed bool
	}{
		{"nested demo", func(*registry.Route) {}, true},
		{"ordinary", func(r *registry.Route) { r.DemoID = "" }, false},
		{"rootfs", func(r *registry.Route) { r.Runtime = registry.RuntimeRootfsV1 }, false},
		{"sidecar", func(r *registry.Route) { r.Kind = "sidecar" }, false},
		{"flat", func(r *registry.Route) {
			r.DBPath = provision.DefaultDBPath("/data", r.Host)
			r.Socket = "/run/carlos/" + r.Host + ".sock"
		}, false},
		{"foreign", func(r *registry.Route) { r.Socket = "/somewhere/app.sock" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := base
			tc.change(&rt)
			if err := gate(context.Background(), rt); (err == nil) != tc.allowed {
				t.Fatalf("allowed=%v: %v", tc.allowed, err)
			}
		})
	}
	if calls != 1 {
		t.Fatalf("admitted %d", calls)
	}
}
