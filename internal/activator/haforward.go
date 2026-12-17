package activator

import (
	"context"
	"errors"
	"log"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
)

// Region HA forwarding, the activator's half (region HA P1b-2; spec
// 2026-10-26 §6.2, §6.6). The edge asks ForwardTarget, for a visitor's
// request for a born-HA host, which box to send it to, and tells
// NoteForward how the forward went. The answer comes from the holder cache
// (hacache.go), or on a miss from one read of the host's lock.json. A
// forwarded request this box cannot serve is answered with
// X-Carlos-Holder, so the forwarding box can follow the lease
// (answerForwarded).
//
// True holder entries retain P1b-2 behavior. A named box
// that is out of view, answers "none", or answers 503 without naming
// anyone is dropped at once, and the request is served here or retried
// against a fresh read; one that is unreachable is suspect for 10 s, and
// one shared re-read can discover a release within that window. A box
// that stops holding the host without any of those answers it itself, as
// a verified hop it can wake for. The hour's lifetime bounds the rest.

var _ edge.HAForwarder = (*Service)(nil)

// holderHeader is edge's: the holder's diagnostic on an answer to a
// forwarded request, the box that holds the lease or "none".
const holderHeader = "X-Carlos-Holder"

// holderNone is the header's value for a refusal that names no holder.
const holderNone = "none"

// forwardedHop is edge.HopVerified: whether r arrived as a proven hop from
// another box. A var only so a test can make a request one.
var forwardedHop = edge.HopVerified

// forwardLearned is edge.ForwardToLearnedHolder, forwardToLearnedHolder's
// hand-off. A var only so a test can see the call.
var forwardLearned = edge.ForwardToLearnedHolder

// readHolderLock is lease.ReadLock, the miss's one lock read. A var only so
// a test can hold the read open.
var readHolderLock = lease.ReadLock

// holderLockReader is the backend's half of a miss: where rt's lock is,
// and who this box is. The exec backend has it; a backend without it
// forwards nothing.
type holderLockReader interface {
	readHolderView(ctx context.Context, rt registry.Route) (hafresh.View, error)
	self() hafresh.Self
}

func (b *ExecBackend) readHolderView(ctx context.Context, rt registry.Route) (hafresh.View, error) {
	return readHolderLock(ctx, b.Cfg.Bucket, b.Cfg.hibernatePrefix(rt.Host), b.Cfg.Region)
}

// holderReaderFor is the backend that reads rt's holder, nil for none. The
// agent's backend is a SplitBackend (host/agent.go): rt goes to the half
// that serves it, as every other call does, and the unit half (which never
// wakes a born-HA host) reads nothing.
func holderReaderFor(b Backend, rt registry.Route) holderLockReader {
	switch b := b.(type) {
	case *SplitBackend:
		return holderReaderFor(b.pick(rt), rt)
	case holderLockReader:
		return b
	}
	return nil
}

// boxSelfRef is this box's reference as its HA leases name it: the exec
// backend's identity, through a SplitBackend too. ok is false for a
// backend that takes no HA lease.
func boxSelfRef(b Backend) (string, bool) {
	switch b := b.(type) {
	case *SplitBackend:
		return boxSelfRef(b.Exec)
	case holderLockReader:
		return b.self().Ref, true
	}
	return "", false
}

// holderReadTimeout bounds holder discovery's one lock read, headers and
// body: a store that takes the connection and stalls holds no request, nor
// any request queued on the read, past it. The read then answers "serve
// here" and caches nothing.
const holderReadTimeout = 2 * time.Second

// holderReadErrLogged is when a failed lock read was last logged (unix
// nanos): at most one line a minute for the box, since every request of
// a host whose read fails reads again.
var holderReadErrLogged atomic.Int64

// ForwardTarget says what to do with rt's request: forward it to the box
// that holds the host, refuse it while that box is suspect, or serve it
// here. Always here for a host that is not born HA, or that is awake or
// waking here (begin's own first look, a live entry). Otherwise the cache
// answers; a miss reads the lock once, however many requests miss
// together, and an unexpired HA lease of another box sets the entry,
// anything else the negative one. A read that fails caches nothing.
func (a *Service) ForwardTarget(ctx context.Context, rt registry.Route, snapshot func() boxchoice.WakeSnapshot) edge.ForwardDecision {
	d, _ := a.forwardTarget(ctx, rt, snapshot, false)
	return d
}

// ForwardTargetFromMemory is ForwardTarget without the lock read, for a
// request on the edge-held streams path (spec 2026-10-28 §2, §4): ok is
// false when the answer would need a read (no live holder-cache entry),
// and nothing is read or waited on.
func (a *Service) ForwardTargetFromMemory(rt registry.Route, snapshot func() boxchoice.WakeSnapshot) (edge.ForwardDecision, bool) {
	return a.forwardTarget(context.Background(), rt, snapshot, true)
}

var _ edge.HAForwarderFromMemory = (*Service)(nil)

// forwardTarget is ForwardTarget; with memoryOnly, a holder-cache miss
// answers ok false instead of reading the lock.
func (a *Service) forwardTarget(ctx context.Context, rt registry.Route, snapshot func() boxchoice.WakeSnapshot, memoryOnly bool) (edge.ForwardDecision, bool) {
	eligible := a.LocalEligible(rt)
	a.mu.Lock()
	refusal := a.haLeaseRefusalLocked(rt)
	e := a.entries[rt.Host]
	here := eligible && a.servesHereLocked(e, rt)
	waking := here && e.state == actWaking
	// Health can fail between the first check and the shortcut's own read.
	if !here && refusal == nil {
		refusal = a.haLeaseRefusalLocked(rt)
	}
	l := a.haLoss.hosts[rt.Host]
	foreign := l != nil && l.foreign
	a.mu.Unlock()
	if refusal != nil {
		a.retryHALostHost(rt)
		if foreign {
			if resolved, ok := a.holders.peek(rt.Host); ok && resolved.Ref != "" && !resolved.Refuse {
				token, _ := a.peers.holderToken(resolved.Ref, a.holders.clock())
				return edge.ForwardDecision{Ref: resolved.Ref, Gen: resolved.Gen, PeerGen: token}, true
			}
		}
		return edge.ForwardDecision{Unavailable: true}, true
	}
	if !rt.HA {
		return edge.ForwardDecision{Unavailable: !eligible}, true
	}
	r := holderReaderFor(a.backend, rt)
	if r == nil {
		return edge.ForwardDecision{Unavailable: !eligible}, true
	}
	if here {
		// Joining a wake under way: that wake can still meet another
		// box's lease (#1815).
		return edge.ForwardDecision{Wakes: waking}, true
	}
	var resolved holderResolution
	if memoryOnly {
		var hit bool
		if resolved, hit = a.holders.peek(rt.Host); !hit {
			return edge.ForwardDecision{}, false
		}
	} else {
		resolved = a.holders.resolve(ctx, rt.Host, a.holderReadFor(ctx, rt, r))
		failed := resolved.Refuse || resolved.Ref != "" && a.holders.failed.recent(resolved.Ref, time.Now())
		if failed && a.deadHolderServedHere(rt, r, resolved.View, snapshot) {
			// #1765: served here, so the local wake's acquire runs the
			// `fast` row that takes a terminated holder's lock.
			return edge.ForwardDecision{Wakes: true}, true
		}
	}
	return a.decideForward(rt, r, resolved, snapshot), true
}

// servesHereLocked is whether e, rt's entry, serves rt here now: the same
// route, healthy, not fenced, and waking or awake with its process
// running. a.mu is held.
func (a *Service) servesHereLocked(e *actEntry, rt registry.Route) bool {
	return samePoolRoute(e, rt) && !e.retired && !e.probeHeld && e.err == nil && a.fences[rt.Host] == 0 && !a.shuttingDown && (e.state == actWaking || (e.state == actAwake && e.proc != nil && !e.proc.Exited() && servingError(e) == nil))
}

// liveHolderProof is the termination confirmer as the forward path asks
// it (#1765): termfence.Confirmer's Cached and Refresh, which never make a
// request wait on EC2 and never run its OnConfirmed.
type liveHolderProof interface {
	Cached(iid string) (terminated, known bool)
	Refresh(iid string)
}

// liveTakeoverProver is the backend's half of deadHolderServedHere: the
// exec backend has it; any other backend proves nothing.
type liveTakeoverProver interface {
	liveHolderTerminated(v hafresh.View) bool
}

// deadHolderServedHere is whether a request for a holder that failed a
// forward (#1765) is served here instead: refused while the holder is
// suspect, or, once the suspect window has passed and a re-read named the
// same holder again, forwarded back to it. Without this, every box keeps
// forwarding to a crashed holder until its lease expires, and the `fast`
// row that takes a terminated holder's lock never runs. It is served here
// when this box would place a wake on itself (it serves rt's pool, is not
// draining, and its own edges file does not deny it), and v, the lock the
// cache last read, is a generations lock whose holder this box's `fast`
// acquire would take now (liveHolderTerminated). No store request; EC2 is
// asked only in the background (Refresh), while a holder is failing.
func (a *Service) deadHolderServedHere(rt registry.Route, r holderLockReader, v *hafresh.View, snapshot func() boxchoice.WakeSnapshot) bool {
	if v == nil || !a.LocalEligible(rt) || a.IsDraining() {
		return false
	}
	p, ok := r.(liveTakeoverProver)
	if !ok || !p.liveHolderTerminated(*v) {
		return false
	}
	if snapshot != nil {
		if s := snapshot(); s.Enabled && s.LocalDenied {
			return false
		}
	}
	return true
}

// liveHolderTerminated is the `fast` row's question about v before the
// acquire asks it (hafresh.DecideAcquire): this box takes generations
// locks under `fast`, v is another box's unreleased generations lock, and
// the confirmer has that box's instance cached as terminated. With
// nothing cached it starts a describe in the background and answers
// false. The acquire asks again, from a fresh read of the lock, and
// decides.
func (b *ExecBackend) liveHolderTerminated(v hafresh.View) bool {
	if b.LiveHolderProof == nil {
		return false
	}
	if _, fast := generationsEligible(haGetenv); !fast {
		return false
	}
	if v.Absent || v.Lock.Release != nil || !v.Generations() {
		return false
	}
	o, ok := hafresh.ParseOwner(v.Lock.Owner)
	if !ok || !o.HA || o.IID == "" || o.IID == b.self().IID {
		return false
	}
	gone, known := b.LiveHolderProof.Cached(o.IID)
	if !known {
		b.LiveHolderProof.Refresh(o.IID)
	}
	return gone
}

// unreachableHolders is when each holder ref last failed a forward
// (ForwardUnreachable), until a forward to it is answered or
// lease.LeaseTTL has passed: past that, its lease would have expired
// anyway. It only lets deadHolderServedHere ask about a holder the
// holder cache names again after its suspect window (#1765). Refs are
// boxes, so it stays small; it is bounded all the same.
type unreachableHolders struct {
	mu  sync.Mutex
	at  map[string]time.Time
	ttl time.Duration // lease.LeaseTTL when zero
}

func (u *unreachableHolders) life() time.Duration {
	if u.ttl > 0 {
		return u.ttl
	}
	return lease.LeaseTTL
}

func (u *unreachableHolders) mark(ref string, now time.Time) {
	if ref == "" {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.at == nil {
		u.at = map[string]time.Time{}
	}
	if len(u.at) >= holderCacheMax {
		for r, t := range u.at {
			if now.Sub(t) >= u.life() {
				delete(u.at, r)
			}
		}
		if len(u.at) >= holderCacheMax {
			return
		}
	}
	u.at[ref] = now
}

func (u *unreachableHolders) clear(ref string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	delete(u.at, ref)
}

func (u *unreachableHolders) recent(ref string, now time.Time) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	t, ok := u.at[ref]
	return ok && now.Sub(t) < u.life()
}

// holderReadFor is resolve's read of rt's lock through r.
func (a *Service) holderReadFor(ctx context.Context, rt registry.Route, r holderLockReader) func() holderRead {
	return func() holderRead {
		// The read is every queued caller's, not only this one's: detached
		// from this request's cancellation, so one visitor hanging up does
		// not fail the rest, and bounded on its own.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), holderReadTimeout)
		defer cancel()
		v, err := r.readHolderView(rctx, rt)
		if err != nil {
			now := time.Now()
			if last := holderReadErrLogged.Load(); now.UnixNano()-last >= int64(time.Minute) && holderReadErrLogged.CompareAndSwap(last, now.UnixNano()) {
				log.Printf("activator: %s: reading the holder: %v; serving here", rt.Host, err)
			}
			return holderRead{Err: err}
		}
		return holderRead{Ref: otherHolder(v, r.self(), a.holders.clock()), View: &v}
	}
}

// decideForward turns a holder resolution into the edge's decision.
func (a *Service) decideForward(rt registry.Route, r holderLockReader, resolved holderResolution, snapshot func() boxchoice.WakeSnapshot) edge.ForwardDecision {
	if resolved.Refuse {
		return edge.ForwardDecision{Refuse: true}
	}
	if resolved.Ref != "" {
		token, _ := a.peers.holderToken(resolved.Ref, a.holders.clock())
		return edge.ForwardDecision{Ref: resolved.Ref, Gen: resolved.Gen, PeerGen: token}
	}
	var s boxchoice.WakeSnapshot
	if snapshot != nil {
		s = snapshot()
	}
	// A draining box places nothing on itself (§25.4 step 1), from the
	// moment it starts, before its own published file folds back here:
	// the same local denial that file's draining field gives.
	s.LocalDenied = s.LocalDenied || a.IsDraining()
	now := a.holders.clock()
	// Decide and reserve against the same peer state. A concurrent failure
	// cannot turn a selected peer suspect between the rule and admission.
	a.peers.mu.Lock()
	pv := a.peers.snapshotForLocked(now, rt.Host, s.Serving)
	local := a.LocalEligible(rt)
	if resolved.View != nil && resolved.View.Generations() {
		// #1767: a box that takes no generations lock (a fixed box, or
		// the switch off) places a generations host elsewhere, as a box
		// outside the pool does.
		eligible, _ := generationsEligible(haGetenv)
		local = local && eligible
	}
	d := DecidePlacement(rt, r.self(), resolved.View, s, local, pv, now)
	var token uint64
	if (d.Kind == Recovery || d.Kind == Place) && d.Ref != s.Self {
		token, _ = a.peers.beginLocked(d.Ref, now)
	}
	a.peers.mu.Unlock()
	if d.Kind == Refuse {
		a.observePlacement(rt.Host, d, s, resolved.View, now)
		return edge.ForwardDecision{Unavailable: true}
	}
	if d.Kind == Base || d.Ref == s.Self {
		a.observePlacement(rt.Host, d, s, resolved.View, now)
		return edge.ForwardDecision{Wakes: true}
	}
	kind := edge.Placement
	if d.Kind == Recovery {
		kind = edge.Recovery
	}
	gen := a.holders.placement(rt.Host, d.Ref, kind, resolved.Gen)
	if gen == 0 {
		// A concurrent observation or acquire won. This loser may return
		// 503 when local service is denied; log that final rule decision.
		fallback := DecidePlacement(rt, r.self(), nil, s, local, pv, now)
		a.observePlacement(rt.Host, fallback, s, nil, now)
		return edge.ForwardDecision{Unavailable: fallback.Kind == Refuse, Wakes: fallback.Kind != Refuse}
	}
	a.observePlacement(rt.Host, d, s, resolved.View, now)
	return edge.ForwardDecision{Ref: d.Ref, Kind: kind, Gen: gen, PeerGen: token}
}

// otherHolder is the box v names as holding the host, when that is an
// unexpired HA lease of a box other than self: "" for an absent lock, a
// release marker, an expired lease, a lock that is not in the HA box
// format, or this box's own.
func otherHolder(v hafresh.View, self hafresh.Self, now time.Time) string {
	if v.Absent || v.Lock.Release != nil || now.After(v.Lock.ExpiresAt) {
		return ""
	}
	o, ok := hafresh.ParseOwner(v.Lock.Owner)
	if !ok || !o.HA || o.Ref == "" || o.Ref == self.Ref || (self.IID != "" && o.IID == self.IID) {
		return ""
	}
	return o.Ref
}

// NoteForward follows a forward's outcome for host: a named box out of
// view, an answer of "none", and a 503 that names nobody drop the entry; an
// answer naming a box sets it, unless the box is this one, which drops it
// (this box is never forwarded to). An unreachable or silent holder
// is suspect for holderSuspectTTL, unless the forward's generation is
// older than the entry's; any other answer from a box clears a suspect
// entry: that box is the holder.
func (a *Service) NoteForward(host string, res edge.ForwardResult) {
	if res.Outcome == edge.ForwardCanceled {
		return
	}
	if res.Outcome == edge.ForwardNameRefused {
		a.noteNameRefused(host, res)
		return
	}
	if res.Outcome == edge.ForwardDone && res.Ref != "" && (res.Status == 101 || res.Status >= 200 && res.Status < 400) {
		// The box served host: any exclusion of it from host's placement
		// is over.
		a.peers.clearNameRefused(host, res.Ref)
	}
	// §25.5 "Silence": a held hop is silent by design, so silence from a
	// box in the drain state costs no lock re-read and no placement
	// suspicion. Every other outcome from it, and silence from any other
	// box, goes on as before.
	if res.Outcome == edge.ForwardSilent && a.peerDraining(res.Ref) {
		return
	}
	switch {
	case res.Kind == edge.Holder && res.Outcome == edge.ForwardUnreachable:
		a.holders.failed.mark(res.Ref, time.Now())
	case res.Outcome == edge.ForwardDone && res.Status != 0:
		a.holders.failed.clear(res.Ref)
	}
	self, _ := boxSelfRef(a.backend)
	accepted := false
	note := func() {
		peerResult := res
		if res.Kind == edge.Holder && (res.Outcome == edge.ForwardUnreachable || res.Outcome == edge.ForwardSilent) {
			// N-HA15: a release found by the suspect re-read must not send
			// placement back to this failed box. Reuse N-HA12's classifier.
			peerResult.Kind = edge.Placement
			peerResult.Outcome = edge.ForwardUnreachable
		}
		a.peers.note(peerResult, a.holders.clock())
		accepted = true
	}
	if res.Kind != edge.Holder {
		// Local ownership supersedes routing advice, even after its cache
		// entry was dropped. Keep this check and the note under the service
		// mutex so a new wake cannot enter between them.
		a.mu.Lock()
		entry := a.entries[host]
		var rt registry.Route
		if entry != nil {
			rt = entry.route
		}
		a.mu.Unlock()
		eligible := entry != nil && a.LocalEligible(rt)
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.entries[host] == entry && (!eligible || entry == nil) {
			a.holders.hintResult(host, self, res, note)
		}
		return
	}
	a.holders.holderResult(host, self, res, note)
	if accepted && res.Outcome == edge.ForwardUnreachable && a.OnDepartureSuspect != nil {
		a.OnDepartureSuspect(res.Ref)
	}
}

// answerForwarded is the holder diagnostic on the refusal err of a
// forwarded request (a verified hop) on an HA route; it reports whether it
// wrote the whole answer. A held lease is 503, Retry-After: 1 and the
// holder's ref, whoever holds it (this box's own previous process
// included), so the forwarding box follows the lease. Any other refusal
// gets X-Carlos-Holder: none, so the forwarding box stops forwarding, and
// the caller writes today's answer under it. A cancelled request, a legacy
// route and a request that was not forwarded are left as they are.
func (a *Service) answerForwarded(w http.ResponseWriter, r *http.Request, rt registry.Route, err error) bool {
	if !forwardedHA(r, rt, err) {
		return false
	}
	var held *errLeaseHeld
	if errors.As(err, &held) {
		if o, ok := hafresh.ParseOwner(held.holder); ok && o.Ref != "" {
			w.Header().Set(holderHeader, o.Ref)
			edge.MarkAnswered(r)
			edge.Unavailable(w, "forwarded-waking-elsewhere", "instance is waking elsewhere; retry shortly", 1)
			return true
		}
	}
	w.Header().Set(holderHeader, holderNone)
	return false
}

// noteNoHolder is answerForwarded for a refusal that never names a holder
// (a sidecar request's: asleep, or fenced): X-Carlos-Holder: none on a
// forwarded HA request, and the caller's answer as today.
func noteNoHolder(w http.ResponseWriter, r *http.Request, rt registry.Route, err error) {
	if forwardedHA(r, rt, err) {
		w.Header().Set(holderHeader, holderNone)
	}
}

// forwardedHA is whether the refusal err of r is owed the holder
// diagnostic: r is a verified hop for an HA route, and was not cancelled.
func forwardedHA(r *http.Request, rt registry.Route, err error) bool {
	return rt.HA && forwardedHop(r) && !errors.Is(err, context.Canceled)
}

// LocalEligible reads the configured pool boundary, independently of peer evidence.
func (a *Service) LocalEligible(rt registry.Route) bool {
	if !rt.HA && !rt.Provisioned {
		return true
	}
	if gate, ok := a.backend.(interface{ poolEligible(registry.Route) bool }); ok {
		return gate.poolEligible(rt)
	}
	return true
}

const reasonRouteIdentityChanged = "ha_route_identity_changed"

func samePoolRoute(e *actEntry, rt registry.Route) bool {
	return e != nil && e.route.Host == rt.Host && e.route.Account == rt.Account && e.route.App == rt.App && e.route.Pool == rt.Pool && e.route.Region == rt.Region && e.route.Incarnation == rt.Incarnation && e.route.ServingSeq == rt.ServingSeq
}

// otherHolderRetryAfter is the Retry-After, in seconds, of a wake refused
// because another box holds the host's HA lease (#1763): the edge's usual
// answer while a holder is reached.
const otherHolderRetryAfter = 10

// otherHAHolder is the box holder, a held lease's owner, names when it is
// another box's HA lease on rt, an HA route: not this box's (a previous
// agent process here, by ref or by instance id, as otherHolder decides),
// and not a lease in any other format.
func (a *Service) otherHAHolder(rt registry.Route, holder string) (string, bool) {
	o, ok := hafresh.ParseOwner(holder)
	if !rt.HA || !ok || !o.HA || o.Ref == "" {
		return "", false
	}
	r := holderReaderFor(a.backend, rt)
	if r == nil {
		return "", false
	}
	self := r.self()
	if o.Ref == self.Ref || (self.IID != "" && o.IID == self.IID) {
		return "", false
	}
	return o.Ref, true
}

// learnLeaseHolder is a wake refused by held, a lease another box holds
// on rt (#1763): that box holds the host now, so the holder cache names
// it and the next request is forwarded there, not woken here again. Not
// for a holder that failed a forward (a dead holder this box could not
// take over: its suspect entry and the lock view it carries stand) or one
// that published drained. Only the holder this host's own entry already
// names counts as failed here: a lease another box won supersedes it,
// whatever that box did for other hosts (round 3). It reports whether held
// was another box's.
func (a *Service) learnLeaseHolder(rt registry.Route, held *errLeaseHeld) bool {
	ref, ok := a.otherHAHolder(rt, held.holder)
	if !ok {
		return false
	}
	cached, _, _ := a.holders.get(rt.Host)
	if (cached == ref && a.holders.failed.recent(ref, time.Now())) || a.holders.isDrained(ref) {
		log.Printf("activator: LEASE HELD for %s by box %s, which is not reachable; refusing to wake", rt.Host, ref)
		return true
	}
	if !a.holders.set(rt.Host, ref) {
		log.Printf("activator: LEASE HELD for %s by box %s, which has drained; refusing to wake", rt.Host, ref)
		return true
	}
	held.learned = ref
	log.Printf("activator: LEASE HELD for %s by box %s; forwarding its requests there", rt.Host, ref)
	return true
}

// beginAfterLearned is serve's second look at a begin error err (#1815).
// A wake that met the lease of a live box which learnLeaseHolder made the
// holder cache name hands its request to that box itself, instead of
// answering 503 and leaving only the requests after it to be forwarded.
// Every waiter coalesced on the refused wake carries the same error, so
// each hands itself over, once.
//
// The holder is checked again from memory only (learnedHolder): the entry
// this wake installed, still naming that box, not suspect and not drained.
// No lock is read, and a new wake of the host since does not hide it. The
// edge forwards the request as it arrived (edge.ForwardToLearnedHolder).
//
// answered is true when the edge wrote the answer. When the holder handed
// the request back to this box (a handover answer naming it, §25.5), it is
// served here: local eligibility and the lease-loss latch are checked
// again and begin runs once more, and release and err are that begin's.
// The request has had its forward (I4), so whatever this begin answers is
// final. Otherwise err comes back unchanged for today's answer. Never for a
// verified hop (answerForwarded's diagnostic stands), and never for a
// holder this box refused to learn.
func (a *Service) beginAfterLearned(w http.ResponseWriter, r *http.Request, rt registry.Route, stamp bool, err error) (release func(), answered bool, _ error) {
	var held *errLeaseHeld
	if !rt.HA || forwardedHop(r) || !errors.As(err, &held) || held.learned == "" {
		return nil, false, err
	}
	gen, ok := a.holders.learnedHolder(rt.Host, held.learned)
	if !ok {
		// The entry went. When this box has taken the host itself since (a
		// handover's take succeeded here, and its acquire dropped the
		// entry), a waiter released late is served here; otherwise today's
		// answer.
		a.mu.Lock()
		here := a.servesHereLocked(a.entries[rt.Host], rt)
		a.mu.Unlock()
		if !here {
			return nil, false, err
		}
		return a.beginOnceMore(r, rt, stamp)
	}
	token, _ := a.peers.holderToken(held.learned, a.holders.clock())
	switch forwardLearned(w, r, rt, edge.ForwardDecision{Ref: held.learned, Gen: gen, PeerGen: token}) {
	case edge.LearnedAnswered:
		return nil, true, nil
	case edge.LearnedServeHere:
		return a.beginOnceMore(r, rt, stamp)
	}
	return nil, false, err
}

// beginOnceMore is the one more begin beginAfterLearned allows a request
// it serves here, after local eligibility (a box that no longer serves the
// pool answers as the front door does for it: HA-unavailable) and the
// lease-loss latch are checked again. Whatever it answers is final: the
// request is never handed over again (I4).
func (a *Service) beginOnceMore(r *http.Request, rt registry.Route, stamp bool) (func(), bool, error) {
	if !a.LocalEligible(rt) {
		return nil, false, &errLeaseRefused{reason: hafresh.ReasonPoolIneligible}
	}
	a.mu.Lock()
	refusal := a.haLeaseRefusalLocked(rt)
	a.mu.Unlock()
	if refusal != nil {
		a.retryHALostHost(rt)
		return nil, false, refusal
	}
	release, err := a.begin(r.Context(), rt, stamp, r)
	return release, false, err
}

// leaseHeldRetryAfter is the Retry-After, in seconds, of a wake refused by
// held: the lease's remaining time, or at most otherHolderRetryAfter for
// another box's HA lease, which is renewed while that box lives, so its
// remaining time says nothing about when to come back (#1763).
func (a *Service) leaseHeldRetryAfter(rt registry.Route, held *errLeaseHeld) int {
	retry := int(held.retryAfter/time.Second) + 1
	if _, ok := a.otherHAHolder(rt, held.holder); ok && retry > otherHolderRetryAfter {
		retry = otherHolderRetryAfter
	}
	return retry
}

// noteNameRefused follows a box that refused host's name in the TLS
// handshake (edge.ForwardNameRefused). The box answered, so nothing is
// marked against it: not holders.failed, not its placement peer, and no
// departure check. What is marked is host's alone: the box is left out of
// host's placement for holderSuspectTTL, and a holder that refused is
// suspect for host as an unreachable one is (holderResult), so host's
// lock is read again before it is forwarded there.
//
// Only a refusal about host's entry as it stands counts
// (holderCache.nameRefusalCurrent): one a newer answer has superseded is
// dropped, as a superseded failure is.
func (a *Service) noteNameRefused(host string, res edge.ForwardResult) {
	gen, ok := a.holders.nameRefusalCurrent(host, res)
	if !ok {
		return
	}
	a.peers.noteNameRefused(host, res.Ref, a.holders.clock())
	if res.Kind != edge.Holder {
		return
	}
	self, _ := boxSelfRef(a.backend)
	hostOnly := res
	hostOnly.Outcome = edge.ForwardUnreachable
	hostOnly.Gen = gen
	a.holders.holderResult(host, self, hostOnly, func() {})
}
