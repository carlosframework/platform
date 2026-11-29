package instancectl

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/execsandbox"
)

// The readback of a gVisor unit without host containment (F4, gVisor
// flagship plan slice 3), as systemd 257 showed it before the pin
// (testdata capture 20261109T074820-cf2de7): the full bounding set left by
// the Protect* settings, no IP deny, nothing hidden.
var gvisorUncontained = map[string]string{
	"CapabilityBoundingSet": "cap_chown cap_dac_override cap_dac_read_search cap_fowner cap_fsetid cap_kill cap_setgid cap_setuid cap_setpcap cap_linux_immutable cap_net_bind_service cap_net_broadcast cap_net_admin cap_net_raw cap_ipc_lock cap_ipc_owner cap_sys_rawio cap_sys_chroot cap_sys_ptrace cap_sys_pacct cap_sys_admin cap_sys_boot cap_sys_nice cap_sys_resource cap_sys_tty_config cap_mknod cap_lease cap_audit_write cap_audit_control cap_setfcap cap_mac_override cap_mac_admin cap_block_suspend cap_audit_read cap_perfmon cap_bpf cap_checkpoint_restore",
	"IPAddressDeny":         "",
	"InaccessiblePaths":     "",
}

func TestGVisorUnitRefusesUncontained(t *testing.T) {
	pin, err := execsandbox.RunscFor(runtime.GOOS + "-" + runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []Role{RoleRun, roleProbe} {
		host := "demo.example"
		if role == roleProbe {
			host = ProbeDirName
		}
		valid := gvisorShownFixture(t, host, role)
		if err := gvisorUnitShown(valid, host, role, pin, gvisorTestLayout(t, host, role)); err != nil {
			t.Fatal(err)
		}
		for key, old := range gvisorUncontained {
			t.Run(string(role)+"/"+key, func(t *testing.T) {
				var lines []string
				for _, line := range strings.Split(valid, "\n") {
					if !strings.HasPrefix(line, key+"=") {
						lines = append(lines, line)
					}
				}
				lines = append(lines, key+"="+old)
				if gvisorUnitShown(strings.Join(lines, "\n"), host, role, pin, gvisorTestLayout(t, host, role)) == nil {
					t.Fatalf("accepted an uncontained %s=%q", key, old)
				}
			})
		}
	}
}

// systemd reads the IP deny back in either order from boot to boot.
func TestGVisorUnitIPDenyEitherOrder(t *testing.T) {
	pin, err := execsandbox.RunscFor(runtime.GOOS + "-" + runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []Role{RoleRun, roleProbe} {
		host := "demo.example"
		if role == roleProbe {
			host = ProbeDirName
		}
		valid := gvisorShownFixture(t, host, role)
		for value, ok := range map[string]bool{"::/0 0.0.0.0/0": true, "0.0.0.0/0 ::/0": true, "::/0": false, "0.0.0.0/0 ::/0 10.0.0.0/8": false} {
			shown := strings.Replace(valid, "IPAddressDeny=0.0.0.0/0 ::/0", "IPAddressDeny="+value, 1)
			if err := gvisorUnitShown(shown, host, role, pin, gvisorTestLayout(t, host, role)); (err == nil) != ok {
				t.Errorf("%s IPAddressDeny=%q: %v", role, value, err)
			}
		}
	}
}

// F4 round 1: an allow on the unit beats its IPAddressDeny=any, and a
// unit view wider than its own paths shows other tenants' files and the
// box's sockets. The readback refuses both.
func TestGVisorUnitRefusesAllowAndWiderView(t *testing.T) {
	pin, err := execsandbox.RunscFor(runtime.GOOS + "-" + runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []Role{RoleRun, roleProbe} {
		host := "demo.example"
		iid := "demo.example"
		if role == roleProbe {
			host, iid = ProbeDirName, ProbeDirName
		}
		valid := gvisorShownFixture(t, host, role)
		if err := gvisorUnitShown(valid, host, role, pin, gvisorTestLayout(t, host, role)); err != nil {
			t.Fatal(err)
		}
		view := gvisorViewShownFixture(t, host, role)
		for _, bad := range []string{
			strings.Replace(valid, "IPAddressAllow=", "IPAddressAllow=10.0.0.2/32", 1),
			strings.Replace(valid, "BindPaths="+view["BindPaths"], "BindPaths="+view["BindPaths"]+" /data/instances:/data/instances:rbind", 1),
			strings.Replace(valid, "BindReadOnlyPaths="+view["BindReadOnlyPaths"], "BindReadOnlyPaths="+view["BindReadOnlyPaths"]+" /run/carlos-control:/run/carlos-control:rbind", 1),
			strings.Replace(valid, "ReadWritePaths="+view["ReadWritePaths"], "ReadWritePaths="+view["ReadWritePaths"]+" /run/carlos-runsc", 1),
			strings.Replace(valid, "TemporaryFileSystem=", "TemporaryFileSystem=/run/carlos:ro ", 1),
			strings.Replace(valid, "RuntimeDirectory=", "RuntimeDirectory=carlos-runsc", 1),
			// Round 2: every app's build, the box's management sockets, or
			// no runsc set at all.
			strings.Replace(valid, "BindReadOnlyPaths="+view["BindReadOnlyPaths"], "BindReadOnlyPaths="+view["BindReadOnlyPaths"]+" /opt/carlos:/opt/carlos:rbind", 1),
			strings.Replace(valid, "BindReadOnlyPaths="+view["BindReadOnlyPaths"], "BindReadOnlyPaths="+view["BindReadOnlyPaths"]+" /run/systemd:/run/systemd:rbind", 1),
			strings.Replace(valid, "BindReadOnlyPaths="+view["BindReadOnlyPaths"], "BindReadOnlyPaths="+strings.Replace(view["BindReadOnlyPaths"], execsandbox.RunscDir(pin)+":"+execsandbox.RunscDir(pin)+":rbind ", "", 1), 1),
			strings.Replace(valid, "TemporaryFileSystem=/data:ro /opt:ro /run:ro /var:ro", "TemporaryFileSystem=/data:ro /run:ro /var:ro", 1),
			strings.Replace(valid, "ProtectControlGroupsEx=strict", "ProtectControlGroupsEx=yes", 1),
		} {
			if bad == valid {
				t.Fatalf("%s: mutation did not apply", role)
			}
			if gvisorUnitShown(bad, host, role, pin, gvisorTestLayout(t, host, role)) == nil {
				t.Errorf("%s: accepted %q", role, bad)
			}
		}
		drop, err := gvisorDropIn(pin, host, role, gvisorTestLayout(t, host, role))
		if err != nil {
			t.Fatal(err)
		}
		id, _ := GVisorID(host, role, 0)
		// Round 2: the runsc set, the platform binary and the app's
		// resolved executable (the same file for the probe) and live
		// directory come back from the emptied /opt and /run.
		app := " /opt/carlos/app"
		if role == roleProbe {
			app = ""
		}
		for _, want := range []string{
			"BindPaths=/run/carlos-runsc/" + id + " /data/instances/" + iid + " /run/carlos/instances/" + iid + "\n",
			"BindReadOnlyPaths=" + execsandbox.RunscDir(pin) + " /run/carlos-control/oci/" + id + " /var/lib/carlos/oci-rootfs/" + id + " /opt/carlos/carlos" + app + " /run/carlos-control/exe/" + iid + "/live\n",
			"ReadWritePaths=/run/carlos-runsc/" + id + " /data/instances/" + iid + " /run/carlos/instances/" + iid + "\n",
			" --root=/run/carlos-runsc/" + id + " ",
		} {
			if !strings.Contains(drop, want) {
				t.Errorf("%s drop-in lacks %q:\n%s", role, want, drop)
			}
		}
		if strings.Contains(drop, "--root=/run/carlos-runsc ") {
			t.Errorf("%s drop-in names the shared runsc root", role)
		}
	}
}

// F4 round 1: before a gVisor probe or start, a resolver allow the native
// probe left on carlos-instances.slice and an egress allow on the host
// slice are reset and read back empty; an allow on any other ancestor
// refuses, and so does a reset that does not take.
func TestGVisorClearsInheritedAllows(t *testing.T) {
	host := "demo.example"
	for _, tc := range []struct {
		name      string
		allows    map[string]string
		stick     bool
		ok        bool
		wantReset []string
	}{
		{"clean", nil, false, true, nil},
		{"resolver and host", map[string]string{InstancesSlice: "10.0.0.2/32", SliceName(host): "10.0.5.20/32"}, false, true, []string{InstancesSlice, SliceName(host)}},
		{"carlos.slice", map[string]string{"carlos.slice": "10.0.0.2/32"}, false, false, nil},
		{"root slice", map[string]string{"-.slice": "10.0.0.2/32"}, false, false, nil},
		{"reset does not take", map[string]string{InstancesSlice: "10.0.0.2/32"}, true, false, []string{InstancesSlice}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, starts := gvisorStartFixture(t)
			allows := map[string]string{}
			for k, v := range tc.allows {
				allows[k] = v
			}
			var reset, shown []string
			base := s.Systemctl
			s.Systemctl = func(ctx context.Context, args ...string) (string, error) {
				if len(args) == 5 && args[0] == "show" && args[1] == "-p" && args[2] == "IPAddressAllow" && args[3] == "--" {
					shown = append(shown, args[4])
					return "IPAddressAllow=" + allows[args[4]] + "\n", nil
				}
				if len(args) == 4 && args[0] == "set-property" && args[3] == "IPAddressAllow=" {
					reset = append(reset, args[2])
					if !tc.stick {
						delete(allows, args[2])
					}
					return "", nil
				}
				return base(ctx, args...)
			}
			w := httptest.NewRecorder()
			s.handleStart(w, gvisorStartRequest(s))
			if ok := w.Code/100 == 2 && starts() == 1; ok != tc.ok {
				t.Fatalf("start %d %s, starts %d; want ok=%t", w.Code, w.Body, starts(), tc.ok)
			}
			if !slices.Equal(reset, tc.wantReset) {
				t.Errorf("reset %v, want %v", reset, tc.wantReset)
			}
			if tc.ok && !slices.Equal(slices.Compact(shown), []string{"-.slice", "carlos.slice", InstancesSlice, SliceName(host)}) {
				t.Errorf("chain read %v", shown)
			}
		})
	}
}

// F4 round 2 (ruling 1): no gVisor path clears a shared slice's allow
// until the native family is proven drained. With a native instance still
// populated, the probe and a start refuse with the resolver allow left in
// place; once it has drained, the same paths clear it.
func TestGVisorAllowsClearOnlyAfterNativeDrain(t *testing.T) {
	host := "demo.example"
	native := filepath.Join(parentSlices, UnitName(RoleRun, "native.example"))
	for _, path := range []string{"probe", "start"} {
		for _, drained := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/drained=%t", path, drained), func(t *testing.T) {
				s, _ := gvisorStartFixture(t)
				group := filepath.Join(s.CgroupRoot, native)
				if err := os.MkdirAll(group, 0755); err != nil {
					t.Fatal(err)
				}
				populated := "populated 1\n"
				if drained {
					populated = "populated 0\n"
				}
				if err := os.WriteFile(filepath.Join(group, "cgroup.events"), []byte(populated), 0600); err != nil {
					t.Fatal(err)
				}
				allows := map[string]string{InstancesSlice: "10.0.0.2/32", SliceName(host): "10.0.5.20/32"}
				var reset []string
				base := s.Systemctl
				s.Systemctl = func(ctx context.Context, args ...string) (string, error) {
					if len(args) == 5 && args[0] == "show" && args[1] == "-p" && args[2] == "IPAddressAllow" && args[3] == "--" {
						return "IPAddressAllow=" + allows[args[4]] + "\n", nil
					}
					if len(args) == 4 && args[0] == "set-property" && args[3] == "IPAddressAllow=" {
						reset = append(reset, args[2])
						delete(allows, args[2])
						return "", nil
					}
					return base(ctx, args...)
				}
				var err error
				if path == "probe" {
					err = s.assertGVisorUnit(t.Context(), ProbeDirName, gvisorProbeUnit)
				} else {
					w := httptest.NewRecorder()
					s.handleStart(w, gvisorStartRequest(s))
					if w.Code/100 != 2 {
						err = errors.New(w.Body.String())
					}
				}
				if !drained {
					if err == nil || !strings.Contains(err.Error(), "EXEC-SANDBOX-DRAIN") {
						t.Fatalf("undrained %s: %v", path, err)
					}
					if len(reset) != 0 || allows[InstancesSlice] != "10.0.0.2/32" {
						t.Fatalf("undrained %s changed shared policy: reset %v, allows %v", path, reset, allows)
					}
					return
				}
				if !slices.Contains(reset, InstancesSlice) || allows[InstancesSlice] != "" {
					t.Fatalf("drained %s left the resolver allow: reset %v, allows %v (%v)", path, reset, allows, err)
				}
				if path == "start" && err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}
