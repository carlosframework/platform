package edge

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/assetcache"
)

// serveAssetEntry answers r from a stored asset entry (edge asset cache
// design §5.5) and reports how the answer was reached in Carlos-Cache: result
// is "hit" for a hit, and "miss" for a buffered initiator answered from the
// entry it has just filled.
//
// The stored headers are copied, Age is the entry's age at now, and an entry
// with a gzip copy carries Vary: Accept-Encoding whichever encoding it sends.
// The gzip copy is chosen only when the client accepts gzip and sends no
// Range; its ETag is the identity ETag weakened, so a range is never
// validated against compressed bytes. Everything else is http.ServeContent
// over the chosen file: conditional requests, one Range, If-Range, 416.
//
// A request naming more than one range would be answered by ServeContent as
// multipart/byteranges. It gets the whole identity body instead: the Range
// header is dropped from the request ServeContent sees (the caller's request
// is not changed).
//
// What the platform alone says (appScrubVocabulary) is never taken from the
// entry: one stored by a release that did not know a name still has the
// app's. An image's Carlos-Image is on w already (serveImageEntry).
//
// The response never carries X-Carlos-Version: an entry can outlive many
// deploys, so a version on it would be a false "verified" for the deploy
// watch.
//
// The body is opened before anything is written. If Open fails (the entry was
// evicted or replaced since the caller looked it up) the error is returned
// with the ResponseWriter untouched, so the caller can fall back to a fill or
// a forward. The reader is closed before returning.
func serveAssetEntry(w http.ResponseWriter, r *http.Request, e *assetcache.Entry, now time.Time, result string) error {
	hasGzip := e.Meta.GzipSize > 0
	_, hasRange := r.Header["Range"]
	useGzip := hasGzip && !hasRange && acceptsGzip(r.Header)

	body, err := e.Open(useGzip)
	if err != nil {
		return err
	}
	defer body.Close()

	h := w.Header()
	for k, vs := range e.Meta.Header {
		if isAppScrubVocabulary(k) {
			continue
		}
		h[k] = append([]string(nil), vs...)
	}
	h.Del("X-Carlos-Version")
	h.Del("Content-Length")
	h.Set("Age", strconv.FormatInt(int64(e.Meta.Age(now)/time.Second), 10))
	h.Set(assetCacheHeader, result)
	if hasGzip && !varyNamesAcceptEncoding(h) {
		h.Add("Vary", "Accept-Encoding")
	}
	if useGzip {
		h.Set("Content-Encoding", "gzip")
		weakenETag(h)
		// ServeContent leaves Content-Length alone when Content-Encoding is
		// set, and the compressed length is known.
		h.Set("Content-Length", strconv.FormatInt(e.Meta.GzipSize, 10))
	}

	var modtime time.Time
	if lm := h.Get("Last-Modified"); lm != "" {
		if t, err := http.ParseTime(lm); err == nil {
			modtime = t
		}
	}

	req := r
	if countByteRanges(r.Header.Get("Range")) > 1 {
		req = r.Clone(r.Context())
		req.Header.Del("Range")
	}
	if useGzip {
		w = gzipPreconditionGuard{w}
	}
	http.ServeContent(w, req, "", modtime, body)
	return nil
}

// gzipPreconditionGuard clears the gzip body headers when ServeContent answers
// 412. ServeContent writes a failed If-Match or If-Unmodified-Since as a bare
// status and returns without touching headers, so the compressed length and
// Content-Encoding set for the body it was about to send would frame a
// response that has none. 304 needs no help: ServeContent already deletes
// them. Only a 200 carries the gzip representation (a Range never selects it).
type gzipPreconditionGuard struct{ http.ResponseWriter }

func (g gzipPreconditionGuard) WriteHeader(code int) {
	if code == http.StatusPreconditionFailed {
		h := g.Header()
		h.Del("Content-Length")
		h.Del("Content-Encoding")
		h.Del("Content-Type")
	}
	g.ResponseWriter.WriteHeader(code)
}

// varyNamesAcceptEncoding reports whether h's Vary already covers
// Accept-Encoding, by name or by "*".
func varyNamesAcceptEncoding(h http.Header) bool {
	for _, v := range h.Values("Vary") {
		for _, name := range strings.Split(v, ",") {
			name = strings.TrimSpace(name)
			if name == "*" || strings.EqualFold(name, "Accept-Encoding") {
				return true
			}
		}
	}
	return false
}

// countByteRanges counts the non-empty ranges in a "bytes=" Range value.
// Other units, and an absent header, count as zero.
func countByteRanges(v string) int {
	spec, ok := strings.CutPrefix(strings.TrimSpace(v), "bytes=")
	if !ok {
		return 0
	}
	n := 0
	for _, part := range strings.Split(spec, ",") {
		if strings.TrimSpace(part) != "" {
			n++
		}
	}
	return n
}
