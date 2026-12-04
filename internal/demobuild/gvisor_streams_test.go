package demobuild

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/execsandbox"
)

// F9 R1 (Fable N5): a build's diagnostics file reaches the demo API's
// visitor (Run, then the job's diagnostics), so only the guest writes to
// it. runsc and its hooks write to the unit's journal; OpenFile= gives
// ExecStart alone the file as descriptor 3, and runsc run
// --pass-fd=3:1,3:2 hands it to the guest as its stdout and stderr. The
// file is opened for appending (F9 R2, Fable P2): gVisor imports the
// descriptor once for each of the guest's fds, each with its own offset,
// so without O_APPEND the guest's stdout and stderr write over each other.
func TestGVisorBuildStreamsSeparate(t *testing.T) {
	w, j, _, _ := workerFixture(t)
	l, err := layoutFor(w.root, filepath.Join(w.root, j.ID, "1"), execsandbox.FamilyGVisor)
	if err != nil {
		t.Fatal(err)
	}
	drop, err := gvisorBuildDropIn(l, gvisorTestToolchain)
	if err != nil {
		t.Fatal(err)
	}
	diagnostics := l.work + "/diagnostics"
	open := "OpenFile=" + diagnostics + "::append\n"
	for _, line := range []string{"StandardOutput=journal\n", "StandardError=journal\n", open} {
		if strings.Count(drop, line) != 1 {
			t.Fatalf("drop-in has %d of %q:\n%s", strings.Count(drop, line), line, drop)
		}
	}
	if strings.Contains(drop, "append:") || strings.Contains(drop, "=inherit") {
		t.Fatalf("drop-in still sends a stream to the diagnostics file:\n%s", drop)
	}
	commands, err := gvisorBuildCommands(l)
	if err != nil {
		t.Fatal(err)
	}
	for key, cmds := range commands {
		for _, cmd := range cmds {
			if passed := slices.Contains(cmd.args, execsandbox.RunscGuestLog); passed != (key == "ExecStart") {
				t.Fatalf("%s %q: guest log flag %t, want it on ExecStart alone", key, cmd.args, passed)
			}
		}
	}

	// The unit source: the journal for runsc's output, and exactly the one
	// OpenFile= for the diagnostics file, opened for appending.
	if err := gvisorBuildSource(drop, l); err != nil {
		t.Fatal(err)
	}
	for _, change := range [][2]string{
		{"StandardOutput=journal\n", "StandardOutput=append:" + diagnostics + "\n"},
		{open, ""},
		{open, open + "OpenFile=/etc/passwd\n"},
		{open, "OpenFile=" + l.work + "/elsewhere::append\n"},
		{open, "OpenFile=" + diagnostics + "\n"},
		{open, "OpenFile=" + diagnostics + "::truncate\n"},
		{open, "OpenFile=" + diagnostics + "::append,graceful\n"},
		{open, "OpenFile=" + diagnostics + ":diagnostics:append\n"},
		{" " + execsandbox.RunscGuestLog, ""},
	} {
		if !strings.Contains(drop, change[0]) {
			t.Fatalf("fixture lacks %q", change[0])
		}
		if gvisorBuildSource(strings.Replace(drop, change[0], change[1], 1), l) == nil {
			t.Fatal("accepted source mutation", change)
		}
	}

	// What systemd shows: both streams the journal, the one file, opened
	// for appending; systemd 257 shows it as path::append.
	p := gvisorBuildShownFixture(t, l)
	render := func() string {
		var b strings.Builder
		for key, value := range p {
			fmt.Fprintf(&b, "%s=%s\n", key, value)
		}
		return b.String()
	}
	if err := gvisorBuildShown(render(), l, gvisorTestToolchain); err != nil {
		t.Fatal(err)
	}
	if p["OpenFile"] != diagnostics+"::append" {
		t.Fatalf("shown OpenFile %q, want %q", p["OpenFile"], diagnostics+"::append")
	}
	for _, change := range [][2]string{{"StandardOutput", "append"}, {"StandardError", "inherit"}, {"OpenFile", ""}, {"OpenFile", diagnostics}, {"OpenFile", diagnostics + "::truncate"}} {
		key, bad := change[0], change[1]
		old := p[key]
		p[key] = bad
		if gvisorBuildShown(render(), l, gvisorTestToolchain) == nil {
			t.Fatalf("accepted %s=%q", key, bad)
		}
		p[key] = old
	}
	if gvisorBuildShown(render()+"OpenFile=/etc/passwd\n", l, gvisorTestToolchain) == nil {
		t.Fatal("accepted a second OpenFile=")
	}
}
