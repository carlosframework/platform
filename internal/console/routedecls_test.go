package console

import (
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/demo"
)

// checkDeclRegistration compares what each configuration registered with
// what routeDecls says it should have. registered[i] is the route patterns
// the server built with cfgs[i] registered. It reports:
//   - an empty declaration list;
//   - a declaration whose gate is not in routeGates (a group disconnected
//     from the gates the matrix flips);
//   - a gate in routeGates the matrix never turns on, or never turns off;
//   - a declaration no configuration registers (its gate never holds);
//   - for each configuration, a declaration whose gate holds that was not
//     registered, and a registered pattern no holding declaration names (a
//     registration outside the list).
func checkDeclRegistration(decls []routeDecl, cfgs []Config, registered [][]string) []string {
	var problems []string
	if len(decls) == 0 {
		return []string{"routeDecls is empty"}
	}
	if len(cfgs) != len(registered) {
		return []string{fmt.Sprintf("%d configurations but %d registrations", len(cfgs), len(registered))}
	}
	for _, d := range decls {
		if d.Gate != nil && !slices.Contains(routeGates, d.Gate) {
			problems = append(problems, fmt.Sprintf("%s: gate %q is not in routeGates", d.Pattern, d.Gate.name))
		}
	}
	for _, g := range routeGates {
		on, off := false, false
		for _, c := range cfgs {
			if g.holds(c) {
				on = true
			} else {
				off = true
			}
		}
		if !on || !off {
			problems = append(problems, fmt.Sprintf("gate %q is never %s in the configuration matrix", g.name, map[bool]string{true: "off", false: "on"}[on]))
		}
	}
	holds := func(d routeDecl, c Config) bool { return d.Gate == nil || d.Gate.holds(c) }
	for _, d := range decls {
		ever := false
		for _, c := range cfgs {
			ever = ever || holds(d, c)
		}
		if !ever {
			problems = append(problems, fmt.Sprintf("%s: no configuration registers it (gate %q never holds)", d.Pattern, d.Gate.name))
		}
	}
	for i, c := range cfgs {
		want := map[string]bool{}
		for _, d := range decls {
			if holds(d, c) {
				want[d.Pattern] = true
			}
		}
		got := map[string]bool{}
		for _, p := range registered[i] {
			got[p] = true
			if !want[p] {
				problems = append(problems, fmt.Sprintf("configuration %d: %s is registered but no declaration whose gate holds names it", i, p))
			}
		}
		for p := range want {
			if !got[p] {
				problems = append(problems, fmt.Sprintf("configuration %d: %s is declared and its gate holds, but it was not registered", i, p))
			}
		}
	}
	slices.Sort(problems)
	return problems
}

// TestRouteDeclsMatchRegistrations: under every configuration of the
// matrix, the routes NewServer registered (claimEntries of kind route) are
// exactly the declarations whose gate holds; every gate is on in one
// configuration and off in another; every declaration is registered in at
// least one.
func TestRouteDeclsMatchRegistrations(t *testing.T) {
	if len(routeDecls) == 0 {
		t.Fatal("routeDecls is empty")
	}
	base := func(*testing.T) Config {
		return Config{Origin: "https://console.example", Keymail: "https://keymail.example"}
	}
	demoCfg := func(t *testing.T) Config {
		c := demoTestDeploymentConfig(t)
		c.Keymail = "https://keymail.example"
		return c
	}
	matrix := []struct {
		name string
		cfg  func(t *testing.T) Config
	}{
		{"default", base},
		{"host-claim", func(t *testing.T) Config { c := base(t); c.HostClaim = true; return c }},
		{"host-claim-region-ha", func(t *testing.T) Config { c := base(t); c.HostClaim, c.RegionHA = true, true; return c }},
		{"moves", func(t *testing.T) Config { c := base(t); c.MovesEnabled = true; return c }},
		{"instance-usage", func(t *testing.T) Config { c := base(t); c.InstanceUsage = true; return c }},
		{"demo", demoCfg},
		// A host-claim console refuses demos at startup (validateDemoConfig),
		// so demos and host claims together are a demo box: gateDemo
		// holds through Demo.BoxMode while gateNoHostClaim does not.
		{"demo-box-host-claim", func(t *testing.T) Config { c := demoCfg(t); c.Demo.Enabled = false; c.HostClaim = true; return c }},
	}
	var cfgs []Config
	var registered [][]string
	for _, tc := range matrix {
		cfg := tc.cfg(t)
		st := openTestStore(t)
		if cfg.Demo.Enabled {
			st, _ = demoTestStore(t)
		}
		if cfg.HostClaim {
			var err error
			st, err = OpenGated(filepath.Join(t.TempDir(), tc.name+".db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { st.Close() })
		}
		s, err := NewServer(cfg, st)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		var got []string
		linkDoors := 0
		for _, e := range s.claimEntries.snapshot() {
			if e.Kind == "route" {
				got = append(got, e.Pattern)
				// A kindLink door is registered behind linkRoute, its one
				// gate, and no other route is.
				behindLinkRoute := strings.Contains(e.Handler, ".linkRoute.")
				if linkDoorPatterns()[e.Pattern] != behindLinkRoute {
					t.Errorf("%s: %s is registered with handler %s; kindLink doors, and only they, go through linkRoute",
						tc.name, e.Pattern, e.Handler)
				}
				if behindLinkRoute {
					linkDoors++
				}
			}
		}
		if linkDoors != len(linkDoorPatterns()) {
			t.Errorf("%s: %d routes registered behind linkRoute, want the %d kindLink doors", tc.name, linkDoors, len(linkDoorPatterns()))
		}
		cfgs = append(cfgs, s.cfg)
		registered = append(registered, got)
	}
	if problems := checkDeclRegistration(routeDecls, cfgs, registered); len(problems) > 0 {
		for i, tc := range matrix {
			t.Logf("configuration %d is %s", i, tc.name)
		}
		for _, p := range problems {
			t.Error(p)
		}
	}
}

// TestCheckDeclRegistrationRefuses: the comparison reports each way the
// declarations and the registrations can part company.
func TestCheckDeclRegistrationRefuses(t *testing.T) {
	h := func(*Server, http.ResponseWriter, *http.Request) {}
	// Off and on for every gate in routeGates.
	flip := []Config{{}, {HostClaim: true, RegionHA: true, MovesEnabled: true, InstanceUsage: true, Demo: demo.Config{Enabled: true}}}
	decls := []routeDecl{
		{Pattern: "GET /a", Handler: h},
		{Pattern: "GET /b", Gate: gateHostClaim, Handler: h},
	}
	clean := [][]string{{"GET /a"}, {"GET /a", "GET /b"}}
	if p := checkDeclRegistration(decls, flip, clean); len(p) != 0 {
		t.Fatalf("matching declarations and registrations reported %q", p)
	}
	orphan := &routeGate{"orphan", func(Config) bool { return true }}
	for _, c := range []struct {
		name       string
		decls      []routeDecl
		cfgs       []Config
		registered [][]string
		want       string
	}{
		{"empty list", nil, flip, clean, "routeDecls is empty"},
		{"gate never true",
			append(slices.Clone(decls), routeDecl{Pattern: "GET /c", Gate: gateMoves, Handler: h}),
			[]Config{{}, {HostClaim: true}}, [][]string{{"GET /a"}, {"GET /a", "GET /b"}},
			`GET /c: no configuration registers it (gate "moves" never holds)`},
		{"gate the matrix never flips",
			decls, []Config{{}, {HostClaim: true}}, clean,
			`gate "moves" is never on in the configuration matrix`},
		{"disconnected group",
			append(slices.Clone(decls), routeDecl{Pattern: "GET /d", Gate: orphan, Handler: h}),
			flip, [][]string{{"GET /a", "GET /d"}, {"GET /a", "GET /b", "GET /d"}},
			`GET /d: gate "orphan" is not in routeGates`},
		{"direct registration",
			decls, flip, [][]string{{"GET /a", "GET /direct"}, {"GET /a", "GET /b"}},
			"configuration 0: GET /direct is registered but no declaration whose gate holds names it"},
		{"declared but not registered",
			decls, flip, [][]string{{"GET /a"}, {"GET /a"}},
			"configuration 1: GET /b is declared and its gate holds, but it was not registered"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := checkDeclRegistration(c.decls, c.cfgs, c.registered)
			if !slices.Contains(p, c.want) {
				t.Errorf("want %q among %q", c.want, p)
			}
		})
	}
}
