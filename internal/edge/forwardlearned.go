package edge

import (
	"context"
	"io"
	"net/http"
	"reflect"
	"sync/atomic"

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/registry"
)

// A request served here for a born-HA host whose wake then meets another
// live box's lease (#1815). frontForwardHA asked the activator and was told
// to serve here: the holder cache had nothing for the host, or a read that
// failed. The local acquire then found the lease, and the activator learned
// the holder (#1763), so every later request was forwarded, but this one
// was answered 503. During a planned member swap that was the first request
// for each host the draining member held.
//
// Now the activator hands that request back (ForwardToLearnedHolder) and it
// goes to the holder once, the way a request with a warm cache goes: the
// same ForwardTarget decision, a Holder forward with its NoteForward
// bookkeeping, and a handover answer followed. What goes is the request as
// it reached frontForwardHA, before any per-request step ran here: the
// gate, for one, takes its cookie off the request in place, and the holder
// runs every step itself.

// learnedForwardKey carries a request's learnedForward.
type learnedForwardKey struct{}

// learnedForward is what frontForwardHA keeps for a request it served here
// by waking: what the forward needs, and the request as it arrived.
type learnedForward struct {
	e        *Edge
	host     string
	rt       registry.Route
	fw       HAForwarder
	snapshot func() boxchoice.WakeSnapshot
	// orig is the request as frontForwardHA had it: its headers and URL
	// copied, its body the same reader.
	orig *http.Request
	// used makes the forward happen at most once for the request.
	used atomic.Bool
}

// keepForLearnedHolder is r carrying what ForwardToLearnedHolder needs.
// Called only on the wake path (ForwardDecision.Wakes), so a request for a
// host awake here copies nothing.
func keepForLearnedHolder(e *Edge, r *http.Request, host string, rt registry.Route, fw HAForwarder, snapshot func() boxchoice.WakeSnapshot) *http.Request {
	lf := &learnedForward{e: e, host: host, rt: rt, fw: fw, snapshot: snapshot, orig: r.Clone(r.Context())}
	return r.WithContext(context.WithValue(r.Context(), learnedForwardKey{}, lf))
}

// ForwardToLearnedHolder is the activator's call for r, a request whose
// wake here met the lease of a box the activator now names as the host's
// holder (#1815). It reports whether r was answered; false writes nothing,
// and the caller gives today's answer. False when:
//   - frontForwardHA kept nothing for r: a verified hop, a door call, a
//     tunnel delivery, a linked request, a regional name, a marked request,
//     a platform call that never came through the front door (a scheduled
//     tick), or a request that already had its forward;
//   - r was handed here before (one forward per request);
//   - r's body is no longer the one that arrived (a login POST passed
//     through has been read): it cannot be sent whole;
//   - the activator's decision now is not a holder to forward to (the
//     holder suspect, the host unavailable, serve here);
//   - the holder is not in view, or a handover answer named this box.
//
// Otherwise r went to the holder as a warm-cache request goes, and its
// answer, or the fail-closed 503 for a holder that could not be reached, is
// written. This box then neither bills, files nor stores it: the holder
// meters, records and caches the request it served, as for any forward.
func ForwardToLearnedHolder(w http.ResponseWriter, r *http.Request) bool {
	lf, _ := r.Context().Value(learnedForwardKey{}).(*learnedForward)
	if lf == nil || !lf.used.CompareAndSwap(false, true) {
		return false
	}
	if !sameBody(r.Body, lf.orig.Body) || r.ContentLength != lf.orig.ContentLength {
		lf.e.logThrottled("forward-learned-body "+lf.rt.Host, "forward "+lf.rt.Host+": the request body was read here before the holder was learned; not forwarding it")
		return false
	}
	d := lf.fw.ForwardTarget(r.Context(), lf.rt, lf.snapshot)
	if d.Unavailable || d.Refuse || d.Ref == "" || d.Kind != Holder {
		return false
	}
	res := lf.e.forwardHAAndNote(w, lf.orig.WithContext(r.Context()), lf.host, lf.rt, lf.fw, d)
	if res.Outcome == ForwardNotInView {
		return false
	}
	if o := outcomeFrom(r); o != nil {
		o.unbilled, o.answered, o.relayed = true, true, true
	}
	return true
}

// sameBody is whether a and b are the same request body, without the
// panic == gives two interfaces holding an uncomparable type.
func sameBody(a, b io.ReadCloser) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	ta := reflect.TypeOf(a)
	return ta == reflect.TypeOf(b) && ta.Comparable() && a == b
}
