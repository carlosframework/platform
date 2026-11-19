package mediahandler

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/media"
)

// putRetries is how many times one PUT is made again after a broken
// attempt: at most three attempts in all.
const putRetries = 2

// deniedMargin is how close to the grant's expiry a 403 may come and
// still be taken as the grant's end (errGrantExpired). Earlier, a 403 is
// the store refusing this writer: engine_failed (Task 6 fix 1). A
// minute covers the task's clock running behind the store's.
const deniedMargin = 60 * time.Second

// upload PUTs one collected output with its transfer t (create-only:
// t's signed If-None-Match: *), reading every byte from c's open file
// through an io.SectionReader, with Content-Length c.Size. It answers
// the MD5 of those bytes, lower-case hex: the ETag S3 gives a
// single-part PUT under SSE-S3, which the console requires the object's
// HEAD to match exactly (mediajobs Track). See put for the rules.
func upload(ctx context.Context, cfg Config, p media.Payload, t media.Transfer, c collected) (etag string, err error) {
	if t.Method != http.MethodPut || t.Name != c.Name || c.File == nil || c.Size < 1 {
		// engine.upload.mismatch (approved, Luna pass 5).
		cfg.Logf("codec: the upload of %s does not match its transfer", c.Name)
		return "", jobError{media.CodeEngineFailed}
	}
	return put(ctx, cfg, p, t, c.Name, c.Size, func() io.Reader { return io.NewSectionReader(c.File, 0, c.Size) })
}

// storeDenied is a PUT the store refused (403) well before the grant's
// expiry: engine_failed, and the failure result is still attempted.
type storeDenied struct{}

func (storeDenied) Error() string { return media.CodeEngineFailed }

func (storeDenied) Unwrap() error { return jobError{media.CodeEngineFailed} }

// put makes one create-only PUT of size bytes (body makes the reader
// for each attempt) with transfer t; what names it in the log. It
// answers the MD5 of the bytes, lower-case hex, never "". Rules:
//
//   - before every attempt, now at or after the grant's expiry is
//     errGrantExpired, and nothing is sent (spec §5.4);
//   - the request carries t's signed headers exactly, Content-Length,
//     and Accept-Encoding: identity, and follows no redirect; each read
//     of its body must come within idleTimeout of the last (and the
//     answer within idleTimeout of the body's end), else the attempt is
//     broken; the response's body is closed unread, so a store that
//     stalls it cannot hold the handler;
//   - 200: done. The MD5 is the one hashed as the body was sent; an
//     ETag in the answer other than it means the store holds other
//     bytes than these: engine_failed;
//   - 412 on the first attempt: the store already holds the key, which
//     no one but this execution should write (spec §9): engine_failed;
//   - a broken attempt (a transport error; or 409, 500, 502, 503 or
//     504, which may have stored the object) is made again, at most
//     putRetries times, after resumeDelay. A 412 after one is taken as
//     this upload's own object, and answered with this upload's MD5,
//     not the store's. That is safe only because the console requires
//     the object's HEAD ETag to equal the reported MD5 exactly: the
//     app's own store credentials can write under derived/, so after a
//     lost answer it could put other bytes of the same length there, and
//     that object's ETag then fails the job (Task 6 fix 1, Astra P1);
//   - 403 within deniedMargin of the expiry: errGrantExpired (a clock
//     behind the store's, and the result PUT will meet the same
//     refusal); earlier: storeDenied (engine_failed);
//   - any other status: engine_failed.
//
// No error and no log line carries the URL, the query or a header
// (preflight F6); ctx's error is returned as it is.
func put(ctx context.Context, cfg Config, p media.Payload, t media.Transfer, what string, size int64, body func() io.Reader) (sum string, err error) {
	expiry := time.Unix(p.Expiry, 0)
	broken := false
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if !cfg.Now().Before(expiry) {
			return "", errGrantExpired
		}
		status, storeETag, sent, err := putOnce(ctx, cfg, p, t, size, body())
		if err != nil {
			return "", err
		}
		switch status {
		case http.StatusOK:
			if sent == "" {
				if sent, err = hashAll(cfg, what, body()); err != nil {
					return "", err
				}
			}
			if storeETag != "" && storeETag != sent {
				// engine.upload.other_bytes (approved, Luna pass 5).
				cfg.Logf("codec: the store's ETag for %s is not the MD5 of the bytes sent", what)
				return "", jobError{media.CodeEngineFailed}
			}
			return sent, nil
		case http.StatusPreconditionFailed:
			if broken {
				// engine.upload.exists_after_retry (approved, Luna pass 5).
				cfg.Logf("codec: the store holds %s after a broken attempt; reported with this upload's MD5", what)
				return hashAll(cfg, what, body())
			}
			// engine.upload.exists (approved, Luna pass 5).
			cfg.Logf("codec: the store already holds %s", what)
			return "", jobError{media.CodeEngineFailed}
		case http.StatusForbidden:
			if !cfg.Now().Before(expiry.Add(-deniedMargin)) {
				// engine.upload.expired (approved, Luna pass 5).
				cfg.Logf("codec: the store refused %s (403) at the grant's expiry", what)
				return "", errGrantExpired
			}
			// engine.upload.denied (approved, Luna pass 5).
			cfg.Logf("codec: the store refused %s (403) before the grant's expiry", what)
			return "", storeDenied{}
		case statusBroken, http.StatusConflict, http.StatusInternalServerError, http.StatusBadGateway,
			http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		default:
			// engine.upload.status (approved, Luna pass 5).
			cfg.Logf("codec: the store answered %d to %s", status, what)
			return "", jobError{media.CodeEngineFailed}
		}
		if attempt == putRetries {
			// engine.upload.gave_up (approved, Luna pass 5).
			cfg.Logf("codec: the upload of %s broke %d times; giving up", what, putRetries+1)
			return "", jobError{media.CodeEngineFailed}
		}
		broken = true
		// engine.upload.retry (approved, Luna pass 5).
		cfg.Logf("codec: the upload of %s broke; retry %d of %d", what, attempt+1, putRetries)
		if err := cfg.wait(ctx, resumeDelay(attempt)); err != nil {
			return "", err
		}
	}
}

// statusBroken is putOnce's status for an attempt that got no answer.
const statusBroken = -1

// putOnce makes one attempt and answers its status (statusBroken for a
// transport error or an idle body), the store's ETag, unquoted, and the
// MD5 of the body sent ("" unless the transport read and released all
// size bytes). err is final: ctx's own, or engine_failed for a request
// that cannot be built.
func putOnce(ctx context.Context, cfg Config, p media.Payload, t media.Transfer, size int64, r io.Reader) (status int, etag, sum string, err error) {
	actx, cancel := context.WithCancel(ctx)
	defer cancel()
	idle := cfg.idle(idleTimeout, cancel)
	defer idle.Stop()
	b := newSentBody(r, idle)
	req, err := http.NewRequestWithContext(actx, http.MethodPut, p.Transfers.URL(t), b)
	if err != nil {
		// url.Parse's error quotes the URL: drop it.
		// engine.upload.unbuildable (approved, Luna pass 5).
		cfg.Logf("codec: a request for the store cannot be built")
		return 0, "", "", jobError{media.CodeEngineFailed}
	}
	req.ContentLength = size
	for k, v := range t.Header {
		req.Header.Set(k, v)
	}
	req.Header.Set("Accept-Encoding", "identity")
	client := *cfg.HTTP
	client.CheckRedirect = noRedirect
	idle.Reset(idleTimeout)
	resp, err := client.Do(req)
	idle.Stop()
	if err != nil {
		// *url.Error quotes the URL; only ctx's own error is passed on.
		if ctx.Err() != nil {
			return 0, "", "", ctx.Err()
		}
		return statusBroken, "", "", nil
	}
	// Unread: the answer's body holds nothing used, and a store that
	// sent its headers and then stalls the body must not hold the
	// handler (Task 6 fix 1).
	resp.Body.Close()
	return resp.StatusCode, unquoteETag(resp.Header.Get("ETag")), b.seal(size), nil
}

// errBodySealed is a body read begun after its hash was taken.
var errBodySealed = errors.New("request body read after its hash was taken")

// sentBody is a PUT's body: it hashes and counts what the transport
// reads and resets the idle timer on each read. The transport may read
// it on its own goroutine and close it at any time, also after Do has
// returned (HTTP/2 closes request bodies asynchronously after an early
// answer, and Go allows Read and Close to overlap), so the hash and
// count are kept under mu, and seal takes them only once no Read is in
// progress (Task 6 fix 2, Astra P2). The rule: a Read in progress when
// seal begins is waited for and counted; a Read begun after seal is
// rejected (errBodySealed) and counts nothing. Close does not change
// the hash; it is the transport's to call.
type sentBody struct {
	r    io.Reader
	idle idleTimer

	mu      sync.Mutex
	settled *sync.Cond // signalled when a Read ends
	h       hash.Hash
	n       int64
	reading int  // Reads in progress
	sealed  bool // seal has begun: later Reads are rejected
}

func newSentBody(r io.Reader, idle idleTimer) *sentBody {
	b := &sentBody{r: r, idle: idle, h: md5.New()}
	b.settled = sync.NewCond(&b.mu)
	return b
}

func (b *sentBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	if b.sealed {
		b.mu.Unlock()
		return 0, errBodySealed
	}
	b.reading++
	b.mu.Unlock()

	n, err := b.r.Read(p)

	b.mu.Lock()
	if n > 0 {
		b.h.Write(p[:n])
		b.n += int64(n)
	}
	b.reading--
	b.settled.Broadcast()
	b.mu.Unlock()
	if n > 0 {
		b.idle.Reset(idleTimeout)
	}
	return n, err
}

func (b *sentBody) Close() error { return nil }

// seal ends the body: no Read begins after it, it waits for any Read in
// progress (a local file or buffer: it returns), and it answers the MD5
// of the bytes read, lower-case hex, when they are all size of them, else
// "" (the caller hashes the whole body afresh). It may be called again
// and answers the same.
func (b *sentBody) seal(size int64) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sealed = true
	for b.reading > 0 {
		b.settled.Wait()
	}
	if b.n != size {
		return ""
	}
	return hex.EncodeToString(b.h.Sum(nil))
}

// hashAll is the MD5 of everything r reads, lower-case hex. MD5 is the
// store's ETag for a single-part PUT, compared with HEAD's; it is not a
// secret's hash. A read failure of the handler's own file is
// engine_failed.
func hashAll(cfg Config, what string, r io.Reader) (string, error) {
	h := md5.New()
	if _, err := io.Copy(h, r); err != nil {
		// engine.upload.unhashable (approved, Luna pass 5).
		cfg.Logf("codec: %s cannot be read to hash it: %s", what, sysReason(err))
		return "", jobError{media.CodeEngineFailed}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// unquoteETag is a strong ETag's value without its quotes: "" for none,
// a weak one, or one holding anything but printable ASCII.
func unquoteETag(h string) string {
	if len(h) < 3 || len(h) > 258 || h[0] != '"' || h[len(h)-1] != '"' {
		return ""
	}
	v := h[1 : len(h)-1]
	for i := 0; i < len(v); i++ {
		if v[i] < 0x21 || v[i] > 0x7e || v[i] == '"' {
			return ""
		}
	}
	return v
}
