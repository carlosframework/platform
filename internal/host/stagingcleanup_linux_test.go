package host

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSystemApplyReapsStagingBeforeLockCreation(t *testing.T) {
	f := newApplyFixture(t, "stable", "v1")
	roots := []string{
		f.a.optDir,
		filepath.Join(f.a.optDir, "versions", "acct", "v1"),
		f.a.stagingDir(),
		filepath.Join(f.a.dataDir, "releases", "healthy"),
		filepath.Join(f.a.etcDir, "carlos"),
		filepath.Join(f.a.etcDir, "systemd", "system"),
		filepath.Join(f.a.etcDir, "systemd", "journald.conf.d"),
		filepath.Join(f.a.etcDir, "sysusers.d"),
		filepath.Join(f.a.etcDir, "tmpfiles.d"),
	}
	var stale, retained []string
	for _, root := range roots {
		for _, tc := range []struct {
			name string
			old  bool
		}{
			{".carlos-write-" + strings.Repeat("a", 32), true},
			{".carlos-write-" + strings.Repeat("b", 32), false},
			{".carlos-write-unrelated", true},
		} {
			path := filepath.Join(root, tc.name)
			if err := os.MkdirAll(path, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(path, "data"), []byte("interrupted"), 0600); err != nil {
				t.Fatal(err)
			}
			if tc.old {
				old := time.Now().Add(-2 * time.Hour)
				for _, entry := range []string{filepath.Join(path, "data"), path} {
					if err := os.Chtimes(entry, old, old); err != nil {
						t.Fatal(err)
					}
				}
			}
			if tc.old && strings.HasSuffix(tc.name, strings.Repeat("a", 32)) {
				stale = append(stale, path)
			} else {
				retained = append(retained, path)
			}
		}
	}
	// Fail at lock creation, proving cleanup needs neither a usable lock nor
	// a successful recovery (which independently removes system staging).
	if err := os.Mkdir(f.a.lockPath(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := f.a.Run(t.Context(), false); err == nil {
		t.Fatal("directory accepted as lock file")
	}
	for _, path := range stale {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("stale staging remains at %s: %v", path, err)
		}
	}
	for _, path := range retained {
		if _, err := os.Stat(filepath.Join(path, "data")); err != nil {
			t.Errorf("retained staging changed at %s: %v", path, err)
		}
	}
}
