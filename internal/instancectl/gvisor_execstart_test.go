package instancectl

import (
	"runtime"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/execsandbox"
)

// The installed carlos-instance-gvisor@.service and the probe unit carry an
// empty ExecStart= by design: root supplies the command in a per-instance
// drop-in (gvisorDropIn), and systemd refuses ("Service has no
// ExecStart=") whenever that drop-in is absent, as it is after a stop.
// This guards the other half: whatever the host, the drop-in resets
// ExecStart and then sets exactly one non-empty runsc command, so the
// merged unit always has something to run. assertGVisorUnit checks the
// same thing on the box, through systemctl, before every start.
func TestGVisorDropInAlwaysSetsOneNonEmptyExecStart(t *testing.T) {
	pin, err := execsandbox.RunscFor(runtime.GOOS + "-" + runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("a", 50) + ".example.com" // a hashed instance ID (#854)
	for _, tc := range []struct {
		host string
		role Role
	}{{"demo.example", RoleRun}, {long, RoleRun}, {ProbeDirName, roleProbe}} {
		source, err := gvisorDropIn(pin, tc.host, tc.role, gvisorTestLayout(t, tc.host, tc.role))
		if err != nil {
			t.Fatalf("%s %s: %v", tc.host, tc.role, err)
		}
		var starts []string
		for _, line := range strings.Split(source, "\n") {
			value, ok := strings.CutPrefix(line, "ExecStart=")
			if !ok {
				continue
			}
			if value == "" {
				starts = nil // a reset, as systemd reads it
				continue
			}
			starts = append(starts, value)
		}
		run := " run --bundle "
		if tc.role == RoleRun {
			run = " run " + execsandbox.RunscGuestLog + " --bundle "
		}
		if len(starts) != 1 || !strings.HasPrefix(starts[0], execsandbox.RunscPath(pin)+" ") || !strings.Contains(starts[0], run) {
			t.Fatalf("%s %s: merged ExecStart = %q, want one runsc run command\n%s", tc.host, tc.role, starts, source)
		}
	}
}
