//go:build linux

package execsandbox

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestGVisorStopRemovesPartialSkeleton(t *testing.T) {
	parent := t.TempDir()
	s := bundleStore{owner: uint32(os.Getuid()), group: uint32(os.Getgid()), openDir: os.Open}
	for _, name := range []string{"run-demo.example", "run-other.example"} {
		if err := os.MkdirAll(filepath.Join(parent, name, "opt", "carlos"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.removeDirectory(filepath.Join(parent, "run-demo.example")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(parent, "run-demo.example")); !os.IsNotExist(err) {
		t.Fatal("partial skeleton remains", err)
	}
	if _, err := os.Stat(filepath.Join(parent, "run-other.example")); err != nil {
		t.Fatal("removed sibling", err)
	}
	if err := s.removeDirectory(filepath.Join(parent, "run-demo.example")); err != nil {
		t.Fatal("missing partial skeleton", err)
	}
}

func TestGVisorStopCleanupDoesNotFollowLinks(t *testing.T) {
	parent, outside := t.TempDir(), t.TempDir()
	s := bundleStore{owner: uint32(os.Getuid()), group: uint32(os.Getgid()), openDir: os.Open}
	marker := filepath.Join(outside, "keep")
	if err := os.WriteFile(marker, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(parent, "run-demo.example")
	if err := os.Symlink(outside, target); err != nil {
		t.Fatal(err)
	}
	if err := s.removeDirectory(target); err == nil {
		t.Fatal("accepted symlink as skeleton")
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(target, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(target, "link")); err != nil {
		t.Fatal(err)
	}
	if err := s.removeDirectory(target); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("followed child link", err)
	}
}

func TestGVisorCleanupAbsentWithoutTrustedParent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run-demo.example")
	checks := 0
	s := bundleStore{openDir: func(string) (*os.File, error) { checks++; return nil, os.ErrPermission }}
	if err := s.removeDirectory(path); err != nil || checks != 0 {
		t.Fatalf("absent: %v checks=%d", err, checks)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := s.removeDirectory(path); !errors.Is(err, os.ErrPermission) || checks != 1 {
		t.Fatalf("existing: %v checks=%d", err, checks)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("removed through untrusted parent", err)
	}
}
