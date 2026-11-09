package main

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/publicrelease"
	"github.com/klauspost/compress/zstd"
)

func runscArchive(t *testing.T, fault string) ([]byte, execsandbox.RunscPin) {
	t.Helper()
	pin, err := execsandbox.RunscFor("linux-amd64")
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	zw, _ := zstd.NewWriter(&b)
	tw := tar.NewWriter(zw)
	entry := func(name string, kind byte, body string, size int64) {
		t.Helper()
		h := &tar.Header{Name: name, Mode: 0755, Typeflag: kind, Size: size}
		if kind == tar.TypeSymlink || kind == tar.TypeLink {
			h.Linkname = "runsc"
			h.Size = 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Size == int64(len(body)) && h.Size > 0 {
			if _, err := tw.Write([]byte(body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	for i := range pin.Files {
		f := &pin.Files[i]
		body := "ELF " + f.Path
		f.SHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
		if f.Path == "runsc" {
			pin.SHA256 = f.SHA256
		}
		if fault == "missing" && i == 0 {
			continue
		}
		entry(f.Path, tar.TypeReg, body, int64(len(body)))
	}
	switch fault {
	case "duplicate":
		entry("runsc", tar.TypeReg, "x", 1)
	case "alias":
		entry("./runsc", tar.TypeReg, "x", 1)
	case "symlink":
		entry("link", tar.TypeSymlink, "", 0)
	case "hardlink":
		entry("link", tar.TypeLink, "", 0)
	case "traversal":
		entry("../escape", tar.TypeReg, "x", 1)
	case "absolute":
		entry("/escape", tar.TypeReg, "x", 1)
	case "oversize":
		entry("huge", tar.TypeReg, "", 1<<30)
	}
	if fault != "oversize" {
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	raw := b.Bytes()
	pin.TarballSHA512 = fmt.Sprintf("%x", sha512.Sum512(raw))
	if fault == "archive-hash" {
		pin.TarballSHA512 = strings.Repeat("0", 128)
	}
	if fault == "binary-hash" {
		pin.Files[0].SHA256 = strings.Repeat("0", 64)
	}
	return raw, pin
}

func TestRunscAssets(t *testing.T) {
	for _, fault := range []string{"", "archive-hash", "binary-hash", "missing", "duplicate", "alias", "symlink", "hardlink", "traversal", "absolute", "oversize"} {
		t.Run(fault, func(t *testing.T) {
			raw, pin := runscArchive(t, fault)
			files, err := extractRunsc(raw, pin)
			if fault != "" {
				if err == nil {
					t.Fatal("accepted unsafe archive")
				}
				return
			}
			if err != nil || len(files) != 5 {
				t.Fatalf("files=%d err=%v", len(files), err)
			}
			for _, f := range pin.Files {
				if string(files[f.Path]) != "ELF "+f.Path {
					t.Fatalf("wrong member %s", f.Path)
				}
			}
		})
	}
	t.Run("cut-directory", func(t *testing.T) {
		raw, pin := runscArchive(t, "")
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(raw) }))
		defer ts.Close()
		pin.TarballURL = ts.URL
		lock := execsandbox.RunscLock{Platforms: map[string]execsandbox.RunscPin{"linux-arm64": pin, "linux-amd64": pin}}
		out := t.TempDir()
		if err := cutRunsc(context.Background(), ts.Client(), lock, out); err != nil {
			t.Fatal(err)
		}
		entries, _ := os.ReadDir(out)
		if len(entries) != 10 {
			t.Fatalf("wrote %d assets", len(entries))
		}
		for plat := range lock.Platforms {
			for _, f := range pin.Files {
				name := publicrelease.RunscMemberAssetName(plat, f.Path)
				st, err := os.Stat(filepath.Join(out, name))
				if err != nil || st.Mode().Perm() != 0755 {
					t.Fatalf("%s: %v %v", name, st, err)
				}
			}
		}
		if err := cutRunsc(context.Background(), ts.Client(), lock, filepath.Join(out, "missing")); err == nil {
			t.Fatal("accepted missing output directory")
		}
	})
	t.Run("output-symlink", func(t *testing.T) {
		raw, pin := runscArchive(t, "")
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(raw) }))
		defer ts.Close()
		pin.TarballURL = ts.URL
		out := t.TempDir()
		outside := filepath.Join(t.TempDir(), "outside")
		if err := os.WriteFile(outside, []byte("keep"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(out, "runsc-linux-amd64")); err != nil {
			t.Fatal(err)
		}
		err := cutRunsc(context.Background(), ts.Client(), execsandbox.RunscLock{Platforms: map[string]execsandbox.RunscPin{"linux-amd64": pin}}, out)
		if err == nil {
			t.Fatal("accepted occupied asset")
		}
		b, _ := os.ReadFile(outside)
		if string(b) != "keep" {
			t.Fatal("followed output symlink")
		}
	})
}
