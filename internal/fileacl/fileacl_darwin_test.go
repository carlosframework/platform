//go:build darwin

package fileacl

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A 0600 file has no ACL until chmod +a gives it one, which grants another
// account read and write that the mode does not show; chmod -N removes it.
func TestExtendedDarwin(t *testing.T) {
	p := filepath.Join(t.TempDir(), "env")
	if err := os.WriteFile(p, []byte("A=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	check := func(want bool) {
		t.Helper()
		f, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		got, err := Extended(f)
		if err != nil || got != want {
			t.Fatalf("Extended = %v, %v, want %v", got, err, want)
		}
	}
	check(false)
	if out, err := exec.Command("/bin/chmod", "+a", "everyone allow read,write", p).CombinedOutput(); err != nil {
		t.Fatalf("chmod +a: %v: %s", err, out)
	}
	check(true)
	if out, err := exec.Command("/bin/chmod", "-N", p).CombinedOutput(); err != nil {
		t.Fatalf("chmod -N: %v: %s", err, out)
	}
	check(false)
}
