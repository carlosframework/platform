package instancectl

import (
	"runtime"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/provision"
)

// F9: the gVisor run unit keeps the guest's stdout and stderr on the
// tenant's log socket and gives runsc and every hook the journal.
//
// runsc run passes its own stdio to the guest and writes its own errors
// to its own stderr whatever --log says (runsc util.Errorf), so the two
// cannot share a descriptor. The unit's stdout and stderr are the
// journal, for runsc and for every command the unit runs (ExecStartPre,
// ExecStop and both ExecStopPost hooks, carlos instance-exit included).
// The log socket reaches only ExecStart, as descriptor 3 through
// OpenFile=, and runsc hands that descriptor to the guest as its fds 1
// and 2 (--pass-fd=3:1,3:2). systemd opens both before it builds the
// unit's mount namespace, so the emptied /run does not hide them.
func TestGVisorRunStreamsSeparateGuestFromRunscAndHooks(t *testing.T) {
	pin, err := execsandbox.RunscFor(runtime.GOOS + "-" + runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}
	host := "demo.example"
	source, err := gvisorDropIn(pin, host, RoleRun, gvisorTestLayout(t, host, RoleRun))
	if err != nil {
		t.Fatal(err)
	}
	directives := map[string][]string{}
	for _, line := range strings.Split(source, "\n") {
		if key, value, ok := strings.Cut(line, "="); ok {
			directives[key] = append(directives[key], value)
		}
	}
	socket := provision.LogSocket(host, string(RoleRun))
	for key, want := range map[string]string{"StandardOutput": "journal", "StandardError": "journal", "OpenFile": socket} {
		if got := directives[key]; len(got) != 1 || got[0] != want {
			t.Fatalf("run drop-in %s = %q, want [%q]\n%s", key, got, want, source)
		}
	}
	commands, err := gvisorCommands(pin, host, RoleRun)
	if err != nil {
		t.Fatal(err)
	}
	for key, list := range commands {
		for _, cmd := range list {
			passes := strings.Contains(strings.Join(cmd.Args, " "), "--pass-fd")
			if key == "ExecStart" {
				i := indexOf(cmd.Args, "run")
				if i < 0 || i+1 >= len(cmd.Args) || cmd.Args[i+1] != "--pass-fd=3:1,3:2" || strings.Count(strings.Join(cmd.Args, " "), "--pass-fd") != 1 {
					t.Fatalf("runsc run must hand fd 3 to the guest as its stdout and stderr: %q", cmd.Args)
				}
			} else if passes {
				t.Fatalf("%s passes a descriptor: %q", key, cmd.Args)
			}
		}
	}
	// The probe is not tenant-facing: it keeps its own append file and the
	// journal, and gets no socket and no passed descriptor.
	probe, err := gvisorDropIn(pin, ProbeDirName, roleProbe, gvisorTestLayout(t, ProbeDirName, roleProbe))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(probe, "OpenFile=") || strings.Contains(probe, "--pass-fd") {
		t.Fatalf("probe drop-in carries the run's log wiring:\n%s", probe)
	}
}

func indexOf(list []string, s string) int {
	for i, v := range list {
		if v == s {
			return i
		}
	}
	return -1
}

// The readback refuses a run unit whose streams are not separated: runsc
// or a hook back on the socket, the socket missing, moved or opened twice,
// or the guest not handed it.
func TestGVisorRunStreamsReadback(t *testing.T) {
	pin, _ := execsandbox.RunscFor(runtime.GOOS + "-" + runtime.GOARCH)
	host := "demo.example"
	layout := gvisorTestLayout(t, host, RoleRun)
	valid := gvisorShownFixture(t, host, RoleRun)
	if err := gvisorUnitShown(valid, host, RoleRun, pin, layout); err != nil {
		t.Fatal(err)
	}
	socket := provision.LogSocket(host, string(RoleRun))
	for name, bad := range map[string]string{
		"stdout to the socket":  strings.Replace(valid, "StandardOutput=journal", "StandardOutput=file", 1),
		"stderr inherited":      strings.Replace(valid, "StandardError=journal", "StandardError=inherit", 1),
		"no OpenFile":           strings.Replace(valid, "OpenFile="+socket, "", 1),
		"another socket":        strings.Replace(valid, "OpenFile="+socket, "OpenFile="+provision.LogSocket("other.example", string(RoleRun)), 1),
		"socket opened twice":   valid + "\nOpenFile=" + socket,
		"read-only socket":      strings.Replace(valid, "OpenFile="+socket, "OpenFile="+socket+"::read-only", 1),
		"guest not handed fd 3": strings.Replace(valid, " --pass-fd=3:1,3:2", "", 1),
		"guest stderr dropped":  strings.Replace(valid, "--pass-fd=3:1,3:2", "--pass-fd=3:1", 1),
	} {
		if bad == valid {
			t.Fatalf("%s: mutation did not apply", name)
		}
		if gvisorUnitShown(bad, host, RoleRun, pin, layout) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	probe := gvisorShownFixture(t, ProbeDirName, roleProbe)
	if gvisorUnitShown(probe+"\nOpenFile="+socket, ProbeDirName, roleProbe, pin, gvisorTestLayout(t, ProbeDirName, roleProbe)) == nil {
		t.Error("probe accepted an OpenFile=")
	}
}
