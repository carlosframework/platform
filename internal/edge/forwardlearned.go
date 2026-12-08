package edge

import (
	"context"
	"io"
	"net/http"
	"reflect"
	"sync"
	"sync/atomic"

	"github.com/carlosframework/platform/internal/registry"
)

// A request served here for a born-HA host whose wake then meets another
// live box's lease (#1815). frontForwardHA asked the activator and was told
// to serve here: the holder cache had nothing for the host, a read that
// failed, or named a box out of view. The local acquire then found the
// lease, and the activator learned the holder (#1763), so every later
// request was forwarded, but this one was answered 503. During a planned
// member swap that was the first request for each host the draining member
// held.
//
// Now the activator hands that request back (ForwardToLearnedHolder) and it
// goes to the holder once, the way a request with a warm cache goes: a
// Holder forward with its NoteForward bookkeeping, and a handover answer
// followed. What goes is the request as it reached frontForwardHA, before
// any per-request step ran here: the gate, for one, takes its cookie off
// the request in place, and the holder runs every step itself.

// learnedForwardKey carries a request's learnedForward.
type learnedForwardKey struct{}

// learnedForward is what frontForwardHA keeps for a request it served here
// by waking: what the forward needs, and the request as it arrived.
type learnedForward struct {
	e    *Edge
	host string
	rt   registry.Route
	fw   HAForwarder
	// orig is the request as frontForwardHA had it: its headers and URL
	// copied, its body the same reader (body) and its trailers the same map.
	orig *http.Request
	// header is the header map of the request frontForwardHA returned. A
	// request is that request when it carries the same map: a copy made with
	// WithContext shares it, and a request built afresh (an asset fill's
	// allow-listed GET, whose context still carries this value) does not.
	header http.Header
	// body watches the arrived body; nil for a request without one.
	body *keptBody
	// used makes the hand-off happen at most once for the request.
	used atomic.Bool
}

// keptBody is a kept request's body as it arrived, shared by the request
// served here (under any wrapper a later step adds, as edge rules' trailer
// scrub does) and by the kept copy. It notes whether anything has read it:
// a body any step has started to read cannot be sent whole. reset puts a
// whole copy back in place of the stream, for a request a handover answer
// returned to this box.
type keptBody struct {
	mu      sync.Mutex
	rc      io.ReadCloser
	touched bool
}

func (b *keptBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	b.touched = true
	rc := b.rc
	b.mu.Unlock()
	return rc.Read(p)
}

func (b *keptBody) Close() error {
	b.mu.Lock()
	rc := b.rc
	b.mu.Unlock()
	return rc.Close()
}

func (b *keptBody) read() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.touched
}

func (b *keptBody) reset(rc io.ReadCloser) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rc, b.touched = rc, false
}

// keepForLearnedHolder is r carrying what ForwardToLearnedHolder needs.
// Called only on the wake path (ForwardDecision.Wakes), or on a forward
// whose request has spent no attempt (its box was not in view), so a
// request for a host awake here copies nothing. The late forward runs on
// r's context, so it spends from the attempt counter r carries, if any,
// never a fresh one (I4).
func keepForLearnedHolder(e *Edge, r *http.Request, host string, rt registry.Route, fw HAForwarder) *http.Request {
	lf := &learnedForward{e: e, host: host, rt: rt, fw: fw}
	out := r.WithContext(context.WithValue(r.Context(), learnedForwardKey{}, lf))
	if r.Body != nil && r.Body != http.NoBody {
		lf.body = &keptBody{rc: r.Body}
		out.Body = lf.body
	}
	lf.orig = out.Clone(out.Context())
	lf.orig.Trailer = out.Trailer // net/http fills the request's own map at EOF
	lf.header = out.Header
	return out
}

// LearnedOutcome is ForwardToLearnedHolder's answer.
type LearnedOutcome int

const (
	// LearnedDeclined: nothing was written; the caller gives today's answer.
	LearnedDeclined LearnedOutcome = iota
	// LearnedAnswered: the holder's answer, or the fail-closed answer to a
	// forward that could not reach it, was written.
	LearnedAnswered
	// LearnedServeHere: the holder handed the request back to this box
	// (a handover answer naming it, §25.5). Nothing was written, the body
	// is the whole copy again, and the request has spent its forward: the
	// caller serves it here, once, or gives today's answer.
	LearnedServeHere
)

// ForwardToLearnedHolder is the activator's call for r, a request for rt
// whose wake here met the lease of the box d names, which the activator has
// just made its holder cache name and has checked again from memory
// (#1815). It declines, writing nothing, when:
//   - frontForwardHA kept nothing for r: a verified hop, a door call, a
//     tunnel delivery, a linked request, a regional name, a marked request,
//     a platform call that never came through the front door (a scheduled
//     tick), or a request that already had its forward;
//   - r is not the request frontForwardHA returned, or not for rt's host.
//     An asset fill's own request for the kept one is not declined but
//     aborted (http.ErrAbortHandler), so the fill delivers nothing and
//     falls back to the visitor's own request, which is then handed over;
//   - r was handed here before (one hand-off per request);
//   - any step here has started to read r's body (a login POST passed
//     through, for one): it can no longer be sent whole;
//   - d is not a holder to forward to, or the holder is not in view.
//
// Otherwise r goes to the holder as a warm-cache request goes. Its answer,
// or the fail-closed 503 for a holder that could not be reached, is
// written, and this box neither meters, files, observes, records nor
// stores it: the holder does, for the request it served. A handover answer
// naming this box returns it here (LearnedServeHere).
func ForwardToLearnedHolder(w http.ResponseWriter, r *http.Request, rt registry.Route, d ForwardDecision) LearnedOutcome {
	lf, _ := r.Context().Value(learnedForwardKey{}).(*learnedForward)
	if lf != nil && !sameHeader(r.Header, lf.header) && lf.rt.Host == rt.Host && !lf.used.Load() && learnedHolderDecision(d) {
		if fill, _ := r.Context().Value(assetFillKey{}).(bool); fill {
			// An asset fill for the kept request: it is never handed over,
			// and its answer would be today's 503. It ends here having
			// delivered nothing (runAssetFill's dispatch takes the abort),
			// so the fill falls back to the visitor's own request
			// (leadAssetFill's forward), which is the kept one.
			panic(http.ErrAbortHandler)
		}
	}
	if lf == nil || !sameHeader(r.Header, lf.header) || lf.rt.Host != rt.Host || !lf.used.CompareAndSwap(false, true) {
		return LearnedDeclined
	}
	if lf.body != nil && lf.body.read() {
		lf.e.logThrottled("forward-learned-body "+rt.Host, "forward "+rt.Host+": the request body was read here before the holder was learned; not forwarding it")
		return LearnedDeclined
	}
	if !learnedHolderDecision(d) {
		return LearnedDeclined
	}
	// Relayed from here on, so a stream that aborts mid-answer (a panic
	// through the observer defer) is not observed here either.
	out := outcomeFrom(r)
	if out != nil {
		out.relayed = true
	}
	fr := lf.orig.WithContext(r.Context())
	res, here := lf.e.forwardHAFollow(w, fr, lf.host, lf.rt, lf.fw, d)
	if here || res.Outcome == ForwardNotInView {
		if out != nil {
			out.relayed = false
		}
	}
	switch {
	case here:
		// The whole copy goes back under every wrapper on r's body, and its
		// Expect is already met (bufferBody read it), as for the front
		// door's own handover answer naming this box.
		if lf.body != nil {
			lf.body.reset(fr.Body)
		}
		r.Header.Del("Expect")
		return LearnedServeHere
	case res.Outcome == ForwardNotInView:
		return LearnedDeclined
	}
	return LearnedAnswered
}

// learnedHolderDecision is whether d names a holder to forward to.
func learnedHolderDecision(d ForwardDecision) bool {
	return !d.Unavailable && !d.Refuse && d.Ref != "" && d.Kind == Holder
}

// sameHeader is whether a and b are the same header map.
func sameHeader(a, b http.Header) bool {
	return a != nil && reflect.ValueOf(a).UnsafePointer() == reflect.ValueOf(b).UnsafePointer()
}
