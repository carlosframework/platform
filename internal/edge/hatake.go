package edge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// The take request (region HA spec §25.7, §25.4 step 3.4). A draining box
// A has released host H (its lease is now a release marker) and asks a
// successor B, with a signed POST to HATakePath, to acquire and wake H.
// The request names the host, its lifetime, the marker's generation and
// the drain transaction. B:
//
//   - refuses unless it serves H's pool, is admitted, is not draining, and
//     holds a valid record for H with that lifetime;
//   - runs the ordinary HA acquire (hafresh.DecideAcquire, I1) through the
//     activator's own wake, and never forwards. A lock in any state other
//     than that marker gets the normal acquire decision: the take
//     authorizes nothing the acquire table does not already allow;
//   - answers once H is awake or the wake has failed, within the wake wait
//     bound, with the owner it read or wrote in lock.json: itself, another
//     box (held), or none, and the lock's generation.
//
// A take is a forwarded wake without a visitor: it is answered before any
// route, so it makes no request record, usage or analytics, and it is
// never handed to an app. The request carries the control paths' own
// signature (hadrain.go), bound to the receiver, method, path, transaction,
// timestamp and body, and its body is bounded at 4 KiB.

// TakeAnswer is a take receiver's answer.
type TakeAnswer struct {
	// Holder is the box lock.json names as the host's owner after the
	// acquire: the receiver, or another box that holds it. "" is none.
	Holder string
	// Gen is that lock's generation, 0 with no holder.
	Gen int64
	// Refused is set when the receiver refused before any acquire: one of
	// the TakeRefused reasons.
	Refused string
	// Reason says why there is no holder.
	Reason string
	// WakeTimeout: no holder because the receiver's wake wait reached its
	// bound (branch review r1, Astra B1.1). The wake runs on, detached, and
	// may yet acquire, so the drain re-reads the lock once rather than
	// failing the move.
	WakeTimeout bool
}

// The receiver's refusals, made before any lock request.
const (
	TakeRefusedNoTaker   = "no_taker"
	TakeRefusedNoRoute   = "no_route"
	TakeRefusedPool      = "pool"
	TakeRefusedAdmission = "admission"
	TakeRefusedDraining  = "draining"
	TakeRefusedRecord    = "record"
	// TakeRefusedGenerations: the host's lock is a storage-generations
	// lock and this box takes none (#1767). Refused before any write.
	TakeRefusedGenerations = "generations"
)

// HATaker is the activator's half of a take. The edge finds it on its
// Activator with a type assertion; without it every take is refused.
type HATaker interface {
	// TakeHost runs the receiver's checks, then the ordinary wake of rt,
	// which acquires through the HA acquire, and answers the owner.
	TakeHost(ctx context.Context, rt registry.Route, lifetime string, markerGen int64) TakeAnswer
}

const (
	// haTakeServeBound bounds a take on the receiver: the activator's wake
	// wait bound (30 s), with room for the checks.
	haTakeServeBound = 35 * time.Second
	// haTakeAskTimeout bounds one take on the asker, dial to answer. It
	// outlasts the receiver's bound, so a slow wake is answered, not cut.
	haTakeAskTimeout = 40 * time.Second
	// haTakeMaxHost bounds the host a take names.
	haTakeMaxHost = 253
	// haTakeMaxReason bounds the reason an answer carries.
	haTakeMaxReason = 512
	// takeNone is the answer's holder when there is none.
	takeNone = "none"
)

// haTakeAsk is the take request's JSON body.
type haTakeAsk struct {
	From      string `json:"from"`
	Txn       string `json:"txn"`
	Host      string `json:"host"`
	Lifetime  string `json:"lifetime"`
	MarkerGen int64  `json:"marker_gen"`
}

// haTakeAnswer is the answer's JSON body.
type haTakeAnswer struct {
	Holder  string `json:"holder"`
	Gen     int64  `json:"gen"`
	Refused string `json:"refused,omitempty"`
	Reason  string `json:"reason,omitempty"`
	// Outcome is additive and machine-read: takeOutcomeWakeTimeout with
	// holder none. Absent from older receivers.
	Outcome string `json:"outcome,omitempty"`
}

// takeOutcomeWakeTimeout is a take whose wake wait reached its bound.
const takeOutcomeWakeTimeout = "wake_timeout"

// haTakeHost is a hostname a take may name: lower-case letters, digits,
// dots and hyphens, bounded.
func haTakeHost(s string) bool {
	if s == "" || len(s) > haTakeMaxHost {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '-') {
			return false
		}
	}
	return true
}

// takeHook is a test seam, nil in production: called with every take this
// edge hands to its activator.
var takeHook func(host string)

// serveHATake answers a verified take (serveHAControl has checked the
// method, the path, the signature and the transaction header).
func (e *Edge) serveHATake(w http.ResponseWriter, r *http.Request, txn string, body []byte) {
	var ask haTakeAsk
	if json.Unmarshal(body, &ask) != nil || ask.Txn != txn || !haControlField(ask.From) || ask.From == e.box ||
		!haTakeHost(ask.Host) || !haControlField(ask.Lifetime) || ask.MarkerGen <= 0 {
		refuseHAControl(w)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), haTakeServeBound)
	defer cancel()
	ans := e.takeHost(ctx, ask)
	holder := ans.Holder
	if holder == "" {
		holder = takeNone
	}
	reason := ans.Reason
	if len(reason) > haTakeMaxReason {
		reason = reason[:haTakeMaxReason]
	}
	log.Printf("edge: ha-take %s from %s (txn %s, marker generation %d): holder %s, generation %d%s%s",
		ask.Host, ask.From, ask.Txn, ask.MarkerGen, holder, ans.Gen, takeLogPart("refused", ans.Refused), takeLogPart("reason", reason))
	var outcome string
	if ans.WakeTimeout && ans.Holder == "" && ans.Refused == "" {
		outcome = takeOutcomeWakeTimeout
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(haTakeAnswer{Holder: holder, Gen: ans.Gen, Refused: ans.Refused, Reason: reason, Outcome: outcome})
}

func takeLogPart(name, v string) string {
	if v == "" {
		return ""
	}
	return "; " + name + ": " + v
}

// takeHost is the take's route and activator. An instance is the host's
// own row in the in-memory route table, exactly (no catch-all, no alias:
// the row's Host must equal the asked host), hibernate-managed here and
// not tunnelled. An always-on worker is a sidecar row, which that table
// never holds (sidecars serve no traffic), so it is read from the
// registry the table is built from (takeWorker). Whether the host is HA,
// and every other check, is the activator's.
func (e *Edge) takeHost(ctx context.Context, ask haTakeAsk) TakeAnswer {
	taker, ok := e.act.(HATaker)
	if !ok {
		return TakeAnswer{Refused: TakeRefusedNoTaker}
	}
	var rt registry.Route
	if up, ok := e.current()[ask.Host]; ok && up.route.Host == ask.Host && up.hibernating && !up.viaTunnel {
		rt = up.route
	} else if w, ok := e.takeWorker(ask.Host); ok {
		rt = w
	} else {
		return TakeAnswer{Refused: TakeRefusedNoRoute}
	}
	if takeHook != nil {
		takeHook(ask.Host)
	}
	return taker.TakeHost(ctx, rt, ask.Lifetime, ask.MarkerGen)
}

// takeWorker is host's sidecar row in this edge's registry, when it is one
// the activator may start (status ready, or the legacy empty status, as
// AlwaysOnWorkers selects). One local registry read, made only for a take
// the route table did not answer. A sidecar stays out of HTTP routing:
// this is the take's lookup alone.
func (e *Edge) takeWorker(host string) (registry.Route, bool) {
	if e.reg == nil {
		return registry.Route{}, false
	}
	rt, err := e.reg.Get(host)
	if err != nil || rt == nil || rt.Host != host || !rt.IsSidecar() || (rt.Status != "" && rt.Status != "ready") {
		return registry.Route{}, false
	}
	return *rt, true
}

// TakeRefusedError is a take the successor refused before any acquire.
type TakeRefusedError struct {
	Peer, Reason string
}

func (e *TakeRefusedError) Error() string {
	return fmt.Sprintf("ha-take: %s refused the take: %s", e.Peer, e.Reason)
}

// ErrTakeNoHolder is a take that ran and names no holder: the wake failed,
// or the lock is in a state no acquire may take.
var ErrTakeNoHolder = errors.New("ha-take: no holder")

// ErrTakeWakeTimeout is a take that names no holder because the receiver's
// wake wait reached its bound. It also wraps ErrTakeNoHolder. The wake runs
// on at the receiver; the caller may re-read the lock (§25.4 step 3.4).
var ErrTakeWakeTimeout = errors.New("ha-take: the successor's wake wait timed out")

// ErrTakeUnsupported is a peer whose edges file does not say ha_take: 1.
var ErrTakeUnsupported = errors.New("ha-take: the peer does not answer take requests")

// takeCapable is whether f says ha_take: 1.
func (f edgesFileView) takeCapable() bool {
	var n int
	return len(f.HATake) > 0 && placementField(f.HATake, &n) && n == 1
}

// PeerTakes is whether this edge's fold shows ref's edges file saying
// ha_take: 1. Memory only.
func (e *Edge) PeerTakes(ref string) bool {
	m := e.homes.Load()
	if m == nil || ref == "" {
		return false
	}
	f, ok := m.snapshot().files[edgesPrefix+ref+".json"]
	return ok && f.Box == ref && f.takeCapable()
}

// Take asks peer to take host, whose lease this box has released as a
// marker at generation markerGen, for drain transaction txn (§25.7). It
// answers the confirmed holder, peer or a third box that won the marker
// first, and the lock's generation. An error is a take with no confirmed
// holder: one that could not be sent or got no answer, a
// *TakeRefusedError, ErrTakeNoHolder (wrapped with the peer's reason, and
// with ErrTakeWakeTimeout when the receiver's wake wait timed out),
// ErrTakeUnsupported, or an answer naming this box. It is one request,
// never retried here.
func (e *Edge) Take(ctx context.Context, peer, host, lifetime string, markerGen int64, txn string) (holderRef string, lockGen int64, err error) {
	m := e.homes.Load()
	if m == nil || e.box == "" {
		return "", 0, errors.New("ha-take: this edge has no home map or box name")
	}
	if !haControlField(txn) || !haControlField(peer) || peer == e.box {
		return "", 0, fmt.Errorf("ha-take: bad transaction %q or peer %q", txn, peer)
	}
	if !haTakeHost(host) || !haControlField(lifetime) || markerGen <= 0 {
		return "", 0, fmt.Errorf("ha-take: bad host %q, lifetime %q or marker generation %d", host, lifetime, markerGen)
	}
	if !e.PeerTakes(peer) {
		return "", 0, fmt.Errorf("%w: %s", ErrTakeUnsupported, peer)
	}
	current, next := m.meshKeys()
	key := signingKey(current, next)
	if len(key) == 0 {
		return "", 0, errors.New("ha-take: no mesh key to sign with")
	}
	dial, name, err := m.controlTarget(peer, e.certs.Load())
	if err != nil {
		return "", 0, err
	}
	body, err := json.Marshal(haTakeAsk{From: e.box, Txn: txn, Host: host, Lifetime: lifetime, MarkerGen: markerGen})
	if err != nil {
		return "", 0, err
	}
	if len(body) > haControlMaxBody {
		return "", 0, errors.New("ha-take: request over the body bound")
	}
	ctx, cancel := context.WithTimeout(ctx, haTakeAskTimeout)
	defer cancel()
	u := url.URL{Scheme: "https", Host: name, Path: HATakePath}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(haControlTxnHeader, txn)
	req.Header.Set(haControlAuthHeader, signHAControl(key, peer, http.MethodPost, HATakePath, txn, time.Now(), body))
	resp, err := e.takeTransport(dial).RoundTrip(req)
	if err != nil {
		return "", 0, fmt.Errorf("ha-take: ask %s (%s): %w", peer, dial, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, haControlMaxBody))
		return "", 0, fmt.Errorf("ha-take: %s answered %d", peer, resp.StatusCode)
	}
	var ans haTakeAnswer
	if err := json.NewDecoder(io.LimitReader(resp.Body, haControlMaxBody)).Decode(&ans); err != nil {
		return "", 0, fmt.Errorf("ha-take: %s's answer: %w", peer, err)
	}
	switch {
	case ans.Refused != "":
		return "", 0, &TakeRefusedError{Peer: peer, Reason: ans.Refused}
	case (ans.Holder == "" || ans.Holder == takeNone) && ans.Outcome == takeOutcomeWakeTimeout:
		return "", 0, fmt.Errorf("%w (%w): %s: %s", ErrTakeNoHolder, ErrTakeWakeTimeout, peer, ans.Reason)
	case ans.Holder == "" || ans.Holder == takeNone:
		return "", 0, fmt.Errorf("%w: %s: %s", ErrTakeNoHolder, peer, ans.Reason)
	case !haControlField(ans.Holder) || ans.Gen <= 0:
		return "", 0, fmt.Errorf("ha-take: %s answered holder %q at generation %d", peer, ans.Holder, ans.Gen)
	case ans.Holder == e.box:
		return "", 0, fmt.Errorf("ha-take: %s says this box still holds %s", peer, host)
	}
	return ans.Holder, ans.Gen, nil
}

// takeTransport is the backhaul transport to dial, cloned with a response
// header timeout of haTakeAskTimeout: a take is answered only once the
// host is awake, which may take the whole wake wait bound.
func (e *Edge) takeTransport(dial string) *http.Transport {
	if tr, ok := e.takeTransports.Load(dial); ok {
		return tr.(*http.Transport)
	}
	tr := e.backhaulTransport(dial).Clone()
	tr.ResponseHeaderTimeout = haTakeAskTimeout
	tr.MaxIdleConnsPerHost, tr.MaxIdleConns = 4, 4
	if existing, loaded := e.takeTransports.LoadOrStore(dial, tr); loaded {
		return existing.(*http.Transport)
	}
	return tr
}
