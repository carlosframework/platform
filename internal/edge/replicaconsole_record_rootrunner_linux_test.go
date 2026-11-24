//go:build linux && rootrunner

package edge

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/consolefleet"
	"github.com/carlosframework/platform/internal/rootstate"
)

// TestReplicaConsoleRecordReaderTrust is the production reader against a
// trusted chain (task 4 review R1 P2-3): root's record root:root 0644 is
// accepted; another owner, 0666 (writable) and 0600 (only
// CheckPublicConfig refuses it) are not; nor is a record while root's
// reload-pending marker stands. Root only: it needs a root-owned directory
// chain, which /tmp is not.
func TestReplicaConsoleRecordReaderTrust(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	dir, err := os.MkdirTemp("/var/lib", "carlos-console-fleet-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, consolefleet.StatusFile)
	write := func(mode os.FileMode, uid int) {
		t.Helper()
		os.Remove(path)
		if err := os.WriteFile(path, []byte(`{"schema":1,"outcome":"unchanged","exclusive":true,"console_uid":997,"at":"2026-11-24T10:00:00Z"}`), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(path, uid, 0); err != nil {
			t.Fatal(err)
		}
	}
	write(0o644, 0)
	if rec, err := readConsoleFleetRecordIn(dir); err != nil || !rec.Exclusive || rec.ConsoleUID != 997 {
		t.Fatalf("root's record refused: %+v %v", rec, err)
	}
	marker := filepath.Join(dir, consolefleet.ReloadPending)
	if err := os.WriteFile(marker, []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readConsoleFleetRecordIn(dir); err == nil {
		t.Fatal("accepted with a reload pending")
	}
	os.Remove(marker)
	for name, tc := range map[string]struct {
		mode os.FileMode
		uid  int
	}{"another owner": {0o644, 1000}, "writable by others": {0o666, 0}, "not public": {0o600, 0}} {
		write(tc.mode, tc.uid)
		if _, err := readConsoleFleetRecordIn(dir); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// TestReplicaConsoleRecordFromRootsStore joins root's writer to the edge's
// reader (whole-branch review P3): a record written through the rootstate
// public store root uses passes the edge's trusted read.
func TestReplicaConsoleRecordFromRootsStore(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	dir, err := os.MkdirTemp("/var/lib", "carlos-console-fleet-store-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	st, err := rootstate.Open(dir, true, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Write(consolefleet.StatusFile, []byte(`{"schema":1,"outcome":"installed","exclusive":true,"console_uid":997,"at":"2026-11-24T10:00:00Z"}`)); err != nil {
		t.Fatal(err)
	}
	if rec, err := readConsoleFleetRecordIn(dir); err != nil || !rec.Exclusive || rec.ConsoleUID != 997 {
		t.Fatalf("root's store write refused by the edge: %+v %v", rec, err)
	}
}
