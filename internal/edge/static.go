// The static serving class (routes with Kind=="static"): channel-tracked
// file trees served at the edge. A static route names an app + release
// channel; the release for that channel carries ONE artifact, site.tar.gz
// (a gzipped tar of the site tree, produced by PackDir). The handler
// resolves the signed channel pointer (cached, re-checked every 60s),
// extracts the sha256-verified tar into <cacheDir>/<app>/<version>/, and
// serves it with http.FileServer semantics — index.html for directories,
// clean 404s. A pointer advance atomically swaps the served version (and the
// `current` symlink) without dropping a request.
package edge

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/apperr"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// siteArtifactFile is the one artifact a static release carries: the gzipped
// tar of the site tree (`carlos ship -kind static` packs it via PackDir).
const siteArtifactFile = "site.tar.gz"

// staticRecheck is how long a resolved channel pointer is trusted before the
// handler re-reads it from the store. Tests drop it to 0 (re-check every
// request) via the staticSite field or Edge.SetStaticRecheck.
const staticRecheck = 60 * time.Second

// PackDir packs a site tree into the gzipped tar the static handler expects.
// The output is deterministic — sorted paths, zeroed times/uid/gid, fixed
// 0644 modes — so re-shipping an unchanged tree produces byte-identical
// artifacts (and Ship's immutable-put treats it as an idempotent no-op).
// Only regular files are packed: directories are implied by file paths, and
// anything else (symlinks, devices) in a site tree is a mistake, not content.
func PackDir(dir string) ([]byte, error) {
	var names []string
	err := filepath.WalkDir(dir, func(p string, de fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if de.IsDir() {
			return nil
		}
		if !de.Type().IsRegular() {
			return fmt.Errorf("pack %s: %s is not a regular file", dir, p)
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		names = append(names, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(names)
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, name := range names {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
		if err != nil {
			return nil, err
		}
		if err := tw.WriteHeader(&tar.Header{
			Typeflag: tar.TypeReg,
			Name:     name,
			Mode:     0o644,
			Size:     int64(len(b)),
			ModTime:  time.Unix(0, 0), // zeroed: determinism over provenance
		}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(b); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// staticSite serves one static route. All mutable state (resolved version,
// last pointer check) sits behind mu; requests serve from an immutable
// per-version directory, so a swap never races a response in flight.
type staticSite struct {
	// acct is the account sqid whose bucket keys this app's objects live
	// under — part of every key, and part of the cache path: app names are
	// unique per ACCOUNT, so two accounts can both have a "docs" static site
	// and their extracted trees must never share a directory.
	acct         string
	app, channel string
	store        release.Store
	pub          ed25519.PublicKey
	cacheDir     string
	// recheck is how long a resolved pointer is trusted; 0 = every request.
	recheck time.Duration

	mu        sync.Mutex
	version   string    // currently served version; "" until first resolve
	checkedAt time.Time // when the pointer was last read
}

// newStaticHandler builds the serving handler for one static route. The
// route's empty Channel defaults to "stable", mirroring `carlos add`.
func newStaticHandler(rt registry.Route, store release.Store, pub ed25519.PublicKey, cacheDir string) http.Handler {
	ch := rt.Channel
	if ch == "" {
		ch = "stable"
	}
	return &staticSite{
		acct:     release.RouteAccount(rt),
		app:      rt.App,
		channel:  ch,
		store:    store,
		pub:      pub,
		cacheDir: cacheDir,
		recheck:  staticRecheck,
	}
}

func (s *staticSite) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	dir, version, err := s.currentDir(r.Context())
	if err != nil {
		// Nothing has ever resolved here, so there is no version to name:
		// this 502 stays unstamped rather than claiming a build it isn't
		// serving.
		log.Printf("edge: static %s/%s: %v", s.app, s.channel, err)
		noteCause(r, apperr.CauseStatic)
		http.Error(w, "static site unavailable", http.StatusBadGateway)
		return
	}
	// X-Carlos-Version for the static class (issue #112). Binary routes get
	// this from the route table (edge.go, versionHeader), which the adopt
	// pass stamps; a static route is never adopted, so the truth lives here
	// instead — and it is PER-REQUEST truth, the version whose tree answers
	// THIS request, which is strictly better than a table stamp that can lag
	// the process it describes. That includes the degraded path: currentDir
	// returns the CACHED version when the pointer is unreadable, and this
	// stamps what is actually served, never the pointer's unreachable head.
	// Set before any body is written, so it lands on the tree's own 404s too
	// (the handler serving that tree IS a version).
	w.Header().Set("X-Carlos-Version", version)
	s.serveTree(dir, w, r)
}

// dir is where version's tree lives once extracted.
func (s *staticSite) dir(version string) string {
	return filepath.Join(s.appDir(), version)
}

// appDir is this app's cache root, under its account: app names are unique
// per ACCOUNT, so two accounts' "docs" sites must never share a tree.
func (s *staticSite) appDir() string {
	return filepath.Join(s.cacheDir, s.acct, s.app)
}

// currentDir returns the directory to serve this request from AND the version
// that directory holds, re-resolving the channel pointer when the cache window
// has lapsed. A resolution or staging failure NEVER takes down a site that was
// already serving: the cached version keeps answering and the pointer is
// retried next window. Only a handler that has never resolved (nothing safe to
// serve) errors out.
//
// The version comes back with the dir rather than being read off s.version
// afterwards so ServeHTTP can stamp X-Carlos-Version without re-taking mu (and
// without the window in between, where a concurrent resolve could swap
// s.version and make the header describe a different tree than the one served).
func (s *staticSite) currentDir(ctx context.Context) (dir, version string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.version != "" && s.recheck > 0 && time.Since(s.checkedAt) < s.recheck {
		// Inside the trust window: this request is answered from the cached
		// version, and stamping that version is honest by construction — the
		// header names what the bytes are, not what the pointer may have
		// advanced to since the last check.
		return s.dir(s.version), s.version, nil
	}
	cp, err := release.Channel(ctx, s.store, s.pub, s.acct, s.app, s.channel)
	if err != nil {
		return s.stale(fmt.Errorf("resolve channel: %w", err))
	}
	if cp.Version != s.version {
		if err := s.ensureExtracted(ctx, cp.Version); err != nil {
			return s.stale(fmt.Errorf("stage %s: %w", cp.Version, err))
		}
		if err := s.pointCurrent(cp.Version); err != nil {
			return s.stale(fmt.Errorf("swap current -> %s: %w", cp.Version, err))
		}
		s.version = cp.Version
	}
	s.checkedAt = time.Now()
	return s.dir(s.version), s.version, nil
}

// stale is the degraded path: keep serving the version we already verified
// and extracted — and name it, so the response header describes the CACHED
// tree rather than the head this handler could not reach — or fail if there
// has never been one.
func (s *staticSite) stale(err error) (string, string, error) {
	if s.version == "" {
		return "", "", err
	}
	log.Printf("edge: static %s/%s: %v — still serving cached %s", s.app, s.channel, err, s.version)
	s.checkedAt = time.Now() // back off: retry next recheck window, not next request
	return s.dir(s.version), s.version, nil
}

// ensureExtracted makes <cacheDir>/<app>/<version>/ exist and hold the
// release's verified site tree. The tar's sha256 is checked against the
// manifest BEFORE extraction — tampered artifact bytes never touch the
// serving path — and extraction goes to a temp dir renamed into place, so
// the version dir's existence means "complete and verified". app and version
// are path-safe by construction: both came out of a signature-verified
// pointer whose fields passed ValidApp/ValidVersion.
func (s *staticSite) ensureExtracted(ctx context.Context, version string) error {
	dst := s.dir(version)
	if _, err := os.Stat(dst); err == nil {
		return nil // already staged by an earlier check (or a sibling handler)
	}
	m, err := release.GetManifest(ctx, s.store, s.acct, s.app, version)
	if err != nil {
		return err
	}
	if m.Kind != "static" {
		return fmt.Errorf("release %s/%s is kind %q, not static", s.app, version, m.Kind)
	}
	var art *release.Artifact
	for _, a := range m.Artifacts {
		if a.File == siteArtifactFile {
			art = &a
			break
		}
	}
	if art == nil {
		return fmt.Errorf("release %s/%s has no %s artifact", s.app, version, siteArtifactFile)
	}
	data, _, err := release.GetQualified(ctx, s.store, release.ArtifactKey(s.acct, s.app, version, art.File))
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != art.SHA256 {
		return fmt.Errorf("%s sha256 mismatch (manifest %s, stored %s) — refusing to extract",
			siteArtifactFile, art.SHA256, hex.EncodeToString(sum[:]))
	}
	if int64(len(data)) != art.Size {
		return fmt.Errorf("%s size mismatch (manifest %d, stored %d)", siteArtifactFile, art.Size, len(data))
	}
	appDir := s.appDir()
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(appDir, ".extract-")
	if err != nil {
		return err
	}
	if err := extractSiteTar(data, tmp); err != nil {
		os.RemoveAll(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.RemoveAll(tmp)
		if _, serr := os.Stat(dst); serr == nil {
			return nil // lost the staging race; the winner's tree is identical
		}
		return err
	}
	return nil
}

// pointCurrent atomically swaps the app's `current` symlink to version's dir
// (temp symlink + rename — the same swap versions.go's PointLive uses), so
// anything looking at the cache dir sees the version flip as one atomic step.
func (s *staticSite) pointCurrent(version string) error {
	link := filepath.Join(s.appDir(), "current")
	tmp := link + ".tmp"
	_ = os.Remove(tmp) // a leftover from a crashed swap
	if err := os.Symlink(version, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, link); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// extractSiteTar unpacks a verified site tar into dst, rejecting anything
// that would write outside it: absolute names, ".." traversal, and non-file
// entry types (a symlink in a site tar could alias the extraction outside
// the cache — PackDir never emits one, so none is ever legitimate).
func extractSiteTar(data []byte, dst string) error {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("site tar: %v", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("site tar: %v", err)
		}
		name := filepath.FromSlash(path.Clean(hdr.Name))
		if !filepath.IsLocal(name) {
			return fmt.Errorf("site tar: entry %q escapes the extraction dir", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(filepath.Join(dst, name), 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			p := filepath.Join(dst, name)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return err
			}
			f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
			if err != nil {
				return err
			}
			if _, err := io.Copy(f, tr); err != nil {
				f.Close()
				return err
			}
			if err := f.Close(); err != nil {
				return err
			}
		case tar.TypeXGlobalHeader:
			// pax global header: metadata, nothing to write
		default:
			return fmt.Errorf("site tar: entry %q has unsupported type %d", hdr.Name, hdr.Typeflag)
		}
	}
}

// serveTree answers one request from an extracted version dir:
// http.FileServer semantics with index.html for directories and a clean 404
// (never a directory listing) when neither the file nor an index exists.
func (s *staticSite) serveTree(dir string, w http.ResponseWriter, r *http.Request) {
	// Clean rooted at "/" so no request path can climb out of the tree.
	p := path.Clean("/" + r.URL.Path)
	fp := filepath.Join(dir, filepath.FromSlash(p))
	fi, err := os.Stat(fp)
	if err == nil && fi.IsDir() {
		fp = filepath.Join(fp, "index.html")
		fi, err = os.Stat(fp)
	}
	if err != nil || fi.IsDir() {
		http.NotFound(w, r)
		return
	}
	// ServeFile brings Content-Type, ranges, If-Modified-Since for free.
	http.ServeFile(w, r, fp)
}
