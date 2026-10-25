package edge

import (
	"net/http"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/reqrec"
)

// RequestRecorder is where the edge files request records: one Response per
// response the observer defer sees, and one Match per request a protection
// rule blocked or watched. reqrec.Recorder satisfies it; the interface keeps
// the edge's dependency on the contract, as AnalyticsMeter does.
type RequestRecorder interface {
	Response(reqrec.Response)
	Match(reqrec.Match)
}

type requestRecorderRef struct{ RequestRecorder }

// EnableRequestRecords wires the recorder in; nil turns recording off. A nil
// interface is stored as no pointer at all, so the serving path's one Load
// is the whole cost of recording being off.
func (e *Edge) EnableRequestRecords(rec RequestRecorder) {
	if rec == nil {
		e.requestRecords.Store(nil)
		return
	}
	e.requestRecords.Store(&requestRecorderRef{rec})
}

// requestResponse is the Response for r on rt, shared by the observer defer
// and recordMatch so a match and a plain response describe a request the
// same way. Woke is left for the caller: only the defer knows it. When is
// left zero, so the recorder stamps it from its own clock; the environment
// is the route's as it was when this request was served.
func requestResponse(rt registry.Route, r *http.Request, status int) reqrec.Response {
	geoAns, _ := geoAnswerFrom(r.Context())
	return reqrec.Response{
		Acct: release.RouteAccount(rt), App: rt.App, Host: rt.Host, Environment: rt.Environment,
		Method: r.Method, Path: r.URL.Path, RawQuery: r.URL.RawQuery,
		UA: r.Header.Get("User-Agent"), ClientIP: clientIP(r), Country: geoAns.Country,
		Status: status,
	}
}

// observeRecords files one Response for a completed response. It runs inside
// the observer defer in ServeHTTP, after observeAnalytics, and like it only
// reads what the response already settled.
//
// viaTunnel means this box handed the request to another box over a reverse
// channel. Any wake happened there, out of this box's sight, so the record
// says whether the request woke the app only when the wake was this box's
// to see (WokeKnown).
func (e *Edge) observeRecords(rt registry.Route, viaTunnel bool, r *http.Request, ob *countingWriter, out *outcome) {
	ref := e.requestRecords.Load()
	if ref == nil {
		return
	}
	// One record per served response, observeAnalytics's rule: the hub that
	// forwarded this over the tunnel records it from its own defer.
	if fromTunnel(r.Context()) {
		return
	}
	status := ob.status
	if status == 0 {
		status = http.StatusOK // nothing written: net/http answers 200
	}
	x := requestResponse(rt, r, status)
	x.WokeKnown = !viaTunnel
	x.Woke = out != nil && out.woke
	ref.Response(x)
}

// recordMatch files a Match for a request a protection rule blocked (kind
// KindBlock) or only watched (KindWatch), and returns the reference code the
// block page shows. The code is sealed with the current mesh key when this
// box has one, and unsealed otherwise, so a box outside the mesh can still
// show one. It is returned even when recording is off: the visitor's page
// does not depend on whether anything was written.
//
// frag must already have passed through reqrec.Fragment.
func (e *Edge) recordMatch(rt registry.Route, r *http.Request, kind reqrec.Kind, tier reqrec.Tier, ruleID, frag string, status int) string {
	key, _ := e.homes.Load().meshKeys()
	code := reqrec.NewRef(time.Now(), tier, ruleID, e.box, key)
	ref := e.requestRecords.Load()
	if ref == nil {
		return code
	}
	x := requestResponse(rt, r, status)
	// A blocked request never reaches the activator, so it woke nothing, and
	// that is known on whichever box answers it. A watched one is forwarded
	// and may wake the app, which nothing passed in here says, so its record
	// leaves woke out rather than claim it did not.
	x.WokeKnown = kind == reqrec.KindBlock
	ref.Match(reqrec.Match{Response: x, Kind: kind, Tier: tier, RuleID: ruleID, Fragment: frag, Ref: code})
	return code
}
