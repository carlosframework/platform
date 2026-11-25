//go:build linux

package managedboot

import (
	"os"
	"path/filepath"
	"testing"
)

func TestManagedFleetKeyLoadStatus(t *testing.T) {
	root := t.TempDir()
	uid := os.Getuid()
	if code, present, err := LoadKeyStatus(root, uid); code != "" || present || err != nil {
		t.Fatalf("absent: %q %v %v", code, present, err)
	}
	dir := filepath.Join(root, "etc/carlos")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, KeyStatusPath)
	if code, present, err := LoadKeyStatus(root, uid); present || err != nil {
		t.Fatalf("no file: %q %v %v", code, present, err)
	}
	body, _ := EncodeKeyStatus(KeyStatusRegistrationRefused)
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
	if code, present, err := LoadKeyStatus(root, uid); code != KeyStatusRegistrationRefused || !present || err != nil {
		t.Fatalf("written: %q %v %v", code, present, err)
	}
	if _, present, err := LoadKeyStatus(root, uid+1); !present || err == nil {
		t.Fatal("a file another uid owns was read")
	}
	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}
	if _, present, err := LoadKeyStatus(root, uid); !present || err == nil {
		t.Fatal("a world-writable status was read")
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o775); err != nil {
		t.Fatal(err)
	}
	if _, present, err := LoadKeyStatus(root, uid); !present || err == nil {
		t.Fatal("a status in a group-writable directory was read")
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, path+".real"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path+".real", path); err != nil {
		t.Fatal(err)
	}
	if _, present, err := LoadKeyStatus(root, uid); !present || err == nil {
		t.Fatal("a symlinked status was read")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"code":"ok"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, present, err := LoadKeyStatus(root, uid); !present || err == nil {
		t.Fatal("a non-canonical status was read")
	}
}
