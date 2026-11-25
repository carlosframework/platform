//go:build linux

package host

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/hostenv"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// TestManagedRefusedKeepsMaintenance (final wave, Astra P2-1): a managed box
// whose host.env also says CARLOS_BOX_REFERENCE=group takes the refused
// path at the agent's one decision. Every later consumer follows that
// decision: automatic updates stay armed, the heartbeat and metrics label
// are the fleet label (no group identity resolution), and workloads stay
// refused. The same environment on a BYO box keeps group behaviour.
func TestManagedRefusedKeepsMaintenance(t *testing.T) {
	f := newJoinFixture(t)
	env := map[string]string{
		hostenv.BoxReference: hostenv.GroupReference,
		"CARLOS_FLEET":       f.m.ID.Fleet,
		"CARLOS_FLEET_BOX":   f.m.ID.Label,
	}
	getenv := func(k string) string { return env[k] }
	resolved := 0
	prevIdentity := groupIdentity
	groupIdentity = func() (string, string, error) { resolved++; return "", "", errNoGroupReference }
	t.Cleanup(func() { groupIdentity = prevIdentity })
	// The box's live /etc carries a group marker too.
	etc := t.TempDir()
	if err := os.MkdirAll(filepath.Join(etc, "carlos"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(etc, "carlos", "group.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	prevEtc := liveEtc
	liveEtc = etc
	t.Cleanup(func() { liveEtc = prevEtc })
	prevArmed := armedAgentStartup.Load()
	t.Cleanup(func() { armedAgentStartup.Store(prevArmed) })

	// BYO first: group reference consumers act as before.
	armedAgentStartup.Store(&agentStartup{})
	if newSystemLeg(nil, nil, getenv, t.TempDir(), t.TempDir()) != nil {
		t.Fatal("BYO group box armed automatic updates")
	}
	if !groupReferenced(getenv) {
		t.Fatal("BYO group reference ignored")
	}
	byoEnv := func(string) string { return "" }
	if newSystemLeg(nil, nil, byoEnv, t.TempDir(), t.TempDir()) != nil || !groupMarkerPresent(liveEtc) {
		t.Fatal("BYO group marker ignored")
	}

	// Managed: the entry decision refuses the join for the group setting.
	startup, err := decideAgentStartup(context.Background(), f.m.Root, f.m.Path("etc/carlos/group.json"), getenv, f.door, f.logf)
	if err != nil || startup.join == nil || !startup.join.refused {
		t.Fatalf("decision: %+v %v", startup, err)
	}
	armedAgentStartup.Store(&startup)

	// Updates stay on, for the reference and for the marker. Other etc
	// roots (staging trees, the root apply) are unaffected.
	if newSystemLeg(nil, nil, getenv, t.TempDir(), t.TempDir()) == nil || groupMarkerPresent(liveEtc) {
		t.Fatal("automatic updates off on a managed box with group configuration")
	}
	staging := t.TempDir()
	if err := os.MkdirAll(filepath.Join(staging, "carlos"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staging, "carlos", "group.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !groupMarkerPresent(staging) {
		t.Fatal("another etc root's marker ignored")
	}
	// The heartbeat publishes under the fleet label, with no group identity
	// resolution.
	s := release.NewDirStore(t.TempDir())
	reg := openTestRegistry(t)
	if err := groupStatusTick(context.Background(), s, reg, status.Probes{MachineID: "m"}, false, f.m.ID.Label, getenv); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	if resolved != 0 {
		t.Fatal("resolved a group identity on a managed box")
	}
	raw, _, err := s.Get(context.Background(), "status/boxes/"+f.m.ID.Label+".json")
	if err != nil {
		t.Fatalf("heartbeat not published under the fleet label: %v", err)
	}
	var beat status.Box
	if json.Unmarshal(raw, &beat) != nil || beat.Label != f.m.ID.Label {
		t.Fatalf("heartbeat label %q", beat.Label)
	}
	if got := metricsBoxLabel(getenv, "m"); got != f.m.ID.Label {
		t.Fatalf("metrics label %q", got)
	}
	// Workloads stay refused.
	svc, eb := &activator.Service{}, &activator.ExecBackend{}
	startup.join.bind(svc, eb)
	rt := registry.Route{Host: "shop.example.com", Kind: "instance"}
	if !startup.join.Joining() || svc.TenantAdmitted() || eb.TenantStartAllowed(rt) {
		t.Fatal("the refused path opened a workload predicate")
	}
}
