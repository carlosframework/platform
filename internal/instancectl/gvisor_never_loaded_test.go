package instancectl

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/execsandbox"
)

// A systemd-mode box stops the gVisor sibling of every run. Its template's
// empty ExecStart= makes systemd log "Refusing" whenever the name is loaded,
// so a sibling systemd does not hold, with no cgroup and no drop-in, is
// proven gone without its name reaching systemctl. Every other answer keeps
// the show/stop proof.
func TestGVisorSiblingNeverLoadedIsNotNamed(t *testing.T) {
	const host = "hs-ie.example"
	sibling := GVisorUnitName(host)
	if !strings.Contains(sibling, `\x2d`) {
		t.Fatalf("fixture must exercise an escaped name: %s", sibling)
	}
	for _, tc := range []struct {
		name      string
		listing   string
		listErr   error
		cgroup    bool
		dropIn    bool
		wantNamed bool
	}{
		{name: "unlisted", listing: "carlos-instance-gvisor@other.example.service loaded inactive dead x\n"},
		{name: "empty listing", listing: ""},
		{name: "listed escaped name", listing: sibling + " loaded inactive dead carlos gVisor demo instance\n", wantNamed: true},
		{name: "listed with marker column", listing: "● " + sibling + " loaded failed failed x\n", wantNamed: true},
		{name: "cgroup present", cgroup: true, wantNamed: true},
		{name: "drop-in present", dropIn: true, wantNamed: true},
		{name: "listing error", listErr: errors.New("bus"), wantNamed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			s := &Server{CgroupRoot: t.TempDir(), DropInDir: t.TempDir(), SandboxEffective: execsandbox.EffectiveSystemd}
			s.removeSandbox = func(string) error { return nil }
			s.Systemctl = func(_ context.Context, args ...string) (string, error) {
				calls = append(calls, strings.Join(args, " "))
				if args[0] == "list-units" {
					return tc.listing, tc.listErr
				}
				return systemd257Stopped(args[len(args)-1]), nil
			}
			if tc.cgroup {
				if err := os.MkdirAll(filepath.Join(s.CgroupRoot, parentSlices, SliceName(host), sibling), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if tc.dropIn {
				if err := os.MkdirAll(filepath.Join(s.DropInDir, sibling+".d"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.stopRunFamilies(context.Background(), host); err != nil {
				t.Fatal(err)
			}
			named := false
			for _, c := range calls {
				if strings.HasPrefix(c, "list-units") {
					if !strings.HasSuffix(c, " "+UnitPrefixGVisor+"*.service") || strings.Contains(c, `\`) {
						t.Fatalf("listing must ask the family glob, not the escaped name: %q", c)
					}
					continue
				}
				if strings.Contains(c, sibling) {
					named = true
				}
			}
			if named != tc.wantNamed {
				t.Fatalf("gVisor name passed to systemctl = %v, want %v\n%s", named, tc.wantNamed, strings.Join(calls, "\n"))
			}
			if !strings.Contains(strings.Join(calls, "\n"), "stop "+UnitName(RoleRun, host)) {
				t.Fatalf("native run not stopped:\n%s", strings.Join(calls, "\n"))
			}
		})
	}
}

// The best-effort stop (a fence that could not be taken) and demo cleanup
// follow the same rule.
func TestGVisorSiblingNeverLoadedBestEffortAndDemo(t *testing.T) {
	const host = "hs-ie.example"
	sibling := GVisorUnitName(host)
	var calls []string
	s := &Server{CgroupRoot: t.TempDir(), DropInDir: t.TempDir(), SandboxEffective: execsandbox.EffectiveSystemd}
	s.removeSandbox = func(string) error { return nil }
	s.Systemctl = func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		if args[0] == "list-units" {
			return "", nil
		}
		return systemd257Stopped(args[len(args)-1]), nil
	}
	s.stopRunFamiliesBestEffort(context.Background(), host)
	if _, err := s.stopDemoUnits(context.Background(), host); err != nil {
		t.Fatal(err)
	}
	for _, c := range calls {
		if !strings.HasPrefix(c, "list-units") && strings.Contains(c, sibling) {
			t.Fatalf("gVisor name passed to systemctl: %q\n%s", c, strings.Join(calls, "\n"))
		}
	}
}
