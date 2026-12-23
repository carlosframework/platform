package activator

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// A trial restore the agent stopped in the middle of leaves a tenant's
// database and its sidecars in PromoteProofDir; the sweep at start
// removes every one of them and says so (#2053, round 6). It follows no
// link: a link in the directory is removed, never what it names, and a
// directory that is itself a link is not entered.
func TestSweepPromoteProofsRemovesLeftoversAndFollowsNoLink(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("safefile follows no link on Linux, where the agent runs")
	}
	logs := captureLog(t)

	dd := t.TempDir()
	dir := filepath.Join(dd, PromoteProofDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	name := "0123456789abcdef0123456789abcdef.db"
	var left []string
	for _, s := range []string{"", ".tmp", "-wal", "-shm", ".tmp-wal"} {
		p := filepath.Join(dir, name+s)
		if err := os.WriteFile(p, []byte("tenant data"), 0o600); err != nil {
			t.Fatal(err)
		}
		left = append(left, p)
	}
	outside := filepath.Join(t.TempDir(), "elsewhere.db")
	if err := os.WriteFile(outside, []byte("not the agent's"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link.db")); err != nil {
		t.Fatal(err)
	}

	SweepPromoteProofs(dd)
	if es, _ := os.ReadDir(dir); len(es) != 0 {
		t.Fatalf("the sweep left %v", es)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("the sweep followed a link and removed what it named: %v", err)
	}
	for _, p := range left {
		if !strings.Contains(logs.String(), "removed a leftover trial restore file "+p) {
			t.Fatalf("the log does not name %s:\n%s", p, logs.String())
		}
	}

	// The directory itself a link to somewhere else: nothing there is
	// touched.
	dd2 := t.TempDir()
	target := t.TempDir()
	victim := filepath.Join(target, "victim.db")
	if err := os.WriteFile(victim, []byte("not the agent's"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dd2, PromoteProofDir)); err != nil {
		t.Fatal(err)
	}
	SweepPromoteProofs(dd2)
	if _, err := os.Stat(victim); err != nil {
		t.Fatalf("the sweep entered a linked directory: %v", err)
	}
	SweepPromoteProofs(t.TempDir()) // no directory: nothing to do, no panic
}
