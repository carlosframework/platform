package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// writeOCILayout writes the directory src as an OCI image layout at dst: one
// gzip layer, a linux/arm64 config whose WorkingDir is /app, and an index.
// The layer's root entry "./" carries rootMode, so a witness can ship an
// image whose root is sticky and world-writable (01777), which the ship
// door must force to 0755. Entries are 0:0. dst must not exist or must be an
// empty directory.
func writeOCILayout(src, dst string, rootMode fs.FileMode) error {
	if fi, err := os.Stat(src); err != nil {
		return err
	} else if !fi.IsDir() {
		return fmt.Errorf("rootfswitness: %s is not a directory", src)
	}
	if ents, err := os.ReadDir(dst); err == nil && len(ents) > 0 {
		return fmt.Errorf("rootfswitness: %s is not empty", dst)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	var layer bytes.Buffer
	if err := writeLayer(&layer, src, rootMode); err != nil {
		return err
	}
	diffID := digestOf(layer.Bytes())
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	if _, err := zw.Write(layer.Bytes()); err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}

	type obj = map[string]any
	config, err := json.Marshal(obj{
		"architecture": "arm64",
		"os":           "linux",
		"config":       obj{"WorkingDir": "/app"},
		"rootfs":       obj{"type": "layers", "diff_ids": []string{diffID}},
	})
	if err != nil {
		return err
	}
	desc := func(media string, b []byte) obj {
		return obj{"mediaType": media, "digest": digestOf(b), "size": len(b)}
	}
	mf, err := json.Marshal(obj{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.oci.image.manifest.v1+json",
		"config":        desc("application/vnd.oci.image.config.v1+json", config),
		"layers":        []obj{desc("application/vnd.oci.image.layer.v1.tar+gzip", gz.Bytes())},
	})
	if err != nil {
		return err
	}
	mfDesc := desc("application/vnd.oci.image.manifest.v1+json", mf)
	mfDesc["platform"] = obj{"os": "linux", "architecture": "arm64"}
	idx, err := json.Marshal(obj{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.oci.image.index.v1+json",
		"manifests":     []obj{mfDesc},
	})
	if err != nil {
		return err
	}

	blobs := filepath.Join(dst, "blobs", "sha256")
	if err := os.MkdirAll(blobs, 0o755); err != nil {
		return err
	}
	for _, f := range []struct {
		path string
		body []byte
	}{
		{filepath.Join(blobs, hexOf(gz.Bytes())), gz.Bytes()},
		{filepath.Join(blobs, hexOf(config)), config},
		{filepath.Join(blobs, hexOf(mf)), mf},
		{filepath.Join(dst, "oci-layout"), []byte(`{"imageLayoutVersion":"1.0.0"}` + "\n")},
		{filepath.Join(dst, "index.json"), idx},
	} {
		if err := os.WriteFile(f.path, f.body, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// writeLayer writes the tar of src to w: "./" first with rootMode, then
// every directory, regular file and symlink under src in path order. Other
// kinds (devices, sockets, pipes) are left out.
func writeLayer(w io.Writer, src string, rootMode fs.FileMode) error {
	tw := tar.NewWriter(w)
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		var link string
		switch {
		case fi.Mode()&fs.ModeSymlink != 0:
			if link, err = os.Readlink(p); err != nil {
				return err
			}
		case !fi.IsDir() && !fi.Mode().IsRegular():
			return nil
		}
		h, err := tar.FileInfoHeader(fi, link)
		if err != nil {
			return err
		}
		h.Uid, h.Gid, h.Uname, h.Gname = 0, 0, "", ""
		if rel == "." {
			h.Name = "./"
			h.Mode = tarMode(rootMode)
		} else {
			h.Name = filepath.ToSlash(rel)
			if fi.IsDir() {
				h.Name += "/"
			}
		}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if fi.Mode().IsRegular() {
			f, err := os.Open(p)
			if err != nil {
				return err
			}
			defer f.Close()
			_, err = io.Copy(tw, f)
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	return tw.Close()
}

// tarMode is m as the permission and set-id bits a tar header carries.
func tarMode(m fs.FileMode) int64 {
	bits := int64(m.Perm())
	if m&fs.ModeSetuid != 0 {
		bits |= 0o4000
	}
	if m&fs.ModeSetgid != 0 {
		bits |= 0o2000
	}
	if m&fs.ModeSticky != 0 {
		bits |= 0o1000
	}
	return bits
}

func hexOf(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func digestOf(b []byte) string { return "sha256:" + hexOf(b) }
