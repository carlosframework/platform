package host

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Parse sections and assignments, refusing duplicates that could override a
// safe-looking earlier value. Every required restriction is checked locally.
func TestDemoClaimSnapshotUnitContract(t *testing.T) {
	b, err := unitsFS.ReadFile("units/carlos-demo-snapshot@.service")
	if err != nil {
		t.Fatal(err)
	}
	props := map[string]string{}
	var filters []string
	section := ""
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			section = line
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			t.Fatalf("bad unit line %q", line)
		}
		key := section + "/" + k
		// The one list-valued key: an allow-list, then what it takes back
		// out (#527 Q5). Checked in order below.
		if key == "[Service]/SystemCallFilter" {
			filters = append(filters, v)
			continue
		}
		if _, exists := props[key]; exists {
			t.Fatalf("duplicate %s", key)
		}
		props[key] = v
	}
	want := map[string]string{
		"Type": "exec", "RemainAfterExit": "yes", "DynamicUser": "yes", "Restart": "no", "Slice": "system.slice",
		"ExecStart": "/snapshot-worker __demo-snapshot", "WorkingDirectory": "/work",
		"BindPaths":         "/var/lib/carlos-demo-snapshots/%i/work:/work",
		"BindReadOnlyPaths": "/opt/carlos/carlos:/snapshot-worker",
		"MemoryMax":         "268435456", "MemorySwapMax": "0", "CPUQuota": "50%", "TasksMax": "32",
		"RuntimeMaxSec": "120", "TimeoutStopSec": "5", "KillMode": "control-group", "SendSIGKILL": "yes", "OOMPolicy": "kill",
		"LimitFSIZE": "268435456", "UMask": "0077", "Environment": "HOME=/work TMPDIR=/work GOMEMLIMIT=192MiB",
		"PassEnvironment": "", "SetLoginEnvironment": "no", "StandardInput": "null", "StandardOutput": "null", "StandardError": "null",
		"ProtectSystem": "strict", "ProtectHome": "yes",
		"TemporaryFileSystem": "/data:ro /run:ro /var:ro /opt:ro /etc:ro /tmp:ro /dev/shm:ro /dev/mqueue:ro /dev/pts:ro",
		"PrivateDevices":      "yes", "PrivateIPC": "yes", "PrivatePIDs": "yes", "PrivateNetwork": "yes",
		"NetworkNamespacePath": "", "RestrictAddressFamilies": "AF_UNIX", "IPAddressDeny": "any", "IPAddressAllow": "",
		"CapabilityBoundingSet": "", "AmbientCapabilities": "", "NoNewPrivileges": "yes", "RestrictNamespaces": "yes",
		"ProtectControlGroups": "yes", "ProtectProc": "invisible", "ProcSubset": "pid",
		"ProtectKernelTunables": "yes", "ProtectKernelModules": "yes", "ProtectKernelLogs": "yes", "ProtectClock": "yes", "ProtectHostname": "yes",
		"RemoveIPC": "yes", "LockPersonality": "yes", "RestrictRealtime": "yes", "MemoryDenyWriteExecute": "yes", "SystemCallArchitectures": "native",
		"SystemCallErrorNumber": "ENOSYS",
	}
	if strings.Join(filters, "\n") != "@system-service\n~@keyring io_uring_setup io_uring_enter io_uring_register userfaultfd" {
		t.Errorf("SystemCallFilter lines = %q", filters)
	}
	for key := range props {
		if name, ok := strings.CutPrefix(key, "[Service]/"); ok {
			if _, known := want[name]; !known {
				t.Errorf("unreviewed service property %s", name)
			}
		}
	}
	for k, v := range want {
		if got, ok := props["[Service]/"+k]; !ok || got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	for _, k := range []string{"BindsTo", "After"} {
		if props["[Unit]/"+k] != "carlos-instance-control.service" {
			t.Error(k)
		}
	}
	if props["[Unit]/RequiresMountsFor"] != "/var/lib/carlos-demo-snapshots/%i/work" {
		t.Fatal("snapshot lacks mount ordering")
	}
	for k := range props {
		if strings.HasPrefix(k, "[Install]/") {
			t.Fatal("snapshot unit enables itself")
		}
	}
	for _, list := range [][]string{enabledUnits, ensureSystemArmed} {
		for _, name := range list {
			if strings.HasPrefix(name, "carlos-demo-snapshot") {
				t.Fatal("snapshot armed", name)
			}
		}
	}
	names, err := unitNames()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, name := range names {
		if name == "carlos-demo-snapshot@.service" {
			found = true
		}
	}
	if !found {
		t.Fatal("bootstrap omits snapshot unit")
	}
}

func TestDemoClaimSnapshotBootstrap(t *testing.T) {
	root := t.TempDir()
	// Snapshot scratch is installed only for a configured source demo box.
	etc := filepath.Join(root, "etc/carlos")
	if err := os.MkdirAll(etc, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(etc, "host.env"), []byte("CARLOS_DEMO_BOX=1\nCARLOS_DEMO_ACCOUNT=shop\nCARLOS_DEMO_FLEET=demo\nCARLOS_DEMO_DOMAIN=example.com\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := bootstrap(root, nil); err != nil {
		t.Fatal(err)
	}
	want, err := unitsFS.ReadFile("units/carlos-demo-snapshot@.service")
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(root, "etc/systemd/system/carlos-demo-snapshot@.service"))
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("staged snapshot template differs: %v", err)
	}
	control, err := os.ReadFile(filepath.Join(root, "etc/systemd/system/carlos-instance-control.service"))
	if err != nil {
		t.Fatal(err)
	}
	for _, directive := range []string{"StateDirectory=carlos-demo-snapshots", "StateDirectoryMode=0700"} {
		if !strings.Contains(string(control), "\n"+directive+"\n") {
			t.Fatal("root scratch not installed", directive)
		}
	}
}

func TestDemoClaimSnapshotCapabilityStaysOff(t *testing.T) {
	f := newClaimFixture(t)
	if f.w.claimActivator == nil || f.w.claimFreeze == nil || f.w.claimSnapshot == nil {
		t.Fatal("fixture must provide every callback")
	}
	if f.w.demoHeartbeat(time.Now()).ClaimCapability != "" {
		t.Fatal("snapshot advertised without root readiness")
	}
}
