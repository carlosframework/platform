//go:build linux

package main

import (
	"encoding/binary"
	"errors"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	"golang.org/x/sys/unix"
)

type devboxACLEntry struct {
	tag, perm uint16
	id        uint32
}

func decodeDevboxACL(t *testing.T, data []byte) []devboxACLEntry {
	t.Helper()
	if len(data) != 44 || binary.LittleEndian.Uint32(data[:4]) != 2 {
		t.Fatalf("ACL header/length = %x", data)
	}
	var entries []devboxACLEntry
	for offset := 4; offset < len(data); offset += 8 {
		entries = append(entries, devboxACLEntry{binary.LittleEndian.Uint16(data[offset:]), binary.LittleEndian.Uint16(data[offset+2:]), binary.LittleEndian.Uint32(data[offset+4:])})
	}
	return entries
}

func TestGrantServiceACLEncodes(t *testing.T) {
	for _, uid := range []uint32{0, 1001, 0x12345678} {
		want := []devboxACLEntry{{1, 6, 0xffffffff}, {2, 6, uid}, {4, 0, 0xffffffff}, {16, 6, 0xffffffff}, {32, 0, 0xffffffff}}
		if got := decodeDevboxACL(t, devboxServiceACL(uid)); !reflect.DeepEqual(got, want) {
			t.Fatalf("ACL = %+v, want %+v", got, want)
		}
	}
}

func TestGrantServiceACLSocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "acl.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if err := os.Chmod(path, 0o777); err != nil {
		t.Fatal(err)
	}
	err = grantServiceACL(path, uint32(os.Getuid()))
	if errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.ENOSYS) {
		fi, statErr := os.Stat(path)
		if statErr != nil || fi.Mode().Perm() != 0o777 {
			t.Fatalf("unsupported ACL changed permissions: %v, %v", fi, statErr)
		}
		t.Skipf("socket ACL unsupported: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 256)
	n, err := unix.Getxattr(path, "system.posix_acl_access", data)
	if err != nil {
		t.Fatal(err)
	}
	want := decodeDevboxACL(t, devboxServiceACL(uint32(os.Getuid())))
	if got := decodeDevboxACL(t, data[:n]); !reflect.DeepEqual(got, want) {
		t.Fatalf("read-back ACL = %+v, want %+v", got, want)
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o660 {
		t.Fatalf("mode with ACL mask = %v, %v", fi, err)
	}
}

func TestDevboxServiceUID(t *testing.T) {
	u, err := user.LookupId(strconv.Itoa(os.Getuid()))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CARLOS_DEVBOX_SERVICE_USER", u.Username)
	uid, err := devboxServiceUID()
	if err != nil || uid != uint32(os.Getuid()) {
		t.Fatalf("service UID = %d, %v", uid, err)
	}
	t.Setenv("CARLOS_DEVBOX_SERVICE_USER", "carlos-devbox-test-nonexistent-user")
	if _, err := devboxServiceUID(); err == nil {
		t.Fatal("missing service account accepted")
	}
	t.Setenv("CARLOS_DEVBOX_SERVICE_USER", "")
	want, lookupErr := user.Lookup("carlos-devbox")
	uid, err = devboxServiceUID()
	if lookupErr != nil {
		if err == nil {
			t.Fatal("missing default service account accepted")
		}
	} else if err != nil || strconv.FormatUint(uint64(uid), 10) != want.Uid {
		t.Fatalf("default service UID = %d, %v; want %s", uid, err, want.Uid)
	}
}

func TestGrantServiceACLRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "private")
	if err := os.WriteFile(target, []byte("private data"), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "tool.sock")
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if err := grantServiceACL(path, uint32(os.Getuid())); err == nil {
		t.Error("granted ACL through a symlink")
	}
	assertDevboxACLTargetUntouched(t, target)
}

func assertDevboxACLTargetUntouched(t *testing.T, path string) {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0600 {
		t.Errorf("target mode = %v, %v; want 0600", fi, err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "private data" {
		t.Errorf("target content = %q, %v", data, err)
	}
	if _, err := unix.Getxattr(path, "system.posix_acl_access", nil); !errors.Is(err, unix.ENODATA) {
		t.Errorf("target ACL changed: %v", err)
	}
}
