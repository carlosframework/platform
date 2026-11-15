//go:build linux || darwin

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"testing"
)

// TestOfflineRunSurvivesAClosedStdout (finding 5): `carlos move offline
// run` keeps going when its standard output is a pipe nobody reads any
// more (an SSH session without a terminal, dropped). Go's runtime kills a
// program with SIGPIPE on a write to such a stdout unless SIGPIPE is
// ignored, which ignoreDetach does with SIGHUP. The child writes to a
// closed pipe with and without it; only without is it killed.
func TestOfflineRunSurvivesAClosedStdout(t *testing.T) {
	switch os.Getenv("CARLOS_TEST_RUN_STDOUT") {
	case "detached":
		ignoreDetach()
		fallthrough
	case "attached":
		for i := 0; i < 100; i++ {
			fmt.Fprintln(os.Stdout, "a line nobody reads")
		}
		os.Exit(7)
	}
	for _, c := range []struct {
		mode   string
		killed bool
	}{{"attached", true}, {"detached", false}} {
		t.Run(c.mode, func(t *testing.T) {
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			r.Close()
			defer w.Close()
			cmd := exec.Command(os.Args[0], "-test.run=^TestOfflineRunSurvivesAClosedStdout$")
			cmd.Env = append(os.Environ(), "CARLOS_TEST_RUN_STDOUT="+c.mode, "TMPDIR="+t.TempDir())
			cmd.Dir = t.TempDir()
			cmd.Stdout = w
			err = cmd.Run()
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				t.Fatalf("the child ended %v", err)
			}
			st := exit.Sys().(syscall.WaitStatus)
			switch {
			case c.killed && !(st.Signaled() && st.Signal() == syscall.SIGPIPE):
				t.Fatalf("without ignoreDetach the child was not killed by SIGPIPE (%v): the test does not bite", st)
			case !c.killed && (st.Signaled() || st.ExitStatus() != 7):
				t.Fatalf("with ignoreDetach the child ended %v, want exit 7", st)
			}
		})
	}
}
