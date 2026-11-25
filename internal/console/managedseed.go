package console

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/release"
)

// COPY: the seed door's own refusal awaits the controller's copy review;
// its other refusals are enrolment's.
const managedSeedInvalid = "invalid seed request"

// managedSeedMaxBytes caps one seed stream; the box enforces the same cap.
const managedSeedMaxBytes = 96 << 20

// managedSeedStreams bounds concurrent seed streams across the console.
var managedSeedStreams = make(chan struct{}, 4)

// managedSeedStreamTimeout bounds one seed stream's whole life: the store
// open, every store read and every socket write. Five minutes carries the
// 96 MiB cap at about 330 KiB/s, far below any EC2-to-console path (a real
// seed is a few tens of MiB at several MiB/s), so it only ends streams that
// have stalled. It is a variable only so tests can shorten it.
var managedSeedStreamTimeout = 5 * time.Minute

// managedSeedActive holds the boxes with a stream in flight. A box needs
// one stream; refusing a second keeps one token from holding more than one
// of the four slots.
var managedSeedActive = struct {
	sync.Mutex
	boxes map[string]bool
}{boxes: map[string]bool{}}

func managedSeedClaim(id string) (release func(), ok bool) {
	managedSeedActive.Lock()
	defer managedSeedActive.Unlock()
	if managedSeedActive.boxes[id] {
		return nil, false
	}
	managedSeedActive.boxes[id] = true
	return func() {
		managedSeedActive.Lock()
		delete(managedSeedActive.boxes, id)
		managedSeedActive.Unlock()
	}, true
}

// handleManagedSeed is POST /api/fleet/enrol/seed: a box presents its
// unused enrolment token and receives the frozen seed binary. The token is
// not consumed. The console does not vouch for the bytes; the box checks
// them against its frozen digest before running them. Unknown, used,
// expired and not-yet-launched tokens get enrolment's one 403.
func (s *Server) handleManagedSeed(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	now := time.Now().UTC()
	if !s.cli.managedEnrolIP.allow(s.clientIP(r), now) || !s.cli.managedEnrolGlobal.allow("deployment", now) {
		w.Header().Set("Retry-After", "60")
		jsonError(w, http.StatusTooManyRequests, managedEnrolRetry)
		return
	}
	var wire struct {
		Token *string `json:"token"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	var extra any
	if dec.Decode(&wire) != nil || dec.Decode(&extra) != io.EOF || wire.Token == nil {
		jsonError(w, http.StatusBadRequest, managedSeedInvalid)
		return
	}
	if s.cfg.HostClaim {
		jsonError(w, http.StatusConflict, errManagedHostClaim.Error())
		return
	}
	frozen, b, err := s.managedSeedBox(r.Context(), *wire.Token, now)
	if err != nil {
		writeManagedEnrolError(w, err)
		return
	}
	releaseBox, ok := managedSeedClaim(b.Fleet + "/" + b.Label)
	if !ok {
		writeManagedEnrolError(w, errManagedEnrolRetryable)
		return
	}
	defer releaseBox()
	select {
	case managedSeedStreams <- struct{}{}:
		defer func() { <-managedSeedStreams }()
	default:
		writeManagedEnrolError(w, errManagedEnrolRetryable)
		return
	}
	// One deadline covers the whole stream. The write deadline unblocks a
	// client that stops reading; cancelling ctx closes the store body,
	// which unblocks a stalled read. Either way the handler returns and the
	// slots above are released.
	deadline := time.Now().Add(managedSeedStreamTimeout)
	ctx, cancel := context.WithDeadline(r.Context(), deadline)
	defer cancel()
	if err = http.NewResponseController(w).SetWriteDeadline(deadline); err != nil && !errors.Is(err, http.ErrNotSupported) {
		writeManagedEnrolError(w, errManagedEnrolRetryable)
		return
	}
	body, size, err := s.openManagedSeed(ctx, frozen.SeedKey)
	if err != nil {
		log.Printf("console: managed seed: %s/%s: seed unavailable", b.Fleet, b.Label)
		writeManagedEnrolError(w, errManagedEnrolRetryable)
		return
	}
	var closeOnce sync.Once
	closeBody := func() { closeOnce.Do(func() { body.Close() }) }
	stop := context.AfterFunc(ctx, closeBody)
	defer func() { stop(); closeBody() }()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.WriteHeader(http.StatusOK)
	if _, err = io.CopyN(w, body, size); err != nil {
		log.Printf("console: managed seed: %s/%s: stream ended early", b.Fleet, b.Label)
		return
	}
	log.Printf("console: managed seed: %s/%s: served", b.Fleet, b.Label)
}

// openManagedSeed streams key when the store can, else reads it whole; an
// object of unknown or excessive size is refused.
func (s *Server) openManagedSeed(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	if s.cfg.Releases == nil {
		return nil, 0, os.ErrNotExist
	}
	if o, ok := s.cfg.Releases.(release.Opener); ok {
		body, _, err := o.Open(ctx, key)
		if err != nil {
			return nil, 0, err
		}
		size := int64(-1)
		if sized, ok := body.(interface{ Size() int64 }); ok {
			size = sized.Size()
		} else if f, ok := body.(*os.File); ok {
			if info, err := f.Stat(); err == nil && info.Mode().IsRegular() {
				size = info.Size()
			}
		}
		if size < 0 || size > managedSeedMaxBytes {
			body.Close()
			return nil, 0, errManagedEnrolRetryable
		}
		return body, size, nil
	}
	b, _, err := s.cfg.Releases.Get(ctx, key)
	if err != nil {
		return nil, 0, err
	}
	if len(b) > managedSeedMaxBytes {
		return nil, 0, errManagedEnrolRetryable
	}
	return io.NopCloser(bytes.NewReader(b)), int64(len(b)), nil
}

// managedSeedFor returns the frozen boot inputs of the box that token
// belongs to, if the token is unused and inside its launching window. It
// reads only: no claim, no state change. Errors are enrolment's
// (errManagedEnrolForbidden, or errManagedEnrolRetryable when SQL fails).
func (s *Server) managedSeedFor(ctx context.Context, token string, now time.Time) (managedboot.Frozen, error) {
	f, _, err := s.managedSeedBox(ctx, token, now)
	return f, err
}

func (s *Server) managedSeedBox(ctx context.Context, token string, now time.Time) (managedboot.Frozen, managedBox, error) {
	refused := func() (managedboot.Frozen, managedBox, error) {
		return managedboot.Frozen{}, managedBox{}, errManagedEnrolForbidden
	}
	if s.cfg.HostClaim || !managedHashRE.MatchString(token) || now.UnixNano() <= 0 {
		return refused()
	}
	digest := sha256.Sum256([]byte(token))
	hash := hex.EncodeToString(digest[:])
	boxes, err := managedLoadBoxes(ctx, s.store.db, `WHERE json_extract(CAST(launch AS TEXT),'$.EnrolHash')=? AND json_extract(CAST(launch AS TEXT),'$.EnrolHash') != ''`, hash)
	if err != nil {
		return managedboot.Frozen{}, managedBox{}, errManagedEnrolRetryable
	}
	if len(boxes) != 1 {
		return refused()
	}
	b := boxes[0]
	// The same predicate as enrolment's claim, without the claim.
	if b.EnrolHash != hash || !b.EnrolUsedAt.IsZero() || (b.State != "launching" && b.State != "booting") || b.LaunchStartedAt.IsZero() || now.Before(b.LaunchStartedAt) || !now.Before(b.EnrolExpires) {
		return refused()
	}
	if b.Boot.IsZero() || b.Boot.Validate() != nil {
		return refused()
	}
	return b.Boot, b, nil
}
