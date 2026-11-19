package mediahandler

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/media"
)

// maxResumes is how many times one download may resume (spec §6 and plan
// 3's Global Constraints: at most 20).
const maxResumes = 20

// maxResumeDelay caps the wait before a resume.
const maxResumeDelay = 10 * time.Second

// readChunk is the size of one read from the body.
const readChunk = 256 << 10

// The default client's bounds (AGENTS.md: network calls carry a
// deadline). There is no whole-request timeout: a source is up to the
// preset's byte cap, and the deadline container bounds the run.
const (
	dialTimeout           = 30 * time.Second
	tlsHandshakeTimeout   = 15 * time.Second
	responseHeaderTimeout = time.Minute
)

// defaultHTTPClient is the client a Config gets when it names none. It
// never asks for compression (preflight F20: Go's transport would ask for
// gzip and inflate a gzip-encoded object, so the bytes on disk would not
// be the stored bytes the cap and Range offsets count), takes no proxy
// from the environment (a proxy would see every signed URL), and follows
// no redirect.
func defaultHTTPClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			Proxy:                 nil,
			DialContext:           (&net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout:   tlsHandshakeTimeout,
			ResponseHeaderTimeout: responseHeaderTimeout,
			ExpectContinueTimeout: time.Second,
			IdleConnTimeout:       90 * time.Second,
			ForceAttemptHTTP2:     true,
			DisableCompression:    true,
		},
		CheckRedirect: noRedirect,
	}
}

// noRedirect makes the client answer a 3xx as it is.
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// resumeDelay is the wait before resume n (0 for the first):
// min(2^n s, 10 s).
func resumeDelay(n int) time.Duration {
	if n >= 4 {
		return maxResumeDelay
	}
	return min(time.Duration(1<<n)*time.Second, maxResumeDelay)
}

// waitCtx waits d, or until ctx ends.
func waitCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// idleTimeout is how long a body may send nothing before the attempt is
// treated as a broken connection and resumed (within maxResumes).
const idleTimeout = 60 * time.Second

// idleTimer is the part of *time.Timer the idle check uses.
type idleTimer interface {
	Reset(time.Duration) bool
	Stop() bool
}

// newIdleTimer is a stopped timer that runs f when it fires.
func newIdleTimer(d time.Duration, f func()) idleTimer {
	t := time.AfterFunc(d, f)
	t.Stop()
	return t
}

// download streams the source to dst (which must not exist) with the
// source transfer: its signed headers exactly, plus Accept-Encoding:
// identity, and on a resume Range: bytes=<written>-. Rules:
//
//   - the source transfer must carry one strong If-Match, named in its
//     X-Amz-SignedHeaders, else engine_failed before any request;
//   - before every attempt, now at or after the expiry is errGrantExpired;
//     no transfer begins after the grant (spec §5.4);
//   - every 200 or 206 must carry the If-Match ETag (else source_changed,
//     or unreadable when it has none) before a byte is written;
//   - 200 answers the first GET only, with a Content-Length (over the cap
//     is source_too_large before any byte is read) or chunked; a body
//     delimited by the connection's close is unreadable;
//   - 206 answers a resume only; its Content-Range must start at the bytes
//     written and end at the object's last byte, its total must be the
//     total seen before (a "*" total needs one seen before), and its
//     Content-Length must be the range's length; else unreadable;
//   - every byte is counted as it streams, and one past the cap is
//     source_too_large;
//   - a body ending cleanly is the whole download when every byte of a
//     known total has been written, or when it is a chunked 200 that
//     reached its last chunk; a cut chunked 200 resumes like any broken
//     body, and its resume must give the total; else unreadable;
//   - 404 source_not_found, 412 source_changed; 403 at or after the
//     expiry errGrantExpired, before it source_unreadable; 500, 502, 503
//     and 504 are retried as a broken connection; any other status is
//     source_unreadable;
//   - a broken connection or body, or idleTimeout with no body bytes,
//     resumes after resumeDelay under the same If-Match; past maxResumes
//     resumes, unreadable.
//
// On any failure dst is removed. ctx's error is returned as it is.
func download(ctx context.Context, cfg Config, p media.Payload, dst string) (err error) {
	ifMatch, ok := signedIfMatch(p.Transfers.Source)
	if !ok {
		return jobError{media.CodeEngineFailed}
	}
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return jobError{media.CodeEngineFailed}
	}
	defer func() {
		cerr := f.Close()
		if err == nil && cerr != nil {
			err = jobError{media.CodeEngineFailed}
		}
		if err != nil {
			os.Remove(dst)
		}
	}()
	d := &fetch{cfg: cfg, p: p, f: f, ifMatch: ifMatch, expiry: time.Unix(p.Expiry, 0), total: -1}
	for resumes := 0; ; resumes++ {
		if !cfg.Now().Before(d.expiry) {
			return errGrantExpired
		}
		broken, err := d.attempt(ctx)
		if err != nil || !broken {
			return err
		}
		if resumes == maxResumes {
			// engine.download.gave_up (approved, Luna pass 5).
			cfg.Logf("source download: broke %d times; giving up", maxResumes+1)
			return jobError{media.CodeUnreadable}
		}
		// engine.download.resume (approved, Luna pass 5).
		cfg.Logf("source download: broke after %d bytes; resume %d of %d", d.written, resumes+1, maxResumes)
		if err := cfg.wait(ctx, resumeDelay(resumes)); err != nil {
			return err
		}
	}
}

// signedIfMatch is the source transfer's If-Match: exactly one header of
// that name (in any case), a strong ETag ("…", not W/"…"), and if-match
// among the query's X-Amz-SignedHeaders, so the store checks it.
func signedIfMatch(src media.Transfer) (string, bool) {
	value, n := "", 0
	for k, v := range src.Header {
		if http.CanonicalHeaderKey(k) == "If-Match" {
			value, n = v, n+1
		}
	}
	if n != 1 || len(value) < 3 || value[0] != '"' || value[len(value)-1] != '"' || strings.Contains(value[1:len(value)-1], `"`) {
		return "", false
	}
	q, err := url.ParseQuery(src.Query)
	if err != nil {
		return "", false
	}
	for _, h := range strings.Split(q.Get("X-Amz-SignedHeaders"), ";") {
		if h == "if-match" {
			return value, true
		}
	}
	return "", false
}

// fetch is one download's state across its attempts.
type fetch struct {
	cfg     Config
	p       media.Payload
	f       *os.File
	ifMatch string
	expiry  time.Time
	written int64
	total   int64 // the object's size once a response has said it; -1 before
}

// attempt makes one GET from d.written. broken reports a connection or
// body that failed in a way a resume may cure; err is a final answer.
// Neither ever carries the request's URL.
func (d *fetch) attempt(ctx context.Context) (broken bool, err error) {
	src := d.p.Transfers.Source
	actx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(actx, http.MethodGet, d.p.Transfers.URL(src), nil)
	if err != nil {
		// url.Parse's error quotes the URL: drop it.
		return false, jobError{media.CodeEngineFailed}
	}
	for k, v := range src.Header {
		req.Header.Set(k, v)
	}
	req.Header.Set("Accept-Encoding", "identity")
	if d.written > 0 {
		req.Header.Set("Range", "bytes="+strconv.FormatInt(d.written, 10)+"-")
	}
	client := *d.cfg.HTTP
	client.CheckRedirect = noRedirect
	resp, err := client.Do(req)
	if err != nil {
		// *url.Error quotes the URL; only ctx's own error is passed on.
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return true, nil
	}
	defer resp.Body.Close()
	if err := d.check(resp); err != nil {
		if errors.Is(err, errRetry) {
			return true, nil
		}
		return false, err
	}
	return d.stream(ctx, resp.Body, cancel)
}

// check decides what a response's status and headers allow, before any
// byte of its body is read.
func (d *fetch) check(resp *http.Response) error {
	limit := d.p.Limits.SourceBytes
	switch resp.StatusCode {
	case http.StatusOK:
		if d.written > 0 {
			// The store ignored the Range: the body would start again.
			return jobError{media.CodeUnreadable}
		}
		if resp.ContentLength > limit {
			return jobError{media.CodeSourceTooLarge}
		}
		if resp.ContentLength < 0 && !chunked(resp) {
			// Delimited by the connection's close, a cut body would
			// look whole.
			return jobError{media.CodeUnreadable}
		}
		if err := d.sameObject(resp); err != nil {
			return err
		}
		d.total = resp.ContentLength
		return nil
	case http.StatusPartialContent:
		if d.written == 0 {
			// No Range was sent.
			return jobError{media.CodeUnreadable}
		}
		start, end, total, ok := contentRange(resp.Header.Get("Content-Range"))
		if !ok || start != d.written {
			return jobError{media.CodeUnreadable}
		}
		if total < 0 {
			// "*" stands only for the total an earlier answer gave. With
			// none, total stays -1 and the end check below refuses it:
			// the object's size is unknown.
			total = d.total
		}
		if d.total >= 0 && total != d.total {
			return jobError{media.CodeUnreadable}
		}
		if total > limit {
			return jobError{media.CodeSourceTooLarge}
		}
		// The resume asked for the rest of the object, and the body
		// must be exactly that range.
		if end != total-1 || (resp.ContentLength >= 0 && resp.ContentLength != end-start+1) {
			return jobError{media.CodeUnreadable}
		}
		if err := d.sameObject(resp); err != nil {
			return err
		}
		d.total = total
		return nil
	case http.StatusNotFound:
		return jobError{media.CodeSourceNotFound}
	case http.StatusPreconditionFailed:
		return jobError{media.CodeSourceChanged}
	case http.StatusForbidden:
		if !d.cfg.Now().Before(d.expiry) {
			return errGrantExpired
		}
		return jobError{media.CodeSourceUnreadable}
	case http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return errRetry
	}
	return jobError{media.CodeSourceUnreadable}
}

// sameObject requires the response to be of the object If-Match names: a
// store that ignored the condition would answer another object's ETag.
// Every response is held to the signed value, so every response of one
// download carries the same ETag.
func (d *fetch) sameObject(resp *http.Response) error {
	switch resp.Header.Get("ETag") {
	case d.ifMatch:
		return nil
	case "":
		return jobError{media.CodeUnreadable}
	}
	return jobError{media.CodeSourceChanged}
}

// chunked reports whether the body is framed by chunked encoding.
func chunked(resp *http.Response) bool {
	return len(resp.TransferEncoding) > 0 && resp.TransferEncoding[0] == "chunked"
}

// errRetry is a status the store answers when it may do better on a
// retry; attempt turns it into a broken connection.
var errRetry = errors.New("retry")

// stream copies body to the file, counting every byte against the cap.
// Each read must bring bytes within idleTimeout, or cancel ends the
// attempt as a broken connection.
func (d *fetch) stream(ctx context.Context, body io.Reader, cancel func()) (broken bool, err error) {
	limit := d.p.Limits.SourceBytes
	idle := d.cfg.idle(idleTimeout, cancel)
	defer idle.Stop()
	buf := make([]byte, readChunk)
	for {
		idle.Reset(idleTimeout)
		n, rerr := body.Read(buf)
		idle.Stop()
		if n > 0 {
			if d.written+int64(n) > limit {
				return false, jobError{media.CodeSourceTooLarge}
			}
			if _, werr := d.f.Write(buf[:n]); werr != nil {
				return false, jobError{media.CodeEngineFailed}
			}
			d.written += int64(n)
		}
		switch {
		case rerr == nil:
			continue
		case rerr == io.EOF:
			// A known size must be met exactly. The size is unknown
			// only for a chunked 200 (a 206 always resolves its total,
			// and a resume never accepts a 200): Go reports its last
			// chunk as this clean EOF and a stream cut before it as an
			// error, so that body is whole.
			if d.total >= 0 && d.written != d.total {
				return false, jobError{media.CodeUnreadable}
			}
			return false, nil
		case ctx.Err() != nil:
			return false, ctx.Err()
		}
		return true, nil
	}
}

// contentRange reads "bytes <start>-<end>/<total>" (total "*" is -1).
func contentRange(h string) (start, end, total int64, ok bool) {
	rest, found := strings.CutPrefix(h, "bytes ")
	if !found {
		return 0, 0, 0, false
	}
	span, size, found := strings.Cut(rest, "/")
	if !found {
		return 0, 0, 0, false
	}
	first, last, found := strings.Cut(span, "-")
	if !found {
		return 0, 0, 0, false
	}
	start, err1 := strconv.ParseInt(first, 10, 64)
	end, err2 := strconv.ParseInt(last, 10, 64)
	if err1 != nil || err2 != nil || start < 0 || end < start {
		return 0, 0, 0, false
	}
	if size == "*" {
		return start, end, -1, true
	}
	total, err := strconv.ParseInt(size, 10, 64)
	if err != nil || total <= end {
		return 0, 0, 0, false
	}
	return start, end, total, true
}
