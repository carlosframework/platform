package console

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/publicrelease"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// The console half of `carlos system` (spec §5). Every door here is for an
// OWNER of the ops account on a PERSON session, checked on every call;
// refusal is a bare 404 like the operator doors, so a non-owner learns
// nothing. The console holds the bucket, the signing key and the egress;
// the operator's laptop holds none of them.

const (
	systemUploadMaxBytes = int64(128 << 20)
	systemAssetMaxBytes  = int64(256 << 20)
	systemJobTTL         = time.Hour
)

// systemPlatformRe validates a "<goos>-<goarch>" the operator typed before it
// becomes part of an object key — the same shape and the same reason as
// apicli.go's targetRe, which is why it IS that expression rather than a
// second copy of it that could drift.
var systemPlatformRe = targetRe

// systemJob is one promote in flight. Steps is the narration an operator
// polls; Err is set once, at the end. The mutex guards all three against the
// polling handler.
type systemJob struct {
	mu    sync.Mutex
	Steps []string
	Done  bool
	Err   string
	at    time.Time
}

func (j *systemJob) step(format string, args ...any) {
	j.mu.Lock()
	j.Steps = append(j.Steps, fmt.Sprintf(format, args...))
	j.mu.Unlock()
}

func (j *systemJob) finish(err error) {
	j.mu.Lock()
	j.Done = true
	if err != nil {
		j.Err = err.Error()
	}
	j.mu.Unlock()
}

// systemUpload is the one parked local build: `carlos system update --file`
// PUTs the bytes, then names the handle on the update request. There is no
// timestamp on it and no TTL sweep, because there is only ever ONE — the next
// upload evicts it — so the bound on what a forgotten one costs is the upload
// cap, not the age of the slot.
type systemUpload struct {
	version, platform string
	data              []byte
}

// apiSystemOwner is the gate every door in this file opens with: a person,
// and an OWNER of the ops account. A refusal is a bare 404 — the same answer
// a nonexistent path gives — because whether this deployment has a system
// surface at all is not something a member needs to learn.
func (s *Server) apiSystemOwner(w http.ResponseWriter, r *http.Request) (string, bool) {
	p, ok := principalFrom(r.Context())
	if !ok || p.Kind != PrincipalUser {
		http.NotFound(w, r)
		return "", false
	}
	role, err := s.store.Role(OpsAccountID, p.Address)
	if err != nil {
		log.Printf("console: api system: role: %v", err)
		http.NotFound(w, r)
		return "", false
	}
	if role != RoleOwner {
		http.NotFound(w, r)
		return "", false
	}
	return p.Address, true
}

// auditSystem records an operator's platform action against the OPS account.
//
// It exists instead of s.audit because that one takes an *Account and
// dereferences it: these actions have no tenant account behind them — their
// subject is the deployment itself — so there is no *Account to pass and a
// nil would panic. The ops account is the right home for the row: its owners
// are the only callers that ever reach these doors.
func (s *Server) auditSystem(addr, action, detail string) {
	if err := s.store.RecordEvent(OpsAccountID, "platform", addr, action, detail, time.Now()); err != nil {
		log.Printf("console: audit %s platform: %v", action, err)
	}
}

// systemBucket refuses on a console with no deployment bucket. Config.Releases
// == nil is a legal shape (see ensureAccountManifest and bumpSerial, which
// both guard for it), and every door here reads or writes the bucket — the
// pointer, the mirrored artifacts, the box heartbeats — so without this the
// answer to an ops owner on such a console is a nil-interface panic rather
// than a sentence.
func (s *Server) systemBucket(w http.ResponseWriter) bool {
	if s.cfg.Releases == nil {
		jsonError(w, http.StatusServiceUnavailable,
			"this console serves no deployment bucket, so there is no platform pointer to read or move")
		return false
	}
	return true
}

func (s *Server) systemFeed() publicrelease.Feed {
	if s.cfg.SystemFeed.DownloadBase == "" {
		return publicrelease.Default()
	}
	return s.cfg.SystemFeed
}

// systemBoxes reads every heartbeat: the platform prefix and each fleet's.
func (s *Server) systemBoxes(ctx context.Context) ([]status.Box, error) {
	boxes, err := status.LoadBoxes(ctx, s.cfg.Releases)
	if err != nil {
		return nil, err
	}
	reg, err := s.openPassRegistry()
	if err != nil {
		return boxes, nil // no registry: platform boxes only
	}
	fleets, err := reg.ListFleets()
	if err != nil {
		return boxes, nil
	}
	for _, f := range fleets {
		fb, err := status.LoadBoxes(ctx, release.NewPrefixStore(s.cfg.Releases, "fleets/"+f.Name+"/"))
		if err != nil {
			log.Printf("console: api system: fleet %s boxes: %v", f.Name, err)
			continue
		}
		boxes = append(boxes, fb...)
	}
	return boxes, nil
}

type systemUpdateRequest struct {
	Component string `json:"component"`
	Channel   string `json:"channel"`
	Version   string `json:"version"`
	Upload    string `json:"upload"`
	Spread    string `json:"spread"`
}

// handleAPISystemUpdate starts the promote and answers with a job id. The
// work happens off the request because ingesting a release is minutes of
// downloading and mirroring, and an operator watching a spinner over a
// connection that may drop is not a place to hold it.
func (s *Server) handleAPISystemUpdate(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.apiSystemOwner(w, r)
	if !ok {
		return
	}
	if !s.systemBucket(w) {
		return
	}
	if s.cfg.Key == nil {
		jsonError(w, http.StatusServiceUnavailable, "no signing key on this host — the console is running read-only")
		return
	}
	var in systemUpdateRequest
	if !readJSONStrictLimit(w, r, &in, 4<<10) {
		return
	}
	if in.Component == "" {
		in.Component = release.SystemComponentRouter
	}
	if in.Component != release.SystemComponentRouter {
		jsonError(w, http.StatusBadRequest, "unknown component "+in.Component)
		return
	}
	if in.Channel != release.RungCanary && in.Channel != release.RungStable {
		jsonError(w, http.StatusBadRequest, "channel must be canary or stable")
		return
	}
	spread := 5 * time.Minute
	if in.Spread != "" {
		d, err := time.ParseDuration(in.Spread)
		if err != nil || d < 0 || d > 24*time.Hour {
			jsonError(w, http.StatusBadRequest, "spread must be a duration between 0 and 24h")
			return
		}
		spread = d
	}
	id, job := s.newSystemJob()
	go s.runSystemUpdate(context.WithoutCancel(r.Context()), job, addr, in, spread)
	writeJSON(w, http.StatusOK, map[string]string{"job": id})
}

// newSystemJob mints a job id and its record, sweeping jobs older than the
// TTL on the way past — the registry is process memory, and an operator who
// promoted an hour ago is not still polling.
func (s *Server) newSystemJob() (string, *systemJob) {
	b := make([]byte, 8)
	rand.Read(b)
	id := hex.EncodeToString(b)
	job := &systemJob{at: time.Now()}
	s.systemMu.Lock()
	defer s.systemMu.Unlock()
	if s.systemJobs == nil {
		s.systemJobs = map[string]*systemJob{}
	}
	for k, j := range s.systemJobs {
		if time.Since(j.at) > systemJobTTL {
			delete(s.systemJobs, k)
		}
	}
	s.systemJobs[id] = job
	return id, job
}

// runSystemUpdate is the promote: resolve, ingest (or take the upload),
// mirror, sign, bump. Every step is idempotent, so a lost job is re-run.
func (s *Server) runSystemUpdate(ctx context.Context, job *systemJob, actor string, in systemUpdateRequest, spread time.Duration) {
	err := func() error {
		var rel release.SystemRelease
		if in.Upload != "" {
			s.systemMu.Lock()
			up, ok := s.systemUploads[in.Upload]
			delete(s.systemUploads, in.Upload)
			s.systemMu.Unlock()
			if !ok {
				return errors.New("upload handle unknown or already consumed")
			}
			if in.Version != "" && in.Version != up.version {
				return fmt.Errorf("upload is %s, request says %s", up.version, in.Version)
			}
			job.step("using uploaded %s for %s", up.version, up.platform)
			sum := sha256.Sum256(up.data)
			sha := hex.EncodeToString(sum[:])
			rel = release.SystemRelease{Version: up.version, Source: "file", Artifacts: map[string]release.SystemArtifact{}}
			if err := s.mirrorSystemArtifact(ctx, job, up.version, up.platform, up.data, sha); err != nil {
				return err
			}
			rel.Artifacts[up.platform] = release.SystemArtifact{Key: release.SystemArtifactKey(up.version, up.platform), SHA256: sha}
		} else {
			feed := s.systemFeed()
			tag := in.Version
			if tag == "" {
				var err error
				if tag, err = feed.Latest(ctx); err != nil {
					return err
				}
			}
			if !publicrelease.TagRe.MatchString(tag) {
				return fmt.Errorf("%q is not a release tag; use --file for a local build", tag)
			}
			job.step("resolved %s", tag)
			platforms, err := s.systemPlatforms(ctx)
			if err != nil {
				return err
			}
			rel = release.SystemRelease{Version: tag, Source: "release:" + tag, Artifacts: map[string]release.SystemArtifact{}}
			for _, plat := range platforms {
				data, sha, err := feed.Asset(ctx, tag, publicrelease.AssetName(plat), systemAssetMaxBytes)
				if err != nil {
					return fmt.Errorf("%s: %w", plat, err)
				}
				job.step("verified %s (%d bytes)", publicrelease.AssetName(plat), len(data))
				if err := s.mirrorSystemArtifact(ctx, job, tag, plat, data, sha); err != nil {
					return err
				}
				rel.Artifacts[plat] = release.SystemArtifact{Key: release.SystemArtifactKey(tag, plat), SHA256: sha}
			}
		}
		p, err := release.PromoteSystem(ctx, s.cfg.Releases, release.RootSigner(s.cfg.Key), in.Component, in.Channel, rel,
			release.SystemPromoteOptions{Actor: actor, Spread: spread})
		if err != nil {
			return err
		}
		job.step("pointed %s/%s at %s (spread %s)", in.Component, in.Channel, p.Current.Version, p.Spread)
		s.auditSystem(actor, "system-update", "pointed "+in.Component+"/"+in.Channel+" at "+p.Current.Version)
		s.bumpSerial(ctx)
		job.step("serial bumped: boxes on %s start their spread", in.Channel)
		return nil
	}()
	job.finish(err)
}

// systemPlatforms: the distinct platforms the fleet reports; linux-arm64
// when nothing has reported the field yet.
func (s *Server) systemPlatforms(ctx context.Context) ([]string, error) {
	boxes, err := s.systemBoxes(ctx)
	if err != nil {
		return nil, err
	}
	set := map[string]bool{}
	for _, b := range boxes {
		if b.Metrics != nil && b.Metrics.Platform != "" {
			set[b.Metrics.Platform] = true
		}
	}
	if len(set) == 0 {
		set["linux-arm64"] = true
	}
	var out []string
	for p := range set {
		out = append(out, p)
	}
	sort.Strings(out)
	return out, nil
}

// mirrorSystemArtifact: present with the same sha → skip; present with a
// different sha → refuse (versions are immutable, spec §3).
func (s *Server) mirrorSystemArtifact(ctx context.Context, job *systemJob, version, platform string, data []byte, sha string) error {
	key := release.SystemArtifactKey(version, platform)
	existing, _, err := s.cfg.Releases.Get(ctx, key)
	switch {
	case err == nil:
		sum := sha256.Sum256(existing)
		if hex.EncodeToString(sum[:]) == sha {
			job.step("%s already mirrored", key)
			return nil
		}
		return fmt.Errorf("%s exists with different bytes — versions are immutable; pick a new version", key)
	case errors.Is(err, os.ErrNotExist):
	default:
		return err
	}
	// Create-only: the empty ifMatch IS the CAS, so a concurrent promote of
	// the same version loses rather than overwrites a byte a box may already
	// have fetched.
	if _, err := s.cfg.Releases.Put(ctx, key, data, ""); err != nil {
		return err
	}
	job.step("mirrored %s", key)
	return nil
}

func (s *Server) handleAPISystemJob(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.apiSystemOwner(w, r); !ok {
		return
	}
	s.systemMu.Lock()
	job, ok := s.systemJobs[r.PathValue("id")]
	s.systemMu.Unlock()
	if !ok {
		jsonError(w, http.StatusNotFound, "no such job — the console may have restarted; re-run, every step is idempotent")
		return
	}
	job.mu.Lock()
	defer job.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"steps": append([]string(nil), job.Steps...), "done": job.Done, "error": job.Err})
}

// handleAPISystemUpload parks one local build in memory for the job that
// names its handle. It is a streamed multipart read rather than a JSON body
// because the payload is a binary; the meta part comes FIRST so the version
// and platform are known — and refusable — before any bytes are buffered.
func (s *Server) handleAPISystemUpload(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.apiSystemOwner(w, r); !ok {
		return
	}
	if !s.systemBucket(w) {
		return // refuse before buffering bytes no promote could ever consume
	}
	r.Body = http.MaxBytesReader(w, r.Body, systemUploadMaxBytes+64<<10)
	mr, err := r.MultipartReader()
	if err != nil {
		jsonError(w, http.StatusBadRequest, "multipart body required")
		return
	}
	var meta struct {
		Version  string `json:"version"`
		Platform string `json:"platform"`
	}
	first, err := mr.NextPart()
	if err != nil || first.FormName() != "meta" {
		jsonError(w, http.StatusBadRequest, "first part must be meta")
		return
	}
	if err := json.NewDecoder(io.LimitReader(first, 4<<10)).Decode(&meta); err != nil {
		jsonError(w, http.StatusBadRequest, "meta: "+err.Error())
		return
	}
	if !release.ValidVersion(meta.Version) || meta.Version == "dev" {
		jsonError(w, http.StatusBadRequest, "meta.version is required and must be a version")
		return
	}
	if !systemPlatformRe.MatchString(meta.Platform) {
		jsonError(w, http.StatusBadRequest, "meta.platform is required (e.g. linux-arm64): the console cannot run a foreign binary to ask it")
		return
	}
	part, err := mr.NextPart()
	if err != nil || part.FormName() != "file" {
		jsonError(w, http.StatusBadRequest, "second part must be file")
		return
	}
	data, err := io.ReadAll(io.LimitReader(part, systemUploadMaxBytes+1))
	if err != nil {
		jsonError(w, http.StatusBadRequest, "file: "+err.Error())
		return
	}
	if int64(len(data)) > systemUploadMaxBytes {
		jsonError(w, http.StatusRequestEntityTooLarge, "file exceeds 128 MiB")
		return
	}
	b := make([]byte, 8)
	rand.Read(b)
	handle := hex.EncodeToString(b)
	s.systemMu.Lock()
	if s.systemUploads == nil {
		s.systemUploads = map[string]systemUpload{}
	}
	for k := range s.systemUploads { // one slot: a forgotten upload is not a memory leak
		delete(s.systemUploads, k)
	}
	s.systemUploads[handle] = systemUpload{version: meta.Version, platform: meta.Platform, data: data}
	s.systemMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"upload": handle, "size": len(data)})
}

// handleAPISystemRollback points a channel back at what it ran before. It
// answers inline rather than as a job: nothing is fetched or mirrored,
// because the previous release travels whole inside the pointer's history.
func (s *Server) handleAPISystemRollback(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.apiSystemOwner(w, r)
	if !ok {
		return
	}
	if !s.systemBucket(w) {
		return
	}
	if s.cfg.Key == nil {
		jsonError(w, http.StatusServiceUnavailable, "no signing key on this host — the console is running read-only")
		return
	}
	var in struct {
		Component string `json:"component"`
		Channel   string `json:"channel"`
	}
	if !readJSONStrictLimit(w, r, &in, 1<<10) {
		return
	}
	if in.Component == "" {
		in.Component = release.SystemComponentRouter
	}
	p, err := release.RollbackSystem(r.Context(), s.cfg.Releases, release.RootSigner(s.cfg.Key), in.Component, in.Channel, addr)
	switch {
	case errors.Is(err, release.ErrNoSystemHistory):
		jsonError(w, http.StatusConflict, err.Error())
		return
	case errors.Is(err, os.ErrNotExist):
		jsonError(w, http.StatusNotFound, "no "+in.Channel+" pointer to roll back")
		return
	case err != nil:
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.auditSystem(addr, "system-rollback", "pointed "+in.Component+"/"+in.Channel+" back at "+p.Current.Version)
	s.bumpSerial(r.Context())
	writeJSON(w, http.StatusOK, map[string]string{"channel": in.Channel, "version": p.Current.Version})
}

// handleAPISystemStatus is the whole picture in one read: what each channel
// points at, and what every box actually runs against it.
func (s *Server) handleAPISystemStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.apiSystemOwner(w, r); !ok {
		return
	}
	if !s.systemBucket(w) {
		return
	}
	ctx := r.Context()
	pointers := map[string]any{}
	targets := map[string]string{}
	for _, ch := range []string{release.RungCanary, release.RungStable} {
		p, _, err := release.GetSystemPointer(ctx, s.cfg.Releases, s.cfg.ReleasePub, release.SystemComponentRouter, ch)
		if err != nil {
			pointers[ch] = nil
			continue
		}
		pointers[ch] = map[string]any{"version": p.Current.Version, "promoted_at": p.PromotedAt, "spread": p.Spread, "source": p.Current.Source,
			"history": len(p.History)}
		targets[ch] = p.Current.Version
	}
	boxes, err := s.systemBoxes(ctx)
	if err != nil {
		jsonError(w, http.StatusBadGateway, "box heartbeats unreadable: "+err.Error())
		return
	}
	now := time.Now()
	rows := make([]map[string]any, 0, len(boxes))
	for _, b := range boxes {
		row := map[string]any{"label": b.Label, "region": b.Region, "stale": status.BoxStale(b, now, status.SnapshotPeriod),
			"platform": "", "channel": "", "release": "", "target": "", "system": nil}
		if b.Metrics != nil {
			ch := b.Metrics.SystemChannel
			if ch == "" {
				ch = release.RungStable
			}
			row["platform"], row["channel"], row["release"] = b.Metrics.Platform, ch, b.Metrics.Release
			row["target"] = targets[ch]
			if b.Metrics.System != nil {
				row["system"] = b.Metrics.System
			}
		}
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i]["label"].(string) < rows[j]["label"].(string) })
	writeJSON(w, http.StatusOK, map[string]any{"pointers": pointers, "boxes": rows})
}
