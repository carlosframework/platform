//go:build linux

package host

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/hostenv"
)

// TestGroupMaintenanceAppsDomain: in-place maintenance assembles the
// member's own host.env through the group allowlist (#1091). A host.env
// carrying a valid apps domain, or an empty one, is a valid configuration;
// a value the seed would refuse is refused here too.
func TestGroupMaintenanceAppsDomain(t *testing.T) {
	cases := []struct {
		name, value string
		set, valid  bool
	}{
		{"control", "", false, true},
		{"present-empty", "", true, true},
	}
	for _, c := range appsDomainBoundary() {
		cases = append(cases, struct {
			name, value string
			set, valid  bool
		}{c.value[:min(len(c.value), 20)], c.value, true, c.valid})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, _, cmd := maintenancePrepareFixture(t)
			path := filepath.Join(f.a.etcDir, "carlos", "host.env")
			if tc.set {
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				env, err := hostenv.Parse(b)
				if err != nil {
					t.Fatal(err)
				}
				env["PLATFORM_APPS_DOMAIN"] = tc.value
				// Render refuses nothing here: every boundary value is in its safe set.
				if b, err = hostenv.Render(env); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, b, 0600); err != nil {
					t.Fatal(err)
				}
			}
			raw, err := runMaintenanceVerb(cmd, "prepare", nil)
			if !tc.valid {
				if !errors.Is(err, hostenv.ErrValue) {
					t.Fatalf("prepare with %q: %v (%s), want ErrValue", tc.value, err, raw)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				Config string `json:"config_check"`
			}
			if err := json.Unmarshal(raw, &got); err != nil || got.Config != "valid" {
				t.Fatalf("config_check %q (%v): %s", got.Config, err, raw)
			}
		})
	}
}
