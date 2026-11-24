//go:build linux && rootrunner

package host

import (
	"os"
	"path/filepath"
	"testing"
)

// TestReadConsoleFleetDropInRepairs: in a root-owned directory, root's own
// drop-in reads back; a symlink, a hard link or a file another user owns
// at the path reads as present with no bytes, so the step replaces it
// (task 3 review R2 P2-2); an absent file is absent. Root only: the trust
// walk needs a root-owned directory chain, which /tmp is not.
func TestReadConsoleFleetDropInRepairs(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	dir, err := os.MkdirTemp("/var/lib", "carlos-console-dropin-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "70-carlos-fleet-socket.conf")
	if b, exists, err := readConsoleFleetDropInAt(path); err != nil || exists || b != nil {
		t.Fatalf("absent: %q %v %v", b, exists, err)
	}
	body := []byte("[Service]\nRuntimeDirectory=carlos-console\n")
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
	if b, exists, err := readConsoleFleetDropInAt(path); err != nil || !exists || string(b) != string(body) {
		t.Fatalf("root's file: %q %v %v", b, exists, err)
	}
	other := filepath.Join(dir, "other")
	if err := os.WriteFile(other, body, 0o644); err != nil {
		t.Fatal(err)
	}
	for name, setup := range map[string]func(){
		"symlink": func() {
			os.Remove(path)
			if err := os.Symlink(other, path); err != nil {
				t.Fatal(err)
			}
		},
		"hard link": func() {
			os.Remove(path)
			if err := os.Link(other, path); err != nil {
				t.Fatal(err)
			}
		},
		"another owner": func() {
			os.Remove(path)
			if err := os.WriteFile(path, body, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chown(path, 1000, 1000); err != nil {
				t.Fatal(err)
			}
		},
	} {
		setup()
		if b, exists, err := readConsoleFleetDropInAt(path); err != nil || !exists || b != nil {
			t.Errorf("%s: %q %v %v, want present with no bytes", name, b, exists, err)
		}
	}
}
