package host

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/instanceexec"
)

// execStopLine is #528's root ExecStop (Paul's option 2): one SIGTERM to
// the main process through a pidfd, a wait, SIGKILL at the helper's budget.
const execStopLine = "ExecStop=-+/opt/carlos/carlos instance-stop $MAINPID"

// The long-running binary templates and the claim-bound template carry the
// helper exactly once, keep KillMode=mixed, and give it a stop budget it
// fits inside; no other template carries it.
func TestInstanceStopExecStopTemplates(t *testing.T) {
	t.Parallel()
	in := map[string]string{
		"carlos-instance@.service":         readUnit(t, "carlos-instance@.service"),
		"carlos-instance-gen@.service":     readUnit(t, "carlos-instance-gen@.service"),
		"carlos-instance-sidecar@.service": readUnit(t, "carlos-instance-sidecar@.service"),
		"claimBoundTemplate":               claimBoundTemplate,
	}
	for name, u := range in {
		ds := directives(u)
		n, stop := 0, time.Duration(0)
		for _, d := range ds {
			if strings.HasPrefix(d, "ExecStop=") {
				n++
				if d != execStopLine {
					t.Errorf("%s: %q, want %q", name, d, execStopLine)
				}
			}
			if v, ok := strings.CutPrefix(d, "TimeoutStopSec="); ok {
				s, err := strconv.Atoi(v)
				if err != nil {
					t.Fatalf("%s: TimeoutStopSec=%s", name, v)
				}
				stop = time.Duration(s) * time.Second
			}
		}
		if n != 1 {
			t.Errorf("%s: %d ExecStop= lines, want 1", name, n)
		}
		// A stop that outlives TimeoutStopSec while the helper runs goes to
		// SIGKILL, never to a second SIGTERM (Astra spec R1 P1).
		if !hasDirective(u, "TimeoutStopFailureMode=kill") {
			t.Errorf("%s lacks TimeoutStopFailureMode=kill", name)
		}
		if !hasDirective(u, "KillMode=mixed") {
			t.Errorf("%s lost KillMode=mixed", name)
		}
		if stop <= instanceexec.StopBudget+instanceexec.KillWait {
			t.Errorf("%s: TimeoutStopSec %s does not exceed the helper's %s budget plus its %s kill wait", name, stop, instanceexec.StopBudget, instanceexec.KillWait)
		}
	}
	for _, name := range []string{"carlos-instance-seed@.service", "carlos-instance-cmd@.service", "carlos-instance-tty@.service", "carlos-instance-probe.service"} {
		if strings.Contains(readUnit(t, name), "instance-stop") {
			t.Errorf("%s carries the stop helper; it is out of scope (spec)", name)
		}
	}
}
