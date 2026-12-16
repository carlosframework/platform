package edge

import (
	"net/http"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/reqrec"
	"github.com/carlosframework/platform/internal/signin"
)

// RequestRecorder is where the edge files request records: one Response per
// response the observer defer sees, one Match per request a protection rule
// blocked or watched, and one Trip per client that trips the probe-burst
// limit. reqrec.Recorder satisfies it; the interface keeps the edge's
// dependency on the contract, as AnalyticsMeter does.
type RequestRecorder interface {
	Response(reqrec.Response)
	Match(reqrec.Match)
	Trip(reqrec.Trip)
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

// requestResponse is the Response for r on rt, shared by the observer
// defer's plain responses and matches so both describe a request the same
// way. Woke is left for the caller: only the defer knows it. When is
// left zero, so the recorder stamps it from its own clock; the environment
// is the route's as it was when this request was served.
func requestResponse(rt registry.Route, r *http.Request, status int) reqrec.Response {
	geoAns, _ := geoAnswerFrom(r.Context())
	x := reqrec.Response{
		Acct: release.RouteAccount(rt), App: rt.App, Host: rt.Host, Environment: rt.Environment,
		Method: r.Method, Path: r.URL.Path, RawQuery: r.URL.RawQuery,
		UA: r.Header.Get("User-Agent"), ClientIP: clientIP(r), Country: geoAns.Country,
		Status: status,
	}
	// A sign-in leg's query (seal, voucher, state, attempt) is never filed
	// (sign-in gate spec §3).
	if signin.IsLegPath(r.URL.Path) {
		x.RawQuery = ""
	}
	if o := outcomeFrom(r); o != nil {
		x.SelectedBox, x.Attempts = o.replicaBox, o.replicaAttempts
	}
	return x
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
	if ref == nil || e.demoUnrecorded(rt, r) {
		return
	}
	// One record per served response, observeAnalytics's rule: the hub that
	// forwarded this over the tunnel records it from its own defer.
	if fromTunnel(r.Context()) {
		return
	}
	status := ob.status
	switch {
	case status == 0 && ob.hijacked:
		// An upgrade the proxy relayed: the client got the upstream's 101
		// on the hijacked connection, filed when the socket ends. It is
		// no 2xx, so the minute counts leave it out of every class (#511
		// drill 3, H2: each websocket dial was one 2xx the client never
		// saw).
		status = http.StatusSwitchingProtocols
	case status == 0:
		status = http.StatusOK // nothing written: net/http answers 200
	}
	x := requestResponse(rt, r, status)
	// A request a protection rule matched is filed as one Match in place of
	// the Response, never both: the Match carries the same response, so a
	// second record would count the request twice.
	if out != nil && out.guard != nil && out.guard.verdict != nil {
		v := out.guard.verdict
		kind := reqrec.KindWatch
		if v.block {
			// A blocked request never reached the activator, so it woke
			// nothing, and that is known on whichever box answered it.
			kind = reqrec.KindBlock
			x.WokeKnown, x.Woke = true, false
		} else {
			// A watched one was forwarded like any other request, so what
			// it woke is known exactly as for a plain response.
			x.WokeKnown, x.Woke = !viaTunnel, out.woke
		}
		ref.Match(reqrec.Match{Response: x, Kind: kind, Tier: v.rule.Tier, RuleID: v.rule.ID, Fragment: v.frag, Ref: v.ref,
			CooldownFrom: v.from, CooldownUntil: v.until})
		return
	}
	x.WokeKnown = !viaTunnel
	x.Woke = out != nil && out.woke
	ref.Response(x)
}

// mintRef returns the reference code for a block by the rule ruleID of tier.
// The code is sealed with the current mesh key when this box has one, and
// unsealed otherwise, so a box outside the mesh can still show one. Minting
// writes nothing: the visitor's page does not depend on whether recording
// is on, and the observer defer files the Match that carries the code.
func (e *Edge) mintRef(tier reqrec.Tier, ruleID string) string {
	key, _ := e.homes.Load().meshKeys()
	return reqrec.NewRef(time.Now(), tier, ruleID, e.box, key)
}
