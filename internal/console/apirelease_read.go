package console

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// The release read doors (#1389 item 1, design
// .superpowers/sdd/2026-11-25-1389/DESIGN.md): the source half of copying a
// shipped release from one console to another. A pipeline reads the stored
// manifest and streams each artifact it names; the target console re-hashes
// what it is sent, so these doors serve bytes and never vouch for them. No
// audit row: they are reads, like GET .../releases.

const (
	// releaseReadsMax is how many artifact downloads may stream at once.
	releaseReadsMax = 4
	// releaseReadDeadline bounds one artifact download, rootfs ship's own
	// bound: an image that may take that long to arrive may take as long to
	// leave.
	releaseReadDeadline = 75 * time.Minute
)

// releaseReadManifest is the shared head of both doors: the app gate, the
// version check and the manifest read. ok false means it has answered.
func (s *Server) releaseReadManifest(ctx context.Context, w http.ResponseWriter, r *http.Request) (*release.Manifest, []byte, *Account, string, string, bool) {
	_, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return nil, nil, nil, "", "", false
	}
	version := r.PathValue("version")
	if !release.ValidVersion(version) {
		jsonError(w, http.StatusBadRequest, "invalid version")
		return nil, nil, nil, "", "", false
	}
	m, raw, err := release.GetManifestRaw(ctx, s.cfg.Releases, acct.Sqid, app, version)
	if errors.Is(err, os.ErrNotExist) {
		jsonError(w, http.StatusNotFound, "release not found")
		return nil, nil, nil, "", "", false
	}
	if err != nil {
		log.Printf("console: api release read %s/%s %s: %v", acct.Sqid, app, version, err)
		jsonError(w, http.StatusBadGateway, "could not read the release")
		return nil, nil, nil, "", "", false
	}
	return m, raw, acct, app, version, true
}

// handleAPIReleaseManifest answers GET .../releases/{version}/manifest with
// the exact bytes the store holds, so a copy can be checked against them.
func (s *Server) handleAPIReleaseManifest(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	_, raw, _, _, _, ok := s.releaseReadManifest(ctx, w, r)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

// handleAPIReleaseArtifact streams GET .../releases/{version}/artifacts/{file}.
// {file} must be an artifact's File in the manifest (rootfs:
// rootfs.squashfs), never the manifest's map key and never any other object
// under the release's prefix.
func (s *Server) handleAPIReleaseArtifact(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), releaseReadDeadline)
	defer cancel()
	m, _, acct, app, version, ok := s.releaseReadManifest(ctx, w, r)
	if !ok {
		return
	}
	file := r.PathValue("file")
	var a release.Artifact
	found := false
	for _, x := range m.Artifacts {
		if x.File == file {
			a, found = x, true
			break
		}
	}
	if !found {
		jsonError(w, http.StatusNotFound, "file not in this release")
		return
	}
	// Non-blocking, as shipSem: a full set of slots is "busy right now",
	// not a queue behind someone else's slow download.
	select {
	case s.releaseReads <- struct{}{}:
	default:
		retryAfter(w, 2*time.Second)
		jsonError(w, http.StatusTooManyRequests, "too many release downloads at once. try again shortly")
		return
	}
	defer func() { <-s.releaseReads }()
	body, _, err := release.OpenObjectStreaming(ctx, s.cfg.Releases, release.ArtifactKey(acct.Sqid, app, version, a.File))
	if err != nil {
		log.Printf("console: api release artifact %s/%s %s %s: %v", acct.Sqid, app, version, a.File, err)
		jsonError(w, http.StatusBadGateway, "could not read the release")
		return
	}
	defer body.Close()
	if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(releaseReadDeadline)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		log.Printf("console: api release artifact %s/%s %s %s: write deadline: %v", acct.Sqid, app, version, a.File, err)
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Length", strconv.FormatInt(a.Size, 10))
	h.Set("X-Content-SHA256", a.SHA256)
	w.WriteHeader(http.StatusOK)
	// A short copy is only logged: the status is already sent, and the
	// caller's own size and hash check refuses what it got.
	if n, err := io.Copy(w, io.LimitReader(body, a.Size)); err != nil || n != a.Size {
		log.Printf("console: api release artifact %s/%s %s %s: sent %d of %d bytes: %v", acct.Sqid, app, version, a.File, n, a.Size, err)
	}
}
