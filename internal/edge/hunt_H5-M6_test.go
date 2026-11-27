package edge

// Hunt H5-M6 (verifier: opus). A static release's site.tar.gz is bounded only
// in its COMPRESSED size (console handleAPIShip / apiShipMaxBytes). The edge's
// ensureExtracted verifies the compressed artifact's sha256 and length, then
// extractSiteTar copies every entry with an unbounded io.Copy and no
// aggregate-byte or entry-count budget. So a tenant can ship a small,
// well-formed release that expands into a large shared-disk write on every
// box that serves it.
//
// Production wiring: release.Ship + release.Promote write a real, signature-
// verified static release whose artifact is a hand-built gzip tar of
// highly compressible data; the real newStaticHandler serves it, which runs
// ensureExtracted -> extractSiteTar on the first request. The secure
// assertion: the extracted tree stays within a sane budget (or the request
// is refused). It FAILS on current code, which writes the whole bomb.

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func buildBombTarGz(t *testing.T, entries, perEntry int) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	zeros := make([]byte, perEntry) // all zero: compresses to almost nothing
	for i := 0; i < entries; i++ {
		name := "f" + string(rune('a'+i%26)) + string(rune('0'+i/26))
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(perEntry), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(zeros); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func dirBytes(t *testing.T, root string) int64 {
	t.Helper()
	var total int64
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, e := d.Info(); e == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

func TestHunt_H5_M6_StaticTarExpandsUnbounded(t *testing.T) {
	const entries, perEntry = 24, 1 << 20 // 24 MiB expanded
	bomb := buildBombTarGz(t, entries, perEntry)
	// The production budget is 1 GiB (siteMaxBytes); lowered to the
	// assertion's own budget so the proof writes megabytes, not a gigabyte.
	const budget = 8 << 20
	old := siteMaxBytes
	siteMaxBytes = budget
	t.Cleanup(func() { siteMaxBytes = old })
	if len(bomb) > 256<<10 {
		t.Fatalf("test bug: the bomb compressed to %d bytes, want it small", len(bomb))
	}

	store := release.NewDirStore(t.TempDir())
	priv, pub := testKeys(t)
	m := release.Manifest{Schema: 1, App: "site", Version: "v1", Kind: "static",
		Artifacts: map[string]release.Artifact{siteArtifactFile: {}}}
	if err := release.Ship(context.Background(), store, release.OpsAccount, m, map[string][]byte{siteArtifactFile: bomb}); err != nil {
		t.Fatal(err)
	}
	if err := release.Promote(context.Background(), store, priv, release.OpsAccount, "site", "canary/x", "v1"); err != nil {
		t.Fatal(err)
	}

	cacheDir := t.TempDir()
	rt := registry.Route{Host: "site.example.com", Kind: "static", App: "site", Channel: "canary/x", Status: "ready"}
	h := newStaticHandler(rt, store, pub, cacheDir)
	h.(*staticSite).recheck = 0
	req, _ := http.NewRequest("GET", "http://site.example.com/f a", nil)
	req.Host = "site.example.com"
	h.ServeHTTP(httptest.NewRecorder(), req)

	got := dirBytes(t, cacheDir)
	if got > budget {
		t.Fatalf("H5-M6: a %d-byte compressed static release expanded to %d MiB on disk (%d entries x %d MiB) "+
			"with no aggregate-byte or entry-count bound; want extraction refused past ~%d MiB",
			len(bomb), got>>20, entries, perEntry>>20, budget>>20)
	}
}

// Each limit refuses on its own, before the entry is written, and a site
// refused for size is not downloaded and extracted again on the next
// request.
func TestSiteTarLimits(t *testing.T) {
	for _, tc := range []struct {
		name             string
		entries, perFile int
		set              func()
	}{
		{"aggregate", 4, 1 << 20, func() { siteMaxBytes = 3 << 20 }},
		{"one file", 1, 2 << 20, func() { siteMaxFileBytes = 1 << 20 }},
		{"entries", 11, 1, func() { siteMaxEntries = 10 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, f, n := siteMaxBytes, siteMaxFileBytes, siteMaxEntries
			t.Cleanup(func() { siteMaxBytes, siteMaxFileBytes, siteMaxEntries = b, f, n })
			tc.set()
			dst := t.TempDir()
			err := ExtractSite(buildBombTarGz(t, tc.entries, tc.perFile), dst)
			if !errors.Is(err, errSiteTooLarge) {
				t.Fatalf("ExtractSite = %v, want errSiteTooLarge", err)
			}
			if got := dirBytes(t, dst); got > siteMaxBytes || got > int64(tc.entries-1)*int64(tc.perFile) {
				t.Fatalf("wrote %d bytes before refusing; want the refused entry unwritten", got)
			}
		})
	}
	t.Run("under every limit", func(t *testing.T) {
		if err := ExtractSite(buildBombTarGz(t, 3, 1<<20), t.TempDir()); err != nil {
			t.Fatalf("a 3 MiB tree: %v", err)
		}
	})
}

func TestOversizedSiteIsNotExtractedTwice(t *testing.T) {
	old := siteMaxBytes
	siteMaxBytes = 1 << 20
	t.Cleanup(func() { siteMaxBytes = old })

	bucket := t.TempDir()
	store := release.NewDirStore(bucket)
	priv, pub := testKeys(t)
	m := release.Manifest{Schema: 1, App: "site", Version: "v1", Kind: "static",
		Artifacts: map[string]release.Artifact{siteArtifactFile: {}}}
	if err := release.Ship(context.Background(), store, release.OpsAccount, m, map[string][]byte{siteArtifactFile: buildBombTarGz(t, 2, 1<<20)}); err != nil {
		t.Fatal(err)
	}
	if err := release.Promote(context.Background(), store, priv, release.OpsAccount, "site", "canary/x", "v1"); err != nil {
		t.Fatal(err)
	}
	rt := registry.Route{Host: "site.example.com", Kind: "static", App: "site", Channel: "canary/x", Status: "ready"}
	h := newStaticHandler(rt, store, pub, t.TempDir()).(*staticSite)
	h.recheck = 0
	for i := 0; i < 2; i++ {
		req, _ := http.NewRequest("GET", "http://site.example.com/", nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusBadGateway {
			t.Fatalf("request %d: %d, want 502 for a site that never served", i, w.Code)
		}
		if i == 0 {
			// The artifact goes; the pointer and manifest stay. A second
			// extraction would now fail on the download with another
			// error, so the size refusal can only come from memory.
			key := release.ArtifactKey(h.acct, "site", "v1", siteArtifactFile)
			if err := os.Remove(filepath.Join(bucket, filepath.FromSlash(key))); err != nil {
				t.Fatal(err)
			}
		}
	}
	h.mu.Lock()
	h.checkedAt = time.Time{}
	_, err := h.resolveLocked(context.Background())
	h.mu.Unlock()
	if !errors.Is(err, errSiteTooLarge) {
		t.Fatalf("a third resolve: %v; want the remembered size refusal, not a download", err)
	}
}

// buildDeepTarGz writes entries archive entries of type typ, each the only
// named leaf of its own chain of depth directories, so the archive names
// entries things and implies entries*depth directories.
func buildDeepTarGz(t *testing.T, entries, depth int, typ byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for i := 0; i < entries; i++ {
		name := fmt.Sprintf("e%d", i)
		for j := 0; j < depth; j++ {
			name += "/d"
		}
		hdr := &tar.Header{Name: name, Mode: 0o755, Typeflag: typ}
		if typ == tar.TypeDir {
			hdr.Name += "/"
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// countInodes is every file and directory under root, root excluded.
func countInodes(t *testing.T, root string) int {
	t.Helper()
	n := -1
	_ = filepath.WalkDir(root, func(string, fs.DirEntry, error) error { n++; return nil })
	return n
}

// The inode budget counts every inode extraction creates, not every archive
// entry: a directory a file or directory entry implies (its missing
// parents) is one too (O4 round 1, H5-M6's fault family). Through the
// production wiring: a shipped, promoted release served by the real static
// handler, whose first request extracts it into the cache dir.
func TestSiteTarImpliedDirectoriesCountAgainstTheInodeBudget(t *testing.T) {
	for _, typ := range []byte{tar.TypeDir, tar.TypeReg} {
		t.Run(fmt.Sprintf("type %c", typ), func(t *testing.T) {
			old := siteMaxEntries
			siteMaxEntries = 50
			t.Cleanup(func() { siteMaxEntries = old })
			// 5 entries, under the budget of 50; 100 directories implied.
			site := buildDeepTarGz(t, 5, 20, typ)

			store := release.NewDirStore(t.TempDir())
			priv, pub := testKeys(t)
			m := release.Manifest{Schema: 1, App: "site", Version: "v1", Kind: "static",
				Artifacts: map[string]release.Artifact{siteArtifactFile: {}}}
			if err := release.Ship(context.Background(), store, release.OpsAccount, m, map[string][]byte{siteArtifactFile: site}); err != nil {
				t.Fatal(err)
			}
			if err := release.Promote(context.Background(), store, priv, release.OpsAccount, "site", "canary/x", "v1"); err != nil {
				t.Fatal(err)
			}
			cacheDir := t.TempDir()
			rt := registry.Route{Host: "site.example.com", Kind: "static", App: "site", Channel: "canary/x", Status: "ready"}
			h := newStaticHandler(rt, store, pub, cacheDir).(*staticSite)
			h.recheck = 0
			req, _ := http.NewRequest("GET", "http://site.example.com/", nil)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != http.StatusBadGateway {
				t.Fatalf("serve: %d, want 502 for a site refused at extraction", w.Code)
			}
			h.mu.Lock()
			_, err := h.resolveLocked(context.Background())
			h.mu.Unlock()
			if !errors.Is(err, errSiteTooLarge) {
				t.Fatalf("resolve: %v, want errSiteTooLarge", err)
			}
			// The refused tree's temp dir is gone; the app dir itself
			// (and nothing else of the release) is what is left.
			if n := countInodes(t, cacheDir); n > 2 {
				t.Fatalf("%d inodes left in the cache after a refusal", n)
			}
		})
	}
	t.Run("budget bounds what is created before the refusal", func(t *testing.T) {
		old := siteMaxEntries
		siteMaxEntries = 50
		t.Cleanup(func() { siteMaxEntries = old })
		dst := t.TempDir()
		if err := ExtractSite(buildDeepTarGz(t, 5, 20, tar.TypeDir), dst); !errors.Is(err, errSiteTooLarge) {
			t.Fatalf("ExtractSite = %v, want errSiteTooLarge", err)
		}
		if n := countInodes(t, dst); n > siteMaxEntries {
			t.Fatalf("created %d inodes before refusing; want at most the budget %d", n, siteMaxEntries)
		}
	})
	t.Run("a tree that fits", func(t *testing.T) {
		old := siteMaxEntries
		siteMaxEntries = 50
		t.Cleanup(func() { siteMaxEntries = old })
		dst := t.TempDir()
		// 2 chains of 20 directories, the leaf named: 42 inodes.
		if err := ExtractSite(buildDeepTarGz(t, 2, 20, tar.TypeReg), dst); err != nil {
			t.Fatalf("ExtractSite: %v", err)
		}
		if n := countInodes(t, dst); n != 42 {
			t.Fatalf("%d inodes, want 42", n)
		}
	})
	t.Run("a name past PATH_MAX", func(t *testing.T) {
		long := buildDeepTarGz(t, 1, 2100, tar.TypeReg) // "e0" + 2100 x "/d"
		if err := ExtractSite(long, t.TempDir()); !errors.Is(err, errSiteTooLarge) {
			t.Fatalf("ExtractSite = %v, want errSiteTooLarge", err)
		}
	})
}

// buildLongDirTarGz writes entries directory entries under one shared deep
// prefix of components of 240 bytes, each with its own leaf, so every entry
// makes one directory whose full name is about prefixLen bytes long.
func buildLongDirTarGz(t *testing.T, entries, components int) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	prefix := ""
	for j := 0; j < components; j++ {
		prefix += strings.Repeat(string(rune('a'+j%26)), 240) + "/"
	}
	for i := 0; i < entries; i++ {
		if err := tw.WriteHeader(&tar.Header{Name: fmt.Sprintf("%sleaf%d/", prefix, i), Mode: 0o755, Typeflag: tar.TypeDir}); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// The directory names extraction keeps, to count each directory once, are
// budgeted in bytes (siteMaxDirNames), as the inodes are in number (O4
// round 2, H5-M6's family). Before, every made directory's full name was
// kept for the whole extraction, bounded only by 100,000 inodes of up to
// 4,096 bytes: about 400 MB of heap from an archive of about 1 MB.
// Through the production wiring: a shipped, promoted release served by
// the real static handler; the budget is lowered so the proof is small.
func TestSiteTarRetainedDirectoryNamesAreBudgeted(t *testing.T) {
	old := siteMaxDirNames
	siteMaxDirNames = 64 << 10
	t.Cleanup(func() { siteMaxDirNames = old })
	// 40 entries under a 16-component prefix: 56 inodes, far under the
	// inode budget, but about 33 KB of names for the prefix's directories
	// and 40 x 3.9 KB for the leaves, 187 KB in all.
	site := buildLongDirTarGz(t, 40, 16)

	store := release.NewDirStore(t.TempDir())
	priv, pub := testKeys(t)
	m := release.Manifest{Schema: 1, App: "site", Version: "v1", Kind: "static",
		Artifacts: map[string]release.Artifact{siteArtifactFile: {}}}
	if err := release.Ship(context.Background(), store, release.OpsAccount, m, map[string][]byte{siteArtifactFile: site}); err != nil {
		t.Fatal(err)
	}
	if err := release.Promote(context.Background(), store, priv, release.OpsAccount, "site", "canary/x", "v1"); err != nil {
		t.Fatal(err)
	}
	cacheDir := t.TempDir()
	rt := registry.Route{Host: "site.example.com", Kind: "static", App: "site", Channel: "canary/x", Status: "ready"}
	h := newStaticHandler(rt, store, pub, cacheDir).(*staticSite)
	h.recheck = 0
	req, _ := http.NewRequest("GET", "http://site.example.com/", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusBadGateway {
		t.Fatalf("serve: %d, want 502 for a site refused at extraction", w.Code)
	}
	h.mu.Lock()
	_, err := h.resolveLocked(context.Background())
	h.mu.Unlock()
	if !errors.Is(err, errSiteTooLarge) {
		t.Fatalf("resolve: %v, want errSiteTooLarge for directory names over a budget of %d bytes", err, siteMaxDirNames)
	}

	t.Run("a tree whose names fit", func(t *testing.T) {
		// The same prefix with 4 leaves: about 48 KB of names.
		if err := ExtractSite(buildLongDirTarGz(t, 4, 16), t.TempDir()); err != nil {
			t.Fatalf("ExtractSite: %v", err)
		}
	})
}
