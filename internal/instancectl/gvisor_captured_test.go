package instancectl

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/execsandbox"
)

func TestGVisorCapturedProbe257(t *testing.T) {
	gvisorCapturedUnit257(t, "probe", ProbeDirName, roleProbe)
}
func TestGVisorCapturedRun257(t *testing.T) {
	gvisorCapturedUnit257(t, "run", "bright-otter-42.example.com", RoleRun)
}
func gvisorCapturedUnit257(t *testing.T, kind, host string, role Role) {
	pin, err := execsandbox.RunscFor("linux-arm64")
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"before", "active"} {
		for _, suffix := range []string{"show", "all.show"} {
			t.Run(state+"/"+suffix, func(t *testing.T) {
				b, err := os.ReadFile("../host/testdata/gvisor-systemd257/" + kind + "-" + state + "." + suffix)
				if err != nil {
					t.Fatal(err)
				}
				raw := string(b)
				if err := gvisorUnitShown(raw, host, role, pin, gvisorTestLayout(t, host, role)); err != nil {
					t.Fatal("captured probe refused", err)
				}
				for key, want := range gvisorUnitProperties(host, role) {
					if want == "" {
						continue
					}
					lines := strings.Split(raw, "\n")
					var kept []string
					for _, line := range lines {
						if !strings.HasPrefix(line, key+"=") {
							kept = append(kept, line)
						}
					}
					if gvisorUnitShown(strings.Join(kept, "\n"), host, role, pin, gvisorTestLayout(t, host, role)) == nil {
						t.Fatal("accepted missing required property", key)
					}
				}
				for _, key := range []string{"ExecCondition", "ExecStartPost", "ExecReload"} {
					if gvisorUnitShown(raw+"\n"+key+"=/bin/true\n", host, role, pin, gvisorTestLayout(t, host, role)) == nil {
						t.Fatal("accepted unexpected command", key)
					}
				}
			})
		}
		b, err := os.ReadFile("../host/testdata/gvisor-systemd257/" + kind + "-" + state + ".cat")
		if err != nil {
			t.Fatal(err)
		}
		if err := gvisorCommandSource(string(b), host, role, pin); err != nil {
			t.Fatal(err)
		}
		if err := gvisorProbeOutputShown(string(b)); role == roleProbe && err != nil {
			t.Fatal(err)
		}
	}
}

func TestGVisorCapturedProbeTermination257(t *testing.T) {
	b, err := os.ReadFile("../host/testdata/gvisor-systemd257/probe-before.show")
	if err != nil {
		t.Fatal(err)
	}
	raw := string(b)
	s := &Server{CgroupRoot: t.TempDir(), Systemctl: func(context.Context, ...string) (string, error) { return raw, nil }}
	if err := s.proveGVisorProbeGone(t.Context()); err != nil {
		t.Fatal("omitted empty Job/ControlGroup/InvocationID refused", err)
	}
	for _, field := range []string{"Job=12", "MainPID=12", "ControlPID=12", "ActiveState=active"} {
		old := raw
		k, _, _ := strings.Cut(field, "=")
		var lines []string
		for _, line := range strings.Split(raw, "\n") {
			if !strings.HasPrefix(line, k+"=") {
				lines = append(lines, line)
			}
		}
		raw = strings.Join(lines, "\n") + "\n" + field
		if s.proveGVisorProbeGone(t.Context()) == nil {
			t.Fatal("accepted unsettled state", field)
		}
		raw = old
	}
}

func TestGVisorMaterializesParentBeforeKernelReadback(t *testing.T) {
	s, _ := gvisorStartFixture(t)
	host := "demo.example"
	unit := GVisorUnitName(host)
	parent := filepath.Join(s.CgroupRoot, parentSlices, SliceName(host))
	values := map[string][]byte{}
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !e.IsDir() {
			b, err := os.ReadFile(filepath.Join(parent, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			values[e.Name()] = b
			os.Remove(filepath.Join(parent, e.Name()))
		}
	}
	if err := os.RemoveAll(filepath.Join(parent, unit)); err != nil {
		t.Fatal(err)
	}
	real := s.Systemctl
	materialized := false
	s.Systemctl = func(ctx context.Context, args ...string) (string, error) {
		if len(args) == 2 && args[0] == "start" && args[1] == SliceName(host) {
			materialized = true
			for name, b := range values {
				if err := os.WriteFile(filepath.Join(parent, name), b, 0600); err != nil {
					t.Fatal(err)
				}
			}
			return "", nil
		}
		return real(ctx, args...)
	}
	if err := s.assertGVisorUnit(t.Context(), host, unit); err != nil {
		t.Fatal(err)
	}
	if !materialized {
		t.Fatal("parent controller files were not materialized before readback")
	}
}
