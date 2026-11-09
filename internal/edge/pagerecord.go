package edge

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/assetcache"
	"github.com/carlosframework/platform/internal/pageindex"
)

// pageRecorder wraps every proxied response of an instance route
// (pageServe.wrap), on every box, armed or not: at the LRU point, and around
// the hold and upgrade branches before it (pageDiagnostics), where it only
// diagnoses. A 101 is informational here and gets no header; an upgrade
// request answered with a final status does.
//
// As the diagnostic writer it sets Carlos-Cache at the first final status
// when the instance is opted in or the response is marked (P2-10, R2-6,
// R3-7): "miss" when the response is being recorded into the page index,
// "bypass" otherwise. On an unarmed box only the marker can set it, and it
// is always "bypass".
//
// As the recorder, for a request being recorded (pageServe.storing), it
// reserves a page at that status when pageAdmit keeps the response and its
// Content-Length (when present) is at most pageindex.MaxBody, then tees the
// body into the reservation while passing every byte on. A body that grows
// past MaxBody, or a reservation write that fails, abandons the recording
// and the rest streams on unrecorded. finish publishes it, or abandons it.
//
// It runs on the request's goroutine only: the proxy writes it, and finish
// runs after the proxy has returned.
type pageRecorder struct {
	http.ResponseWriter
	ps *pageServe

	wrote    bool
	snap     http.Header // the final status's headers, before Carlos-Cache
	lifetime time.Duration
	cl       int64 // the declared Content-Length, -1 when none
	n        int64 // body bytes passed on
	failed   bool  // a write to the client failed: the body may be short
	pend     *pageindex.Pending
}

func (p *pageRecorder) WriteHeader(code int) {
	if code < 200 || p.wrote {
		p.ResponseWriter.WriteHeader(code)
		return
	}
	p.wrote = true
	ps := p.ps
	h := p.Header()
	mark := pageMarkOf(ps.r)
	if ps.storing {
		p.snap = h.Clone()
		if life, ok := pageAdmit(code, h, mark); ok {
			if cl, ok := pageContentLength(h); ok && cl <= pageindex.MaxBody {
				if pend, err := ps.x.Reserve(ps.ticket, ps.key, cl); err == nil {
					p.pend, p.lifetime, p.cl = pend, life, cl
				}
			}
		}
	}
	if ps.optedIn || (mark != nil && mark.Marked) {
		result := "bypass"
		if p.pend != nil {
			result = "miss"
		}
		h.Set(assetCacheHeader, result)
	}
	p.ResponseWriter.WriteHeader(code)
}

// pageContentLength reads h's Content-Length: -1 when there is none, false
// when it is not one non-negative decimal.
func pageContentLength(h http.Header) (int64, bool) {
	vs := h.Values("Content-Length")
	if len(vs) == 0 {
		return -1, true
	}
	if len(vs) != 1 {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(vs[0]), 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func (p *pageRecorder) Write(b []byte) (int, error) {
	if !p.wrote {
		p.WriteHeader(http.StatusOK)
	}
	if p.pend != nil {
		if _, err := p.pend.Write(b); err != nil {
			// Past MaxBody or the reservation, or a disk error: the rest
			// goes to the visitor unrecorded.
			p.abort()
		}
	}
	n, err := p.ResponseWriter.Write(b)
	p.n += int64(n)
	if err != nil {
		p.failed = true
	}
	return n, err
}

func (p *pageRecorder) Flush() {
	if !p.wrote {
		p.WriteHeader(http.StatusOK)
	}
	_ = http.NewResponseController(p.ResponseWriter).Flush()
}

func (p *pageRecorder) Unwrap() http.ResponseWriter { return p.ResponseWriter }

// Hijack forwards to the writers beneath, so an upgrade wrapped by the page
// diagnostics is still an http.Hijacker for the activator and the proxy
// (the upgrade branch's contract). A hijacked response writes nothing more
// here.
func (p *pageRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(p.ResponseWriter).Hijack()
}

// abort abandons the recording, if one runs.
func (p *pageRecorder) abort() {
	if p.pend != nil {
		p.pend.Abort()
		p.pend = nil
	}
}

// pageBeforeMark, when set, runs in finish after stillCurrent has passed and
// before the opt-in mark is written. Tests only: it lets a reload land in
// that window.
var pageBeforeMark func()

// finish publishes the recorded page once the proxy has returned, or
// abandons it: on a body shorter than its Content-Length or a failed client
// write, on a Set-Cookie trailer (announced or not), and when the route, its
// current inputs or its process's inputs are no longer the ones the
// recording began with. Before publishing it makes the instance's opt-in
// mark durable (the LRU is off for the instance from then on); the page is
// stored under assetStoredHeader with its lifetime from now, and the
// marker's ignorable cookies.
func (p *pageRecorder) finish() {
	pend := p.pend
	if pend == nil {
		return
	}
	p.pend = nil
	ps := p.ps
	if !p.wrote || p.failed || (p.cl >= 0 && p.n != p.cl) ||
		assetTrailerVeto(assetTrailers(p.snap, p.Header())) || !ps.stillCurrent() {
		pend.Abort()
		return
	}
	if pageBeforeMark != nil {
		pageBeforeMark()
	}
	// The mark is written only while the recording's epoch is current: a
	// departure or the switch that reset the scope since stillCurrent ended
	// it, and the page could not be published either (MarkOptInFor).
	marked, err := ps.x.MarkOptInFor(ps.ticket)
	if err != nil {
		pend.Abort()
		ps.e.logThrottled("page-mark "+ps.up.route.Host, fmt.Sprintf(
			"page cache: could not record the opt-in of %s, so its page was not stored: %v", ps.up.route.Host, err))
		return
	}
	if !marked {
		pend.Abort()
		return
	}
	var ignore []string
	if m := pageMarkOf(ps.r); m != nil {
		ignore = m.Ignore
	}
	now := ps.e.pageClock()
	_, err = pend.Finish(assetcache.Meta{Header: assetStoredHeader(p.snap), Lifetime: p.lifetime, Expires: now.Add(p.lifetime)}, ignore)
	if err != nil {
		pend.Abort()
		ps.e.logThrottled("page-commit "+ps.up.route.Host, fmt.Sprintf(
			"page cache: storing %s%s for %s failed: %v", ps.key.Host, ps.key.Path, ps.up.route.Host, err))
	}
}
