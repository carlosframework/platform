package host

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// expectedUnits is the contract for what bootstrap installs — a new unit file
// must be added here (and a removed one taken out) or TestUnitsEmbedComplete
// fails, so the embed directive and the fleet's unit set can't drift apart.
var expectedUnits = []string{
	"carlos-adopt.service",
	"carlos-adopt.timer",
	"carlos-app@.service",
	"carlos-app@.socket",
	"carlos-edge.service",
	"carlos-litestream.service",
	"carlos-restore-verify.service",
	"carlos-restore-verify.timer",
}

// requireUnixSockets skips a test when the sandbox forbids unix-socket
// creation (probe: net.Listen("unix") in a temp dir). None of the current
// tests need one; the helper is here for the host tests that will (agent
// serving loops), matching the pattern used across the repo.
func requireUnixSockets(t *testing.T) {
	t.Helper()
	l, err := net.Listen("unix", filepath.Join(t.TempDir(), "probe.sock"))
	if err != nil {
		if strings.Contains(err.Error(), "operation not permitted") {
			t.Skipf("sandbox forbids unix sockets: %v", err)
		}
		t.Fatalf("unix socket probe: %v", err)
	}
	l.Close()
}

func TestUnitsEmbedComplete(t *testing.T) {
	names, err := unitNames()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, n := range names {
		got[n] = true
	}
	for _, want := range expectedUnits {
		if !got[want] {
			t.Errorf("unit %s missing from the embed FS", want)
		}
	}
	if len(names) != len(expectedUnits) {
		t.Errorf("embed FS has %d units %v, expected list has %d — keep them in step", len(names), names, len(expectedUnits))
	}
}

func TestBootstrapWritesUnitsToStagingDir(t *testing.T) {
	root := t.TempDir()
	if err := bootstrap(root); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}

	unitDir := filepath.Join(root, "etc", "systemd", "system")
	for _, name := range expectedUnits {
		b, err := os.ReadFile(filepath.Join(unitDir, name))
		if err != nil {
			t.Errorf("unit not installed: %v", err)
			continue
		}
		content := string(b)
		// Only the edge binds privileged ports; every other unit must not
		// carry the capability.
		if name == "carlos-edge.service" {
			if !strings.Contains(content, "AmbientCapabilities=CAP_NET_BIND_SERVICE") {
				t.Errorf("%s: missing AmbientCapabilities=CAP_NET_BIND_SERVICE", name)
			}
		} else if strings.Contains(content, "CAP_NET_BIND_SERVICE") {
			t.Errorf("%s: must not carry CAP_NET_BIND_SERVICE", name)
		}
	}

	// The edge unit is the agent role.
	edge, err := os.ReadFile(filepath.Join(unitDir, "carlos-edge.service"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"ExecStart=/opt/carlos/carlos agent",
		"EnvironmentFile=-/etc/carlos/host.env",
		"ProtectSystem=strict",
		"ReadWritePaths=/data /run/carlos",
		"NoNewPrivileges=yes",
		"MemoryDenyWriteExecute=yes",
		"SystemCallFilter=@system-service",
		"User=carlos",
		"Restart=always",
	} {
		if !strings.Contains(string(edge), want) {
			t.Errorf("carlos-edge.service: missing %q", want)
		}
	}

	// The tenant socket unit: systemd owns the listener as carlos so the
	// edge can connect and tenants can't reach each other (the whole point).
	sockUnit, err := os.ReadFile(filepath.Join(unitDir, "carlos-app@.socket"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"ListenStream=/run/carlos/apps/%i.sock",
		"SocketUser=carlos",
		"SocketMode=0600",
		"WantedBy=sockets.target",
	} {
		if !strings.Contains(string(sockUnit), want) {
			t.Errorf("carlos-app@.socket: missing %q", want)
		}
	}

	// The standard dirs.
	for _, d := range []string{
		filepath.Join(root, "data"),
		filepath.Join(root, "opt", "carlos", "versions"),
		filepath.Join(root, "opt", "carlos", "live"),
		filepath.Join(root, "etc", "carlos"),
		filepath.Join(root, "run", "carlos"),
		filepath.Join(root, "run", "carlos", "apps"),
	} {
		fi, err := os.Stat(d)
		if err != nil {
			t.Errorf("dir not created: %v", err)
			continue
		}
		if !fi.IsDir() {
			t.Errorf("%s: not a directory", d)
		}
	}

	// The tmpfiles.d entry that keeps /run/carlos across reboots.
	tf, err := os.ReadFile(filepath.Join(root, "etc", "tmpfiles.d", "carlos.conf"))
	if err != nil {
		t.Fatalf("tmpfiles conf: %v", err)
	}
	if !strings.Contains(string(tf), "/run/carlos") {
		t.Errorf("tmpfiles conf %q does not mention /run/carlos", tf)
	}
	if !strings.Contains(string(tf), "/run/carlos/apps") {
		t.Errorf("tmpfiles conf %q does not keep the tenant socket dir", tf)
	}
}

// ---- Task 8: statusTick — the loop's pure part -----------------------------

// TestStatusTickWritesBoxAndPublishesOnlyWhenAsked is the plan's Step-1 test:
// statusTick against a DirStore + fixture registry must always land the
// box's own snapshot under status/boxes/, but only land the merged
// status/fleet.json (+ the embedded page assets PublishFleet ships beside
// it) when publish=true — publish=false is the "another box holds the
// lease" tick, which must still self-report without touching the fleet-wide
// objects.
func TestStatusTickWritesBoxAndPublishesOnlyWhenAsked(t *testing.T) {
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Route{Host: "a.example.com", Kind: "static"}); err != nil {
		t.Fatal(err)
	}

	store := release.NewDirStore(t.TempDir())
	probes := status.Probes{MachineID: "test-machine"}
	ctx := context.Background()

	if err := statusTick(ctx, store, reg, probes, false); err != nil {
		t.Fatalf("statusTick (publish=false): %v", err)
	}
	boxes, err := store.List(ctx, "status/boxes/")
	if err != nil {
		t.Fatalf("List status/boxes/: %v", err)
	}
	if len(boxes) != 1 {
		t.Fatalf("status/boxes/ = %v, want exactly one snapshot", boxes)
	}
	if _, _, err := store.Get(ctx, "status/fleet.json"); err == nil {
		t.Error("publish=false must not write status/fleet.json")
	}

	if err := statusTick(ctx, store, reg, probes, true); err != nil {
		t.Fatalf("statusTick (publish=true): %v", err)
	}
	for _, key := range []string{"status/fleet.json", "status/index.html", "status/status.css"} {
		if _, _, err := store.Get(ctx, key); err != nil {
			t.Errorf("publish=true must write %s: %v", key, err)
		}
	}
	// The box snapshot count must stay at one: the second tick republishes
	// the SAME box's key (WriteBox is last-writer-wins on the label), not a
	// second file.
	boxes, err = store.List(ctx, "status/boxes/")
	if err != nil {
		t.Fatalf("List status/boxes/ after publish tick: %v", err)
	}
	if len(boxes) != 1 {
		t.Errorf("status/boxes/ = %v after second tick, want still exactly one snapshot", boxes)
	}
}

func TestBootstrapIdempotent(t *testing.T) {
	root := t.TempDir()
	if err := bootstrap(root); err != nil {
		t.Fatalf("first bootstrap: %v", err)
	}
	if err := bootstrap(root); err != nil {
		t.Fatalf("second bootstrap: %v", err)
	}
	// Still all present after the re-run.
	for _, name := range expectedUnits {
		if _, err := os.Stat(filepath.Join(root, "etc", "systemd", "system", name)); err != nil {
			t.Errorf("after re-run: %v", err)
		}
	}
}
