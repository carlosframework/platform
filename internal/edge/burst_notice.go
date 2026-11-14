package edge

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/edgesfile"
)

// Probe-burst notices between platform edges (probe-burst spec §4, #491).
// When a client trips here, every other platform edge is told, and applies
// the same cool-down ending at the same moment.
//
// Only boxes holding the deployment's mesh key send or accept a notice, so a
// fleet box (which never gets the key) does neither. A notice goes only to a
// box whose edges file says burst_notices: an older box has no interceptor,
// and the notice path would reach a tenant's app there.
//
// Sending never blocks serving. A trip puts one notice on each peer's own
// bounded queue, and each peer has its own goroutine, so a slow peer delays
// nobody else. The box-wide budget is taken once per message, by the peer's
// goroutine, immediately before it transmits: at most 120 in any 60 seconds,
// so the cap holds however the trips and the queues line up. A notice that
// cannot be sent within 10 seconds of its trip is dropped, since the scanner
// will trip the other box by itself if it gets there. Every drop is counted.
//
// The body is sealed (AES-256-GCM under a key derived from the mesh key)
// as well as signed. The burst_notices flag keeps notices away from a box
// without the interceptor, but a box rolled back to an older build keeps
// its last file, flag included, until something else rewrites it, and its
// edge hands the notice to the app on that host. Sealed, all that app ever
// sees is ciphertext: no client, no box name, no reference.
const (
	burstNoticePath       = "/.carlos/burst-notice"
	burstNoticeAuthHeader = "X-Carlos-Burst-Auth"
	// burstNoticeMaxBody bounds a notice's sealed body; a real one is
	// about 300 bytes.
	burstNoticeMaxBody = 512
	// burstNoticeQueue is each peer's queue length.
	burstNoticeQueue = 64
	// burstNoticeMaxAge is how long after its trip a notice may still be
	// sent.
	burstNoticeMaxAge = 10 * time.Second
	// The two caps, each over any burstWindow (60 s): notices this box
	// transmits, and notices it applies from the other edges.
	burstNoticeSendPerMinute   = 120
	burstNoticeAcceptPerMinute = 600
	// burstNoticeSendTimeout bounds one send from dial to the end of the
	// answer.
	burstNoticeSendTimeout = 3 * time.Second
	// burstNoticeReadTimeout bounds reading a received notice's body.
	burstNoticeReadTimeout = 2 * time.Second
	// burstNoticeIdle is how long a peer's goroutine waits with nothing to
	// send before it ends; the next notice for that peer starts another.
	burstNoticeIdle = 10 * time.Minute
	// burstNoticeMaxWait is the longest a peer's goroutine sleeps between
	// looks at the budget.
	burstNoticeMaxWait = time.Second
)

// burstNoticeKeyInfo is the HKDF info that derives the notice's sealing
// key from the mesh key, so the sealing key is never the MAC key.
const burstNoticeKeyInfo = "carlos-burst-notice-v1"

// burstNoticeWire is a notice's JSON body, before it is sealed.
type burstNoticeWire struct {
	Client string `json:"client"`
	Until  int64  `json:"until"`
	From   string `json:"from"`
	Ref    string `json:"ref"`
}

// burstNoticeStats counts what happened to every notice sent and received.
// Transmitted is Sent plus Failed; every other sending count is a notice
// dropped unsent.
type burstNoticeStats struct {
	Sent       int64 // answered 204
	Failed     int64 // transmitted, and not answered 204 within the timeout
	Overflow   int64 // the peer's queue was full
	OverBudget int64 // no slot in the budget within 10 s of the trip
	Stale      int64 // more than 10 s old, or past its expiry, before a slot
	Gone       int64 // the peer left the edges files with it still queued

	Accepted      int64
	RefusedNoKey  int64 // no mesh key or no box name to check against
	RefusedBody   int64 // too big, too slow or unreadable
	RefusedAuth   int64 // bad, stale or another box's signature
	RefusedSealed int64 // signed, but the body does not open
	RefusedNotice int64 // malformed, or the client not a canonical /32 or /64
	RefusedUntil  int64 // expiry passed or more than a cool-down ahead
	RefusedCap    int64 // over burstNoticeAcceptPerMinute
	RefusedReplay int64 // an exact copy of a notice already taken
}

// burstTarget is one peer as its edges file publishes it: where to dial and
// the host its certificate is fetched for.
type burstTarget struct {
	box, dial, host string
}

type burstNotice struct {
	burstTarget
	body        []byte
	trip, until time.Time
}

// burstPeer is one peer's queue and the goroutine draining it.
type burstPeer struct {
	box  string
	q    chan burstNotice
	stop chan struct{}
}

type burstNotices struct {
	budget burstWindowCap
	accept burstWindowCap
	seen   burstSeen

	mu    sync.Mutex
	peers map[string]*burstPeer
	// targets is the peer list worked out from targetsFrom, an immutable
	// home-map snapshot, so a run of trips reads the edges files once.
	targetsFrom    *homeSnapshot
	targetsSelf    string
	targetsPrivate bool
	targets        []burstTarget

	statMu sync.Mutex
	st     burstNoticeStats
}

func newBurstNotices() *burstNotices {
	return &burstNotices{
		budget: burstWindowCap{n: burstNoticeSendPerMinute},
		accept: burstWindowCap{n: burstNoticeAcceptPerMinute},
		seen:   burstSeen{n: burstNoticeAcceptPerMinute, keys: make(map[string]int64)},
		peers:  make(map[string]*burstPeer),
	}
}

func (n *burstNotices) stats() burstNoticeStats {
	n.statMu.Lock()
	defer n.statMu.Unlock()
	return n.st
}

func (n *burstNotices) count(f func(*burstNoticeStats)) {
	n.statMu.Lock()
	f(&n.st)
	n.statMu.Unlock()
}

// burstWindowCap admits at most n events in any burstWindow. It keeps the
// times of the last n admissions in a ring, so a slot frees exactly 60 s
// after the admission that took it, never at a calendar minute.
type burstWindowCap struct {
	n    int
	mu   sync.Mutex
	at   []int64 // unix nanos, oldest at head once full
	head int
}

// take admits one event if the window has room, reading the clock under
// the lock so the ring stays in time order. When it has none, next is when
// the oldest admission leaves the window.
func (c *burstWindowCap) take(clock func() time.Time) (ok bool, now, next time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now = clock()
	t := now.UnixNano()
	if len(c.at) < c.n {
		c.at = append(c.at, t)
		return true, now, time.Time{}
	}
	if oldest := c.at[c.head]; t-oldest < int64(burstWindow) {
		return false, now, time.Unix(0, oldest).Add(burstWindow)
	}
	c.at[c.head] = t
	c.head = (c.head + 1) % c.n
	return true, now, time.Time{}
}

// burstSeen remembers the signatures of recently taken notices, so an exact
// copy is refused. A signature is only good within hopSkew of its
// timestamp, so an entry is kept for twice that, which covers a copy
// arriving at either edge of the skew. It holds at most n, the acceptance
// cap's worth; at that bound the oldest goes first.
type burstSeen struct {
	n     int
	mu    sync.Mutex
	keys  map[string]int64 // signature → when it was taken (unix nanos)
	order []burstSeenEntry // in the order taken, oldest first
}

type burstSeenEntry struct {
	key string
	at  int64
}

// add records key at now and reports whether it was new.
func (c *burstSeen) add(key string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := now.UnixNano()
	if at, ok := c.keys[key]; ok && t-at < int64(2*hopSkew) {
		return false
	}
	// Expired entries come off the front, and at the bound the oldest. An
	// entry whose key was taken again since is only dropped from the order.
	for len(c.order) > 0 && (t-c.order[0].at >= int64(2*hopSkew) || len(c.order) >= c.n) {
		old := c.order[0]
		c.order = c.order[1:]
		if c.keys[old.key] == old.at {
			delete(c.keys, old.key)
		}
	}
	c.keys[key] = t
	c.order = append(c.order, burstSeenEntry{key: key, at: t})
	return true
}

// burstNow is the probe-burst clock: the limiter's, so a notice's age, its
// expiry and its signature's timestamp are read on the clock that set them.
func (e *Edge) burstNow() time.Time {
	if e.burst != nil {
		return e.burst.now()
	}
	return time.Now()
}

// sendBurstNotices tells the platform's other edges that client tripped
// here, so they apply the same cool-down. It queues one notice per peer
// and returns; it never waits on the network.
func (e *Edge) sendBurstNotices(client netip.Prefix, until time.Time, ref string) {
	n, m := e.notices, e.homes.Load()
	if n == nil || m == nil || e.box == "" {
		return
	}
	if current, next := m.meshKeys(); len(current) == 0 && len(next) == 0 {
		return
	}
	body, err := json.Marshal(burstNoticeWire{Client: client.String(), Until: until.Unix(), From: e.box, Ref: ref})
	if err != nil || burstNoticeSealedLen(len(body)) > burstNoticeMaxBody {
		e.logThrottled("burst-notice-too-big", fmt.Sprintf("probe-burst notice for %s not sent: its body is over %d bytes", client, burstNoticeMaxBody))
		return
	}
	trip := e.burstNow()
	n.mu.Lock()
	defer n.mu.Unlock()
	targets := n.targetsLocked(m.snapshot(), e.box, m.privateDial)
	n.pruneLocked(targets)
	for _, t := range targets {
		p := n.peers[t.box]
		if p == nil {
			p = &burstPeer{box: t.box, q: make(chan burstNotice, burstNoticeQueue), stop: make(chan struct{})}
			n.peers[t.box] = p
			go e.runBurstPeer(n, p)
		}
		select {
		case p.q <- burstNotice{burstTarget: t, body: body, trip: trip, until: until}:
		default:
			n.count(func(s *burstNoticeStats) { s.Overflow++ })
			e.logThrottled("burst-notice-overflow", fmt.Sprintf("probe-burst notice to %s dropped: its queue of %d is full", t.box, burstNoticeQueue))
		}
	}
}

// targetsLocked is the peer list for snap, worked out again only when the
// snapshot changes. Caller holds n.mu.
func (n *burstNotices) targetsLocked(snap *homeSnapshot, self string, privateDial bool) []burstTarget {
	if snap != n.targetsFrom || self != n.targetsSelf || privateDial != n.targetsPrivate {
		n.targets = burstTargets(snap.files, self, privateDial)
		n.targetsFrom, n.targetsSelf, n.targetsPrivate = snap, self, privateDial
	}
	return n.targets
}

// pruneLocked stops the goroutine of every peer no longer in targets: a box
// that left the edges files, stopped advertising notices or lost its dial
// address. Caller holds n.mu.
func (n *burstNotices) pruneLocked(targets []burstTarget) {
	for box, p := range n.peers {
		if !slices.ContainsFunc(targets, func(t burstTarget) bool { return t.box == box }) {
			close(p.stop)
			delete(n.peers, box)
		}
	}
}

// burstTargets lists the boxes a notice goes to: every edges file but this
// box's own that says burst_notices, has a dial address and names a host
// to ask for. The dial is foldHomes', through edgesfile.Reader.Dial with
// this box's own file, so a same-region peer is dialled where a hop would
// be. In sorted key order, so every edge works through its peers alike.
func burstTargets(files map[string]edgesFileView, self string, privateDial bool) []burstTarget {
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var own edgesFileView
	ownKnown := false
	for _, k := range keys {
		if f := files[k]; f.Box == self {
			own, ownKnown = f, true
		}
	}
	reader := edgesfile.Reader{Box: self, Self: own.dialPoint(), SelfKnown: ownKnown, PrivateDial: privateDial}
	var out []burstTarget
	for _, k := range keys {
		f := files[k]
		if f.Box == "" || f.Box == self || !f.BurstNotices {
			continue
		}
		if slices.ContainsFunc(out, func(t burstTarget) bool { return t.box == f.Box }) {
			continue
		}
		dial := reader.Dial(f.dialPoint())
		host := burstNoticeHost(f.Hosts)
		if dial == "" || host == "" {
			continue
		}
		out = append(out, burstTarget{box: f.Box, dial: dial, host: host})
	}
	return out
}

// burstNoticeHost is the host a notice to a peer is addressed to: the
// lowest of the names its file publishes that is not a wildcard, so the
// peer holds a certificate for it.
func burstNoticeHost(hosts map[string]edgesHostView) string {
	best := ""
	for h := range hosts {
		if h == "" || strings.Contains(h, "*") {
			continue
		}
		if best == "" || h < best {
			best = h
		}
	}
	return best
}

// runBurstPeer drains one peer's queue, one notice at a time, until the
// peer is pruned or has had nothing to send for burstNoticeIdle.
func (e *Edge) runBurstPeer(n *burstNotices, p *burstPeer) {
	idle := time.NewTimer(burstNoticeIdle)
	defer idle.Stop()
	for {
		select {
		case <-p.stop:
			// Nothing is queued after stop closes: both happen under n.mu.
			if left := len(p.q); left > 0 {
				n.count(func(s *burstNoticeStats) { s.Gone += int64(left) })
				e.logThrottled("burst-notice-gone", fmt.Sprintf("%d probe-burst notice(s) to %s dropped: the box left the edges files", left, p.box))
			}
			return
		case nt := <-p.q:
			e.dispatchBurstNotice(n, p, nt)
			idle.Reset(burstNoticeIdle)
		case <-idle.C:
			if n.retire(p) {
				return
			}
			idle.Reset(burstNoticeIdle)
		}
	}
}

// burstPeerCurrent reports whether p is still one of this box's notice
// peers in the home map as it stands now, pruning every peer that is not.
// A box that left the edges files, stopped advertising notices or lost its
// dial address is otherwise pruned only on the next trip, so a notice
// queued for it, or waiting for a slot in the budget, would still be sent
// to it (#491 follow-up). Checked before every slot is taken, so a dropped
// notice never spends one.
func (e *Edge) burstPeerCurrent(n *burstNotices, p *burstPeer) bool {
	m := e.homes.Load()
	if m == nil {
		return false
	}
	// The snapshot is read under n.mu, as sendBurstNotices reads it, so a
	// worker can never prune with a map older than the one a newer peer was
	// created from (Astra R1 P2).
	n.mu.Lock()
	defer n.mu.Unlock()
	n.pruneLocked(n.targetsLocked(m.snapshot(), e.box, m.privateDial))
	return n.peers[p.box] == p
}

// retire removes an idle peer, unless a notice arrived for it meanwhile.
func (n *burstNotices) retire(p *burstPeer) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(p.q) > 0 {
		return false
	}
	if n.peers[p.box] == p {
		delete(n.peers, p.box)
	}
	return true
}

// dispatchBurstNotice waits for a slot in the budget, then signs and sends
// one notice. A notice that is too old, past its expiry, or cannot get a
// slot within burstNoticeMaxAge of its trip is dropped unsent. There is no
// retry.
func (e *Edge) dispatchBurstNotice(n *burstNotices, p *burstPeer, nt burstNotice) {
	var at time.Time
	for {
		if !e.burstPeerCurrent(n, p) {
			n.count(func(s *burstNoticeStats) { s.Gone++ })
			e.logThrottled("burst-notice-gone", fmt.Sprintf("probe-burst notice to %s dropped: the box left the edges files", p.box))
			return
		}
		now := e.burstNow()
		if now.Sub(nt.trip) > burstNoticeMaxAge || !nt.until.After(now) {
			n.count(func(s *burstNoticeStats) { s.Stale++ })
			e.logThrottled("burst-notice-stale", fmt.Sprintf("probe-burst notice to %s dropped unsent: more than %v old or past its expiry", nt.box, burstNoticeMaxAge))
			return
		}
		ok, took, next := n.budget.take(e.burstNow)
		if ok {
			at = took
			break
		}
		if next.Sub(nt.trip) > burstNoticeMaxAge {
			n.count(func(s *burstNoticeStats) { s.OverBudget++ })
			e.logThrottled("burst-notice-budget", fmt.Sprintf("probe-burst notice to %s kept local: this box has sent %d notices in the last minute", nt.box, burstNoticeSendPerMinute))
			return
		}
		wait := time.NewTimer(min(next.Sub(now), burstNoticeMaxWait))
		select {
		case <-p.stop:
			wait.Stop()
			n.count(func(s *burstNoticeStats) { s.Gone++ })
			return
		case <-wait.C:
		}
	}
	if err := e.transmitBurstNotice(nt, at); err != nil {
		n.count(func(s *burstNoticeStats) { s.Failed++ })
		e.logThrottled("burst-notice-failed", fmt.Sprintf("probe-burst notice to %s (%s) failed: %v", nt.box, nt.dial, err))
		return
	}
	n.count(func(s *burstNoticeStats) { s.Sent++ })
}

// transmitBurstNotice seals and signs nt now, under the key current at
// dispatch, and sends it to the peer's front door over the backhaul transport, so it is
// verified against the certificate the peer serves for nt.host.
func (e *Edge) transmitBurstNotice(nt burstNotice, now time.Time) error {
	current, next := e.homes.Load().meshKeys()
	key := signingKey(current, next)
	if len(key) == 0 {
		return fmt.Errorf("no mesh key to sign with")
	}
	sealed, err := sealBurstNotice(key, nt.box, now, nt.body)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), burstNoticeSendTimeout)
	defer cancel()
	u := url.URL{Scheme: "https", Host: nt.host, Path: burstNoticePath}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(sealed))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set(burstNoticeAuthHeader, signBurstNotice(key, nt.box, now, sealed))
	resp, err := e.backhaulTransport(nt.dial).RoundTrip(req)
	if err != nil {
		return err
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("answered %d", resp.StatusCode)
	}
	return nil
}

// Refusal reasons, the fixed set the refusal log keys are built from.
const (
	burstRefusedNoKey  = "no-key"
	burstRefusedBody   = "body"
	burstRefusedAuth   = "auth"
	burstRefusedSealed = "sealed"
	burstRefusedNotice = "notice"
	burstRefusedUntil  = "until"
	burstRefusedCap    = "cap"
	burstRefusedReplay = "replay"
)

// serveBurstNotice answers a notice from another edge, and reports whether
// r was one: a POST to burstNoticePath carrying burstNoticeAuthHeader.
// Anything else is left for the app, the path without the header included.
// A notice is answered 204 when it applied and 404 when it was refused for
// any reason, so a refusal says no more than a missing page does. It is
// never passed on and never re-sent. An applied notice is one line in the
// box's own log, at most burstNoticeAcceptPerMinute a minute, and never in a
// tenant's records.
func (e *Edge) serveBurstNotice(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost || r.URL.Path != burstNoticePath {
		return false
	}
	auth := r.Header.Values(burstNoticeAuthHeader)
	if len(auth) == 0 {
		return false
	}
	// The body is read first, bounded in time as well as size as the login
	// body is (edge.go), before any answer, refusals included: net/http
	// drains an unread body before it writes the answer, so a refusal that
	// left it unread would wait on the sender with no deadline at all (the
	// listeners set only ReadHeaderTimeout). On a failed read the deadline
	// is left where it is, past for a stall, and the connection is closed
	// after the answer.
	rc := http.NewResponseController(w)
	bounded := rc.SetReadDeadline(time.Now().Add(burstNoticeReadTimeout)) == nil
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, burstNoticeMaxBody))
	if err != nil {
		w.Header().Set("Connection", "close")
		e.refuseBurstNotice(w, r, burstRefusedBody)
		return true
	}
	if bounded {
		rc.SetReadDeadline(time.Time{})
	}
	n := e.notices
	current, next := e.homes.Load().meshKeys()
	if n == nil || e.burst == nil || e.box == "" || (len(current) == 0 && len(next) == 0) {
		e.refuseBurstNotice(w, r, burstRefusedNoKey)
		return true
	}
	now := e.burstNow()
	if len(auth) != 1 || !verifyBurstNoticeEitherKey(current, next, e.box, auth[0], body, now) {
		e.refuseBurstNotice(w, r, burstRefusedAuth)
		return true
	}
	// The MAC covered the timestamp, so it is the one the body was sealed
	// under.
	ts, _, _ := strings.Cut(auth[0], ":")
	plain, ok := openBurstNotice(current, next, e.box, ts, body)
	if !ok {
		e.refuseBurstNotice(w, r, burstRefusedSealed)
		return true
	}
	var msg burstNoticeWire
	if err := json.Unmarshal(plain, &msg); err != nil {
		e.refuseBurstNotice(w, r, burstRefusedNotice)
		return true
	}
	client, ok := burstNoticeClient(msg.Client)
	if !ok {
		e.refuseBurstNotice(w, r, burstRefusedNotice)
		return true
	}
	until := time.Unix(msg.Until, 0)
	if !until.After(now) || until.After(now.Add(burstCooldown)) {
		e.refuseBurstNotice(w, r, burstRefusedUntil)
		return true
	}
	// An exact copy of a notice already taken (same timestamp, same body,
	// so the same MAC) is a replay: refused before it takes an acceptance
	// slot or a log line. The header is lower-cased so a copy with its hex
	// in capitals is the same copy.
	if !n.seen.add(strings.ToLower(auth[0]), now) {
		e.refuseBurstNotice(w, r, burstRefusedReplay)
		return true
	}
	if ok, _, _ := n.accept.take(e.burstNow); !ok {
		e.refuseBurstNotice(w, r, burstRefusedCap)
		return true
	}
	if !e.burst.apply(client, until) {
		// The clock moved past a bound between the check above and here.
		e.refuseBurstNotice(w, r, burstRefusedUntil)
		return true
	}
	n.count(func(s *burstNoticeStats) { s.Accepted++ })
	log.Printf("edge: probe-burst notice from %q applied: client %s cooling until %s (ref %q)", msg.From, client, until.UTC().Format(time.RFC3339), msg.Ref)
	w.WriteHeader(http.StatusNoContent)
	return true
}

// refuseBurstNotice counts a refusal by reason, logs it throttled under a
// key built from that fixed reason only, and answers 404 with no body.
func (e *Edge) refuseBurstNotice(w http.ResponseWriter, r *http.Request, reason string) {
	if n := e.notices; n != nil {
		n.count(func(s *burstNoticeStats) {
			switch reason {
			case burstRefusedNoKey:
				s.RefusedNoKey++
			case burstRefusedBody:
				s.RefusedBody++
			case burstRefusedAuth:
				s.RefusedAuth++
			case burstRefusedSealed:
				s.RefusedSealed++
			case burstRefusedNotice:
				s.RefusedNotice++
			case burstRefusedUntil:
				s.RefusedUntil++
			case burstRefusedCap:
				s.RefusedCap++
			case burstRefusedReplay:
				s.RefusedReplay++
			}
		})
	}
	e.logThrottled("burst-notice-refused "+reason, fmt.Sprintf("probe-burst notice from %s refused (%s)", r.RemoteAddr, reason))
	w.WriteHeader(http.StatusNotFound)
}

// burstNoticeClient parses a notice's client key, accepting only the form
// ratelimit.ClientKey makes: an IPv4 /32 or an IPv6 /64, masked, in its
// canonical text. Anything wider would let one notice cool a whole network.
func burstNoticeClient(s string) (netip.Prefix, bool) {
	p, err := netip.ParsePrefix(s)
	if err != nil {
		return netip.Prefix{}, false
	}
	a := p.Addr()
	switch {
	case a.Is4():
		if p.Bits() != 32 {
			return netip.Prefix{}, false
		}
	case a.Is6() && !a.Is4In6():
		if p.Bits() != 64 {
			return netip.Prefix{}, false
		}
	default:
		return netip.Prefix{}, false
	}
	if p != p.Masked() || p.String() != s {
		return netip.Prefix{}, false
	}
	return p, true
}

// burstNoticeAEAD is AES-256-GCM under the notice key HKDF-SHA256 derives
// from meshKey.
func burstNoticeAEAD(meshKey []byte) (cipher.AEAD, error) {
	k, err := hkdf.Key(sha256.New, meshKey, nil, burstNoticeKeyInfo, 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// burstNoticeAD binds a sealed body to its receiver and its timestamp, the
// two things the MAC binds besides the body itself.
func burstNoticeAD(receiver, ts string) []byte {
	return []byte(receiver + "\n" + ts)
}

// burstNoticeSealedLen is the wire length of a sealed body of n bytes:
// base64 of a 12-byte nonce, the ciphertext and the 16-byte tag.
func burstNoticeSealedLen(n int) int {
	return base64.StdEncoding.EncodedLen(12 + n + 16)
}

// sealBurstNotice is a notice's wire body: base64(nonce || ciphertext)
// under a fresh random nonce, with the receiver and the timestamp the
// signature carries as associated data.
func sealBurstNotice(key []byte, receiver string, now time.Time, plain []byte) ([]byte, error) {
	aead, err := burstNoticeAEAD(key)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	raw := aead.Seal(nonce, nonce, plain, burstNoticeAD(receiver, strconv.FormatInt(now.Unix(), 10)))
	out := make([]byte, base64.StdEncoding.EncodedLen(len(raw)))
	base64.StdEncoding.Encode(out, raw)
	return out, nil
}

// openBurstNotice opens a sealed body under either mirrored key, as the
// MAC is verified, so a rotation never refuses a notice.
func openBurstNotice(current, next []byte, receiver, ts string, body []byte) ([]byte, bool) {
	enc := base64.StdEncoding.Strict()
	raw := make([]byte, enc.DecodedLen(len(body)))
	n, err := enc.Decode(raw, body)
	if err != nil {
		return nil, false
	}
	raw = raw[:n]
	ad := burstNoticeAD(receiver, ts)
	for _, key := range [][]byte{next, current} {
		if len(key) == 0 {
			continue
		}
		aead, err := burstNoticeAEAD(key)
		if err != nil || len(raw) < aead.NonceSize()+aead.Overhead() {
			continue
		}
		if plain, err := aead.Open(nil, raw[:aead.NonceSize()], raw[aead.NonceSize():], ad); err == nil {
			return plain, true
		}
	}
	return nil, false
}
