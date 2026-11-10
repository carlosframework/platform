package edge

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/edgesfile"
)

// Planned-handover drain acknowledgements (region HA spec §25.4 steps 1 and
// 4, §25.7, R3.8, R3.9).
//
// A draining box A publishes its drain state in its edges file, then asks
// every live box that views its region whether it now sees it: a POST to
// HADrainPath naming the drain transaction, the phase (draining, or
// drained) and the identity of the publication (the file's ha_drain
// object: transaction and a per-transition ID, never a whole-second
// generation, so no two transitions can alias). The receiver refreshes its
// fold of the edges files (one normal fold read: a LIST and a GET per file)
// unless its fold already holds that exact publication, and answers whether
// the publication satisfies the phase. For drained it answers yes only once
// the fold's drained effects for that publication have completed: the
// edge's own backhaul holder entries and the activator's holder cache are
// cleared of A. A settled answer is remembered, so a repeat ask costs no
// store read. A refresh that fails, or a fold holding another publication,
// answers "not seen" and is not remembered.
//
// Both control paths, HADrainPath and HATakePath (§25.7, hatake.go), are
// reserved on every ingress: ServeHTTP answers them
// first, ahead of every route and every forward, so a client's request for
// either is refused at the front door and reaches no app on any box. Each
// carries its own mesh-key signature over the receiver, the method, the
// path, the drain transaction, the timestamp and the body. The ordinary hop
// signature binds only host and time (mesh.go), so it is not enough here.
// A drain ask also carries a fresh nonce, and the answer is signed under
// the mesh key over the receiver, the asker, the transaction, the phase,
// the id, that nonce and the answer (haDrainAnswerMAC). The asker counts
// nothing else as an acknowledgement: an older binary, or a tenant app
// behind one, cannot sign, and an answer to another ask fails its nonce.
//
// This reader is member-blind (§24.3): it reads the asker's own file, by
// its exact key, whatever its name shape, region or pool. A terminated
// member's unchanged file keeps answering as it was last published until
// the departure removes it, which a drain never relies on: the asker is
// alive and asking.
const (
	HADrainPath = "/.carlos/ha-drain"
	HATakePath  = "/.carlos/ha-take"

	haControlAuthHeader = "X-Carlos-HA-Auth"
	haControlTxnHeader  = "X-Carlos-HA-Txn"
	// haControlMaxBody bounds a control request's body (R3.8).
	haControlMaxBody = 4 << 10
	// haControlReadTimeout bounds reading a control request's body.
	haControlReadTimeout = 2 * time.Second
	// haDrainAskTimeout bounds one ask, dial to answer, the receiver's fold
	// read included.
	haDrainAskTimeout = 15 * time.Second
	// haDrainRefreshTimeout bounds the receiver's fold read for one ask.
	haDrainRefreshTimeout = 10 * time.Second
	// haDrainAcksMax bounds the remembered answers; the oldest goes first.
	haDrainAcksMax = 256
	// haControlMaxField bounds the transaction id and the asker's name.
	haControlMaxField = 128
)

// haControlDomain separates the control paths' MAC from the hop's, the
// door mark's and the probe-burst notice's, by the NUL argument
// hopDoorDomain makes.
const haControlDomain = "carlos-ha-control\x00"

// haDrainAnswerDomain separates the drain answer's MAC from the ask's and
// every other mesh-key MAC.
const haDrainAnswerDomain = "carlos-ha-drain-answer\x00"

// The phases an ask names.
const (
	DrainPhaseDraining = "draining"
	DrainPhaseDrained  = "drained"
)

// haDrainAsk is the ask's JSON body. Nonce is 16 fresh random bytes in
// lower-case hex, chosen by the asker for this ask alone: the answer's MAC
// covers it, so an answer to another ask cannot be replayed.
type haDrainAsk struct {
	From  string `json:"from"`
	Txn   string `json:"txn"`
	Phase string `json:"phase"`
	ID    uint64 `json:"id"`
	Nonce string `json:"nonce"`
}

// haDrainMarkView is a file's ha_drain object.
type haDrainMarkView struct {
	Txn string `json:"txn"`
	ID  uint64 `json:"id"`
}

// haDrainAnswer is the receiver's answer: seen, and Sig, the hex MAC
// (haDrainAnswerMAC) under the mesh key. Only a receiver that holds the
// mesh key and runs this build can sign it, so an older binary, or a
// tenant app behind one, cannot acknowledge (held floor capability
// ruling, 2026-11-10). Seen is a pointer so an answer without it is
// refused, never read as false or true.
type haDrainAnswer struct {
	Seen *bool  `json:"seen"`
	Sig  string `json:"sig"`
}

// haDrainNonce is a valid ask nonce: 32 lower-case hex digits.
func haDrainNonce(s string) bool {
	if len(s) != 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// haDrainAnswerMAC is the answer's HMAC over the domain, the receiver
// (answering) box, the asking box, the transaction, the phase, the
// publication id, the ask's nonce and the answer.
func haDrainAnswerMAC(key []byte, receiver string, ask haDrainAsk, seen bool) []byte {
	mac := hmac.New(sha256.New, key)
	for _, part := range []string{haDrainAnswerDomain, receiver, ask.From, ask.Txn, ask.Phase,
		strconv.FormatUint(ask.ID, 10), ask.Nonce, strconv.FormatBool(seen)} {
		mac.Write([]byte(part))
		mac.Write([]byte("\n"))
	}
	return mac.Sum(nil)
}

// verifyHADrainAnswer checks an answer's MAC under either mirrored key, in
// constant time.
func verifyHADrainAnswer(current, next []byte, receiver string, ask haDrainAsk, seen bool, sig string) bool {
	got, err := hex.DecodeString(sig)
	if err != nil || len(got) != sha256.Size {
		return false
	}
	if len(next) > 0 && hmac.Equal(got, haDrainAnswerMAC(next, receiver, ask, seen)) {
		return true
	}
	return len(current) > 0 && hmac.Equal(got, haDrainAnswerMAC(current, receiver, ask, seen))
}

// haControlPath reports whether p, cleaned, is one of the reserved control
// paths or beneath one.
func haControlPath(p string) bool {
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	c := path.Clean(p)
	for _, reserved := range []string{HADrainPath, HATakePath} {
		if c == reserved || strings.HasPrefix(c, reserved+"/") {
			return true
		}
	}
	return false
}

// signHAControl is the value of haControlAuthHeader: the timestamp, then
// the hex HMAC over the domain, the receiving box's name, the method, the
// path, the transaction, the timestamp and the body.
func signHAControl(key []byte, receiver, method, p, txn string, now time.Time, body []byte) string {
	ts := strconv.FormatInt(now.Unix(), 10)
	return ts + ":" + hex.EncodeToString(haControlMAC(key, receiver, method, p, txn, ts, body))
}

// verifyHAControlEitherKey checks header under either mirrored key: the
// timestamp within ±hopSkew of now, the MAC compared in constant time.
func verifyHAControlEitherKey(current, next []byte, receiver, method, p, txn, header string, body []byte, now time.Time) bool {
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
	if len(next) > 0 && hmac.Equal(got, haControlMAC(next, receiver, method, p, txn, ts, body)) {
		return true
	}
	return len(current) > 0 && hmac.Equal(got, haControlMAC(current, receiver, method, p, txn, ts, body))
}

func haControlMAC(key []byte, receiver, method, p, txn, ts string, body []byte) []byte {
	mac := hmac.New(sha256.New, key)
	for _, part := range []string{haControlDomain, receiver, method, p, txn, ts} {
		mac.Write([]byte(part))
		mac.Write([]byte("\n"))
	}
	mac.Write(body)
	return mac.Sum(nil)
}

// haControlField is a transaction id or box name a control request may
// carry: printable ASCII with no slash, bounded.
func haControlField(s string) bool {
	if s == "" || len(s) > haControlMaxField {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; c <= ' ' || c > '~' || c == '/' {
			return false
		}
	}
	return true
}

// refuseHAControl answers a refused control request: a bare 404, so a
// refusal says no more than a missing page does.
func refuseHAControl(w http.ResponseWriter) {
	w.WriteHeader(http.StatusNotFound)
}

// serveHAControl answers a request for a reserved control path. It is
// called for every such request, whoever sent it; anything that is not a
// signed ask for this box is refused.
func (e *Edge) serveHAControl(w http.ResponseWriter, r *http.Request) {
	auth, txns := r.Header.Values(haControlAuthHeader), r.Header.Values(haControlTxnHeader)
	p := r.URL.Path
	if r.Method != http.MethodPost || (p != HADrainPath && p != HATakePath) || len(auth) != 1 || len(txns) != 1 {
		w.Header().Set("Connection", "close")
		refuseHAControl(w)
		return
	}
	// The body is read before any answer, bounded in time and size, as a
	// probe-burst notice's is (burst_notice.go): net/http would otherwise
	// drain an unread body before writing the refusal, with no deadline.
	rc := http.NewResponseController(w)
	bounded := rc.SetReadDeadline(time.Now().Add(haControlReadTimeout)) == nil
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, haControlMaxBody))
	if err != nil {
		w.Header().Set("Connection", "close")
		refuseHAControl(w)
		return
	}
	if bounded {
		rc.SetReadDeadline(time.Time{})
	}
	m := e.homes.Load()
	if m == nil || e.box == "" {
		refuseHAControl(w)
		return
	}
	current, next := m.meshKeys()
	if len(current) == 0 && len(next) == 0 {
		refuseHAControl(w)
		return
	}
	txn := txns[0]
	if !haControlField(txn) || !verifyHAControlEitherKey(current, next, e.box, r.Method, p, txn, auth[0], body, time.Now()) {
		e.logThrottled("ha-control-refused "+p, fmt.Sprintf("%s request from %s refused (signature)", p, r.RemoteAddr))
		refuseHAControl(w)
		return
	}
	if p == HATakePath {
		e.serveHATake(w, r, txn, body)
		return
	}
	var ask haDrainAsk
	if json.Unmarshal(body, &ask) != nil || ask.Txn != txn || !haControlField(ask.From) || ask.From == e.box || ask.ID == 0 ||
		(ask.Phase != DrainPhaseDraining && ask.Phase != DrainPhaseDrained) || !haDrainNonce(ask.Nonce) {
		refuseHAControl(w)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), haDrainRefreshTimeout)
	defer cancel()
	seen := m.drainSeen(ctx, ask)
	sig := hex.EncodeToString(haDrainAnswerMAC(signingKey(current, next), e.box, ask, seen))
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(haDrainAnswer{Seen: &seen, Sig: sig})
}

// drainAcks is the receiver's memory of answered asks (R3.9). mu also
// serializes asks, so concurrent asks for one generation share one fold
// read.
type drainAcks struct {
	mu    sync.Mutex
	seen  map[string]bool
	order []string
}

// drainSeen answers an ask: whether the fold holds the asker's publication
// ask names and that publication satisfies the phase, its drained effects
// complete. The fold is read again unless it already holds that
// publication; a failed read, or a fold still holding another one, answers
// false and remembers nothing.
func (m *homeMap) drainSeen(ctx context.Context, ask haDrainAsk) bool {
	a := &m.drainAcks
	a.mu.Lock()
	defer a.mu.Unlock()
	key := fmt.Sprintf("%s\x00%s\x00%s\x00%d", ask.Txn, ask.From, ask.Phase, ask.ID)
	if seen, ok := a.seen[key]; ok {
		return seen
	}
	seen, settled := m.foldedDrain(ask)
	if !settled {
		if err := m.refreshHostsNow(ctx); err != nil {
			return false
		}
		if seen, settled = m.foldedDrain(ask); !settled {
			return false
		}
	}
	if a.seen == nil {
		a.seen = make(map[string]bool)
	}
	for len(a.order) >= haDrainAcksMax {
		delete(a.seen, a.order[0])
		a.order = a.order[1:]
	}
	a.seen[key] = seen
	a.order = append(a.order, key)
	return seen
}

// foldedDrain reads the asker's file in the current fold. settled is true
// only when the fold holds exactly the publication ask names (transaction
// and ID) and, for drained, the fold's drained effects for it have
// completed (notePeerDrained). seen is then whether that publication
// satisfies the phase.
func (m *homeMap) foldedDrain(ask haDrainAsk) (seen, settled bool) {
	f, ok := m.snapshot().files[edgesPrefix+ask.From+".json"]
	if !ok || f.Box != ask.From {
		return false, false
	}
	mark, ok := f.drainMark()
	if !ok || mark.Txn != ask.Txn || mark.ID != ask.ID {
		return false, false
	}
	if ask.Phase == DrainPhaseDraining {
		return f.drainState(), true
	}
	if !f.drainedState() {
		return false, true
	}
	return true, m.drainedDone(ask.From) == mark.ID
}

// drainMark is f's ha_drain object, when it has a valid one.
func (f edgesFileView) drainMark() (haDrainMarkView, bool) {
	var mark haDrainMarkView
	if len(f.HADrain) == 0 || !placementField(f.HADrain, &mark) || mark.Txn == "" || mark.ID == 0 {
		return haDrainMarkView{}, false
	}
	return mark, true
}

// drainState is whether f says its box is in the drain state: draining, or
// drained (which a drained box also publishes as draining).
func (f edgesFileView) drainState() bool {
	var draining, drained bool
	placementField(f.Draining, &draining)
	placementField(f.HADrained, &drained)
	return draining || drained
}

// drainedState is whether f says ha_drained.
func (f edgesFileView) drainedState() bool {
	var drained bool
	placementField(f.HADrained, &drained)
	return drained
}

// refreshHostsNow is one fold read on an ask's behalf: the hosts half of a
// refresh, under the poll's own lock, so it never races the poll.
func (m *homeMap) refreshHostsNow(ctx context.Context) error {
	m.refreshMu.Lock()
	defer m.refreshMu.Unlock()
	if err := m.refreshHosts(ctx); err != nil {
		return err
	}
	m.health.MapLoaded()
	return nil
}

// notePeerDrained runs the drained effects for each box whose file in
// files says ha_drained, once per publication (ha_drain ID, else the
// generation), and records each as completed only after its effects ran.
// Caller holds refreshMu.
func (m *homeMap) notePeerDrained(files map[string]edgesFileView) {
	now := make(map[string]uint64)
	for _, f := range files {
		if f.Box == "" || f.Box == m.self || !f.drainedState() {
			continue
		}
		mark, _ := f.drainMark()
		now[f.Box] = mark.ID
	}
	m.drainedMu.Lock()
	prev := m.drainedNoted
	m.drainedMu.Unlock()
	done := make(map[string]uint64, len(now))
	for box, id := range now {
		if old, ok := prev[box]; !ok || old != id {
			if m.peerDrained != nil {
				m.peerDrained(box)
			}
		}
		done[box] = id
	}
	// A box noted drained whose file no longer says so (a later
	// publication, or no file) is a holder again.
	for box := range prev {
		if _, ok := now[box]; !ok && m.peerUndrained != nil {
			m.peerUndrained(box)
		}
	}
	m.drainedMu.Lock()
	m.drainedNoted = done
	m.drainedMu.Unlock()
}

// drainedDone is the publication ID of box's drained file whose effects
// last completed here, 0 for none.
func (m *homeMap) drainedDone(box string) uint64 {
	m.drainedMu.Lock()
	defer m.drainedMu.Unlock()
	if id, ok := m.drainedNoted[box]; ok && id != 0 {
		return id
	}
	return 0
}

// PeerDraining is whether this edge's fold shows ref's edges file in the
// drain state. Memory only.
func (e *Edge) PeerDraining(ref string) bool {
	m := e.homes.Load()
	if m == nil || ref == "" {
		return false
	}
	f, ok := m.snapshot().files[edgesPrefix+ref+".json"]
	return ok && f.Box == ref && f.drainState()
}

// SetPeerDrainedHook sets what else runs when this edge's fold first sees a
// peer's file say drained (§25.4 step 4): the activator's holder-cache
// drop. The edge's own backhaul holder entries are dropped first, wired or
// not. Both run inside the fold, and a drained ack waits for them.
func (e *Edge) SetPeerDrainedHook(fn func(ref string)) {
	if fn == nil {
		e.peerDrained.Store(nil)
		return
	}
	e.peerDrained.Store(&fn)
}

// SetPeerUndrainedHook sets what else runs when this edge's fold sees a
// peer it noted drained no longer say so: the activator's holder cache
// accepts it again. The edge's own backhaul cache does first.
func (e *Edge) SetPeerUndrainedHook(fn func(ref string)) {
	if fn == nil {
		e.peerUndrained.Store(nil)
		return
	}
	e.peerUndrained.Store(&fn)
}

func (e *Edge) runPeerUndrained(ref string) {
	e.backhaulHolders.allowRef(ref)
	if fn := e.peerUndrained.Load(); fn != nil {
		(*fn)(ref)
	}
}

func (e *Edge) runPeerDrained(ref string) {
	if n := e.backhaulHolders.dropRef(ref); n > 0 {
		e.logThrottled("backhaul-holder-drained "+ref, fmt.Sprintf("backhaul holder: dropped %d entries naming %s: it published drained", n, ref))
	}
	if fn := e.peerDrained.Load(); fn != nil {
		(*fn)(ref)
	}
}

// AskDrainSeen asks peer whether it sees this box's drain publication id of
// transaction txn, in phase (DrainPhaseDraining or DrainPhaseDrained). seen
// is the peer's answer; err is a request that got no answer (no key, no
// file for the peer, no verified name to address it by, a dial or a
// refusal). A drain driver asks again on its own cadence.
func (e *Edge) AskDrainSeen(ctx context.Context, peer, txn, phase string, id uint64) (bool, error) {
	m := e.homes.Load()
	if m == nil || e.box == "" {
		return false, errors.New("ha-drain: this edge has no home map or box name")
	}
	if !haControlField(txn) || !haControlField(peer) || peer == e.box {
		return false, fmt.Errorf("ha-drain: bad transaction %q or peer %q", txn, peer)
	}
	if id == 0 || (phase != DrainPhaseDraining && phase != DrainPhaseDrained) {
		return false, fmt.Errorf("ha-drain: bad phase %q or publication %d", phase, id)
	}
	current, next := m.meshKeys()
	key := signingKey(current, next)
	if len(key) == 0 {
		return false, errors.New("ha-drain: no mesh key to sign with")
	}
	dial, host, err := m.controlTarget(peer, e.certs.Load())
	if errors.Is(err, errNoControlFile) {
		// A box on the verb's list that this fold has not read yet (it
		// published after the last poll, or polls have failed): read the
		// fold once now, as a receiver does for an ask, then try again.
		// Still absent, or unreadable, the ask fails and names the box.
		rctx, rcancel := context.WithTimeout(ctx, haDrainRefreshTimeout)
		rerr := m.refreshHostsNow(rctx)
		rcancel()
		if rerr != nil {
			return false, fmt.Errorf("%w (fold read: %v)", err, rerr)
		}
		dial, host, err = m.controlTarget(peer, e.certs.Load())
	}
	if err != nil {
		return false, err
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return false, fmt.Errorf("ha-drain: nonce: %w", err)
	}
	ask := haDrainAsk{From: e.box, Txn: txn, Phase: phase, ID: id, Nonce: hex.EncodeToString(nonce[:])}
	body, err := json.Marshal(ask)
	if err != nil {
		return false, err
	}
	if len(body) > haControlMaxBody {
		return false, errors.New("ha-drain: ask over the body bound")
	}
	ctx, cancel := context.WithTimeout(ctx, haDrainAskTimeout)
	defer cancel()
	u := url.URL{Scheme: "https", Host: host, Path: HADrainPath}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(haControlTxnHeader, txn)
	req.Header.Set(haControlAuthHeader, signHAControl(key, peer, http.MethodPost, HADrainPath, txn, time.Now(), body))
	resp, err := e.backhaulTransport(dial).RoundTrip(req)
	if err != nil {
		return false, fmt.Errorf("ha-drain: ask %s (%s): %w", peer, dial, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		return false, fmt.Errorf("ha-drain: %s answered %d", peer, resp.StatusCode)
	}
	var ans haDrainAnswer
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&ans); err != nil {
		return false, fmt.Errorf("ha-drain: %s's answer: %w", peer, err)
	}
	// An answer is an acknowledgement only when signed for this ask: an
	// unsigned body, a bad MAC or another ask's answer fails closed.
	current, next = m.meshKeys()
	if ans.Seen == nil || !verifyHADrainAnswer(current, next, peer, ask, *ans.Seen, ans.Sig) {
		return false, fmt.Errorf("ha-drain: %s's answer is not signed for this ask", peer)
	}
	return *ans.Seen, nil
}

// errNoControlFile is a peer with no edges file in this edge's fold.
var errNoControlFile = errors.New("ha-drain: no edges file")

// controlTarget is where a control request to peer goes: its dial address,
// by the same rule a hop uses, and a name to ask for. Every edge serves
// every mirrored certificate (certsync.go), and a group member may publish
// no hosts (§24.1), so the name comes from this box's certificate mirror,
// not from either box's host map: the lowest of peer's own published names
// the mirror holds a usable certificate for, else the lowest exact name the
// mirror holds one for. A host a stale file still lists without a
// certificate is never chosen. TLS verification of that name is the
// transport's as for any hop, and the request's own MAC binds the
// receiving box.
func (m *homeMap) controlTarget(peer string, certs *certMirror) (dial, host string, err error) {
	snap := m.snapshot()
	f, ok := snap.files[edgesPrefix+peer+".json"]
	if !ok || f.Box != peer {
		return "", "", fmt.Errorf("%w for %s", errNoControlFile, peer)
	}
	own, ownKnown := snap.files[edgesPrefix+m.self+".json"]
	ownKnown = ownKnown && own.Box == m.self
	reader := edgesfile.Reader{Box: m.self, Self: own.dialPoint(), SelfKnown: ownKnown, PrivateDial: m.privateDial}
	if dial = reader.Dial(f.dialPoint()); dial == "" {
		return "", "", fmt.Errorf("ha-drain: no dial address for %s", peer)
	}
	if host = certs.controlName(f.Hosts); host == "" {
		return "", "", fmt.Errorf("ha-drain: no mirrored certificate to address %s by", peer)
	}
	return dial, host, nil
}

// controlName is a name m holds a usable certificate for, under either of
// its cache keys: the lowest of prefer's exact names that has one, else the
// lowest exact hostname it holds one for.
// "" when m is nil or holds none.
func (m *certMirror) controlName(prefer map[string]edgesHostView) string {
	if m == nil {
		return ""
	}
	best := ""
	for h := range prefer {
		if h != "" && !strings.Contains(h, "*") && (best == "" || h < best) && m.certificate(h, false) != nil {
			best = h
		}
	}
	if best != "" {
		return best
	}
	// Cache keys are autocert's: "<host>" or "<host>+rsa" (certEntryNames).
	// Each is its hostname, checked through the same lookup a handshake
	// uses, so an RSA-only entry counts.
	for key := range m.snapshot().certs {
		name := strings.TrimSuffix(key, "+rsa")
		if name == "" || strings.Contains(name, "*") || (best != "" && name >= best) || m.certificate(name, false) == nil {
			continue
		}
		best = name
	}
	return best
}
