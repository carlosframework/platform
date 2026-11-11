package host

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// unitValues is every value a unit gives key (section-qualified, as
// "[Unit]Before"), split on whitespace, in file order. An empty assignment
// resets the list, as in systemd.
func unitValues(body, key string) []string {
	var out []string
	section := ""
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			section = line
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || section+strings.TrimSpace(k) != key {
			continue
		}
		if strings.TrimSpace(v) == "" {
			out = nil
			continue
		}
		out = append(out, strings.Fields(v)...)
	}
	return out
}

// Spec §9 "Units": systemd stops a unit only after the stops ordered before
// it have finished, so a tenant unit that misses Before= would start its
// stop while the drain is still running and drop the requests the drain
// exists to keep.
func TestTenantUnitsStopAfterTheIngressDrain(t *testing.T) {
	names, err := unitNames()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(names, ingressDrainUnit) {
		t.Fatalf("%s is not embedded", ingressDrainUnit)
	}
	tenants := 0
	for _, name := range names {
		if name == ingressDrainUnit {
			continue
		}
		body := readUnit(t, name)
		if !slices.Contains(unitValues(body, "[Unit]BindsTo"), systemEdgeUnit+".service") {
			continue
		}
		tenants++
		if !slices.Contains(unitValues(body, "[Unit]Before"), ingressDrainUnit) {
			t.Errorf("%s is bound to the edge and lacks Before=%s", name, ingressDrainUnit)
		}
	}
	// Twelve today; the floor catches a parser that finds none.
	if tenants < 12 {
		t.Errorf("found %d tenant units bound to the edge, want at least 12", tenants)
	}
	edge := readUnit(t, systemEdgeUnit+".service")
	if !slices.Contains(unitValues(edge, "[Unit]Upholds"), ingressDrainUnit) {
		t.Errorf("%s lacks Upholds=%s", systemEdgeUnit, ingressDrainUnit)
	}
}

func TestIngressDrainUnitShape(t *testing.T) {
	u := readUnit(t, ingressDrainUnit)
	for key, want := range map[string]string{
		"[Unit]BindsTo":            "carlos-edge.service",
		"[Unit]After":              "carlos-edge.service",
		"[Service]Type":            "oneshot",
		"[Service]RemainAfterExit": "yes",
		"[Service]ExecStart":       "/bin/true",
		"[Service]ExecStop":        "-/opt/carlos/carlos __ingress-drain",
		"[Service]TimeoutStopSec":  "170",
		"[Service]User":            "carlos",
		"[Service]Group":           "carlos",
		// Only the drain socket is dialled.
		"[Service]RestrictAddressFamilies": "AF_UNIX",
		"[Install]WantedBy":                "carlos-edge.service",
	} {
		if got := strings.Join(unitValues(u, key), " "); got != want {
			t.Errorf("%s %s = %q, want %q", ingressDrainUnit, key, got, want)
		}
	}
	// An empty bounding set, written out, and no ambient capability.
	if !hasDirective(u, "CapabilityBoundingSet=") || len(unitValues(u, "[Service]CapabilityBoundingSet")) != 0 {
		t.Errorf("%s must carry an empty CapabilityBoundingSet=", ingressDrainUnit)
	}
	if strings.Contains(u, "AmbientCapabilities") {
		t.Errorf("%s must not grant AmbientCapabilities", ingressDrainUnit)
	}
	// The edge's hardening, line for line.
	edge := readUnit(t, systemEdgeUnit+".service")
	for _, key := range []string{"NoNewPrivileges", "ProtectSystem", "ProtectHome", "PrivateTmp", "PrivateDevices",
		"ProtectClock", "ProtectHostname", "ProtectKernelTunables", "ProtectKernelModules", "ProtectKernelLogs",
		"ProtectProc", "RestrictNamespaces", "RestrictRealtime", "LockPersonality", "MemoryDenyWriteExecute",
		"SystemCallFilter", "SystemCallErrorNumber", "SystemCallArchitectures"} {
		want := unitValues(edge, "[Service]"+key)
		if len(want) == 0 {
			t.Fatalf("%s has no %s to copy", systemEdgeUnit, key)
		}
		if got := unitValues(u, "[Service]"+key); !slices.Equal(got, want) {
			t.Errorf("%s %s = %v, want the edge's %v", ingressDrainUnit, key, got, want)
		}
	}
	// It writes nothing, so it is given nowhere to write.
	if len(unitValues(u, "[Service]ReadWritePaths")) != 0 {
		t.Errorf("%s needs no writable path", ingressDrainUnit)
	}
}

// The drain unit is enabled with the others (its WantedBy= adds it to the
// edge's start) and never started by bootstrap or an apply's arm: BindsTo=
// would pull the edge up with it, and bootstrap must not start the edge.
// The apply starts it by restarting the edge after daemon-reload
// (Upholds=). Group members install and enable it like any box.
func TestIngressDrainUnitIsEnabledNotArmed(t *testing.T) {
	plan := currentBootstrapPlan()
	if !slices.Contains(plan.Enabled, ingressDrainUnit) {
		t.Errorf("plan does not enable %s: %v", ingressDrainUnit, plan.Enabled)
	}
	if slices.Contains(plan.Armed, ingressDrainUnit) {
		t.Errorf("plan starts %s, which would start the edge: %v", ingressDrainUnit, plan.Armed)
	}
	if groupAutomaticUnit(ingressDrainUnit) || !slices.Contains(groupManualUnits(plan.Enabled), ingressDrainUnit) {
		t.Errorf("group members must install and enable %s", ingressDrainUnit)
	}
}

// Spec §5.3: apply installs the drain unit with the others, and the edge
// restart after daemon-reload is what starts it; a rollback to a build
// without it disables, stops and removes it, as any unit the newer set
// added.
func TestApplyInstallsTheIngressDrainUnitBeforeTheEdgeRestart(t *testing.T) {
	f, _ := applyHappy(t)
	staged := filepath.Join(f.a.stagingDir(), "carlos")
	f.answer["plan:"+staged] = strings.Replace(f.answer["plan:"+staged], `"carlos-new-only.path"`, `"carlos-new-only.path","`+ingressDrainUnit+`"`, 1)
	f.answer["units:"+staged] += " " + ingressDrainUnit
	unitFile := filepath.Join(f.a.etcDir, "systemd", "system", ingressDrainUnit)
	installedAtReload := false
	orig := f.a.ops.systemctl
	f.a.ops.systemctl = func(args ...string) (string, error) {
		if args[0] == "daemon-reload" && !installedAtReload {
			_, err := os.Stat(unitFile)
			installedAtReload = err == nil
		}
		return orig(args...)
	}
	if err := f.a.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if !installedAtReload {
		t.Fatalf("%s not installed by the first daemon-reload", ingressDrainUnit)
	}
	joined := strings.Join(f.calls, "\n")
	reload := strings.Index(joined, "systemctl daemon-reload")
	restart := strings.Index(joined, "systemctl restart carlos-edge")
	enable := strings.Index(joined, "systemctl enable ")
	if !(reload >= 0 && reload < restart && restart < enable) {
		t.Fatalf("want daemon-reload, restart of the edge, then enable:\n%s", joined)
	}
	if !strings.Contains(joined[enable:], ingressDrainUnit) {
		t.Errorf("%s not enabled:\n%s", ingressDrainUnit, joined)
	}
	for _, c := range f.calls {
		if strings.HasPrefix(c, "systemctl start ") && strings.Contains(c, ingressDrainUnit) {
			t.Errorf("apply started %s itself, which would start a stopped edge: %s", ingressDrainUnit, c)
		}
	}
}

func TestRollbackRemovesTheIngressDrainUnitTheNewerSetAdded(t *testing.T) {
	f, _ := applyHappy(t)
	staged := filepath.Join(f.a.stagingDir(), "carlos")
	f.answer["units:"+staged] += " " + ingressDrainUnit
	// v2 never comes up; v1 does, so the gate failure is a rollback.
	f.edgeUp = false
	orig := f.a.ops.systemctl
	f.a.ops.systemctl = func(args ...string) (string, error) {
		if args[0] == "restart" {
			if b, _ := os.ReadFile(systemBinaryPath(f.a.optDir)); strings.Contains(string(b), "carlos v1") {
				f.edgeUp = true
			}
		}
		return orig(args...)
	}
	if err := f.a.Run(context.Background(), false); err == nil {
		t.Fatal("a failed gate must exit non-zero")
	}
	if !f.called("systemctl disable --now " + ingressDrainUnit) {
		t.Errorf("rollback did not disable and stop %s:\n%s", ingressDrainUnit, strings.Join(f.calls, "\n"))
	}
	if _, err := os.Stat(filepath.Join(f.a.etcDir, "systemd", "system", ingressDrainUnit)); err == nil {
		t.Errorf("%s survived the rollback", ingressDrainUnit)
	}
}
