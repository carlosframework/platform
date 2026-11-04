package host

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/demo"
)

func TestDemoControlFreshBoxPaths(t *testing.T) {
	root := t.TempDir()
	if err := bootstrap(root, nil); err != nil {
		t.Fatal(err)
	}
	raw, err := unitsFS.ReadFile("units/" + claimControlUnit)
	if err != nil {
		t.Fatal(err)
	}
	for _, worker := range []bool{false, true} {
		cfg := claimUnitSettings{demo: demo.Config{Account: "shop", Fleet: "demo", Domain: "example.com", BuildWorker: worker, BuildConcurrency: 1}}
		content := string(claimUnitContent(claimControlUnit, raw, cfg))
		stateDirs := map[string]bool{}
		for _, line := range strings.Split(content, "\n") {
			if value, ok := strings.CutPrefix(line, "StateDirectory="); ok {
				for _, dir := range strings.Fields(value) {
					stateDirs["/var/lib/"+dir] = true
				}
			}
		}
		if !stateDirs[rootReleasePrivate] || !strings.Contains(content, "StateDirectoryMode=0700\n") {
			t.Errorf("worker=%v: private release state must be created with mode 0700 before namespace setup", worker)
		}
		for _, line := range strings.Split(content, "\n") {
			if strings.HasPrefix(line, "User=") || strings.HasPrefix(line, "Group=") {
				t.Fatalf("root control changed identity: %s", line)
			}
			value, ok := strings.CutPrefix(line, "ReadWritePaths=/data ")
			if !ok {
				continue
			}
			for _, path := range strings.Fields("/data " + value) {
				if stateDirs[path] {
					continue
				}
				info, err := os.Stat(filepath.Join(root, path))
				if err != nil || !info.IsDir() {
					t.Errorf("worker=%v: writable path %s is absent on fresh bootstrap: %v", worker, path, err)
				}
			}
		}
	}
}
