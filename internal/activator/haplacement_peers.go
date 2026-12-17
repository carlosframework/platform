package activator

import (
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/edge"
)

type placementPeer struct {
	epoch uint64
	until time.Time
	idle  time.Time
}
type placementPeers struct {
	mu   sync.Mutex
	refs map[string]*placementPeer
	seq  uint64
	// refused is the boxes that refused a host's name in the TLS
	// handshake (edge.ForwardNameRefused), until when, keyed by host and
	// box (refusedKey). A refusal excludes that box from that host's
	// placement only: the box answered, and its other hosts are its own.
	refused map[string]time.Time
}

// refusedLimit bounds placementPeers.refused.
const refusedLimit = holderCacheMax

func refusedKey(host, ref string) string { return host + "\x00" + ref }

// noteNameRefused excludes ref from host's placement for holderSuspectTTL.
// At the bound, expired exclusions are reclaimed first; a live one is never
// evicted for a new one, which is then not admitted.
func (p *placementPeers) noteNameRefused(host, ref string, now time.Time) {
	if host == "" || ref == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.refused == nil {
		p.refused = map[string]time.Time{}
	}
	key := refusedKey(host, ref)
	if _, ok := p.refused[key]; !ok && len(p.refused) >= refusedLimit {
		for k, until := range p.refused {
			if !now.Before(until) {
				delete(p.refused, k)
			}
		}
		if len(p.refused) >= refusedLimit {
			return
		}
	}
	p.refused[key] = now.Add(holderSuspectTTL)
}

// clearNameRefused ends host's exclusion of ref: ref has served host.
func (p *placementPeers) clearNameRefused(host, ref string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.refused, refusedKey(host, ref))
}

func (p *placementPeers) reclaim(now time.Time) {
	for ref, e := range p.refs {
		if !now.Before(e.until) && !now.Before(e.idle) {
			delete(p.refs, ref)
		}
	}
}
func (p *placementPeers) snapshot(now time.Time) PlacementPeerView {
	p.mu.Lock()
	defer p.mu.Unlock()
	// Scan only when full; expired suspicion is also ignored below.
	if len(p.refs) >= holderCacheMax {
		p.reclaim(now)
	}
	v := PlacementPeerView{Suspect: map[string]bool{}, Saturated: len(p.refs) >= holderCacheMax}
	for ref, e := range p.refs {
		if now.Before(e.until) {
			v.Suspect[ref] = true
		}
	}
	return v
}

// snapshotForLocked copies only candidates this decision can use. Cold requests
// do not scan the entire tracked-reference set unless reclamation is needed.
// A box that refused host's name (noteNameRefused) is suspect for host's
// decision alone.
func (p *placementPeers) snapshotForLocked(now time.Time, host string, candidates []boxchoice.Candidate) PlacementPeerView {
	if len(p.refs) >= holderCacheMax {
		p.reclaim(now)
	}
	v := PlacementPeerView{Suspect: map[string]bool{}, Saturated: len(p.refs) >= holderCacheMax}
	for _, c := range candidates {
		if e := p.refs[c.BoxID]; e != nil && now.Before(e.until) {
			v.Suspect[c.BoxID] = true
		}
		if until, ok := p.refused[refusedKey(host, c.BoxID)]; ok && now.Before(until) {
			v.Suspect[c.BoxID] = true
		}
	}
	return v
}

func (p *placementPeers) begin(ref string, now time.Time) (uint64, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.beginLocked(ref, now)
}

func (p *placementPeers) beginLocked(ref string, now time.Time) (uint64, bool) {
	if e := p.refs[ref]; e != nil {
		if now.Before(e.until) {
			return 0, false
		}
		e.idle = now.Add(holderNegativeTTL)
		return e.epoch, true
	}
	if len(p.refs) >= holderCacheMax {
		p.reclaim(now)
	}
	if len(p.refs) >= holderCacheMax {
		return 0, false
	}
	if p.refs == nil {
		p.refs = map[string]*placementPeer{}
	}
	p.seq++
	p.refs[ref] = &placementPeer{epoch: p.seq, idle: now.Add(holderNegativeTTL)}
	return p.seq, true
}

// note is the sole classifier for reference-level wake failures (N-HA12).
func (p *placementPeers) note(res edge.ForwardResult, now time.Time) {
	if res.Outcome == edge.ForwardCanceled || res.Outcome == edge.ForwardNameRefused {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	e := p.refs[res.Ref]
	if e == nil || res.PeerGen == 0 || e.epoch != res.PeerGen {
		return
	}
	named := res.Holder != "" && res.Holder != holderNone
	success := res.Outcome == edge.ForwardDone && (res.Status == 101 || res.Status >= 200 && res.Status < 400) && res.Holder != holderNone
	failure := res.Kind != edge.Holder && (res.Holder == holderNone || res.Outcome != edge.ForwardDone || res.Status == 0 || res.Status == 502 || res.Status == 503)
	if named || success {
		e.until = time.Time{}
	} else if failure {
		e.until = now.Add(holderSuspectTTL)
	} else {
		return
	}
	p.seq++
	e.epoch = p.seq
	e.idle = now.Add(holderNegativeTTL)
}

// A true holder is still routed while a placement hint is suspect. Its answer
// can clear that reference's suspicion without replacing lease authority.
func (p *placementPeers) holderToken(ref string, now time.Time) (uint64, bool) {
	p.mu.Lock()
	if e := p.refs[ref]; e != nil {
		token := e.epoch
		p.mu.Unlock()
		return token, true
	}
	p.mu.Unlock()
	return p.begin(ref, now)
}
