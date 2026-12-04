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
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/apperr"
	"github.com/carlosframework/platform/internal/edgeguard"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/reqrec"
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
		if name == redirectsFile {
			// Refused here rather than skipped at the edge, so a rule the
			// edge cannot use is an error the shipper sees, not a redirect
			// that silently never happens.
			if _, err := parseRedirects(b); err != nil {
				return nil, fmt.Errorf("pack %s: %s: %w", dir, name, err)
			}
		}
		if name == headersFile {
			// Refused here for the same reason: a header the edge cannot
			// send is an error the shipper sees, not one that silently
			// never arrives.
			if _, err := parseHeaders(b); err != nil {
				return nil, fmt.Errorf("pack %s: %s: %w", dir, name, err)
			}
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
	version   string         // currently served version; "" until first resolve
	checkedAt time.Time      // when the pointer was last read
	digest    string         // the served tree's manifest digest
	name      string         // the served tree's directory: siteDirName(version, digest)
	redirects *redirectRules // the served tree's _redirects; nil when it has none
	headers   *headerRules   // the served tree's _headers; nil when it has none

	// ratchet is #253's per-box ratchet for this process's pointer reads
	// (Edge.staticRatchet); nil admits every verified pointer.
	ratchet *release.DigestRatchet

	// trees is the edge's record of the static cache (static_trees.go): a
	// sweep keeps the tree serving names, and leaves the app directory alone
	// while this handler chooses a tree there. nil records nothing.
	trees   *staticTrees
	serving atomic.Pointer[string]

	// oversized is the tree name (siteDirName) whose extraction was last
	// refused for size (errSiteTooLarge), with that refusal. The release is
	// immutable under its digest, so a retry would refuse again, after
	// downloading the artifact and writing up to the budget a second time:
	// a site that never served would otherwise pay that on every request.
	// Under mu.
	oversized    string
	oversizedErr error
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
	tree, err := s.currentDir(r.Context())
	defer tree.release()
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
	w.Header().Set("X-Carlos-Version", tree.version)
	// A page out of the tree is revalidated before it is reused, and so is
	// the tree's own 404. With Last-Modified alone a browser GUESSES a
	// freshness lifetime — typically a tenth of the file's age — and reuses
	// its copy without asking, so a site last deployed a month ago kept
	// showing the old page for days after the next deploy (discussion #195).
	// no-cache is "store it, but ask first"; the ETag serveTree sets is what
	// makes asking cost a 304. A _headers rule may replace it on an answer
	// that carries a file (serveFile); the edge's own shared cache holds none
	// of them either way, since Edge.ServeHTTP leaves static routes out of
	// it. (net/http strips the header again from the errors it writes
	// itself, a 416 or a 400: neither is a status a browser caches on a
	// guess.)
	w.Header().Set("Cache-Control", "no-cache")
	s.serveTree(tree, w, r)
}

// servedTree is what one request is answered from: an extracted tree, the
// version it holds, and the rules its _redirects and _headers declared. They
// travel together so a request never pairs one version's files with another's
// rules.
type servedTree struct {
	dir, version string
	redirects    *redirectRules
	headers      *headerRules
	// unpin ends the tree's hold against the sweep (staticTrees.pin).
	unpin func()
}

// release ends the tree's hold against the sweep, once the request is done.
func (t servedTree) release() {
	if t.unpin != nil {
		t.unpin()
	}
}

// dir is where the tree named name lives once extracted.
func (s *staticSite) dir(name string) string {
	return filepath.Join(s.appDir(), name)
}

// siteDirName keys the extracted-site cache by the verified manifest digest
// as well as the version (#253, spec section 4.6), so a tree extracted from
// other bytes under a reused name is never reused. A bare version name, the
// key before this change, never matches.
func siteDirName(version, digest string) string { return version + "@" + digest }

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
// The tree's redirect rules come back with it for the same reason.
//
// The tree comes back pinned against the sweep, taken while mu is held so
// it is one this handler still names; the caller releases it when done.
func (s *staticSite) currentDir(ctx context.Context) (servedTree, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tree, err := s.resolveLocked(ctx)
	if err == nil {
		tree.unpin = s.trees.pin(tree.dir)
	}
	return tree, err
}

// resolveLocked is currentDir's work. The caller holds mu.
func (s *staticSite) resolveLocked(ctx context.Context) (servedTree, error) {
	if s.version != "" && s.recheck > 0 && time.Since(s.checkedAt) < s.recheck {
		// Inside the trust window: this request is answered from the cached
		// version, and stamping that version is honest by construction — the
		// header names what the bytes are, not what the pointer may have
		// advanced to since the last check.
		return s.served(), nil
	}
	cp, err := release.Channel(ctx, s.store, s.pub, s.acct, s.app, s.channel)
	if err != nil {
		return s.stale(fmt.Errorf("resolve channel: %w", err))
	}
	if err := s.ratchet.Admit(s.acct, cp); err != nil {
		return s.stale(err)
	}
	if want := cp.Digest; cp.Version != s.version || (want != "" && want != s.digest) {
		// A pointer that signs no digest (the account's marker off, the
		// default) binds nothing by itself: the bytes under the version are
		// whatever the bucket holds. So the build is bound to its signed
		// promotion record instead, as adoption binds a digestless head
		// (stagePointerHead), before anything is fetched: without a record,
		// or with a manifest that does not hash to it, nothing is extracted
		// and the cached tree, if any, keeps being served (hunt H3-M1 class,
		// fix round 1).
		if want == "" {
			bound, err := release.RecordedManifestDigest(ctx, s.store, s.pub, s.acct, s.app, cp.Version)
			if err != nil {
				return s.stale(fmt.Errorf("stage %s: %w", cp.Version, err))
			}
			want = bound
		}
		// From the check of what is on disk to the record of what is served,
		// no sweep touches this app's directory.
		done := s.trees.begin(s.appDir())
		name, digest, err := s.ensureExtracted(ctx, cp.Version, want)
		if err != nil {
			done()
			return s.stale(fmt.Errorf("stage %s: %w", cp.Version, err))
		}
		if err := s.pointCurrent(name); err != nil {
			done()
			return s.stale(fmt.Errorf("swap current -> %s: %w", name, err))
		}
		s.version, s.digest, s.name = cp.Version, digest, name
		s.serving.Store(&name)
		done()
		s.trees.swapped()
		s.redirects = s.loadRedirects(s.dir(name), cp.Version)
		s.headers = s.loadHeaders(s.dir(name), cp.Version)
	}
	s.checkedAt = time.Now()
	return s.served(), nil
}

// served is the tree currently being served. The caller holds mu.
func (s *staticSite) served() servedTree {
	return servedTree{dir: s.dir(s.name), version: s.version, redirects: s.redirects, headers: s.headers}
}

// readRuleFile reads a _headers or _redirects file, never more than its
// parser's limit plus one byte, so an oversized file costs a bounded read
// whatever its size on disk (a devbox folder link comes straight from a
// local user, with no ship check in between). A file over the limit is an
// error, which the loaders log before serving without its rules, as they do
// for any file they cannot read.
func readRuleFile(name string, limit int) ([]byte, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, fmt.Errorf("over the %d byte limit", limit)
	}
	return data, nil
}

// RuleFileLimit reports the most bytes the edge reads of the rule file a
// tree holds at its root path name (_headers or _redirects), and false for
// any other name. The devbox registrar refuses an upload whose rule file
// is larger.
func RuleFileLimit(name string) (int64, bool) {
	switch name {
	case headersFile:
		return headersMaxBytes, true
	case redirectsFile:
		return redirectsMaxBytes, true
	}
	return 0, false
}

// loadRedirects parses the _redirects at the root of an extracted tree, once
// per version swap. A tree without one has no rules. A line that does not
// parse is logged and skipped: ship refuses such a tree (PackDir), so only a
// tree packed some other way gets here, and its remaining rules still apply.
func (s *staticSite) loadRedirects(dir, version string) *redirectRules {
	data, err := readRuleFile(filepath.Join(dir, redirectsFile), redirectsMaxBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		log.Printf("edge: static %s/%s: %s %s: %v — serving without its rules", s.app, s.channel, version, redirectsFile, err)
		return nil
	}
	rules, err := parseRedirects(data)
	if err != nil {
		log.Printf("edge: static %s/%s: %s %s: %s", s.app, s.channel, version, redirectsFile, strings.ReplaceAll(err.Error(), "\n", "; "))
	}
	return rules
}

// loadHeaders parses the _headers at the root of an extracted tree, once per
// version swap, as loadRedirects does _redirects: no file is no rules, and a
// line that does not parse is logged and skipped (ship refuses such a tree).
func (s *staticSite) loadHeaders(dir, version string) *headerRules {
	data, err := readRuleFile(filepath.Join(dir, headersFile), headersMaxBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		log.Printf("edge: static %s/%s: %s %s: %v — serving without its rules", s.app, s.channel, version, headersFile, err)
		return nil
	}
	rules, err := parseHeaders(data)
	if err != nil {
		log.Printf("edge: static %s/%s: %s %s: %s", s.app, s.channel, version, headersFile, strings.ReplaceAll(err.Error(), "\n", "; "))
	}
	return rules
}

// stale is the degraded path: keep serving the version we already verified
// and extracted — and name it, so the response header describes the CACHED
// tree rather than the head this handler could not reach — or fail if there
// has never been one.
func (s *staticSite) stale(err error) (servedTree, error) {
	if s.version == "" {
		return servedTree{}, err
	}
	log.Printf("edge: static %s/%s: %v — still serving cached %s", s.app, s.channel, err, s.version)
	s.checkedAt = time.Now() // back off: retry next recheck window, not next request
	return s.served(), nil
}

// ensureExtracted makes the version's verified tree exist and returns its
// directory name and manifest digest. want is the pointer entry's signed
// digest: when set, the manifest must hash to it before anything is
// downloaded (#253, spec section 4.6), and either way the tree is keyed by the
// digest of the manifest actually used. The tar's sha256 is checked against
// that manifest before extraction, and extraction goes to a temp dir renamed
// into place, so a directory's existence means "complete and verified". app
// and version are path-safe by construction: both came out of a
// signature-verified pointer whose fields passed ValidApp/ValidVersion.
func (s *staticSite) ensureExtracted(ctx context.Context, version, want string) (string, string, error) {
	m, raw, err := release.CheckManifestDigest(ctx, s.store, s.acct, s.app, version, want)
	if err != nil {
		return "", "", err
	}
	digest := release.ManifestDigest(raw)
	name := siteDirName(version, digest)
	dst := s.dir(name)
	if _, err := os.Stat(dst); err == nil {
		return name, digest, nil // extracted by an earlier check or a sibling handler
	}
	if name == s.oversized {
		return "", "", s.oversizedErr
	}
	if m.Kind != "static" {
		return "", "", fmt.Errorf("release %s/%s is kind %q, not static", s.app, version, m.Kind)
	}
	var art *release.Artifact
	for _, a := range m.Artifacts {
		if a.File == siteArtifactFile {
			art = &a
			break
		}
	}
	if art == nil {
		return "", "", fmt.Errorf("release %s/%s has no %s artifact", s.app, version, siteArtifactFile)
	}
	if art.Size < 0 || art.Size == math.MaxInt64 {
		return "", "", fmt.Errorf("%s invalid size %d", siteArtifactFile, art.Size)
	}
	started := time.Now()
	key := release.ArtifactKey(s.acct, s.app, version, art.File)
	body, _, err := release.OpenQualifiedStreaming(ctx, s.store, key)
	if errors.Is(err, errors.ErrUnsupported) {
		const getFallbackMax = 64 << 20
		if art.Size > getFallbackMax {
			return "", "", fmt.Errorf("%s size %d exceeds Get-only store limit %d", siteArtifactFile, art.Size, getFallbackMax)
		}
		body, _, err = release.OpenQualified(ctx, s.store, key)
	}
	if err != nil {
		return "", "", err
	}
	defer body.Close()
	appDir := s.appDir()
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		return "", "", err
	}
	artifact, err := os.CreateTemp(appDir, ".artifact-")
	if err != nil {
		return "", "", err
	}
	named := true
	defer func() {
		artifact.Close()
		if named {
			os.Remove(artifact.Name())
		}
	}()
	if unlinkOpenStaticArtifact {
		if err := os.Remove(artifact.Name()); err != nil {
			return "", "", err
		}
		named = false
	}
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(artifact, hash), io.LimitReader(body, art.Size+1))
	if err != nil {
		return "", "", err
	}
	if n > art.Size {
		return "", "", fmt.Errorf("%s size mismatch (manifest %d, stored more than %d)", siteArtifactFile, art.Size, art.Size)
	}
	if n < art.Size {
		return "", "", fmt.Errorf("%s size mismatch (manifest %d, stored %d)", siteArtifactFile, art.Size, n)
	}
	if sum := hex.EncodeToString(hash.Sum(nil)); sum != art.SHA256 {
		return "", "", fmt.Errorf("%s sha256 mismatch (manifest %s, stored %s): refusing to extract",
			siteArtifactFile, art.SHA256, sum)
	}
	if _, err := artifact.Seek(0, io.SeekStart); err != nil {
		return "", "", err
	}
	tmp, err := os.MkdirTemp(appDir, ".extract-")
	if err != nil {
		return "", "", err
	}
	defer os.RemoveAll(tmp)
	if err := extractSiteTar(artifact, tmp); err != nil {
		if errors.Is(err, errSiteTooLarge) {
			s.oversized, s.oversizedErr = name, err
		}
		return "", "", err
	}
	if err := os.Rename(tmp, dst); err != nil {
		if _, serr := os.Stat(dst); serr != nil {
			return "", "", err
		}
	}
	log.Printf("INFO edge: static site=%s/%s version=%s bytes=%d seconds=%.3f", s.acct, s.app, version, n, time.Since(started).Seconds())
	return name, digest, nil
}

// pointCurrent atomically swaps the app's `current` symlink to the tree named name
// (temp symlink + rename — the same swap versions.go's PointLive uses), so
// anything looking at the cache dir sees the version flip as one atomic step.
//
// The tree's mtime is set to now first: it records when the tree last
// became current, which is how the sweep tells the previous tree.
func (s *staticSite) pointCurrent(name string) error {
	now := time.Now()
	_ = os.Chtimes(s.dir(name), now, now)
	link := filepath.Join(s.appDir(), "current")
	tmp := link + ".tmp"
	_ = os.Remove(tmp) // a leftover from a crashed swap
	if err := os.Symlink(name, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, link); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// ExtractSite is extractSiteTar for callers outside this package: the devbox
// registrar (localstatic.go) fills its local tree with it, under the same
// refusals.
func ExtractSite(data []byte, dst string) error { return extractSiteTar(bytes.NewReader(data), dst) }

// The expanded size of a site tree, bounded at extraction (hunt H5-M6). The
// ship cap (the console's apiShipMaxBytes, 256 MiB; the devbox's
// MaxFolderBytes, 200 MiB) bounds only the COMPRESSED artifact, and gzip
// expands highly repetitive input about a thousandfold, so a small release
// could unpack into gigabytes on the shared disk of every box that serves
// it, or into enough empty files to run the disk out of inodes. Each limit
// is checked against the tar header before the entry is written, so a
// refused tree has written at most the budget, and that into a temp dir
// that is removed.
//
//   - siteMaxBytes, 1 GiB in all: the smallest plan's disk for one running
//     thing (the free plan's disk_bytes in deploy/billing's catalog), and
//     four times the ship cap, which
//     covers a tree of text and markup that gzip shrank to a quarter.
//     Images, fonts and video, the bulk of a big site, barely compress, so
//     a real site that fits the ship cap expands to little more.
//   - siteMaxFileBytes, 256 MiB for any one file: the ship cap. A static
//     site has no business serving one file bigger than a whole release.
//   - siteMaxEntries, 100,000 inodes: an inode budget, many times the
//     largest generated docs site. Every inode extraction creates counts,
//     before it is created: each entry's own file or directory, and each
//     directory an entry implies (a missing parent, which extraction makes
//     for it). An entry that makes nothing (a pax global header, a
//     directory already made) still costs one, so none is free to read.
//     Counting archive entries alone let a few deep names make a great
//     many directories (O4 round 1).
//   - siteMaxName, 4,096 bytes for an entry's name: PATH_MAX, past which
//     no file could be made anyway. It bounds the work a name costs, as
//     the inode budget bounds the names.
//   - siteMaxDirNames, 8 MiB: the full names of the directories made,
//     which extraction keeps (siteDirs) so each is counted once. A real
//     site's are a few bytes to a hundred each: 8 MiB is 80,000
//     directories at 100 bytes. Without it, the other limits allowed
//     100,000 names of 4,096 bytes, about 400 MB of edge heap from an
//     archive of about 1 MB (O4 round 2).
//
// Vars, not consts, so a test can lower them.
var (
	siteMaxBytes     int64 = 1 << 30
	siteMaxFileBytes int64 = 256 << 20
	siteMaxEntries         = 100_000
	siteMaxDirNames        = 8 << 20
)

const siteMaxName = 4096

// errSiteTooLarge is the refusal of a tree over one of the limits above.
var errSiteTooLarge = errors.New("site tar: over the expanded size limit")

// extractSiteTar unpacks a verified site tar into dst, rejecting anything
// that would write outside it: absolute names, ".." traversal, and non-file
// entry types (a symlink in a site tar could alias the extraction outside
// the cache — PackDir never emits one, so none is ever legitimate). A tree
// over siteMaxBytes, siteMaxFileBytes, siteMaxEntries or siteMaxDirNames,
// or with a name over siteMaxName, is refused with errSiteTooLarge; the caller removes
// what was written.
func extractSiteTar(src io.Reader, dst string) error {
	gz, err := gzip.NewReader(src)
	if err != nil {
		return fmt.Errorf("site tar: %v", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var total int64
	x := siteDirs{dst: dst, made: map[string]struct{}{}}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("site tar: %v", err)
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader {
			// pax global header: metadata, nothing to write, but an entry
			// to read, so it costs one like any other.
			if err := x.count(); err != nil {
				return err
			}
			continue
		}
		if len(hdr.Name) > siteMaxName {
			return fmt.Errorf("%w: a name of %d bytes, over %d", errSiteTooLarge, len(hdr.Name), siteMaxName)
		}
		name := filepath.FromSlash(path.Clean(hdr.Name))
		if !filepath.IsLocal(name) {
			return fmt.Errorf("site tar: entry %q escapes the extraction dir", hdr.Name)
		}
		// hdr.Size is what a read of the entry yields (archive/tar stops
		// there, and expands a sparse entry to it), so checking it here
		// bounds what the copy below can write.
		switch hdr.Typeflag {
		case tar.TypeDir:
			made, err := x.mkdirs(name)
			if err != nil {
				return err
			}
			// An entry naming a directory already made (or dst itself)
			// still costs one, so no entry is free to read.
			if made == 0 {
				if err := x.count(); err != nil {
					return err
				}
			}
		case tar.TypeReg:
			if hdr.Size > siteMaxFileBytes {
				return fmt.Errorf("%w: %q is %d bytes, over %d", errSiteTooLarge, hdr.Name, hdr.Size, siteMaxFileBytes)
			}
			if total += hdr.Size; total > siteMaxBytes {
				return fmt.Errorf("%w: more than %d bytes in all", errSiteTooLarge, siteMaxBytes)
			}
			if _, err := x.mkdirs(filepath.Dir(name)); err != nil {
				return err
			}
			// The file's own inode. A name written twice counts twice,
			// which only errs toward refusing.
			if err := x.count(); err != nil {
				return err
			}
			f, err := os.OpenFile(filepath.Join(dst, name), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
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
		default:
			return fmt.Errorf("site tar: entry %q has unsupported type %d", hdr.Name, hdr.Typeflag)
		}
	}
}

// siteDirs is extractSiteTar's inode budget and the directories it has
// made under dst, so each is counted once, when it is made. nameBytes is
// what made holds in names, budgeted by siteMaxDirNames.
type siteDirs struct {
	dst       string
	made      map[string]struct{}
	inodes    int
	nameBytes int
}

// count charges one inode to the budget, refusing past siteMaxEntries.
func (x *siteDirs) count() error {
	if x.inodes++; x.inodes > siteMaxEntries {
		return fmt.Errorf("%w: more than %d files and directories", errSiteTooLarge, siteMaxEntries)
	}
	return nil
}

// mkdirs makes rel (local, cleaned) and each missing parent under x.dst,
// top down, charging each to the budget before it is made. The walk up
// stops at the first directory already made, whose parents were made with
// it, so a directory costs one lookup per entry under it and its making
// once; the name cap bounds the walk. made holds at most siteMaxEntries
// keys and siteMaxDirNames bytes of them, each charged before its
// directory is made. A key is its own copy: a slice of the entry's name
// would keep all of that name alive for the price of its prefix. It
// returns how many it made.
func (x *siteDirs) mkdirs(rel string) (int, error) {
	var missing []string
	for d := rel; d != "."; d = filepath.Dir(d) {
		if _, ok := x.made[d]; ok {
			break
		}
		missing = append(missing, d)
	}
	for i := len(missing) - 1; i >= 0; i-- {
		if err := x.count(); err != nil {
			return 0, err
		}
		if x.nameBytes += len(missing[i]); x.nameBytes > siteMaxDirNames {
			return 0, fmt.Errorf("%w: more than %d bytes of directory names", errSiteTooLarge, siteMaxDirNames)
		}
		if err := os.Mkdir(filepath.Join(x.dst, missing[i]), 0o755); err != nil && !existingDir(filepath.Join(x.dst, missing[i]), err) {
			return 0, err
		}
		x.made[strings.Clone(missing[i])] = struct{}{}
	}
	return len(missing), nil
}

// existingDir reports whether err, from a Mkdir of p, says only that p is
// already a directory: dst itself may be one ExtractSite's caller made
// with content, and MkdirAll accepted that before.
func existingDir(p string, err error) bool {
	if !errors.Is(err, fs.ErrExist) {
		return false
	}
	fi, serr := os.Lstat(p)
	return serr == nil && fi.IsDir()
}

// serveTree answers one request from an extracted version dir:
// http.FileServer semantics with index.html for directories and a clean 404
// (never a directory listing) when neither the file nor an index exists —
// after the tree's _redirects (redirects.go) has had its say. A rule applies
// only where no file answers the path, unless it is forced.
//
// It serves the file itself rather than through http.ServeFile, because
// ServeFile offers the file's mtime as Last-Modified and answers
// If-Modified-Since from it — and an extracted file's mtime is when THIS box
// unpacked the tree, which is not a fact about the content. It differs
// between edges serving the same release, and it runs backwards on a
// rollback: the tree rolled back to was unpacked before the one the browser
// holds, so "modified since?" answers no and the browser keeps the build that
// was withdrawn. No date is offered, so there is none to compare.
//
// The validator is the file's content (tagCache). What ServeFile did besides
// is kept by hand: the refusal of a ".." element, and the redirect off a
// trailing /index.html onto its directory.
func (s *staticSite) serveTree(tree servedTree, w http.ResponseWriter, r *http.Request) {
	if containsDotDot(r.URL.Path) {
		// The Clean below would resolve it harmlessly inside the tree; this
		// keeps the answer ServeFile always gave such a path.
		http.Error(w, "invalid URL path", http.StatusBadRequest)
		return
	}
	// Clean rooted at "/" so no request path can climb out of the tree.
	p := path.Clean("/" + r.URL.Path)
	// The _headers rules match the URL the browser holds, so they are looked
	// up here, before a _redirects rewrite moves p: /1/fiesta.css rewritten
	// onto /1.0.0/fiesta.css keeps /1/*'s short max-age rather than taking
	// the exact release's immutable one (spec section 4.1).
	extra := tree.headers.lookup(requestHost(r.Host), p)
	status, rewritten := http.StatusOK, false
	// guard is whether the guard still has this request to decide: it runs
	// for r, and ServeHTTP's hard check on the request path noted nothing.
	// probe is the probe tier's hit on the request path, held rather than
	// decided until the rules have had their say, because a rewrite onto a
	// hard-tier file must be the verdict instead (one verdict per request).
	guard := staticGuardPending(r)
	var probe edgeguard.Hit
	for {
		fp := filepath.Join(tree.dir, filepath.FromSlash(p))
		fi, err := os.Stat(fp)
		isDir := err == nil && fi.IsDir()
		if isDir {
			fp = filepath.Join(fp, "index.html")
			fi, err = os.Stat(fp)
		}
		// The _redirects and _headers files are configuration and answer
		// nothing.
		found := err == nil && !fi.IsDir() && p != "/"+redirectsFile && p != "/"+headersFile
		if !rewritten {
			// The probe tier, which ServeHTTP leaves to the tree: a path like
			// /wp-login.php is a probe only when the site has no such page,
			// and only the tree knows. A _redirects rule that names the path
			// outright counts as a page there; a catch-all or placeholder rule
			// does not, or one "/* /index.html 200" would exempt every probe.
			// It is decided before the rules act, so a blocked probe is never
			// redirected or given the fallback page; a rewrite is decided
			// below, once its target is known.
			if guard && !found && !tree.redirects.names(requestHost(r.Host), p) {
				probe, _ = edgeguard.CheckTier(r.URL.Path, r.URL.RawQuery, reqrec.TierProbe)
				// The probe-burst cool-down refuses a catalogue path, hard
				// tier or probe, only where the site is not known to have
				// it, which is this point; ServeHTTP leaves it here for
				// both. The hard tier's own verdict on the request path was
				// decided there and stands, for a file that is here too.
				// The rewrite branch below still checks what a rewrite
				// would send after a burst verdict that does not block.
				if staticBurstHit(r, probe) && staticBurstDecide(w, r) {
					return
				}
			}
			act, ok := tree.redirects.resolve(requestHost(r.Host), p, r.URL.Path, r.URL.RawQuery, found)
			if ok && act.location == "" {
				// A rewrite serves another file of the tree at this URL. It is
				// looked up once: rules are not consulted a second time, and a
				// destination with no file is a plain 404.
				p, status, rewritten = act.file, act.status, true
				continue
			}
			if probe.Rule != nil && guardDecide(w, r, probe) {
				return
			}
			if ok {
				http.Redirect(w, r, act.location, act.status)
				return
			}
		} else if guard {
			// A rewrite sends a file the request did not name, so the request's
			// own path passing the hard tier in ServeHTTP says nothing about
			// it: /download rewritten onto /.env would serve a leak. A hard
			// hit on a file that is there wins over the request path's probe
			// hit, which says only what the visitor asked for: "/* /.env 200"
			// must not serve the secret as a watched /admin.
			hit := probe
			if found {
				if h, ok := edgeguard.CheckTier(p, "", reqrec.TierHard); ok {
					hit = h
				}
			}
			if hit.Rule != nil && guardDecide(w, r, hit) {
				return
			}
		}
		if !found {
			http.NotFound(w, r)
			return
		}
		if !rewritten && isDir && r.URL.Path != "" && !strings.HasSuffix(r.URL.Path, "/") &&
			!tree.redirects.names(requestHost(r.Host), p) &&
			!tree.redirects.redirectsSlashForm(requestHost(r.Host), p, r.URL.Path, r.URL.RawQuery) {
			// A directory asked for without its trailing slash goes to the
			// slash form, as GitHub Pages and Netlify send it: one URL per
			// page, so analytics does not count /blog/post and /blog/post/
			// as two, and the page's relative links resolve against its own
			// directory rather than its parent. Relative, so it survives any
			// prefix the request arrived under; "./" so a first segment with
			// a colon is never read as a scheme. The site's _redirects come
			// first: a rule naming this path says the site has a page here,
			// and a rule that would redirect the slash form (a forced
			// "/about/ /about 301!", "/about/* /about 301!" or
			// "/:slug /:slug 301!") would loop with this one, so in either
			// case the path is served as it is.
			loc := "./" + path.Base(r.URL.EscapedPath()) + "/"
			if q := r.URL.RawQuery; q != "" {
				loc += "?" + q
			}
			w.Header().Set("Location", loc)
			w.WriteHeader(http.StatusMovedPermanently)
			return
		}
		if !rewritten && strings.HasSuffix(r.URL.Path, "/index.html") {
			// Relative, as ServeFile wrote it, so it survives any prefix the
			// request arrived under.
			loc := "./"
			if q := r.URL.RawQuery; q != "" {
				loc += "?" + q
			}
			w.Header().Set("Location", loc)
			w.WriteHeader(http.StatusMovedPermanently)
			return
		}
		rep := selectStaticRepresentation(fp, fi, r.Header)
		if guard {
			// Check the file we will send, including an index reached through
			// a directory and a Markdown sibling selected by negotiation.
			target, err := filepath.Rel(tree.dir, rep.path)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			if hit, ok := edgeguard.CheckTier("/"+filepath.ToSlash(target), "", reqrec.TierHard); ok && guardDecide(w, r, hit) {
				return
			}
		}
		if rep.varies {
			w.Header().Add("Vary", "Accept")
		}
		s.serveFile(rep.path, p, rep.info, rep.contentType, status, extra, w, r)
		return
	}
}

// staticGuardPending reports whether the guard runs for r and a check here
// could still change its verdict: there is none yet, or the one there does
// not block, which a block found here replaces (decideVerdict). A burst
// watch on the request path must not spare a rewrite onto a hard-tier file.
// Otherwise serveTree checks nothing, the matcher and the _redirects lookup
// included.
func staticGuardPending(r *http.Request) bool {
	out := outcomeFrom(r)
	return out != nil && out.guard != nil && (out.guard.verdict == nil || !out.guard.verdict.block)
}

// staticBurstHit reports whether r's path is in the catalogue: probe is the
// probe tier's hit, and the hard tier is asked only when that missed.
func staticBurstHit(r *http.Request, probe edgeguard.Hit) bool {
	if probe.Rule != nil {
		return true
	}
	_, hard := edgeguard.CheckTier(r.URL.Path, r.URL.RawQuery, reqrec.TierHard)
	return hard
}

// staticBurstDecide offers the burst rule for a catalogue path the site does
// not have, when r's client is cooling. A static route this box serves is
// never a fleet's.
func staticBurstDecide(w http.ResponseWriter, r *http.Request) bool {
	st := outcomeFrom(r).guard
	until, from, ok := st.cooling(r)
	return ok && burstDecide(w, r, until, from, false)
}

// serveFile sends the tree file at fp, whose tree path is p (for logs). A 200
// gets a content tag and net/http's conditional and range handling. Any other
// status — a _redirects 404 page — is the file's bytes under that status,
// with no validator: ServeContent knows only how to succeed.
//
// extra is the _headers rules' match for the request, nil for none. The 200
// path takes it, through a headerWriter that applies it if ServeContent
// answers 200, 206 or 304 and leaves its 412s and 416s as they are. Any other
// status takes only its pagePolicyHeaders: a 404 page marked immutable would
// pin a typo in every browser for a year.
func (s *staticSite) serveFile(fp, p string, fi os.FileInfo, contentType string, status int, extra http.Header, w http.ResponseWriter, r *http.Request) {
	f, err := os.Open(fp)
	if err != nil {
		// ServeFile's mapping, kept: a file that vanished since the Stat is
		// a 404, but one that is there and will not open is not a missing
		// page, and must not read as one in an access log.
		switch {
		case errors.Is(err, fs.ErrNotExist):
			http.NotFound(w, r)
		case errors.Is(err, fs.ErrPermission):
			http.Error(w, "403 Forbidden", http.StatusForbidden)
		default:
			log.Printf("edge: static %s/%s: open %s: %v", s.app, s.channel, p, err)
			http.Error(w, "500 Internal Server Error", http.StatusInternalServerError)
		}
		return
	}
	defer f.Close()
	if status != http.StatusOK {
		ctype := contentType
		if ctype == "" {
			ctype = mime.TypeByExtension(filepath.Ext(fp))
		}
		if ctype == "" {
			var head [512]byte
			n, _ := io.ReadFull(f, head[:])
			ctype = http.DetectContentType(head[:n])
			if _, err := f.Seek(0, io.SeekStart); err != nil {
				log.Printf("edge: static %s/%s: rewind %s: %v", s.app, s.channel, p, err)
				http.Error(w, "500 Internal Server Error", http.StatusInternalServerError)
				return
			}
		}
		for _, name := range pagePolicyHeaders {
			if v, ok := extra[name]; ok {
				w.Header()[name] = v
			}
		}
		w.Header().Set("Content-Type", ctype)
		w.Header().Set("Content-Length", strconv.FormatInt(fi.Size(), 10))
		w.WriteHeader(status)
		if r.Method != http.MethodHead {
			io.Copy(w, f)
		}
		return
	}
	if extra != nil {
		hw := newHeaderWriter(w, extra)
		defer hw.finish()
		w = hw
	}
	if contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	// Stat the OPEN file: its identity is what a remembered tag is checked
	// against, and it is the file whose bytes are about to be sent.
	if ofi, err := f.Stat(); err == nil && !ofi.IsDir() {
		fi = ofi
		if tag, ctype, err := staticTags.tag(r.Context(), fp, f, fi, contentType); err == nil {
			// The type the tag was computed over is the type sent: set here,
			// ServeContent leaves it alone.
			w.Header().Set("ETag", tag)
			w.Header().Set("Content-Type", ctype)
		} else {
			if !errors.Is(err, errTagBusy) && r.Context().Err() == nil {
				// No tag is the honest answer: the response then carries no
				// validator and no-cache makes the browser refetch it whole.
				log.Printf("edge: static %s/%s: tag %s: %v", s.app, s.channel, p, err)
			}
			// A failed hash rewinds, but if even that failed the file's
			// position is unknown and ServeContent would sniff its type
			// from the middle of it.
			if _, serr := f.Seek(0, io.SeekStart); serr != nil {
				log.Printf("edge: static %s/%s: rewind %s: %v", s.app, s.channel, p, serr)
				http.Error(w, "500 Internal Server Error", http.StatusInternalServerError)
				return
			}
		}
	}
	// ServeContent brings Content-Type, ranges and the conditional-request
	// handling; the zero time is "no Last-Modified, and no date to test".
	http.ServeContent(w, r, fi.Name(), time.Time{}, f)
}

// tagCache computes and remembers the entity tag of each extracted file: a
// hash of its bytes and of the one thing besides them that decides what the
// client receives, its Content-Type.
//
// The content, and nothing that merely names it. A version name is reused —
// a pruned version re-shipped under its old name is a new release
// (release.putImmutable), and a hostname can move between two apps that both
// have a "v1" — so a tag made of the name would hand a browser a 304 over
// bytes it does not hold. Hashing also means identical bytes get one tag on
// every edge, and a file a deploy did not touch keeps its tag across it: the
// release that changed one page does not make every browser refetch every
// asset.
//
// The type is hashed in because the same bytes can be two representations.
// /about served from an extensionless file is sniffed as text/plain; the same
// bytes at about/index.html are text/html; and two boxes whose MIME tables
// differ type one .md file differently. A 304 carries no Content-Type, so
// bytes alone would leave the browser rendering the old one. The type is
// resolved here exactly as net/http resolves it — the extension's mapping,
// else a sniff of the first 512 bytes — and handed back with the tag, so the
// type the tag covers is the type the response carries.
//
// WEAK, although such a hash is as strong as a validator gets. The edge gzips
// compressible responses above this handler and weakens a strong tag when it
// does (compress.go, weakenETag) — but only on the 200. A 304 and a HEAD pass
// through as they are, so a strong tag would come back weak on the page and
// strong on its own revalidation, and a cache may not update the one from the
// other. Weak from the start, it reads the same on all three. The cost is
// that If-Range falls back to the whole file.
//
// One cache for the process rather than one per handler: the edge rebuilds
// every static handler on each route-table reload, and a per-handler memo
// would re-hash every site each time a route anywhere on the box changed.
// What makes a shared, long-lived memo safe:
//
//   - An entry is checked against the file it was computed FROM, not the path
//     it was computed at (os.SameFile, size, mtime). A tree replaced on disk
//     under a live handler — cache maintenance, then a re-shipped version of
//     the same name extracted again — is new files, and hashes again.
//   - A cold file is hashed once however many requests want it: the rest
//     wait for the one in flight.
//   - A file over tagInline hashes under a semaphore, tagHashers at a time,
//     so a sweep of a site's large assets cannot take every core and the disk
//     at once. Small files never queue behind them: their work is bounded by
//     their size and they hash inline.
//   - Nobody waits long. A tag is an optimization, and a request that has
//     waited `wait` for a hasher or for someone else's hash is served without
//     one (errTagBusy): correct, uncached, and tried again on the next
//     request. Only the request doing a hash sees it through, because every
//     later request needs the result.
//   - It is bounded: past tagCacheMax entries it is emptied and refills on
//     demand, which costs hashing and never correctness.
type tagCache struct {
	mu      sync.Mutex
	entries map[staticTagKey]tagEntry
	flights map[staticTagKey]chan struct{} // closed when this representation's hash is done
	sem     chan struct{}
	wait    time.Duration

	// Evidence and a seam for the tests: files hashed, callers currently
	// waiting on another's hash, and a hook run inside a hash (nil in
	// production) so a test can hold one open.
	hashed  atomic.Int64
	waiting atomic.Int64
	hold    func()
}

type staticTagKey struct {
	path, contentType string
}

type tagEntry struct {
	fi         os.FileInfo
	tag, ctype string
}

const (
	tagHashers  = 4
	tagInline   = 1 << 20 // files up to this size hash without a hasher slot
	tagWait     = 250 * time.Millisecond
	tagCacheMax = 1 << 16
)

// errTagBusy: the tag could not be had within the wait budget. The caller
// serves the file untagged.
var errTagBusy = errors.New("static tag: hashers busy")

func newTagCache() *tagCache {
	return &tagCache{
		entries: map[staticTagKey]tagEntry{},
		flights: map[staticTagKey]chan struct{}{},
		sem:     make(chan struct{}, tagHashers),
		wait:    tagWait,
	}
}

var staticTags = newTagCache()

// current reports whether e still describes the file fi is.
func (e tagEntry) current(fi os.FileInfo) bool {
	return e.fi != nil && os.SameFile(e.fi, fi) && e.fi.Size() == fi.Size() && e.fi.ModTime().Equal(fi.ModTime())
}

// tag returns the entity tag and Content-Type for the open file f at fp,
// hashing it if no current entry exists. f is left positioned at its start.
// ctx and the wait budget bound the WAITING — on another request's hash, or
// on a free hasher — never a hash in progress.
func (c *tagCache) tag(ctx context.Context, fp string, f io.ReadSeeker, fi os.FileInfo, contentType string) (tag, ctype string, err error) {
	key := staticTagKey{path: fp, contentType: contentType}
	var budget <-chan time.Time
	for {
		c.mu.Lock()
		if e, ok := c.entries[key]; ok && e.current(fi) {
			c.mu.Unlock()
			return e.tag, e.ctype, nil
		}
		if budget == nil {
			t := time.NewTimer(c.wait)
			defer t.Stop()
			budget = t.C
		}
		if flight, ok := c.flights[key]; ok {
			c.mu.Unlock()
			c.waiting.Add(1)
			select {
			case <-flight:
				c.waiting.Add(-1)
				continue // look again: usually a hit, a miss if the file differs
			case <-ctx.Done():
				c.waiting.Add(-1)
				return "", "", ctx.Err()
			case <-budget:
				c.waiting.Add(-1)
				return "", "", errTagBusy
			}
		}
		done := make(chan struct{})
		c.flights[key] = done
		c.mu.Unlock()

		tag, ctype, err = c.hash(ctx, budget, f, fi, contentType)
		c.mu.Lock()
		if err == nil {
			if len(c.entries) >= tagCacheMax {
				c.entries = map[staticTagKey]tagEntry{}
			}
			c.entries[key] = tagEntry{fi: fi, tag: tag, ctype: ctype}
		}
		delete(c.flights, key)
		c.mu.Unlock()
		close(done)
		return tag, ctype, err
	}
}

func (c *tagCache) hash(ctx context.Context, budget <-chan time.Time, f io.ReadSeeker, fi os.FileInfo, contentType string) (tag, ctype string, err error) {
	if fi.Size() > tagInline {
		select {
		case c.sem <- struct{}{}:
			defer func() { <-c.sem }()
		case <-ctx.Done():
			return "", "", ctx.Err()
		case <-budget:
			return "", "", errTagBusy
		}
	}
	c.hashed.Add(1)
	if c.hold != nil {
		c.hold()
	}
	// From here the file is being read, and it goes back to its start on
	// EVERY path out — a failed hash included. The caller serves the file
	// either way, and net/http sniffs a Content-Type from wherever the file
	// is positioned.
	defer func() {
		if _, serr := f.Seek(0, io.SeekStart); serr != nil && err == nil {
			tag, ctype, err = "", "", serr
		}
	}()
	// net/http's own rule (serveContent): the extension's type, else a sniff
	// of the first 512 bytes.
	var head [512]byte
	n, err := io.ReadFull(f, head[:])
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return "", "", err
	}
	ctype = contentType
	if ctype == "" {
		ctype = mime.TypeByExtension(filepath.Ext(fi.Name()))
	}
	if ctype == "" {
		ctype = http.DetectContentType(head[:n])
	}
	h := sha256.New()
	io.WriteString(h, ctype)
	h.Write([]byte{0})
	h.Write(head[:n])
	if _, err := io.Copy(h, f); err != nil {
		return "", "", err
	}
	return `W/"` + hex.EncodeToString(h.Sum(nil)[:16]) + `"`, ctype, nil
}

// containsDotDot reports whether a URL path has a ".." element — net/http's
// own test, which http.ServeFile applied before this handler served files
// itself.
func containsDotDot(p string) bool {
	if !strings.Contains(p, "..") {
		return false
	}
	for _, el := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if el == ".." {
			return true
		}
	}
	return false
}
