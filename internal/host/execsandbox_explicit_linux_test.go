package host

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancectl"
)

const explicitDemoHostEnv = "CARLOS_DEMO_BOX=1\nCARLOS_DEMO_ACCOUNT=demo\nCARLOS_DEMO_FLEET=demo\nCARLOS_DEMO_DOMAIN=demo.example\n"

// TestDemoBoxSandboxMustBeExplicit is the gVisor flagship plan's slice 2.1
// table: a demo box × {unset, auto, systemd, gvisor} × {aware, older floor},
// each read from a real host.env through the reader root uses.
//
// Aware is this release's agent and control: unset and auto refuse with
// EXEC-SANDBOX-UNSET, so nothing is admitted until the box states a mode.
// The floor is what gates an update or a recovery onto another binary. It
// still resolves unset and auto to systemd, so an older aware release (the
// protocol 1 marker) passes it there and would run demos natively; an
// explicit gvisor is the one value the floor holds against an unaware
// binary, and the value an older aware release honours. That is why a demo
// box keeps an explicit value and nothing relies on auto.
func TestDemoBoxSandboxMustBeExplicit(t *testing.T) {
	aware := append([]byte("an aware release\n"), execsandbox.ProtocolMarker...)
	older := []byte("a release from before the exec-sandbox protocol\n")
	for _, tc := range []struct {
		name, line string
		configured execsandbox.Configured
		refused    error
		effective  execsandbox.Effective
	}{
		{"unset", "", execsandbox.Auto, execsandbox.ErrUnset, execsandbox.EffectiveSystemd},
		{"auto", "CARLOS_EXEC_SANDBOX=auto\n", execsandbox.Auto, execsandbox.ErrUnset, execsandbox.EffectiveSystemd},
		{"systemd", "CARLOS_EXEC_SANDBOX=systemd\n", execsandbox.Systemd, nil, execsandbox.EffectiveSystemd},
		{"gvisor", "CARLOS_EXEC_SANDBOX=gvisor\n", execsandbox.GVisor, nil, execsandbox.EffectiveGVisor},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "host.env")
			if err := os.WriteFile(path, []byte(explicitDemoHostEnv+tc.line), 0600); err != nil {
				t.Fatal(err)
			}
			read := func() (func(string) string, error) { return sandboxHostEnvironmentAt(path) }
			get, err := read()
			if err != nil {
				t.Fatal(err)
			}

			t.Run("aware", func(t *testing.T) {
				c, e, err := execSandboxConfig(get)
				if c != tc.configured || e != tc.effective || !sameRefusal(err, tc.refused) {
					t.Fatalf("agent: %s %s %v; want %s %s %v", c, e, err, tc.configured, tc.effective, tc.refused)
				}
				control := instancectl.SandboxSettingsFromEnvironment(get)
				if control.Configured != tc.configured || control.Effective != tc.effective || !sameRefusal(control.Err, tc.refused) {
					t.Fatalf("control: %+v; want %s %s %v", control, tc.configured, tc.effective, tc.refused)
				}
				// The refusal is a sandbox state root keeps serving, not a
				// demo configuration control would stop for.
				if _, _, err := instancectl.ControlConfig(get, control); err != nil {
					t.Fatalf("control configuration refused: %v", err)
				}
			})

			t.Run("older floor", func(t *testing.T) {
				a := systemApplier{sandboxEnvironment: read}
				floor, err := a.sandboxMode()
				if err != nil || floor != tc.effective {
					t.Fatalf("floor: %s %v; want %s", floor, err, tc.effective)
				}
				for _, bin := range []struct {
					name  string
					raw   []byte
					admit bool
				}{
					{"aware", aware, true},
					{"unaware", older, tc.effective != execsandbox.EffectiveGVisor},
				} {
					_, err := verifiedSandboxCandidate(bytes.NewReader(bin.raw), int64(len(bin.raw)), fmt.Sprintf("%x", sha256.Sum256(bin.raw)), floor)
					if (err == nil) != bin.admit {
						t.Fatalf("%s candidate: %v; want admitted %v", bin.name, err, bin.admit)
					}
				}
				// Recovery onto carlos.prev: an absent one is allowed only
				// where no awareness floor applies. (A present prev needs
				// root-owned directories, so the candidate check above
				// stands for it: both read the same protocol marker.)
				if err := sandboxAllowsPrev(read, filepath.Join(dir, "absent-prev")); (err == nil) != (tc.effective != execsandbox.EffectiveGVisor) {
					t.Fatalf("absent prev: %v", err)
				}
				// The installer fetches the pinned runsc set only for gvisor.
				if required, err := runscRequired(get); err != nil || required != (tc.effective == execsandbox.EffectiveGVisor) {
					t.Fatalf("installer: %v %v", required, err)
				}
				// What an aware binary's own parse makes of the line.
				if parsed, err := execsandbox.Parse(get); err != nil || parsed != tc.configured {
					t.Fatalf("parse: %s %v; want %s", parsed, err, tc.configured)
				}
			})
		})
	}
}

func sameRefusal(err, want error) bool {
	if want == nil {
		return err == nil
	}
	return errors.Is(err, want)
}

// TestDemoBoxSandboxUnsetStatus is slice 2.1's status field, through the
// production pieces: root's control server built from a demo box's
// host.env with no CARLOS_EXEC_SANDBOX, the agent's root client, and the
// layout report the box publishes. The box says its sandbox is unset, and is
// not ready.
func TestDemoBoxSandboxUnsetStatus(t *testing.T) {
	path := filepath.Join(t.TempDir(), "host.env")
	if err := os.WriteFile(path, []byte(explicitDemoHostEnv), 0600); err != nil {
		t.Fatal(err)
	}
	get, err := sandboxHostEnvironmentAt(path)
	if err != nil {
		t.Fatal(err)
	}
	settings := instancectl.SandboxSettingsFromEnvironment(get)
	cfg, _, err := instancectl.ControlConfig(get, settings)
	if err != nil {
		t.Fatal(err)
	}
	_, agentEffective, _ := execSandboxConfig(get)
	ctl := instancectl.NewClient("test", agentEffective)
	// One binary on a box: root and the agent run the same build.
	s := &instancectl.Server{Build: ctl.Build, SandboxConfigured: settings.Configured, SandboxEffective: settings.Effective, SandboxConfigErr: settings.Err, DemoBox: cfg.BoxMode(), DemoConfig: cfg}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	ctl.Dial = func(ctx context.Context, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", strings.TrimPrefix(srv.URL, "http://"))
	}
	armExecSandboxStatus(ctl.SandboxStatus)
	t.Cleanup(func() { armedExecSandboxStatus.Store(nil) })
	got := execSandboxStatusReport()
	if got == nil || got.Configured != string(execsandbox.Unset) || got.Ready || got.Blocked != execsandbox.ErrUnset.Error() {
		t.Fatalf("status %+v; want configured %q, not ready, blocked %q", got, execsandbox.Unset, execsandbox.ErrUnset)
	}
}
