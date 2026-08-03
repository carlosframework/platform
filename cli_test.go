package main

// The ship-time capability declaration surface (cli.go): the one door an
// app's capability block gets into a release manifest through, and the
// refusals a human meets at their own terminal rather than on a box an hour
// later.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/caps"
	"github.com/carlosframework/platform/internal/release"
)

// writeCapsFile drops a capability block at a temp path and returns it.
func writeCapsFile(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "capabilities.json")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestReadCapabilitiesRefusals: everything the strict decoder and
// ValidCapabilities refuse is refused HERE, before resolveMode, before a byte
// crosses any wire and before release.Ship is called — and every refusal
// names the offending thing, because "invalid capabilities" tells an operator
// nothing about which line of their block to fix.
func TestReadCapabilitiesRefusals(t *testing.T) {
	cases := []struct {
		name  string
		body  string
		names string
	}{
		{"unknown capability name", `{"v":1,"daemon":true,"gpu":true}`, "gpu"},
		{"unsupported block version", `{"v":2,"daemon":true}`, "update the platform binary"},
		{"missing v", `{"daemon":true}`, `"v"`},
		{"not JSON at all", `not json`, "capabilities"},
		// The file holds EXACTLY the capabilities object — handing it a whole
		// manifest is refused (on the missing "v", which is checked before
		// the unknown-name sweep), never half-decoded into something.
		{"a whole manifest instead of the block", `{"schema":1,"app":"keymail"}`, `"v"`},
		{"non-privileged port", `{"v":1,"ports":[{"port":8080}]}`, "8080"},
		{"reserved port", `{"v":1,"ports":[{"port":22}]}`, "22"},
		{"reserved runtime_dir", `{"v":1,"runtime_dir":"carlos"}`, "carlos"},
		{"runtime_dir traversal", `{"v":1,"runtime_dir":"../etc"}`, "runtime_dir"},
		{"dbs with replicate app", `{"v":1,"data":{"replicate":"app","dbs":["x.db"]}}`, "dbs"},
		// An explicit null is refused rather than folded into "no
		// capabilities": a human who passed the flag meant to declare
		// something, and silently shipping nothing is config-that-lies.
		{"explicit null", `null`, "omit the flag"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := readCapabilities(writeCapsFile(t, c.body), "keymail")
			if err == nil {
				t.Fatalf("accepted %s, got %+v", c.body, got)
			}
			if !strings.Contains(err.Error(), c.names) {
				t.Fatalf("refusal %q does not contain %q", err, c.names)
			}
		})
	}

	if _, err := readCapabilities(filepath.Join(t.TempDir(), "nope.json"), "keymail"); err == nil {
		t.Fatal("a missing -capabilities file must be an error, not a silent nil")
	}

	// The app name reaches the gate: host_role derives a system user from it,
	// and an app name too long for one is refused at ship, where a human can
	// rename, rather than on a box where nobody can.
	long := strings.Repeat("a", 30)
	if _, err := readCapabilities(writeCapsFile(t, `{"v":1,"host_role":true}`), long); err == nil {
		t.Fatal("host_role on an over-long app name must be refused at ship")
	}
}

// TestReadCapabilitiesHappy: no flag means nil (and therefore a manifest
// byte-identical to yesterday's), and a valid block decodes whole.
func TestReadCapabilitiesHappy(t *testing.T) {
	got, err := readCapabilities("", "keymail")
	if err != nil || got != nil {
		t.Fatalf("no -capabilities = (%+v, %v), want (nil, nil)", got, err)
	}

	got, err = readCapabilities(writeCapsFile(t,
		`{"v":1,"command":"relay","daemon":true,"children":true,"runtime_dir":"keymail",`+
			`"ports":[{"port":25,"name":"mx"}],"data":{"replicate":"app"},"host_role":true}`), "keymail")
	if err != nil {
		t.Fatalf("readCapabilities: %v", err)
	}
	if got.V != 1 || got.Command != "relay" || !got.Daemon || !got.Children ||
		got.RuntimeDir != "keymail" || !got.HostRole {
		t.Fatalf("capabilities = %+v, want the declared block", got)
	}
	if len(got.Ports) != 1 || got.Ports[0].Port != 25 || got.Ports[0].Name != "mx" {
		t.Fatalf("ports = %+v, want [{25 mx}]", got.Ports)
	}
	if got.Data == nil || got.Data.Replicate != caps.DataReplicateApp {
		t.Fatalf("data = %+v, want replicate=app", got.Data)
	}
}

// TestShipDirectModeEmbedsTheCapabilityFile is the end-to-end direct-mode
// path: the flag's file lands in the immutable manifest in the bucket, and —
// the half that matters more — a ship WITHOUT the flag writes a manifest with
// no "capabilities" key at all. That second assertion is what keeps every
// re-ship of a pre-capabilities release idempotent: release.Ship's
// putImmutable compares bytes, so a manifest that grew an empty object would
// turn a harmless repeat into a permanent immutable-object conflict.
func TestShipDirectModeEmbedsTheCapabilityFile(t *testing.T) {
	clearDeploymentEnv(t)
	dir := t.TempDir()
	t.Setenv("CARLOS_DEPLOYMENT_DIR", dir)

	bin := filepath.Join(t.TempDir(), "carlos")
	if err := os.WriteFile(bin, []byte("binary bytes"), 0o755); err != nil {
		t.Fatal(err)
	}
	capsFile := writeCapsFile(t, `{"v":1,"daemon":true,"data":{"replicate":"platform","dbs":["console.db"]}}`)

	captureStdout(t)
	runShip([]string{"-app", "console", "-version", "abc1234", "-target", "linux-arm64",
		"-capabilities", capsFile, bin})
	runShip([]string{"-app", "console", "-version", "def5678", "-target", "linux-arm64", bin})

	ctx := context.Background()
	store := release.NewDirStore(dir)

	m, err := release.GetManifest(ctx, store, release.OpsAccount, "console", "abc1234")
	if err != nil {
		t.Fatalf("manifest: %v", err)
	}
	if m.Capabilities == nil || !m.Capabilities.Daemon {
		t.Fatalf("capabilities = %+v, want the declared block", m.Capabilities)
	}
	if d := m.Capabilities.Data; d == nil || d.Replicate != caps.DataReplicatePlatform ||
		len(d.DBs) != 1 || d.DBs[0] != "console.db" {
		t.Fatalf("data = %+v, want platform replication of console.db", d)
	}

	raw, _, err := store.Get(ctx, release.ManifestKey(release.OpsAccount, "console", "def5678"))
	if err != nil {
		t.Fatalf("read the flagless manifest: %v", err)
	}
	if strings.Contains(string(raw), "capabilities") {
		t.Fatalf("a ship with no -capabilities grew a key:\n%s", raw)
	}
}
