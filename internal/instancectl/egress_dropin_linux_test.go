//go:build linux

package instancectl

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestTrustedDropinReaderEscapedNames: the shared reader (root's egress
// start check, the host's claim checks) reads a drop-in whose directory
// is named as systemd escapes a unit (a host with a dash: \x2d), and
// every trust check still applies to it.
func TestTrustedDropinReaderEscapedNames(t *testing.T) {
	t.Parallel()
	unit := UnitName(RoleRun, "shop-a.example.com")
	if !strings.Contains(unit, `\x2d`) {
		t.Fatalf("fixture: %s is not an escaped unit name", unit)
	}
	const body = "[Service]\nIPAddressAllow=\n"
	setup := func(t *testing.T) (TrustedDropinReader, string) {
		t.Helper()
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(root, "system.control")
		if err := os.MkdirAll(filepath.Join(dir, unit+".d"), 0o755); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, unit+".d", allowDropinName)
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return TrustedDropinReader{ControlDir: dir, Owner: uint32(os.Getuid())}, path
	}

	t.Run("read", func(t *testing.T) {
		r, path := setup(t)
		for _, read := range []func() ([]byte, error){
			func() ([]byte, error) { return r.Read(unit+".d", allowDropinName) },
			func() ([]byte, error) { return r.ReadPath(path) },
		} {
			if got, err := read(); err != nil || string(got) != body {
				t.Fatalf("read = %q, %v; want %q", got, err, body)
			}
		}
	})
	t.Run("absent", func(t *testing.T) {
		r, path := setup(t)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if _, err := r.ReadPath(path); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("ReadPath of a missing drop-in = %v, want fs.ErrNotExist", err)
		}
	})
	for _, tc := range []struct {
		name    string
		breakIt func(t *testing.T, r *TrustedDropinReader, path string) string
	}{
		{"outside the control directory", func(t *testing.T, r *TrustedDropinReader, path string) string {
			return filepath.Join(filepath.Dir(r.ControlDir), unit+".d", allowDropinName)
		}},
		{"not clean", func(t *testing.T, r *TrustedDropinReader, path string) string {
			return r.ControlDir + "/x/../" + unit + ".d/" + allowDropinName
		}},
		{"a symlinked drop-in", func(t *testing.T, r *TrustedDropinReader, path string) string {
			target := filepath.Join(r.ControlDir, "elsewhere.conf")
			if err := os.Rename(path, target); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
			return path
		}},
		{"a symlinked unit directory", func(t *testing.T, r *TrustedDropinReader, path string) string {
			other := filepath.Join(r.ControlDir, "other.d")
			if err := os.Rename(filepath.Dir(path), other); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(other, filepath.Dir(path)); err != nil {
				t.Fatal(err)
			}
			return path
		}},
		{"a group-writable drop-in", func(t *testing.T, r *TrustedDropinReader, path string) string {
			if err := os.Chmod(path, 0o664); err != nil {
				t.Fatal(err)
			}
			return path
		}},
		{"a world-writable unit directory", func(t *testing.T, r *TrustedDropinReader, path string) string {
			if err := os.Chmod(filepath.Dir(path), 0o777); err != nil {
				t.Fatal(err)
			}
			return path
		}},
		{"a drop-in with two links", func(t *testing.T, r *TrustedDropinReader, path string) string {
			if err := os.Link(path, filepath.Join(r.ControlDir, "linked.conf")); err != nil {
				t.Fatal(err)
			}
			return path
		}},
		{"another owner", func(t *testing.T, r *TrustedDropinReader, path string) string {
			r.Owner++ // root's drop-ins must be root's
			return path
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, path := setup(t)
			p := tc.breakIt(t, &r, path)
			if got, err := r.ReadPath(p); err == nil || errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("ReadPath(%s) = %q, %v; want a refusal", p, got, err)
			}
		})
	}
}
