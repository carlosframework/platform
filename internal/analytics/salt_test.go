package analytics

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestDaySaltIsStableAndRotates(t *testing.T) {
	dir := t.TempDir()
	a, err := DaySalt(dir, "2026-09-07")
	if err != nil || len(a) != 32 {
		t.Fatalf("salt: %v len=%d", err, len(a))
	}
	b, _ := DaySalt(dir, "2026-09-07")
	if string(a) != string(b) {
		t.Fatal("same day must return the same salt (restart-stable)")
	}
	if runtime.GOOS != "windows" {
		st, _ := os.Stat(filepath.Join(dir, "analytics-salt-2026-09-07"))
		if st.Mode().Perm() != 0o600 {
			t.Fatalf("mode %v", st.Mode().Perm())
		}
	}
	c, _ := DaySalt(dir, "2026-09-08")
	if string(c) == string(a) {
		t.Fatal("a new day must salt afresh")
	}
	if _, err := os.Stat(filepath.Join(dir, "analytics-salt-2026-09-07")); !os.IsNotExist(err) {
		t.Fatal("rotation must delete the previous day's salt")
	}
}
