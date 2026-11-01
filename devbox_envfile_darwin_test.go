//go:build darwin

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A 0600 file with an ACL entry granting another account access is
// refused, and sets nothing; once chmod -N removes the ACL it loads.
func TestDevboxServeEnvFileRefusesACL(t *testing.T) {
	p := filepath.Join(t.TempDir(), "env")
	if err := os.WriteFile(p, []byte("DBX_TEST_A=one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("/bin/chmod", "+a", "everyone allow read,write", p).CombinedOutput(); err != nil {
		t.Fatalf("chmod +a: %v: %s", err, out)
	}
	t.Setenv("DBX_TEST_A", "")
	err := loadDevboxEnvFile(p, os.Geteuid())
	want := "the environment file " + p + " has an access control list, which can let other accounts read or change it. remove it with: chmod -N " + p
	if err == nil || err.Error() != want {
		t.Fatalf("load = %v, want %q", err, want)
	}
	if os.Getenv("DBX_TEST_A") != "" {
		t.Fatal("a refused file set its variables")
	}
	if out, err := exec.Command("/bin/chmod", "-N", p).CombinedOutput(); err != nil {
		t.Fatalf("chmod -N: %v: %s", err, out)
	}
	if err := loadDevboxEnvFile(p, os.Geteuid()); err != nil || os.Getenv("DBX_TEST_A") != "one" {
		t.Fatalf("load without the ACL = %v (DBX_TEST_A %q)", err, os.Getenv("DBX_TEST_A"))
	}
}
