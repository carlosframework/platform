package instancectl

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/rootfsimage"
)

// Where the control service writes the rootfs probe's image: under its
// own runtime directory, root's alone, which no instance namespace has
// (the binary templates hide /run/carlos-control, and an image root's
// /run is a fresh tmpfs). The probe's exe layout links its image here.
const (
	ProbeImageDir  = "/run/carlos-control/probe"
	ProbeImagePath = ProbeImageDir + "/rootfs.squashfs"
)

// probeMarkerText is what the marker file holds; the probe checks only
// that it is there.
const probeMarkerText = "carlos rootfs probe image: the rootfs probe's root-image line looks for this file\n"

// BuildProbeImage writes the minimal image the rootfs probe runs from:
// /home, /root and the marker as one in-memory tar layer applied to
// rootfsimage.NewTree, then rootfsimage.AddMountPoints (the mount points
// and the empty /etc/resolv.conf carlos ship guarantees, so the probe
// image is shaped exactly as a shipped one), then
// rootfsimage.WriteSquashfs into a temp file beside dst, renamed onto
// dst. The tree's spool sits beside dst too and is removed on every path,
// as is the temp file on failure. dst's directory is made 0700 when
// missing. It never calls (*Tree).Normalise: WriteSquashfs does, and
// forces the root to 0755.
func BuildProbeImage(dst string) (err error) {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	spool, err := os.MkdirTemp(dir, ".probe-spool-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(spool)

	layer, err := probeImageLayer()
	if err != nil {
		return err
	}
	t := rootfsimage.NewTree(spool)
	if err := t.ApplyLayer(bytes.NewReader(layer)); err != nil {
		return err
	}
	if err := rootfsimage.AddMountPoints(t); err != nil {
		return err
	}
	out, err := os.CreateTemp(dir, "."+filepath.Base(dst)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := out.Name()
	defer func() {
		if err != nil {
			os.Remove(tmp)
		}
	}()
	if _, err := rootfsimage.WriteSquashfs(t, out); err != nil {
		out.Close()
		return err
	}
	if err := out.Chmod(0o644); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

// probeImageLayer is the probe image's one layer: /home and /root, which
// ProtectHome= hides as it does in a shipped image, and the marker, all
// root's, at the Unix epoch so every build is the same bytes.
func probeImageLayer() ([]byte, error) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	epoch := time.Unix(0, 0).UTC()
	marker := strings.TrimPrefix(RootfsProbeMarker, "/")
	for _, h := range []*tar.Header{
		{Name: "home/", Typeflag: tar.TypeDir, Mode: 0o755, ModTime: epoch},
		{Name: "root/", Typeflag: tar.TypeDir, Mode: 0o700, ModTime: epoch},
		{Name: marker, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(probeMarkerText)), ModTime: epoch},
	} {
		if err := tw.WriteHeader(h); err != nil {
			return nil, err
		}
		if h.Name == marker {
			if _, err := tw.Write([]byte(probeMarkerText)); err != nil {
				return nil, err
			}
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
