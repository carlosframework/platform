package host

import (
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// runAgent's choice of the Service's fleet state (fleetWakeFor), from the
// box's environment as runAgent resolves it (resolveFleetIdentity once):
// a box on a fleet whose identity is invalid refuses its labelled wakes
// (branch review R2, Paul's ruling: refuse up front); only a box that is
// not on a fleet at all skips the record check.
func TestFleetWakeForTheBoxEnvironment(t *testing.T) {
	store := release.NewDirStore(t.TempDir())
	for _, tc := range []struct {
		name      string
		env       map[string]string
		want      activator.FleetWakeMode
		wantFleet string
		wantLabel string
		errHas    string
	}{
		{"platform box", map[string]string{"CARLOS_REGION": "eu"}, activator.FleetWakeNone, "", "", ""},
		{"no region at all", map[string]string{}, activator.FleetWakeNone, "", "", ""},
		{"fleet box", map[string]string{"CARLOS_FLEET": "pi", "CARLOS_FLEET_BOX": "pi-1", "CARLOS_REGION": "fleet/pi"}, activator.FleetWakeCheck, "pi", "pi-1", ""},
		{"invalid box label", map[string]string{"CARLOS_FLEET": "pi", "CARLOS_FLEET_BOX": "Bad_Box", "CARLOS_REGION": "fleet/pi"}, activator.FleetWakeUnknown, "pi", "", "Bad_Box"},
		{"label not derivable", map[string]string{"CARLOS_FLEET": "pi", "CARLOS_TUNNEL_NAME": "pi-box"}, activator.FleetWakeUnknown, "pi", "", "CARLOS_TUNNEL_NAME"},
		{"invalid fleet name", map[string]string{"CARLOS_FLEET": "Pi Fleet", "CARLOS_FLEET_BOX": "pi-1"}, activator.FleetWakeUnknown, "Pi Fleet", "", "not a valid fleet name"},
		{"fleet region, CARLOS_FLEET unset", map[string]string{"CARLOS_REGION": "fleet/pi"}, activator.FleetWakeUnknown, "pi", "", "CARLOS_FLEET"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			getenv := func(k string) string { return tc.env[k] }
			identity, identErr := resolveFleetIdentity(getenv)
			got := fleetWakeFor(getenv, identity, identErr, store)
			if got.Mode != tc.want {
				t.Fatalf("mode = %d, want %d (%+v)", got.Mode, tc.want, got)
			}
			if got.Fleet != tc.wantFleet || got.Label != tc.wantLabel {
				t.Fatalf("fleet %q label %q, want %q %q", got.Fleet, got.Label, tc.wantFleet, tc.wantLabel)
			}
			switch tc.want {
			case activator.FleetWakeCheck:
				if got.Record == nil {
					t.Fatal("a fleet box with a known label has no record reader")
				}
			case activator.FleetWakeUnknown:
				if got.Err == nil || !strings.Contains(got.Err.Error(), tc.errHas) {
					t.Fatalf("err = %v, want it to name %q", got.Err, tc.errHas)
				}
				if got.Record == nil {
					t.Fatal("a fleet box with an invalid identity has no record reader for the unlabelled wake fence")
				}
			}
		})
	}
	// A fleet box whose deployment store did not open still checks: its
	// reader refuses every labelled wake.
	getenv := func(k string) string {
		return map[string]string{"CARLOS_FLEET": "pi", "CARLOS_FLEET_BOX": "pi-1"}[k]
	}
	identity, identErr := resolveFleetIdentity(getenv)
	if identErr != nil {
		t.Fatal(identErr)
	}
	got := fleetWakeFor(getenv, identity, identErr, nil)
	if got.Mode != activator.FleetWakeCheck || got.Record == nil {
		t.Fatalf("no store: %+v, want a check whose reader refuses", got)
	}
	if _, err := got.Record(t.Context(), registry.Route{Host: "shop.example.com", Account: "bab", App: "shop"}); err == nil {
		t.Fatal("a nil store's reader read a record")
	}
}
