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
		dropInDir bool
		wantNamed bool
	}{
		{name: "unlisted", listing: "carlos-instance-gvisor@other.example.service loaded inactive dead x\n"},
		{name: "empty listing", listing: ""},
		{name: "listed escaped name", listing: sibling + " loaded inactive dead carlos gVisor demo instance\n", wantNamed: true},
		{name: "listed with marker column", listing: "● " + sibling + " loaded failed failed x\n", wantNamed: true},
		{name: "cgroup present", cgroup: true, wantNamed: true},
		{name: "drop-in present", dropIn: true, wantNamed: true},
		{name: "empty drop-in directory", dropInDir: true},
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
			if tc.dropIn || tc.dropInDir {
				if err := os.MkdirAll(filepath.Join(s.DropInDir, sibling+".d"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if tc.dropIn {
				if err := os.WriteFile(filepath.Join(s.DropInDir, sibling+".d", gvisorDropInName), []byte("[Service]\n"), 0o644); err != nil {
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

// The gVisor probe unit, between probes, has no drop-in, and its installed
// template has an empty ExecStart on a gVisor-mode box: naming it to
// systemctl only makes systemd log "Refusing" (three lines a probe on
// v0.34.37 dev demo box-1). Unloaded, with no cgroup and no drop-in file, it
// is proven stopped without its name; anything else keeps the full proof.
// Each entry point is tested on its own server and call log.
type probeGateFixture struct {
	s       *Server
	calls   []string
	removed []string
	active  bool
	stopErr error
}

func newProbeGateFixture(t *testing.T, listing string, listErr error) *probeGateFixture {
	f := &probeGateFixture{}
	f.s = &Server{CgroupRoot: t.TempDir(), DropInDir: t.TempDir(), SandboxEffective: execsandbox.EffectiveGVisor}
	f.s.removeSandbox = func(id string) error { f.removed = append(f.removed, id); return nil }
	f.s.Systemctl = func(_ context.Context, args ...string) (string, error) {
		f.calls = append(f.calls, strings.Join(args, " "))
		switch args[0] {
		case "list-units":
			return listing, listErr
		case "stop":
			if f.stopErr != nil {
				return "", f.stopErr
			}
			f.active = false
		}
		out := systemd257Stopped(args[len(args)-1])
		if f.active {
			out = strings.NewReplacer("ActiveState=inactive", "ActiveState=active", "SubState=dead", "SubState=running", "MainPID=0", "MainPID=42").Replace(out)
		}
		return out, nil
	}
	return f
}

func (f *probeGateFixture) named() bool {
	for _, c := range f.calls {
		if !strings.HasPrefix(c, "list-units") && strings.Contains(c, gvisorProbeUnit) {
			return true
		}
	}
	return false
}

func (f *probeGateFixture) stopped() bool {
	for _, c := range f.calls {
		if c == "stop "+gvisorProbeUnit {
			return true
		}
	}
	return false
}

func TestGVisorProbeGoneSkipsAnUnloadedProbe(t *testing.T) {
	for _, tc := range []struct {
		name, listing string
		listErr       error
		dropIn        bool
		dropInDir     bool
		wantNamed     bool
	}{
		{name: "unloaded"},
		{name: "empty drop-in directory", dropInDir: true},
		{name: "listed", listing: gvisorProbeUnit + " loaded inactive dead x\n", wantNamed: true},
		{name: "drop-in present", dropIn: true, wantNamed: true},
		{name: "listing error", listErr: errors.New("bus"), wantNamed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newProbeGateFixture(t, tc.listing, tc.listErr)
			if tc.dropIn || tc.dropInDir {
				if err := os.MkdirAll(filepath.Join(f.s.DropInDir, gvisorProbeUnit+".d"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if tc.dropIn {
				if err := os.WriteFile(filepath.Join(f.s.DropInDir, gvisorProbeUnit+".d", gvisorDropInName), []byte("[Service]\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.s.proveGVisorProbeGone(context.Background()); err != nil {
				t.Fatal(err)
			}
			if f.named() != tc.wantNamed {
				t.Fatalf("named = %v, want %v\n%s", f.named(), tc.wantNamed, strings.Join(f.calls, "\n"))
			}
		})
	}
}

func TestGVisorProbeFinishKeepsFilesUntilStopIsProven(t *testing.T) {
	listed := gvisorProbeUnit + " loaded active running x\n"
	for _, tc := range []struct {
		name      string
		listing   string
		active    bool
		stopErr   error
		populated bool
		wantErr   bool
		wantNamed bool
		wantStop  bool
	}{
		{name: "unloaded: files removed without the name"},
		{name: "listed and active, no drop-in: stopped, then removed", listing: listed, active: true, wantNamed: true, wantStop: true},
		{name: "stop fails: files kept", listing: listed, active: true, stopErr: errors.New("bus"), wantErr: true, wantNamed: true, wantStop: true},
		{name: "populated cgroup: files kept", populated: true, wantErr: true, wantNamed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newProbeGateFixture(t, tc.listing, nil)
			f.active, f.stopErr = tc.active, tc.stopErr
			if tc.populated {
				dir := filepath.Join(f.s.CgroupRoot, parentSlices, gvisorProbeUnit)
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte("populated 1\nfrozen 0\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			err := f.s.finishGVisorProbe(context.Background())
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v\n%s", err, strings.Join(f.calls, "\n"))
			}
			if f.named() != tc.wantNamed || f.stopped() != tc.wantStop {
				t.Fatalf("named=%v stopped=%v\n%s", f.named(), f.stopped(), strings.Join(f.calls, "\n"))
			}
			if removed := len(f.removed) > 0; removed == tc.wantErr {
				t.Fatalf("files removed = %v with err %v", removed, err)
			}
		})
	}
}
