//go:build linux

package execsandbox

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestRunscIdentityCache(t *testing.T) {
	pin, _ := RunscFor("linux-amd64")
	root := t.TempDir()
	os.Mkdir(filepath.Join(root, "gvisor-bin"), 0755)
	for i := range pin.Files {
		m := &pin.Files[i]
		b := []byte(m.Path)
		m.SHA256 = fmt.Sprintf("%x", sha256.Sum256(b))
		if m.Path == "runsc" {
			pin.SHA256 = m.SHA256
		}
		os.WriteFile(filepath.Join(root, m.Path), b, 0755)
	}
	// Only this fixture opener substitutes the unprivileged test uid. Production
	// Verify always checks root ownership and every ancestor without links.
	open := func(path string) (*os.File, error) {
		fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return nil, err
		}
		f := os.NewFile(uintptr(fd), path)
		st, err := f.Stat()
		if err == nil {
			err = checkFileMetadata(st, uint32(os.Geteuid()), true)
		}
		if err != nil {
			f.Close()
			return nil, err
		}
		return f, nil
	}
	path := filepath.Join(root, "runsc")
	v := new(RunscVerifier)
	check := func(t *testing.T, want bool) {
		t.Helper()
		err := v.verify(path, pin, open)
		if (err == nil) != want {
			t.Fatalf("verify want=%v: %v", want, err)
		}
	}
	check(t, true)
	check(t, true)
	for _, name := range []string{"mode", "links", "size", "mtime", "inode", "helper"} {
		t.Run(name, func(t *testing.T) {
			target := path
			if name == "helper" {
				target = filepath.Join(root, pin.Files[0].Path)
			}
			original, _ := os.ReadFile(target)
			st, _ := os.Stat(target)
			switch name {
			case "mode":
				os.Chmod(target, 0700)
			case "links":
				if err := os.Link(target, target+".link"); err != nil {
					t.Fatal(err)
				}
			case "size":
				os.WriteFile(target, []byte("oversized changed fixture"), 0755)
			case "mtime":
				os.WriteFile(target, []byte("wrong"), 0755)
				os.Chtimes(target, time.Now(), time.Now().Add(time.Second))
			case "inode":
				if err := os.WriteFile(target+".new", []byte("wrong"), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(target+".new", target); err != nil {
					t.Fatal(err)
				}
			case "helper":
				os.WriteFile(target, []byte("wrong helper"), 0755)
			}
			check(t, false)
			if name == "links" {
				os.Remove(target + ".link")
			}
			os.WriteFile(target, original, 0755)
			os.Chmod(target, 0755)
			os.Chtimes(target, st.ModTime(), st.ModTime())
			check(t, true)
		})
	}
	id := identity{dev: 1, ino: 2, size: 3, mtime: 4}
	changed := id
	changed.dev++
	if id == changed {
		t.Fatal("device not part of identity")
	}
}
func TestExecSandboxReadProtocolMetadata(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "carlos")
	os.WriteFile(path, ProtocolMarker, 0755)
	if os.Geteuid() != 0 {
		if _, err := ReadProtocol(path); err == nil {
			t.Fatal("non-root file accepted")
		}
	}
	st, _ := os.Stat(path)
	if err := checkFileMetadata(st, uint32(os.Geteuid()+1), false); err == nil {
		t.Fatal("wrong owner")
	}
	os.Link(path, path+".link")
	st, _ = os.Stat(path)
	if err := checkFileMetadata(st, uint32(os.Geteuid()), false); err == nil {
		t.Fatal("hardlink")
	}
	os.Symlink(path, path+".symlink")
	if _, err := ReadProtocol(path + ".symlink"); err == nil {
		t.Fatal("symlink")
	}
	if _, err := ReadProtocol(root); err == nil {
		t.Fatal("directory")
	}
	os.Symlink(root, root+"-link")
	defer os.Remove(root + "-link")
	if _, err := ReadProtocol(filepath.Join(root+"-link", "carlos")); err == nil {
		t.Fatal("ancestor link")
	}
}
