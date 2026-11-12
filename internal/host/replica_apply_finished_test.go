package host

import (
	"os"
	"path/filepath"
	"testing"
)

// The heartbeat's apply_finished (#511 R16 amendment): finished only when
// root's apply journal is absent. An open journal is unfinished; a state
// directory the agent cannot read is unknown, which reads as unfinished.
func TestReplicaFloorApplyFinished(t *testing.T) {
	opt := t.TempDir()
	if !systemApplyFinished(opt) {
		t.Fatal("no journal read as unfinished")
	}
	dir := systemRootDir(opt)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(dir, "journal.json")
	if err := os.WriteFile(journal, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if systemApplyFinished(opt) {
		t.Fatal("an open journal read as finished")
	}
	if err := os.Remove(journal); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() != 0 {
		if err := os.Chmod(dir, 0o000); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(dir, 0o755)
		if systemApplyFinished(opt) {
			t.Fatal("an unreadable state directory read as finished")
		}
	}
}
