package instancectl

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/KarpelesLab/squashfs"

	"github.com/carlosframework/platform/internal/rootfsimage"
)

// The probe image is shaped as a shipped image is (every mount point and
// an empty etc/resolv.conf), holds /home, /root and the marker, is
// root's throughout, and lands whole: built beside dst, renamed onto it,
// the spool gone. Two builds are the same bytes.
func TestBuildProbeImage(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "probe")
	dst := filepath.Join(dir, "rootfs.squashfs")
	if err := BuildProbeImage(dst); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("probe dir %v, %v; want 0700, root's alone", fi, err)
	}
	if names := dirNames(t, dir); !slices.Equal(names, []string{"rootfs.squashfs"}) {
		t.Errorf("probe dir lists %v, want the image alone (no spool, no temp)", names)
	}
	f, err := os.Open(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sb, err := squashfs.New(f)
	if err != nil {
		t.Fatalf("squashfs.New: %v", err)
	}
	for _, d := range append(append([]string{}, rootfsimage.MountPoints...), "home", "root") {
		if fi, err := sb.Lstat(d); err != nil || !fi.IsDir() {
			t.Errorf("%s: %v, %v; want a directory", d, fi, err)
		}
	}
	for _, p := range []string{strings.TrimPrefix(RootfsProbeMarker, "/"), "etc/resolv.conf"} {
		fi, err := sb.Lstat(p)
		if err != nil || !fi.Mode().IsRegular() {
			t.Errorf("%s: %v, %v; want a regular file", p, fi, err)
		}
	}
	if fi, err := sb.Lstat("etc/resolv.conf"); err == nil && fi.Size() != 0 {
		t.Errorf("etc/resolv.conf is %d bytes, want the empty file the box binds over", fi.Size())
	}
	err = fs.WalkDir(sb, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := sb.Lstat(p)
		if err != nil {
			return err
		}
		in := fi.Sys().(*squashfs.Inode)
		if in.GetUid() != 0 || in.GetGid() != 0 {
			t.Errorf("%s is owned %d:%d, want 0:0", p, in.GetUid(), in.GetGid())
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	first, _ := os.ReadFile(dst)
	if err := BuildProbeImage(dst); err != nil {
		t.Fatal(err)
	}
	if again, _ := os.ReadFile(dst); !bytes.Equal(first, again) {
		t.Error("two builds of the probe image differ")
	}
}

// A failed build leaves nothing of its own: no image at dst, no spool and
// no temp file beside it.
func TestBuildProbeImageLeavesNothingOnFailure(t *testing.T) {
	dir := t.TempDir()
	// dst is a directory with something in it, so the final rename fails.
	dst := filepath.Join(dir, "rootfs.squashfs")
	if err := os.MkdirAll(filepath.Join(dst, "in-the-way"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := BuildProbeImage(dst); err == nil {
		t.Fatal("a build onto a directory succeeded")
	}
	if names := dirNames(t, dir); !slices.Equal(names, []string{"rootfs.squashfs"}) {
		t.Errorf("a failed build left %v", names)
	}
	if names := dirNames(t, dst); !slices.Equal(names, []string{"in-the-way"}) {
		t.Errorf("a failed build wrote into dst: %v", names)
	}
	// dst's directory cannot be made: nothing anywhere.
	file := filepath.Join(dir, "a-file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := BuildProbeImage(filepath.Join(file, "probe", "rootfs.squashfs")); err == nil {
		t.Fatal("a build under a file succeeded")
	}
	if names := dirNames(t, dir); !slices.Equal(names, []string{"a-file", "rootfs.squashfs"}) {
		t.Errorf("a failed build left %v", names)
	}
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}
