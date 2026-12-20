package edge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"time"

	"github.com/carlosframework/platform/internal/assetcache"
	"github.com/carlosframework/platform/internal/imageurl"
	"github.com/carlosframework/platform/internal/imagewire"
	"github.com/carlosframework/platform/internal/unixdial"
)

// The edge's side of one image helper job (edge image resize spec §8,
// internal/imagewire).

// imageHelper starts one worker per connection. Only imageWorker.start calls
// it.
type imageHelper interface {
	startWorker(ctx context.Context) (net.Conn, error)
}

// unixHelper is the helper socket's path.
type unixHelper string

func (h unixHelper) startWorker(ctx context.Context) (net.Conn, error) {
	return unixdial.Checked(ctx, &net.Dialer{}, string(h))
}

// imageJobTimeout bounds a job from the dial to the last output byte. Tests
// shorten it.
var imageJobTimeout = imagewire.JobTimeout

// errImageHelperGone is a worker's connection that ended before the worker
// had read the whole request: systemd refusing it at MaxConnections, or the
// worker dying first. It says nothing about the image.
var errImageHelperGone = errors.New("image helper closed the connection before reading the request")

// imageOutput is a job's whole body in its reservation, not yet committed,
// and the body's hex sha256.
type imageOutput struct {
	*assetcache.Fill
	sha256 string
}

// runImageJob runs one transform of src's identity body and reads the output
// into a reservation for vk in store. opts is the canonical options without
// s. The answer is one of:
//
//   - busy: no worker took the job, or the store has no fill slot. Nothing
//     is known about the image; the visitor may try again. err says why.
//   - rep.Status resized, with fill holding the whole body. The caller
//     commits or aborts it.
//   - rep.Status passthrough, too-large or invalid, as the worker said.
//   - rep.Status invalid with err set: the worker broke the protocol, ran out
//     of time or declared a body the store has no room for (spec §8).
//
// The caller holds a slot for the job and hands over its release.
// runImageJob calls it exactly once on every path, a panic included, after
// the worker's connection has ended or been given up on, with imageWorker's
// answer to whether the worker is known to be gone. fill is non-nil only with resized, and nothing of a
// failed job stays reserved.
func (e *Edge) runImageJob(ctx context.Context, h imageHelper, engine string, src *assetcache.Entry, opts string, class imageurl.Class, vk assetcache.Key, store *assetcache.Store, release func(proven bool)) (rep imagewire.Reply, fill *imageOutput, busy bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, imageJobTimeout)
	defer cancel()
	w := &imageWorker{}
	finished := false
	defer func() {
		defer w.close()
		if !finished {
			w.stop()
		}
		w.awaitExit()
		release(w.gone())
	}()

	// The source first, so one that has gone starts no worker.
	body, err := src.Open(false)
	if err != nil {
		return imagewire.Reply{}, nil, true, fmt.Errorf("%w: %w", errImageSource, err)
	}
	defer body.Close()
	if err := ctx.Err(); err != nil {
		return imagewire.Reply{}, nil, true, fmt.Errorf("image helper: %w", err)
	}
	if err := w.start(ctx, h); err != nil {
		return imagewire.Reply{}, nil, true, fmt.Errorf("image helper: %w", err)
	}

	rep, fill, err = exchangeImageJob(ctx, w, body, src.Meta.Size, opts, class, engine, vk, store)
	switch {
	case err == nil:
		finished = true
		return rep, fill, false, nil
	case errors.Is(err, errImageHelperGone), errors.Is(err, errImageSource), errors.Is(err, assetcache.ErrBusy), errors.Is(err, errImageEngine):
		return imagewire.Reply{}, nil, true, err
	}
	return imagewire.Reply{Status: imagewire.StatusInvalid}, nil, false, err
}

// errImageEngine is a resized body made by another engine than the one the
// edge armed on, so its variant key would name the wrong maker: an update
// or a rollback has changed the helper under the agent. Not the image's
// fault, so busy, and nothing is stored.
var errImageEngine = errors.New("image helper: made by another engine")

// errImageSource is a fault reading the source from this box's own disk: not
// the image's fault, so busy.
var errImageSource = errors.New("image source could not be read from the cache")

// exchangeImageJob is the request, the reply and the output, all before ctx
// ends. On an error or a panic nothing is left reserved, and when it returns
// nothing but the caller sets the worker's deadlines.
func exchangeImageJob(ctx context.Context, w *imageWorker, body io.Reader, size int64, opts string, class imageurl.Class, engine string, vk assetcache.Key, store *assetcache.Store) (rep imagewire.Reply, fill *imageOutput, err error) {
	if deadline, ok := ctx.Deadline(); ok {
		if err := w.setDeadline(deadline); err != nil {
			return imagewire.Reply{}, nil, err
		}
	}
	// A cancelled caller ends the I/O at once. The hook has finished before
	// this returns, so it cannot cut awaitExit's read short.
	hookDone := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(hookDone)
		_ = w.setDeadline(time.Unix(1, 0))
	})
	defer func() {
		if !stop() {
			<-hookDone
		}
	}()

	q := imagewire.Request{V: imagewire.Version, Op: imagewire.OpTransform, Options: opts, Class: string(class), SrcLen: size}
	source := &imageSourceReader{r: body}
	if err := imagewire.WriteRequest(w, q, source); err != nil {
		switch {
		case source.err != nil:
			return imagewire.Reply{}, nil, fmt.Errorf("%w: %w", errImageSource, source.err)
		case connEnded(err):
			return imagewire.Reply{}, nil, fmt.Errorf("%w: %w", errImageHelperGone, err)
		}
		return imagewire.Reply{}, nil, fmt.Errorf("image helper: write the request: %w", err)
	}
	rep, err = imagewire.ReadReply(w)
	if err != nil {
		// Linux resets a connection closed with input unread, so a small
		// request that fitted the socket's buffer is still known not to have
		// been read.
		if connEnded(err) {
			return imagewire.Reply{}, nil, fmt.Errorf("%w: %w", errImageHelperGone, err)
		}
		return imagewire.Reply{}, nil, fmt.Errorf("image helper: read the reply: %w", err)
	}
	switch rep.Status {
	case imagewire.StatusPassthrough, imagewire.StatusTooLarge, imagewire.StatusInvalid:
		if err := requireImageEnd(ctx, w, 0); err != nil {
			return imagewire.Reply{}, nil, err
		}
		return rep, nil, nil
	case imagewire.StatusResized:
	default:
		return imagewire.Reply{}, nil, fmt.Errorf("image helper: answered a transform with %q", rep.Status)
	}
	if rep.Engine != engine {
		return imagewire.Reply{}, nil, fmt.Errorf("%w: %s, armed on %s", errImageEngine, rep.Engine, engine)
	}
	if !imageTypeAllowed(class, rep.Type) {
		return imagewire.Reply{}, nil, fmt.Errorf("image helper: answered class %s with type %q", class, rep.Type)
	}
	if rep.Len > imagewire.MaxOutput {
		return imagewire.Reply{}, nil, fmt.Errorf("image helper: declared %d bytes, the most is %d", rep.Len, imagewire.MaxOutput)
	}
	out, err := store.Reserve(vk, rep.Len)
	if err != nil {
		return imagewire.Reply{}, nil, fmt.Errorf("image helper: reserve %d bytes: %w", rep.Len, err)
	}
	whole := false
	defer func() {
		if !whole {
			out.Abort()
		}
	}()
	sum := sha256.New()
	if _, err := io.CopyN(io.MultiWriter(out, sum), w, rep.Len); err != nil {
		return imagewire.Reply{}, nil, fmt.Errorf("image helper: output short of its declared %d bytes: %w", rep.Len, err)
	}
	if err := requireImageEnd(ctx, w, rep.Len); err != nil {
		return imagewire.Reply{}, nil, err
	}
	whole = true
	return rep, &imageOutput{Fill: out, sha256: hex.EncodeToString(sum.Sum(nil))}, nil
}

// requireImageEnd requires the worker to be gone once its reply, with n body
// bytes, has been read. The worker exits right after its reply (imagewire),
// so the end comes at once; a worker that has not gone by the job's deadline
// or the exit deadline leaves the reply unproven whole, and the job fails. So
// does a job whose context ended meanwhile, even if the end then came.
func requireImageEnd(ctx context.Context, w *imageWorker, n int64) error {
	by := w.exitDeadline()
	deadline, bounded := ctx.Deadline()
	if bounded && deadline.Before(by) {
		by = deadline
	}
	if err := w.setReadDeadline(by); err != nil {
		return err
	}
	// After the line above: a cancellation before it set a deadline that it
	// replaced, and is seen here; one after it sets its own.
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("image helper: %w", err)
	}
	var past [1]byte
	k, err := w.Read(past[:])
	if k > 0 {
		return fmt.Errorf("image helper: sent past its declared %d bytes", n)
	}
	if !w.gone() {
		return fmt.Errorf("image helper: did not end in time after its declared %d bytes: %w", n, err)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("image helper: %w", err)
	}
	if bounded && time.Now().After(deadline) { // the context's timer is late
		return fmt.Errorf("image helper: %w", context.DeadlineExceeded)
	}
	return nil
}

// imageTypeAllowed reports whether a worker may answer class with mediaType:
// an explicit class and auto's avif and webp have one type each, legacy is
// JPEG or PNG. The type becomes the variant's Content-Type, so nothing else
// the worker says is passed on.
func imageTypeAllowed(class imageurl.Class, mediaType string) bool {
	if class == imageurl.ClassLegacy {
		return mediaType == "image/jpeg" || mediaType == "image/png"
	}
	switch mediaType {
	case "image/avif", "image/webp", "image/jpeg", "image/png":
		return mediaType == "image/"+string(class)
	}
	return false
}

// imageSourceReader remembers its own read fault, to tell it from the
// connection's.
type imageSourceReader struct {
	r   io.Reader
	err error
}

func (s *imageSourceReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if err != nil {
		// The body ending before its recorded size is a fault too; WriteRequest
		// never reads past the size, so an end it sees is always early.
		s.err = err
	}
	return n, err
}

// connEnded reports a write or read that failed because the peer closed
// before reading everything. ENOTCONN is macOS's answer to a write just
// after that.
func connEnded(err error) bool {
	return errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ENOTCONN)
}
