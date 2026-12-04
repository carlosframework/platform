package instancectl

import (
	"runtime"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/execsandbox"
)

// A run or probe unit without the syscall deny-list (gvisor follow-ups) is
// refused at readback: as systemd 257 shows a unit with no filter, with
// the default action (which kills runsc on its first denied call instead
// of answering ENOSYS) or EPERM, missing a required name, as an
// allow-list, or denying what runsc needs. One that denies more passes.
func TestGVisorUnitRefusesUnfiltered(t *testing.T) {
	pin, _ := execsandbox.RunscFor(runtime.GOOS + "-" + runtime.GOARCH)
	for _, role := range []Role{RoleRun, roleProbe} {
		host := "demo.example"
		if role == roleProbe {
			host = ProbeDirName
		}
		valid := gvisorShownFixture(t, host, role)
		if err := gvisorUnitShown(valid, host, role, pin, gvisorTestLayout(t, host, role)); err != nil {
			t.Fatal(err)
		}
		shown := parseShow(valid)
		filter := shown["SystemCallFilter"]
		with := func(key, value string) string {
			if old, ok := shown[key]; ok {
				return strings.Replace(valid, key+"="+old, key+"="+value, 1)
			}
			return valid + "\n" + key + "=" + value
		}
		for _, c := range []struct{ key, value string }{
			{"SystemCallFilter", "~"},
			{"SystemCallErrorNumber", "2147483646"},
			{"SystemCallErrorNumber", "1"},
			{"SystemCallFilter", strings.Replace(filter, " bpf ", " ", 1)},
			{"SystemCallFilter", strings.TrimPrefix(filter, "~")},
			{"SystemCallFilter", filter + " ptrace"},
			// Per-call actions (Astra R2 check): a needed call denied with
			// any action, or a required one answering anything but ENOSYS.
			{"SystemCallFilter", filter + " ptrace:EPERM"},
			{"SystemCallFilter", filter + " mount:EPERM"},
			{"SystemCallFilter", strings.Replace(filter, " setns ", " setns:EPERM ", 1)},
		} {
			if gvisorUnitShown(with(c.key, c.value), host, role, pin, gvisorTestLayout(t, host, role)) == nil {
				t.Errorf("%s: accepted %s=%.40s...", role, c.key, c.value)
			}
		}
		// A later systemd that denies more is accepted (round 1).
		if err := gvisorUnitShown(with("SystemCallFilter", filter+" a_future_obsolete_call"), host, role, pin, gvisorTestLayout(t, host, role)); err != nil {
			t.Errorf("%s: refused a filter denying more: %v", role, err)
		}
	}
}
