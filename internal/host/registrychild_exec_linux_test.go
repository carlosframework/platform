//go:build linux

package host

import (
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"golang.org/x/sys/unix"
)

func TestRegistryChildFDHelper(t *testing.T) {
	if len(os.Args) == 0 || os.Args[len(os.Args)-1] != "--fd-probe" {
		return
	}
	closeRegistryExecutable()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		os.Exit(20)
	}
	for _, entry := range entries {
		fd, err := strconv.Atoi(entry.Name())
		if err != nil || fd <= 2 {
			continue
		}
		target, err := os.Readlink("/proc/self/fd/" + entry.Name())
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			os.Exit(21)
		}
		if target != "anon_inode:[eventpoll]" && target != "anon_inode:[eventfd]" {
			os.Exit(22)
		}
	}
	os.Exit(0)
}

func TestRegistryChildPinnedExecutableAndMinimalFDs(t *testing.T) {
	dir := t.TempDir()
	original, err := os.Open("/proc/self/exe")
	if err != nil {
		t.Fatal(err)
	}
	defer original.Close()
	path := filepath.Join(dir, "worker")
	destination, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(destination, original); err != nil {
		t.Fatal(err)
	}
	if err := destination.Close(); err != nil {
		t.Fatal(err)
	}
	pinned, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer pinned.Close()
	saved, savedErr := registryExecutable, registryExecutableError
	registryExecutable, registryExecutableError = pinned, nil
	defer func() { registryExecutable, registryExecutableError = saved, savedErr }()
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("replacement is not executable"), 0755); err != nil {
		t.Fatal(err)
	}
	inherited, err := os.OpenFile(filepath.Join(dir, "must-not-inherit"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer inherited.Close()
	if _, err := unix.FcntlInt(inherited.Fd(), unix.F_SETFD, 0); err != nil {
		t.Fatal(err)
	}
	cmd, err := registryChildExec("unused", 65534, 65534)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Args = []string{cmd.Path, "-test.run=^TestRegistryChildFDHelper$", "--", "--fd-probe"}
	if err := registryChildCloseExec(); err != nil {
		t.Fatal(err)
	}
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("pinned child/fd probe: %v: %s", err, output)
	}
}

func TestRegistryChildRealMainStartup(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root to exercise the real service boundary")
	}
	service, err := user.Lookup(serviceUser)
	if err != nil {
		t.Skip("requires the carlos service account")
	}
	uid, err := strconv.Atoi(service.Uid)
	if err != nil || uid <= 0 {
		t.Fatal("invalid service uid")
	}
	gid, err := strconv.Atoi(service.Gid)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(os.TempDir(), "registry-real-main-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "carlos")
	build := exec.Command("go", "build", "-o", path, ".")
	build.Dir = "../.."
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build real main: %v: %s", err, output)
	}
	pinned, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer pinned.Close()
	saved, savedErr := registryExecutable, registryExecutableError
	registryExecutable, registryExecutableError = pinned, nil
	defer func() { registryExecutable, registryExecutableError = saved, savedErr }()
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("replacement"), 0755); err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(dir, "data")
	if err := os.Mkdir(data, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(data, uid, gid); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(data, "registry.db")
	t.Setenv("CARLOS_HOST_CLAIM", "true")
	r, err := openServiceRegistry(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err := r.Upsert(registry.Route{Host: "real-main", Kind: "instance"}); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		info, err := os.Stat(dbPath + suffix)
		if err != nil {
			t.Fatal(err)
		}
		gotUID, gotGID, ok := fileOwner(info)
		if !ok || gotUID != uid || gotGID != gid {
			t.Fatalf("%s owner = %d:%d", strings.TrimPrefix(dbPath+suffix, dir), gotUID, gotGID)
		}
	}
}
