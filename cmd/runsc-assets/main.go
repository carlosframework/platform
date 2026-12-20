package main

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/imagehelper"
	"github.com/carlosframework/platform/internal/publicrelease"
	"github.com/klauspost/compress/zstd"
)

const (
	archiveLimit  = 128 << 20
	expandedLimit = 512 << 20
	memberLimit   = 128 << 20
	helperLimit   = 32 << 20
)

func main() {
	out := flag.String("out", "", "existing release cut artifact directory")
	flag.Parse()
	if *out == "" || flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: runsc-assets -out <existing-cut-artifact-directory>")
		os.Exit(2)
	}
	lock, err := execsandbox.LoadRunscLock()
	if err == nil {
		err = cutRunsc(context.Background(), &http.Client{Timeout: 5 * time.Minute}, lock, imagehelper.All(), *out)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func extractRunsc(raw []byte, pin execsandbox.RunscPin) (map[string][]byte, error) {
	if len(raw) > archiveLimit || fmt.Sprintf("%x", sha512.Sum512(raw)) != pin.TarballSHA512 {
		return nil, fmt.Errorf("runtime archive SHA512 or size mismatch")
	}
	if pin.SetID() == "" {
		return nil, fmt.Errorf("invalid runtime pin")
	}
	zr, err := zstd.NewReader(bytes.NewReader(raw), zstd.WithDecoderMaxMemory(expandedLimit), zstd.WithDecoderConcurrency(1))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	bounded := &io.LimitedReader{R: zr, N: expandedLimit + 1}
	tr := tar.NewReader(bounded)
	wanted := map[string]string{}
	for _, f := range pin.Files {
		wanted[f.Path] = f.SHA256
	}
	files := map[string][]byte{}
	seen := map[string]bool{}
	for count := 0; ; count++ {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if count >= 1024 {
			return nil, fmt.Errorf("too many runtime archive entries")
		}
		name := strings.TrimSuffix(h.Name, "/")
		if name == "" || path.IsAbs(name) || path.Clean(name) != name || strings.Contains(name, "\\") || name == ".." || strings.HasPrefix(name, "../") {
			return nil, fmt.Errorf("unsafe runtime archive path %q", h.Name)
		}
		if seen[name] {
			return nil, fmt.Errorf("duplicate runtime archive member %q", name)
		}
		seen[name] = true
		if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeDir {
			return nil, fmt.Errorf("runtime archive member %q is not a regular file or directory", name)
		}
		if h.Size < 0 || h.Size > memberLimit {
			return nil, fmt.Errorf("runtime archive member %q exceeds size limit", name)
		}
		want, ok := wanted[name]
		if !ok {
			continue
		}
		if h.Typeflag != tar.TypeReg {
			return nil, fmt.Errorf("runtime member %q is not a regular file", name)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			return nil, err
		}
		if fmt.Sprintf("%x", sha256.Sum256(body)) != want {
			return nil, fmt.Errorf("runtime member %q SHA256 mismatch", name)
		}
		files[name] = body
	}
	// Finish decoding so trailing compressed data and expansion limits are checked.
	if _, err := io.Copy(io.Discard, bounded); err != nil {
		return nil, err
	}
	if bounded.N == 0 {
		return nil, fmt.Errorf("runtime archive exceeds expanded size limit")
	}
	if len(files) != len(wanted) {
		return nil, fmt.Errorf("runtime archive is missing pinned members")
	}
	return files, nil
}

// fetch is the body at url, at most limit bytes.
func fetch(ctx context.Context, client *http.Client, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP status %d", res.StatusCode)
	}
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > limit {
		return nil, fmt.Errorf("larger than %d bytes", limit)
	}
	return raw, nil
}

// cutRunsc puts the pinned runtime files, and the pinned image helper's
// (none until one is published), in a release cut.
func cutRunsc(ctx context.Context, client *http.Client, lock execsandbox.RunscLock, helpers []imagehelper.Pin, out string) error {
	if out == "" {
		return fmt.Errorf("output directory is required")
	}
	root, err := os.OpenRoot(out)
	if err != nil {
		return err
	}
	defer root.Close()
	assets := map[string][]byte{}
	platforms := make([]string, 0, len(lock.Platforms))
	for plat := range lock.Platforms {
		platforms = append(platforms, plat)
	}
	sort.Strings(platforms)
	for _, plat := range platforms {
		pin := lock.Platforms[plat]
		raw, err := fetch(ctx, client, pin.TarballURL, archiveLimit)
		if err != nil {
			return fmt.Errorf("%s: archive: %w", plat, err)
		}
		files, err := extractRunsc(raw, pin)
		if err != nil {
			return fmt.Errorf("%s: %w", plat, err)
		}
		for member, data := range files {
			name := publicrelease.RunscMemberAssetName(plat, member)
			if name == "" {
				return fmt.Errorf("invalid runtime asset for %s %s", plat, member)
			}
			assets[name] = data
		}
	}
	for _, p := range helpers {
		name := imagehelper.AssetName(p.Platform)
		raw, err := fetch(ctx, client, p.URL(), helperLimit)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if fmt.Sprintf("%x", sha256.Sum256(raw)) != p.SHA256 {
			return fmt.Errorf("%s: SHA256 is not the pinned one", name)
		}
		if name == "" || assets[name] != nil {
			return fmt.Errorf("invalid image helper asset for %s", p.Platform)
		}
		assets[name] = raw
	}
	names := make([]string, 0, len(assets))
	for name := range assets {
		names = append(names, name)
	}
	sort.Strings(names)
	created := []string{}
	complete := false
	defer func() {
		if !complete {
			for _, name := range created {
				_ = root.Remove(name)
			}
		}
	}()
	for _, name := range names {
		// Create-only also refuses symlinks and hard links already in the cut.
		f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0755)
		if err != nil {
			return err
		}
		created = append(created, name)
		_, err = f.Write(assets[name])
		if err == nil {
			err = f.Chmod(0755)
		}
		if err == nil {
			err = f.Sync()
		}
		closeErr := f.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	}
	complete = true
	return nil
}
