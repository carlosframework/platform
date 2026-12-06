package edge

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

// The managed box readiness probe (managed fleets 2b-2 Task 5).
//
// The console asks the fleet hub, on the reserved tunnel host, to probe one
// managed box. The request is signed with the deployment's mesh key, which
// only platform boxes hold, in its own MAC domain over the channel it names,
// a timestamp and the body. The hub verifies it before it looks at any
// channel, then sends the body down exactly that box's channel,
// "<fleet>/<label>", with transportFor: never fleetChannelFor, whose
// any-box-of-the-fleet fallback is the sibling hazard this probe exists to
// rule out. Nothing is retried, on that channel or another. A 200 from the
// hub carries the box's reply, checked to echo the request exactly, and
// X-Carlos-Probe-Channel naming the channel the hub used: the hub's
// attestation, which no box can set.
//
// On the box, the request arrives over its own tunnel (FromTunnel) with
// ManagedProbeHeader set: a marker the hub sends only here and scrubs from
// every other request. The box's responder answers only a request naming
// its own fleet, label and op. The branch runs before demo handling, route
// lookup and tenant admission, so a joining box with no routes answers.
//
// The hold (managed fleets 2c-lite Task 1, Paul's rule 21) rides the same
// path: the console's signed hold, MAC'd under the mesh key in its own
// domain (so a probe signature never verifies as a hold or the reverse),
// goes to the hub's fleetHoldPath; the hub sends the unchanged body down
// exactly the channel the hold names, held or not, once, and relays only
// the box's own answer naming that box. The hub keeps no hold state and
// never composes a reply: nothing it says is a proof. On the box the
// hold reaches root, which commits it as the second systemd condition on
// every workload unit, so admission closes on the box itself whatever
// routes to it.
const (
	fleetProbePath          = "/__carlos/fleet-probe"
	managedProbePath        = "/__carlos/managed-probe"
	fleetProbeDomain        = "carlos-fleet-probe\x00"
	fleetProbeAuthHeader    = "X-Carlos-Fleet-Probe-Auth"
	fleetProbeChannelHeader = "X-Carlos-Probe-Channel"
	fleetHoldPath           = "/__carlos/fleet-hold"
	managedHoldPath         = "/__carlos/managed-hold"
	fleetHoldDomain         = "carlos-fleet-hold\x00"
	// fleetProbeReadTimeout bounds reading a probe request's body.
	fleetProbeReadTimeout = 2 * time.Second
)

// The console's names for the hub door: it builds and signs the request
// and reads the attestation, and must agree with the hub byte for byte.
const (
	FleetProbePath          = fleetProbePath
	FleetProbeAuthHeader    = fleetProbeAuthHeader
	FleetProbeChannelHeader = fleetProbeChannelHeader
	FleetHoldPath           = fleetHoldPath
)

// fleetProbeSeenMax bounds the hub's replay memory. At one probe per
// enrolled box per minute it covers thousands of boxes over the window.
const fleetProbeSeenMax = 4096

// fleetProbeReplays is the hub's seen-set of verified probe signatures,
// each kept for twice the timestamp skew (the window in which it would
// verify), as burst notices keep theirs. Usable at its zero value.
type fleetProbeReplays struct {
	once sync.Once
	seen burstSeen
}

// add records the signature header and reports whether it was new.
func (r *fleetProbeReplays) add(header string, now time.Time) bool {
	r.once.Do(func() { r.seen.n, r.seen.keys = fleetProbeSeenMax, map[string]int64{} })
	return r.seen.add(strings.ToLower(header), now)
}

// fleetProbeTimeout bounds the hub's whole exchange with the box; a
// variable so witnesses run without real waits.
var fleetProbeTimeout = 10 * time.Second

// ManagedProbeResponder answers a probe on a managed box (internal/host's
// managedProber). ErrManagedProbeNotMine refuses a request naming another
// box; ErrManagedProbeBusy says a probe is already running.
//
// Hold relays a signed hold to the box's root (2c-lite, rule 21) and
// answers with the box's identity and the hold id root committed;
// ErrManagedProbeNotMine refuses a hold naming another box.
type ManagedProbeResponder interface {
	Respond(ctx context.Context, req managedboot.ProbeRequest) (managedboot.ProbeReply, error)
	Hold(ctx context.Context, wire []byte) (managedboot.HoldReply, error)
}

var (
	ErrManagedProbeNotMine = errors.New("managed probe: not for this box")
	ErrManagedProbeBusy    = errors.New("managed probe: a probe is already running")
)

// WithManagedProbe hands a managed box's responder to its edge. BYO boxes
// get none and answer the probe path as any other unknown path.
func WithManagedProbe(r ManagedProbeResponder) RunOption {
	return func(e *Edge) { e.managedProbe = r }
}

// signFleetProbe is the X-Carlos-Fleet-Probe-Auth value: the timestamp, then
// the hex HMAC over the domain, the channel, the timestamp and the body.
func signFleetProbe(key []byte, channel string, body []byte, now time.Time) string {
	return signFleetMAC(fleetProbeDomain, key, channel, body, now)
}

// signFleetHold is signFleetProbe in the hold's own domain.
func signFleetHold(key []byte, channel string, body []byte, now time.Time) string {
	return signFleetMAC(fleetHoldDomain, key, channel, body, now)
}

func signFleetMAC(domain string, key []byte, channel string, body []byte, now time.Time) string {
	ts := strconv.FormatInt(now.Unix(), 10)
	return ts + ":" + hex.EncodeToString(fleetMAC(domain, key, channel, ts, body))
}

// SignFleetHold is the console's hold signer: SignFleetProbe's key choice,
// in the hold's domain, over the same X-Carlos-Fleet-Probe-Auth header.
func SignFleetHold(current, next []byte, channel string, body []byte, now time.Time) string {
	key := signingKey(current, next)
	if len(key) == 0 {
		return ""
	}
	return signFleetHold(key, channel, body, now)
}

// SignFleetProbe is the console's signer: signingKey's choice of the two
// mirrored keys (the successor the moment it exists), or "" with no key.
func SignFleetProbe(current, next []byte, channel string, body []byte, now time.Time) string {
	key := signingKey(current, next)
	if len(key) == 0 {
		return ""
	}
	return signFleetProbe(key, channel, body, now)
}

// verifyFleetProbeEitherKey checks header for channel and body under either
// mirrored key: the timestamp within ±hopSkew of now, the MAC compared in
// constant time.
func verifyFleetProbeEitherKey(current, next []byte, channel, header string, body []byte, now time.Time) bool {
	return verifyFleetMACEitherKey(fleetProbeDomain, current, next, channel, header, body, now)
}

// verifyFleetMACEitherKey is verifyFleetProbeEitherKey in domain.
func verifyFleetMACEitherKey(domain string, current, next []byte, channel, header string, body []byte, now time.Time) bool {
	ts, sig, ok := strings.Cut(header, ":")
	if !ok || ts == "" || sig == "" {
		return false
	}
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return false
	}
	skew := now.Sub(time.Unix(sec, 0))
	if skew < 0 {
		skew = -skew
	}
	if skew > hopSkew {
		return false
	}
	got, err := hex.DecodeString(sig)
	if err != nil {
		return false
	}
	if len(next) > 0 && hmac.Equal(got, fleetMAC(domain, next, channel, ts, body)) {
		return true
	}
	return len(current) > 0 && hmac.Equal(got, fleetMAC(domain, current, channel, ts, body))
}

func fleetProbeMAC(key []byte, channel, ts string, body []byte) []byte {
	return fleetMAC(fleetProbeDomain, key, channel, ts, body)
}

// fleetMAC is the HMAC over domain, the channel, the timestamp and the
// body: the probe and the hold each in their own domain.
func fleetMAC(domain string, key []byte, channel, ts string, body []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(domain))
	mac.Write([]byte(channel))
	mac.Write([]byte("\n"))
	mac.Write([]byte(ts))
	mac.Write([]byte("\n"))
	mac.Write(body)
	return mac.Sum(nil)
}

// readProbeBody reads at most limit bytes of r's body within
// fleetProbeReadTimeout. ok is false for a larger body or a failed read,
// after which the connection is closed.
func readProbeBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, bool) {
	rc := http.NewResponseController(w)
	bounded := rc.SetReadDeadline(time.Now().Add(fleetProbeReadTimeout)) == nil
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		w.Header().Set("Connection", "close")
		return nil, false
	}
	if bounded {
		rc.SetReadDeadline(time.Time{})
	}
	return body, true
}

// serveFleetProbe is the hub's door: a POST to fleetProbePath on the
// reserved tunnel host. Every authentication failure is the same bare 401,
// answered before any channel is looked up.
func (e *Edge) serveFleetProbe(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	body, ok := readProbeBody(w, r, managedboot.MaxProbeRequest)
	if !ok {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	auth := r.Header.Values(fleetProbeAuthHeader)
	req, err := managedboot.ParseProbeRequest(body)
	current, next := e.homes.Load().meshKeys()
	now := time.Now()
	if err != nil || len(auth) != 1 || !verifyFleetProbeEitherKey(current, next, req.Channel(), auth[0], body, now) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	// A verified probe is taken once: a copy within its window is refused
	// with the same answer as a bad signature, before any channel.
	if !e.fleetProbeSeen.add(auth[0], now) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	channel := req.Channel()
	hub := e.tunnels
	if hub == nil || hub.channel(channel) == nil {
		UnavailableHeader(w, "fleet-probe-no-channel", 2)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), fleetProbeTimeout)
	defer cancel()
	out, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+hub.Host()+managedProbePath, bytes.NewReader(body))
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	out.Header.Set("Content-Type", "application/json")
	out.Header.Set(tunnelclient.ManagedProbeHeader, "1")
	// The exact channel, one attempt: transportFor never falls back to
	// another channel, and the tunnel's client connection never retries.
	resp, err := hub.transportFor(channel).RoundTrip(out)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, managedboot.MaxProbeReply))
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, managedboot.MaxProbeReply+1))
	if err != nil || len(raw) > managedboot.MaxProbeReply {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	reply, err := managedboot.ParseProbeReply(raw)
	if err != nil || !reply.Echoes(req) {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set(fleetProbeChannelHeader, channel)
	w.WriteHeader(http.StatusOK)
	w.Write(raw)
}

// serveManagedProbe is the box's branch, taken only on a managed box (a
// responder is set) for managedProbePath. Anything but a tunnelled POST
// carrying the marker, a well-formed request and the responder's answer
// is a bare 404; a responder already busy is a 503.
func (e *Edge) serveManagedProbe(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost || !tunnelclient.FromTunnel(r.Context()) || r.Header.Get(tunnelclient.ManagedProbeHeader) != "1" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	body, ok := readProbeBody(w, r, managedboot.MaxProbeRequest)
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	req, err := managedboot.ParseProbeRequest(body)
	if err != nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	reply, err := e.managedProbe.Respond(r.Context(), req)
	if errors.Is(err, ErrManagedProbeBusy) {
		UnavailableHeader(w, "managed-probe-busy", 2)
		return
	}
	if err != nil || !reply.Echoes(req) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	raw, err := managedboot.EncodeProbeReply(reply)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.Write(raw)
}

// serveFleetHold is the hub's hold door: a POST to fleetHoldPath on the
// reserved tunnel host. Every authentication failure is the same bare 401,
// answered before any channel is looked up. The hub reads no registry,
// keeps no hold state and composes no reply: it sends the unchanged body
// down exactly the channel the hold names (transportFor, never
// fleetChannelFor, held or not, one attempt) and relays only a clean 200
// whose reply strictly parses and answers that hold.
func (e *Edge) serveFleetHold(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	body, ok := readProbeBody(w, r, managedboot.MaxHoldBytes)
	if !ok {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	auth := r.Header.Values(fleetProbeAuthHeader)
	hold, err := managedboot.PeekHold(body)
	current, next := e.homes.Load().meshKeys()
	now := time.Now()
	if err != nil || len(auth) != 1 || !verifyFleetMACEitherKey(fleetHoldDomain, current, next, hold.Channel(), auth[0], body, now) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if !e.fleetProbeSeen.add(auth[0], now) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	channel := hold.Channel()
	hub := e.tunnels
	if hub == nil || hub.channel(channel) == nil {
		UnavailableHeader(w, "fleet-hold-no-channel", 2)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), fleetProbeTimeout)
	defer cancel()
	out, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+hub.Host()+managedHoldPath, bytes.NewReader(body))
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	out.Header.Set("Content-Type", "application/json")
	out.Header.Set(tunnelclient.ManagedProbeHeader, "1")
	resp, err := hub.transportFor(channel).RoundTrip(out)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, managedboot.MaxProbeReply))
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, managedboot.MaxProbeReply+1))
	if err != nil || len(raw) > managedboot.MaxProbeReply {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	reply, err := managedboot.ParseHoldReply(raw)
	if err != nil || !reply.Answers(hold) {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set(fleetProbeChannelHeader, channel)
	w.WriteHeader(http.StatusOK)
	w.Write(raw)
}

// serveManagedHold is the box's hold branch, taken only on a managed box
// (a responder is set) for managedHoldPath, with serveManagedProbe's
// guards: anything but a tunnelled POST carrying the marker, a well-formed
// hold and the responder's answer naming this box is a bare 404; any other
// failure (root refused or could not commit) is a bare 503.
func (e *Edge) serveManagedHold(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost || !tunnelclient.FromTunnel(r.Context()) || r.Header.Get(tunnelclient.ManagedProbeHeader) != "1" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	body, ok := readProbeBody(w, r, managedboot.MaxHoldBytes)
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	hold, err := managedboot.PeekHold(body)
	if err != nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	reply, err := e.managedProbe.Hold(r.Context(), body)
	if errors.Is(err, ErrManagedProbeNotMine) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if err != nil {
		UnavailableHeader(w, "managed-hold-failed", 2)
		return
	}
	if !reply.Answers(hold) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	raw, err := managedboot.EncodeHoldReply(reply)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.Write(raw)
}
