// The writer that puts a static site's _headers on its answers (headers.go
// parses the file; serveFile installs this). The headers describe a file's
// bytes, so they go on an answer that carries them, or refers to them, and
// on nothing else: a 200, a 206 or a 304. Which of those an answer is gets
// decided inside http.ServeContent, so the headers are applied when the
// status is written, not before (spec section 4.3).
package edge

import "net/http"

// headerWriter applies extra to the header block of an answer whose status
// is 200, 206 or 304, and leaves every other answer's header block exactly as
// the handler wrote it.
//
// It owns a PRIVATE header map, as gzipWriter does (AGENTS.md: a wrapper that
// edits headers needs its own map). Setting extra on the shared map up front
// is not enough: net/http's checkPreconditions writes a 412 straight to the
// writer with whatever is already set, so immutable would ride an answer that
// holds no file, and serveError clears Cache-Control on a 416 but would leave
// Access-Control-Allow-Origin. So ServeContent's own edits (its 304 and error
// deletions included) land on hdr, and the map below is made to match it at
// the status, once extra has had its say or not.
//
// Deliberately does NOT implement io.ReaderFrom: io.Copy (and so
// ServeContent) falls back to Write, which goes through the status hook. An
// Unwrap method does not make a type assertion on ReaderFrom succeed, so the
// writer below's ReadFrom is never reached around it.
type headerWriter struct {
	http.ResponseWriter
	hdr, extra http.Header
	wroteHdr   bool
}

// newHeaderWriter wraps w to apply extra, a headerRules.lookup result. The
// private map starts as a copy of w's, so what ServeHTTP set already (the
// version, the default no-cache) is there for the handler to read and for
// extra to replace.
func newHeaderWriter(w http.ResponseWriter, extra http.Header) *headerWriter {
	return &headerWriter{ResponseWriter: w, hdr: w.Header().Clone(), extra: extra}
}

// Header returns the PRIVATE map. See the type's doc comment.
func (h *headerWriter) Header() http.Header { return h.hdr }

// syncHeader replaces the map below with the private one. Wholesale, not a
// merge, as gzipWriter.syncHeader: a header ServeContent DELETED (a 304's
// Content-Type, a 416's Cache-Control) must be gone below too.
func (h *headerWriter) syncHeader() {
	down := h.ResponseWriter.Header()
	for k := range down {
		delete(down, k)
	}
	for k, v := range h.hdr {
		down[k] = v
	}
}

func (h *headerWriter) WriteHeader(status int) {
	// A 1xx block precedes the final status and describes no bytes: sync and
	// forward without latching or applying, as gzipWriter does.
	if status < 200 {
		h.syncHeader()
		h.ResponseWriter.WriteHeader(status)
		return
	}
	if h.wroteHdr {
		h.ResponseWriter.WriteHeader(status) // superfluous; let the stdlib log it
		return
	}
	h.wroteHdr = true
	switch status {
	case http.StatusOK, http.StatusPartialContent, http.StatusNotModified:
		// Set, not Add: a matched Cache-Control replaces the default
		// no-cache. lookup's keys are canonical and its map is ours.
		for k, v := range h.extra {
			h.hdr[k] = v
		}
	}
	h.syncHeader()
	h.ResponseWriter.WriteHeader(status)
}

func (h *headerWriter) Write(p []byte) (int, error) {
	if !h.wroteHdr {
		h.WriteHeader(http.StatusOK)
	}
	return h.ResponseWriter.Write(p)
}

// Flush is an implicit 200 like Write, so a flush before any body still
// sends the answer's headers through the status hook rather than around it.
func (h *headerWriter) Flush() {
	if !h.wroteHdr {
		h.WriteHeader(http.StatusOK)
	}
	if f, ok := h.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap is for http.ResponseController.
func (h *headerWriter) Unwrap() http.ResponseWriter { return h.ResponseWriter }

// finish copies headers added to the private map after the status down to
// the writer below: net/http sends those as trailers, and they landed on hdr,
// where syncHeader has already been and gone. serveFile defers it.
//
// With no status written (serveFile always writes one, so this is a guard)
// the private map is synced down without extra, as gzipWriter.finish does:
// net/http's implicit 200 then carries what the handler set and none of the
// rule's headers, since it carries none of the file's bytes.
func (h *headerWriter) finish() {
	if !h.wroteHdr {
		h.syncHeader()
		return
	}
	down := h.ResponseWriter.Header()
	for k, v := range h.hdr {
		down[k] = v
	}
}
