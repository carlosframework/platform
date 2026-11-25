package console

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/version"
)

// The ship door's rootfs releases (rootfs apps Plan 1 Task 8). A rootfs
// image is up to 2 GiB, so unlike a binary it is never held in memory: the
// door spools it to the seed scratch disk, hashing as it writes, and
// release.ShipSpooled streams it from there into the bucket.

// apiShipMaxBytesRootfs is the largest image a rootfs release carries. A
// var so a test can lower it.
var apiShipMaxBytesRootfs = release.MaxRootfsBytes

const (
	// apiShipRootfsReadDeadline is how long the image may take to arrive:
	// 2 GiB over a slow uplink, past the 10 minutes a binary gets.
	apiShipRootfsReadDeadline = 60 * time.Minute
	// apiShipRootfsStoreTimeout bounds the put of the spooled image and
	// its manifest.
	apiShipRootfsStoreTimeout = 15 * time.Minute
	// apiShipFramingBytes is the multipart framing a ship body carries
	// beside its parts' contents: boundaries and part headers.
	apiShipFramingBytes = 64 << 10
)

// shipBody is the ship door's request body. It counts the bytes read and
// refuses a read past its limit with the *http.MaxBytesError that
// http.MaxBytesReader gives, so shipMaxBytesRefused answers both. The limit
// starts at the ceiling for any kind and is lowered once the meta part says
// what the rest of the body may hold.
type shipBody struct {
	r     io.ReadCloser
	n     int64
	limit int64
	err   error
}

func newShipBody(r io.ReadCloser, limit int64) *shipBody {
	return &shipBody{r: r, limit: limit}
}

func (b *shipBody) Read(p []byte) (int, error) {
	if b.err != nil {
		return 0, b.err
	}
	if len(p) == 0 {
		return 0, nil
	}
	left := b.limit - b.n
	if left < 0 {
		b.err = &http.MaxBytesError{Limit: b.limit}
		return 0, b.err
	}
	// One byte past the limit is asked for, to tell a body that ends at
	// the limit from one that goes on.
	if int64(len(p)) > left+1 {
		p = p[:left+1]
	}
	n, err := b.r.Read(p)
	if int64(n) <= left {
		b.n += int64(n)
		b.err = err
		return n, err
	}
	b.n += left
	b.err = &http.MaxBytesError{Limit: b.limit}
	return int(left), b.err
}

func (b *shipBody) Close() error { return b.r.Close() }

// lower sets the limit to limit, counted from the body's first byte, unless
// it is already lower.
func (b *shipBody) lower(limit int64) { b.limit = min(b.limit, limit) }

// refuseUnread answers a ship refused before its file parts are read, and
// closes the connection after the answer. The rest of the body may be an
// image of up to 2 GiB: left open, the server would read up to 256 KiB of
// it before answering, from a client that may be waiting for the answer
// before it sends more.
func refuseUnread(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Connection", "close")
	jsonError(w, status, msg)
}

// rootfsMetaRefusal checks a rootfs meta part before any part is read: no
// capabilities, a processes object that decodes and validates, and a
// declared image size within the limit. It returns the processes.
func rootfsMetaRefusal(meta shipMeta) (map[string]release.Process, *doorRefusal) {
	if len(meta.Capabilities) > 0 {
		return nil, &doorRefusal{Status: http.StatusBadRequest, Msg: release.ErrRootfsCapabilities.Error()}
	}
	procs, err := release.DecodeProcesses(meta.Processes)
	if err == nil {
		err = release.ValidateProcesses(procs)
	}
	if err != nil {
		return nil, &doorRefusal{Status: http.StatusBadRequest, Msg: err.Error()}
	}
	if meta.RootfsSize <= 0 {
		return nil, &doorRefusal{Status: http.StatusBadRequest, Msg: "the request does not say how large the rootfs image is, so nothing was read. update carlos and ship again"}
	}
	if meta.RootfsSize > apiShipMaxBytesRootfs {
		return nil, &doorRefusal{Status: http.StatusRequestEntityTooLarge, Msg: "the rootfs image is over 2 GiB, the most one release can carry. make the image smaller and ship again"}
	}
	return procs, nil
}

// shipKindConflict is the sentence of a kind or hibernation refusal in err:
// the conflict's own Error(), never the wrapping around it.
func shipKindConflict(err error) (string, bool) {
	var ke *release.KindConflictError
	if errors.As(err, &ke) {
		return ke.Error(), true
	}
	var he *release.HibernateConflictError
	if errors.As(err, &he) {
		return he.Error(), true
	}
	return "", false
}

// shipKindRefusedAtPublication answers a publication that release.Ship or
// release.ShipSpooled refused on the app's kind: a conflict is the 409 the
// door would have given (a lost first-ship race, which no retry can win),
// and a kind check that could not be made is RFS-1-C79. It reports whether
// it answered.
func shipKindRefusedAtPublication(w http.ResponseWriter, err error) bool {
	if msg, ok := shipKindConflict(err); ok {
		jsonError(w, http.StatusConflict, msg)
		return true
	}
	if errors.Is(err, release.ErrAppKindCheck) {
		jsonError(w, http.StatusServiceUnavailable, shipKindUnchecked)
		return true
	}
	return false
}

// shipRootfsReq is what handleAPIShip has settled when it hands a rootfs
// release to shipRootfsParts: the caller, the app, the version, the meta
// and its decoded processes, and the release of the request's shipSem
// slot (safe to call more than once).
type shipRootfsReq struct {
	addr              string
	acct              *Account
	app, ver, message string
	meta              shipMeta
	procs             map[string]release.Process
	releaseShip       func()
}

// shipRootfsParts reads a rootfs release's one part, the image, into the
// seed scratch and publishes it. handleAPIShip has checked the meta, the
// app's kind and the body's limit.
func (s *Server) shipRootfsParts(w http.ResponseWriter, r *http.Request, mr *multipart.Reader, req shipRootfsReq) {
	acct, app, ver, meta := req.acct, req.app, req.ver, req.meta
	// The app's row, read once: the control-plane guard and the build
	// probe's echo, failing closed as the binary path does.
	cp, probe, err := s.store.AppFlags(acct.ID, app)
	if err != nil {
		log.Printf("console: api ship %s/%s: read app flags: %v", acct.Sqid, app, err)
		refuseUnread(w, http.StatusServiceUnavailable, shipFlagsUnreadable)
		return
	}
	if cp {
		refuseUnread(w, http.StatusBadRequest, fmt.Sprintf("%s is a control-plane app, so its releases are binaries only", app))
		return
	}
	free, ref := s.seedScratch.reserve(acct.Sqid+"/"+app, meta.RootfsSize)
	if ref != nil {
		refuseUnread(w, ref.Status, ref.Msg)
		return
	}
	defer free()
	// The reservation bounds rootfs uploads from here on: one per app and
	// two across the console. Holding a shipSem slot as well, through an
	// upload of up to an hour, would turn every other account's ship away
	// for as long.
	req.releaseShip()
	dir, err := os.MkdirTemp(s.seedScratch.dir(), seedScratchPrefix)
	if err != nil {
		log.Printf("console: api ship %s/%s: scratch: %v", acct.Sqid, app, err)
		ref := seedScratchFull()
		refuseUnread(w, ref.Status, ref.Msg)
		return
	}
	defer os.RemoveAll(dir) // before free: the spool goes, then its room
	if err := http.NewResponseController(w).SetReadDeadline(time.Now().Add(apiShipRootfsReadDeadline)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		log.Printf("console: api ship %s/%s: extend the read deadline: %v", acct.Sqid, app, err)
	}

	part, err := mr.NextPart()
	if err != nil {
		if shipMaxBytesRefused(w, err) {
			return
		}
		if err == io.EOF {
			jsonError(w, http.StatusBadRequest, "no artifact parts in the upload")
			return
		}
		jsonError(w, http.StatusBadRequest, "malformed multipart body")
		return
	}
	if part.FormName() != release.RootfsArtifactKey {
		refuseUnread(w, http.StatusBadRequest, `a rootfs release ships exactly one file part, named "rootfs-linux-arm64"`)
		return
	}
	spool := filepath.Join(dir, release.RootfsArtifactFile)
	sum, ok := spoolRootfsPart(w, part, spool, meta.RootfsSize)
	if !ok {
		return
	}
	if _, err := mr.NextPart(); err != io.EOF {
		if err == nil {
			jsonError(w, http.StatusBadRequest, fmt.Sprintf("too many file parts (max %d for a %s release)", 1, release.KindRootfs))
			return
		}
		if shipMaxBytesRefused(w, err) {
			return
		}
		jsonError(w, http.StatusBadRequest, "malformed multipart body")
		return
	}
	if err := checkShipExpected(meta.ExpectArtifacts, map[string]release.Artifact{release.RootfsArtifactKey: {SHA256: sum, Size: meta.RootfsSize}}); err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}

	m := release.Manifest{
		Schema:  1,
		App:     app,
		Version: ver,
		Kind:    release.KindRootfs,
		BuiltBy: "console-api " + version.Build,
		BuiltAt: time.Now().UTC().Format(time.RFC3339),
		Artifacts: map[string]release.Artifact{release.RootfsArtifactKey: {
			File: release.RootfsArtifactFile, SHA256: sum, Size: meta.RootfsSize,
		}},
		Processes: req.procs,
		Stateless: meta.Stateless, Hibernate: meta.Hibernate,
		JIT:    meta.JIT,
		Label:  meta.Label,
		Notes:  meta.Notes,
		Swap:   meta.Swap,
		Assets: meta.Assets, // nil when the meta part carried no key
	}
	ctx, cancel := context.WithTimeout(r.Context(), apiShipRootfsStoreTimeout)
	defer cancel()

	// A version already on record: the same release again is a 200 that
	// writes nothing; anything that differs is a 409, since versions are
	// immutable. Label and notes are metadata and may differ, as on the
	// binary path.
	if existing, gerr := release.GetManifest(ctx, s.cfg.Releases, acct.Sqid, app, ver); gerr == nil {
		if !shipArtifactsMatch(existing.Artifacts, m.Artifacts) {
			jsonError(w, http.StatusConflict, shipContentConflict(ver))
			return
		}
		if !release.ProcessesEqual(existing.Processes, m.Processes) || existing.Hibernate != m.Hibernate || existing.JIT != m.JIT {
			jsonError(w, http.StatusConflict, fmt.Sprintf("version %s was already shipped with different processes, hibernation or jit. versions are immutable, so ship under a new version", ver))
			return
		}
		if existing.Stateless != meta.Stateless {
			jsonError(w, http.StatusConflict, release.ErrStorageDeclarationConflict.Error())
			return
		}
		if refuseSwapConflict(w, existing.Swap, meta.Swap, ver) {
			return
		}
		if refuseAssetsConflict(w, existing.Assets, meta.Assets, ver) {
			return
		}
		// A reship publishes no manifest. Check a hibernating release under
		// a short hold, then release before any assets backfill.
		_, done, err := s.copiesShipManifestGate(acct)(ctx, existing)
		if err != nil {
			writeCopiesRefusal(w, err)
			return
		}
		done()
		// The binary path's re-ship short-circuit: the stored folders are
		// echoed and the backfill runs again, so a re-ship finishes one that
		// failed part way.
		if !s.mintShippedAssets(ctx, w, acct.Sqid, app, existing.Assets) {
			return
		}
		writeJSON(w, http.StatusOK, rootfsShipAnswer(ver, existing.Artifacts, existing.Swap, existing.Assets, probe, existing.Stateless))
		return
	}
	// The first-ship slot (Plan 4 Task 5): after the re-ship short circuit
	// above, so a re-ship stays a 200, and before ShipSpooled, the only
	// place a rootfs publication can still be refused. Keep the two
	// adjacent.
	if ref := s.fixFirstRootfsKind(ctx, acct, &m); ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	if err := release.ShipSpooled(ctx, s.cfg.Releases, acct.Sqid, m, map[string]string{release.RootfsArtifactKey: spool}, s.copiesShipManifestGate(acct)); err != nil {
		if writeCopiesRefusal(w, err) {
			return
		}
		log.Printf("console: api ship %s %s (rootfs): %v", app, ver, err)
		if shipKindRefusedAtPublication(w, err) {
			return
		}
		if shipImmutableConflict(err) {
			jsonError(w, http.StatusConflict, shipContentConflict(ver))
			return
		}
		jsonError(w, http.StatusBadGateway, shipStoreFailed)
		return
	}
	s.auditActivity(acct, app, req.addr, Activity{
		Action: "ship", TargetType: "release", Target: ver, Message: req.message,
		Detail: "shipped " + ver + " (cli, rootfs)",
	})
	if !s.mintShippedAssets(ctx, w, acct.Sqid, app, m.Assets) {
		return
	}
	writeJSON(w, http.StatusCreated, rootfsShipAnswer(ver, m.Artifacts, m.Swap, m.Assets, probe, m.Stateless))
}

// fixFirstRootfsKind is the ship side of the first-kind boundary (Astra R2
// finding 2; Plan 4 Task 5, rows 5.1 to 5.3). An app whose kind a release
// or a first ship's marker already fixed is left to ShipSpooled, which
// decides by Plan 1's rule. For an app with no kind yet, it takes the app
// lock (s.lockApp), the lock every console writer of an instance record
// holds through its first-kind recheck and its write (createRecordMarked,
// createRecordWithLifetimeLocked: rootfs.go), and under it reads the kind
// again, counts the app's binary instances (firstRootfsShipRefusal) and,
// with none, puts the kind marker (release.EstablishFirstKind). So a
// create and a first rootfs ship are ordered at the lock: a create first
// leaves a binary record this count sees, and the ship refuses with C11
// writing nothing; a ship first leaves a marker the create's recheck reads,
// and the create refuses with its try-again sentence, its retry minting
// rootfs. The lock is released before the answer and before ShipSpooled,
// so it never covers the image upload.
//
// It takes only the app lock and holds nothing else while it waits for it
// (the request's ship slot is already given back, and the scratch
// reservation is not a lock anyone waits on), so it keeps the lock order:
// the account lock, then the app lock, then withHostname.
//
// Every failure to check is RFS-1-C79 at 503 (row 5.1), and a conflict at
// the marker is Plan 1's 409 through its Error().
func (s *Server) fixFirstRootfsKind(ctx context.Context, acct *Account, m *release.Manifest) *doorRefusal {
	info, err := release.EstablishedKind(ctx, s.cfg.Releases, acct.Sqid, m.App)
	if err == nil && info.Kind != "" {
		return nil
	}
	if err == nil {
		var ref *doorRefusal
		ref, err = s.fixFirstRootfsKindLocked(ctx, acct, m)
		if err == nil {
			return ref
		}
	}
	log.Printf("console: api ship %s/%s %s: first kind: %v", acct.Sqid, m.App, m.Version, err)
	if msg, ok := shipKindConflict(err); ok {
		return &doorRefusal{Status: http.StatusConflict, Msg: msg}
	}
	return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: shipKindUnchecked}
}

// fixFirstRootfsKindLocked is fixFirstRootfsKind's part under the app
// lock: the recheck, the count and the marker, nothing else.
func (s *Server) fixFirstRootfsKindLocked(ctx context.Context, acct *Account, m *release.Manifest) (*doorRefusal, error) {
	if held, ok := ctx.Value(copiesHeldKey{}).(copiesHeld); !ok || held != (copiesHeld{acct.ID, m.App}) {
		defer s.lockApp(acct.Sqid, m.App)()
	}
	// Another first ship may have fixed the kind while this one waited.
	switch info, err := release.EstablishedKind(ctx, s.cfg.Releases, acct.Sqid, m.App); {
	case err != nil:
		return nil, err
	case info.Kind != "":
		return nil, nil
	}
	if ref := s.firstRootfsShipRefusal(ctx, acct, m.App); ref != nil {
		return ref, nil
	}
	return nil, release.EstablishFirstKind(ctx, s.cfg.Releases, acct.Sqid, m)
}

// spoolRootfsPart copies the image part to spool, hashing as it writes and
// never reading more than size and one byte, and returns its sha256. A
// part of another length is refused. It has answered w when it reports
// false.
func spoolRootfsPart(w http.ResponseWriter, part io.Reader, spool string, size int64) (string, bool) {
	f, err := os.OpenFile(spool, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		log.Printf("console: api ship: spool: %v", err)
		ref := seedScratchFull()
		jsonError(w, ref.Status, ref.Msg)
		return "", false
	}
	h := sha256.New()
	n, cerr := io.Copy(io.MultiWriter(spoolFile{f}, h), io.LimitReader(part, size+1))
	ferr := f.Close()
	var werr spoolWriteError
	switch {
	case shipMaxBytesRefused(w, cerr):
		return "", false
	case errors.As(cerr, &werr) || cerr == nil && ferr != nil:
		log.Printf("console: api ship: spool: %v", errors.Join(cerr, ferr))
		ref := seedScratchFull()
		jsonError(w, ref.Status, ref.Msg)
		return "", false
	case cerr != nil:
		// The caller went away or the body broke off.
		log.Printf("console: api ship: read the rootfs part: %v", cerr)
		jsonError(w, http.StatusBadRequest, "could not read part "+release.RootfsArtifactKey)
		return "", false
	case n != size:
		jsonError(w, http.StatusBadRequest, "the rootfs part does not match the size the request declared, so nothing was shipped")
		return "", false
	}
	return hex.EncodeToString(h.Sum(nil)), true
}

// spoolFile marks the spool's write errors, so a full scratch disk is told
// apart from a body that broke off.
type spoolFile struct{ f *os.File }

type spoolWriteError struct{ error }

func (s spoolFile) Write(p []byte) (int, error) {
	n, err := s.f.Write(p)
	if err != nil {
		err = spoolWriteError{err}
	}
	return n, err
}

// rootfsShipAnswer is a rootfs ship's answer, in the binary path's shape,
// echoing the stored asset folders as that path does.
func rootfsShipAnswer(ver string, artifacts map[string]release.Artifact, swap string, assets *release.Assets, probe string, stateless ...bool) map[string]any {
	out := make(map[string]any, len(artifacts))
	for name, a := range artifacts {
		out[name] = map[string]any{"sha256": a.SHA256, "size": a.Size}
	}
	body := map[string]any{"result": "shipped", "version": ver, "artifacts": out}
	if len(stateless) > 0 && stateless[0] {
		body["stateless"] = true
	}
	addSwapEcho(body, swap)
	addAssetsEcho(body, assets)
	addBuildProbe(body, probe)
	return body
}
