package host

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/moves"
)

// Hunt H2-M1 (verifier: fable). The carlos-system-update.service ExecStart
// shell selects carlos.prev when a router journal is open and the moves
// floor line /data/.moves/floor.min-release is absent or empty: the
// `! [ -s floor ]` arm short-circuits the floor-allows-prev gate. The floor
// files live under /data/.moves, which openMovesDir chowns to the service
// user (movesfloor_linux.go:65, :279) — the same uid (carlos) that any
// flat-tier workload runs as — so a same-uid process can truncate them.
//
// This test drives the production ExecStart line verbatim (read from the
// embedded unit) with a floor that was armed (floor.json names a release)
// and whose floor.min-release line an owner then emptied, and asserts the
// SECURE outcome: the current binary (carlos) runs, since its own Go floor
// check is the backstop. On current code the empty line reads as "no floor"
// and carlos.prev runs, so the test fails — confirming the lever.
//
// NOTE: this behaviour is the design-acknowledged moves-floor residual
// (movesfloor.go: "What this is not: a defence against a compromised agent.
// The agent owns /data and can remove the floor files there."). The same
// shell outcome is already pinned, as intended, by host_test.go's "no
// floor" case. The finding's novelty is only that the flat tier runs
// UNTRUSTED code as that same uid — the #370 shared-/data root cause — not
// a code defect in the shell.
func TestHunt_H2_M1_EmptiedFloorLineForcesPrev(t *testing.T) {
	line := systemUpdateExecStartLine(t)
	body, ok := strings.CutPrefix(line, "ExecStart=/bin/sh -c '")
	body2, ok2 := strings.CutSuffix(body, "'")
	if !ok || !ok2 {
		t.Fatalf("ExecStart is not one quoted sh -c body: %s", line)
	}

	root := t.TempDir()
	opt, data := filepath.Join(root, "opt"), filepath.Join(root, "data")
	ran := filepath.Join(root, "ran")
	if err := os.MkdirAll(filepath.Join(opt, "system", "router"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(data, ".moves"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Minimal carlos / carlos.prev stubs that record which one ran. The
	// floor gate verb is handed to the real Go gate (this test binary as
	// TestFloorGateHelperProcess, as TestSystemUnitsSelectPrevByTheFloor
	// does), so a shell that asks it gets the production answer rather
	// than a stub's yes. (Setup adapted 2026-11-30: the original stubs
	// answered every verb by recording a run, on the premise that the gate
	// is never reached.)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"carlos", "carlos.prev"} {
		sh := "#!/bin/sh\n" +
			"if [ \"$1\" = system ] && [ \"$2\" = floor-allows-prev ]; then\n" +
			"  shift 2\n" +
			"  exec " + self + " -test.run='^TestFloorGateHelperProcess$' -- \"$@\"\n" +
			"fi\n" +
			"echo " + name + " > " + ran + "\n"
		if err := os.WriteFile(filepath.Join(opt, name), []byte(sh), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// A router journal is open (a prior apply was cut off): the precondition
	// for the prev branch.
	if err := os.WriteFile(filepath.Join(opt, "system", "router", "journal.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The floor was armed — floor.json still names a release — but its
	// one-line floor.min-release, which the units read, has been emptied by
	// a same-uid process. (An unlink would be identical: `! -e` is true.)
	if err := os.WriteFile(filepath.Join(data, ".moves", "floor.json"), []byte(`{"min":1,"min_release":"v0.30.0"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, moves.FloorMinReleaseFile), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	script := strings.ReplaceAll(body2, "/data/", data+"/")
	script = strings.ReplaceAll(script, "/opt/carlos/", opt+"/")
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Env = append(os.Environ(), floorGateHelperEnv+"=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	got, _ := os.ReadFile(ran)
	if g := strings.TrimSpace(string(got)); g != "carlos" {
		t.Errorf("with the floor armed but floor.min-release emptied, %s ran; want carlos (the current binary, whose own Go check backstops the floor). The empty line short-circuits the floor-allows-prev gate and selects carlos.prev", g)
	}
}

// systemUpdateExecStartLine returns the single ExecStart= line from the
// embedded carlos-system-update.service, the production unit.
func systemUpdateExecStartLine(t *testing.T) string {
	t.Helper()
	b, err := unitsFS.ReadFile("units/carlos-system-update.service")
	if err != nil {
		t.Fatal(err)
	}
	var line string
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "ExecStart=") {
			line = l
		}
	}
	if line == "" {
		t.Fatal("no ExecStart line in carlos-system-update.service")
	}
	return line
}
