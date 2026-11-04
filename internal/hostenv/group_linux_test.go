//go:build linux

package hostenv

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGroupConfigSafeFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "marker")
	if err := os.WriteFile(file, []byte("{}"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadGroupFileAt(dir, "/marker", os.Geteuid(), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, 0666); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadGroupFileAt(dir, "/marker", os.Geteuid(), 0644); err == nil {
		t.Fatal("writable marker")
	}
	os.Chmod(file, 0644)
	link := filepath.Join(dir, "link")
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadGroupFileAt(dir, "/link", os.Geteuid(), 0644); err == nil {
		t.Fatal("symlink marker")
	}
	if err := os.Chmod(dir, 0777); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0700)
	if _, err := ReadGroupFileAt(dir, "/marker", os.Geteuid(), 0644); err == nil {
		t.Fatal("writable parent")
	}
}
