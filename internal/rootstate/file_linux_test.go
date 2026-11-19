package rootstate

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestPlan14ProofBindingFileProvenance(t *testing.T) {
	t.Run("root-owned regular file", func(t *testing.T) {
		for _, path := range []string{"/", "/usr", "/usr/bin", "/usr/bin/true"} {
			var st unix.Stat_t
			if err := unix.Lstat(path, &st); err != nil {
				t.Fatal(err)
			}
			if st.Uid != 0 {
				t.Skipf("root-owned fixture unavailable: %s uid=%d", path, st.Uid)
			}
		}
		f, err := OpenTrustedFile("/usr/bin/true")
		if err != nil {
			t.Fatal(err)
		}
		f.Close()
	})
	path := filepath.Join(t.TempDir(), "unit.service")
	if err := os.WriteFile(path, []byte("[Service]\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if f, err := OpenTrustedFile(path); err == nil {
		f.Close()
		t.Fatal("accepted a unit under a writable/nonroot ancestor")
	}
	for _, path := range []string{"relative", "/etc/../etc/passwd", "/"} {
		if _, err := OpenTrustedFile(path); !errors.Is(err, os.ErrPermission) {
			t.Fatalf("%q: %v", path, err)
		}
	}
}

// OpenTrustedDir and OpenTrustedFileIn split OpenTrustedFile's read so a
// caller can tell an untrusted directory chain from an untrusted file.
func TestOpenTrustedDirThenFileIn(t *testing.T) {
	t.Run("root-owned chain", func(t *testing.T) {
		for _, path := range []string{"/", "/usr", "/usr/bin", "/usr/bin/true"} {
			var st unix.Stat_t
			if err := unix.Lstat(path, &st); err != nil {
				t.Fatal(err)
			}
			if st.Uid != 0 {
				t.Skipf("root-owned fixture unavailable: %s uid=%d", path, st.Uid)
			}
		}
		d, err := OpenTrustedDir("/usr/bin")
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		f, err := OpenTrustedFileIn(d, "true")
		if err != nil {
			t.Fatal(err)
		}
		f.Close()
	})
	if os.Geteuid() != 0 {
		if _, err := OpenTrustedDir(t.TempDir()); !errors.Is(err, os.ErrPermission) {
			t.Fatalf("a non-root chain: %v, want os.ErrPermission", err)
		}
	}
	anchor := t.TempDir()
	if err := os.Chmod(anchor, 0o755); err != nil {
		t.Fatal(err)
	}
	body := filepath.Join(anchor, "body")
	if err := os.WriteFile(body, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(body, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(anchor, "loose"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(anchor, "loose"), 0o664); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(body, filepath.Join(anchor, "link")); err != nil {
		t.Fatal(err)
	}
	d, err := OpenTrustedDirFrom(anchor, anchor)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	f, err := OpenTrustedFileIn(d, "body")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, err := OpenTrustedFileIn(d, "absent"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("absent: %v, want os.ErrNotExist", err)
	}
	for _, name := range []string{"loose", "link", "../body", "."} {
		if f, err := OpenTrustedFileIn(d, name); err == nil {
			f.Close()
			t.Fatalf("%s: opened an untrusted file", name)
		}
	}
}
