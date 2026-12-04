//go:build linux

package execsandbox

import (
	"bytes"
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
	"testing"
)

func bundleStoreFixture(t *testing.T) bundleStore {
	t.Helper()
	return bundleStore{owner: uint32(os.Geteuid()), group: uint32(os.Getegid()), openDir: func(path string) (*os.File, error) {
		// The shared home ancestors may be group writable. This private fixture
		// opener retains no-follow resolution; production uses openCheckedDir.
		fd, err := unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS})
		if err != nil {
			return nil, err
		}
		return os.NewFile(uintptr(fd), path), nil
	}}
}

func TestBundleFiles(t *testing.T) {
	store := bundleStoreFixture(t)
	root := t.TempDir()
	dir := filepath.Join(root, "bundle")
	raw := []byte(`{"ociVersion":"1.0.2"}`)
	if err := store.writeBundle(dir, raw, nil); err != nil {
		t.Fatal(err)
	}
	got, err := store.readBundle(dir)
	if err != nil || !bytes.Equal(got, raw) {
		t.Fatal(string(got), err)
	}
	for p, mode := range map[string]os.FileMode{dir: 0700, filepath.Join(dir, "config.json"): 0600} {
		st, err := os.Stat(p)
		if err != nil || st.Mode().Perm() != mode {
			t.Fatal(p, st, err)
		}
	}
	if err := store.writeBundle(dir, []byte(`{}`), nil); err != nil {
		t.Fatal(err)
	}
	if err := store.writeBundle(dir, raw, func(string) ([]byte, error) { return []byte("changed"), nil }); err == nil {
		t.Fatal("readback mismatch accepted")
	}
	if err := store.writeBundle(dir, bytes.Repeat([]byte("a"), BundleLimit+1), nil); err == nil {
		t.Fatal("oversize write")
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), bytes.Repeat([]byte("a"), BundleLimit+1), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.readBundle(dir); err == nil {
		t.Fatal("oversize read")
	}
}

func TestBundleFileRefusals(t *testing.T) {
	for _, kind := range []string{"ancestor", "bundle", "config", "hardlink", "mode", "owner"} {
		t.Run(kind, func(t *testing.T) {
			store := bundleStoreFixture(t)
			root := t.TempDir()
			dir := filepath.Join(root, "bundle")
			raw := []byte(`{}`)
			if err := store.writeBundle(dir, raw, nil); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "ancestor":
				if err := os.Symlink(root, filepath.Join(root, "alias")); err != nil {
					t.Fatal(err)
				}
				dir = filepath.Join(root, "alias", "bundle")
			case "bundle":
				if err := os.Symlink(dir, filepath.Join(root, "alias")); err != nil {
					t.Fatal(err)
				}
				dir = filepath.Join(root, "alias")
			case "config":
				p := filepath.Join(dir, "config.json")
				os.Rename(p, filepath.Join(root, "victim"))
				if err := os.Symlink(filepath.Join(root, "victim"), p); err != nil {
					t.Fatal(err)
				}
			case "hardlink":
				if err := os.Link(filepath.Join(dir, "config.json"), filepath.Join(root, "link")); err != nil {
					t.Fatal(err)
				}
			case "mode":
				os.Chmod(dir, 0755)
			case "owner":
				store.owner++
			}
			if _, err := store.readBundle(dir); err == nil {
				t.Fatal("unsafe read")
			}
			if err := store.writeBundle(dir, raw, nil); err == nil {
				t.Fatal("unsafe write")
			}
		})
	}
}

func TestBundleSkeleton(t *testing.T) {
	for _, mutation := range []string{"none", "extra", "missing", "content", "symlink", "mode", "hardlink", "owner"} {
		t.Run(mutation, func(t *testing.T) {
			store := bundleStoreFixture(t)
			root := filepath.Join(t.TempDir(), "rootfs")
			plan, err := NewMountLayout([]BindMount{{Destination: "/opt/carlos/app", Source: "/opt/carlos/app", File: true, ReadOnly: true}})
			if err != nil {
				t.Fatal(err)
			}
			if err := store.writeRootfs(root, plan); err != nil {
				t.Fatal(err)
			}
			if err := store.verifyRootfs(root, plan); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(root, "opt/carlos/app")
			switch mutation {
			case "extra":
				os.WriteFile(filepath.Join(root, "extra"), nil, 0444)
			case "missing":
				os.Remove(target)
			case "content":
				os.Chmod(target, 0644)
				os.WriteFile(target, []byte("x"), 0444)
				os.Chmod(target, 0444)
			case "symlink":
				os.Remove(target)
				os.Symlink("/etc/passwd", target)
			case "mode":
				os.Chmod(filepath.Join(root, "opt"), 0700)
			case "hardlink":
				os.Link(target, filepath.Join(root, "alias"))
			case "owner":
				store.owner++
			}
			err = store.verifyRootfs(root, plan)
			if (err == nil) != (mutation == "none") {
				t.Fatalf("verification: %v", err)
			}
			if mutation == "none" {
				if err := store.writeRootfs(root, plan); err != nil {
					t.Fatal("idempotent skeleton", err)
				}
			}
		})
	}
}

func TestBundleProductionOwnerRefusal(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires an unprivileged fixture owner")
	}
	dir := filepath.Join(t.TempDir(), "bundle")
	fixture := bundleStoreFixture(t)
	if err := fixture.writeBundle(dir, []byte(`{}`), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := readBundleFile(dir); err == nil {
		t.Fatal("production accepted unprivileged bundle")
	}
	if err := writeBundleFile(dir, []byte(`{}`)); err == nil {
		t.Fatal("production wrote unprivileged bundle")
	}
	p, err := NewMountLayout(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeRootfsDirectory(filepath.Join(t.TempDir(), "rootfs"), p); err == nil {
		t.Fatal("production wrote unprivileged rootfs")
	}
}

func TestBundleSkeletonAncestorRefusal(t *testing.T) {
	s := bundleStoreFixture(t)
	parent := t.TempDir()
	root := filepath.Join(parent, "rootfs")
	p, err := NewMountLayout([]BindMount{{Destination: "/opt/carlos/app", Source: "/opt/carlos/app", File: true, ReadOnly: true}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.writeRootfs(root, p); err != nil {
		t.Fatal(err)
	}
	os.Rename(filepath.Join(root, "opt"), filepath.Join(parent, "opt"))
	if err := os.Symlink(filepath.Join(parent, "opt"), filepath.Join(root, "opt")); err != nil {
		t.Fatal(err)
	}
	if err := s.verifyRootfs(root, p); err == nil {
		t.Fatal("symlink skeleton ancestor")
	}
	if err := s.writeRootfs(root, p); err == nil {
		t.Fatal("rewrote symlink skeleton ancestor")
	}
}

// F4 round 1: root makes each container's runsc state directory before
// the unit binds it, private to root, and refuses one it did not make so.
func TestStateDirectory(t *testing.T) {
	store := bundleStoreFixture(t)
	root := filepath.Join(t.TempDir(), "carlos-runsc")
	if err := store.ensureState(root, "run-a"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{root, filepath.Join(root, "run-a")} {
		st, err := os.Lstat(p)
		if err != nil || !st.IsDir() || st.Mode().Perm() != 0700 {
			t.Fatalf("%s: %v %v", p, st, err)
		}
	}
	if err := store.ensureState(root, "run-a"); err != nil {
		t.Fatal("existing private directory refused", err)
	}
	if err := os.Chmod(filepath.Join(root, "run-a"), 0755); err != nil {
		t.Fatal(err)
	}
	if store.ensureState(root, "run-a") == nil {
		t.Fatal("accepted a widened state directory")
	}
	if err := os.Symlink("/", filepath.Join(root, "run-b")); err != nil {
		t.Fatal(err)
	}
	if store.ensureState(root, "run-b") == nil {
		t.Fatal("followed a planted link")
	}
	if store.ensureState(root, "../x") == nil {
		t.Fatal("accepted an invalid ID")
	}
}
