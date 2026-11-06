//go:build linux

package host

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// This witness checks installed bytes and systemd's parsed restrictions. It
// does not launch a worker or prove runtime isolation, reservation or reaping.
// Those witnesses must accompany the root snapshot controller.
func TestDemoClaimSnapshotUnitDevWitness(t *testing.T) {
	if os.Getenv("CARLOS_DEMO_CLAIM_DEV_WITNESS") != "1" {
		t.Skip("R6: snapshot unit readback requires an explicitly designated systemd sandbox; runtime isolation remains unproven")
	}
	want, err := unitsFS.ReadFile("units/carlos-demo-snapshot@.service")
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile("/etc/systemd/system/carlos-demo-snapshot@.service")
	if err != nil || !bytes.Equal(want, got) {
		t.Fatal("install this binary's snapshot unit in the designated sandbox", err)
	}
	properties := map[string]string{
		"Slice": "system.slice", "DynamicUser": "yes", "MemoryMax": "268435456", "MemorySwapMax": "0", "CPUQuotaPerSecUSec": "500ms", "TasksMax": "32",
		"RuntimeMaxUSec": "2min", "TimeoutStopUSec": "5s", "KillMode": "control-group", "SendSIGKILL": "yes", "OOMPolicy": "kill",
		"LimitFSIZE": "268435456", "LimitFSIZESoft": "268435456", "WorkingDirectory": "/work",
		"ProtectSystem": "strict", "ProtectHome": "yes", "PrivateNetwork": "yes", "PrivateDevices": "yes", "PrivateIPC": "yes", "PrivatePIDs": "yes",
		"RestrictAddressFamilies": "AF_UNIX", "CapabilityBoundingSet": "", "AmbientCapabilities": "", "NoNewPrivileges": "yes",
		"RestrictNamespaces": "yes", "ProtectControlGroups": "yes", "ProtectProc": "invisible", "ProcSubset": "pid",
		"MemoryDenyWriteExecute": "yes", "NetworkNamespacePath": "", "JoinsNamespaceOf": "", "IPAddressAllow": "",
	}
	keys := make([]string, 0, len(properties))
	for key := range properties {
		keys = append(keys, key)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "systemctl", "show", "carlos-demo-snapshot@witness.service", "--property="+strings.Join(keys, ","))
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C", "SYSTEMD_COLORS=0", "SYSTEMD_PAGER="}
	raw, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("unit readback: %s %v", raw, err)
	}
	actual := map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		if key, value, ok := strings.Cut(line, "="); ok {
			actual[key] = value
		}
	}
	for key, value := range properties {
		if got, ok := actual[key]; !ok || got != value {
			t.Errorf("%s = %q, want %q", key, got, value)
		}
	}
}
