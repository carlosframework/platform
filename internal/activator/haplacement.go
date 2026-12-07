package activator

import (
	"log"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

type PlacementKind uint8

const (
	Base PlacementKind = iota
	Recovery
	Place
	Refuse
)

func (k PlacementKind) String() string {
	switch k {
	case Base:
		return "Base"
	case Recovery:
		return "Recovery"
	case Place:
		return "Place"
	case Refuse:
		return "Refuse"
	}
	return "unknown"
}

type PlacementDecision struct {
	Kind         PlacementKind
	Ref          string
	OverCapacity bool
	Reason       string
}
type PlacementPeerView struct {
	Suspect   map[string]bool
	Saturated bool
}

// DecidePlacement supplies routing advice only. The selected box still acquires
// through AcquireHA, including its emptiness and termination proofs.
func DecidePlacement(rt registry.Route, self hafresh.Self, view *hafresh.View, s boxchoice.WakeSnapshot, localEligible bool, peers PlacementPeerView, now time.Time) PlacementDecision {
	base := func(reason string) PlacementDecision {
		if !localEligible || (s.Enabled && s.LocalDenied) {
			return PlacementDecision{Kind: Refuse, Reason: reason}
		}
		return PlacementDecision{Reason: reason}
	}
	if !s.Enabled {
		return base("base-switch-off")
	}
	if view == nil {
		return base("base-no-observation")
	}
	// #1767: a generations lock is never placed on a box that says it
	// takes none (Option A); it would refuse it at the acquire.
	generations := view != nil && view.Generations()
	clean := ""
	recoveryReceiver := false
	if !view.Absent {
		if m := view.Lock.Release; m != nil {
			if !view.HAOn() || m.V != 1 || m.Box == "" {
				return base("base-invalid-marker")
			}
			if m.Clean {
				clean = m.Box
			}
		} else {
			owner, ok := hafresh.ParseOwner(view.Lock.Owner)
			if !ok || !owner.HA {
				return base("base-unknown-owner")
			}
			if localEligible && (owner.Ref == self.Ref || (self.IID != "" && owner.IID == self.IID)) {
				return base("base-self-owner")
			}
			if !now.After(view.Lock.ExpiresAt) {
				return base("base-held-owner")
			}
			if localEligible && peers.Suspect[owner.Ref] {
				return base("peer-suspect")
			}
			if !peers.Saturated && s.Usable && !peers.Suspect[owner.Ref] {
				for _, c := range s.Serving {
					if c.BoxID == owner.Ref && (localEligible || c.BoxID != s.Self) && !(generations && c.RefusesGenerationsLock) && boxchoice.HeadroomFresh(c.Generation, now) {
						return PlacementDecision{Kind: Recovery, Ref: owner.Ref, Reason: "owner-recovery"}
					}
				}
			}
			if localEligible {
				return base("base-owner-outside-view")
			}
			// The receiver still needs expiry and the existing termination proof.
			recoveryReceiver = true
		}
	}
	if !s.Usable || s.Self == "" {
		return base("base-no-snapshot")
	}
	if peers.Saturated {
		return base("base-peer-capacity")
	}
	filtered := s
	filtered.Serving = nil
	excluded := false
	for _, c := range s.Serving {
		if generations && c.RefusesGenerationsLock {
			continue
		}
		if peers.Suspect[c.BoxID] {
			excluded = true
			continue
		}
		if (!localEligible || s.LocalDenied) && c.BoxID == s.Self {
			continue
		}
		filtered.Serving = append(filtered.Serving, c)
	}
	choice, ok := boxchoice.ChooseColdWake(rt.Host, release.RouteAccount(rt)+"/"+rt.App, clean, filtered, now)
	if !ok {
		if excluded {
			return base("peer-suspect")
		}
		return base("base-no-snapshot")
	}
	reason := "roomiest"
	if choice.Ref == clean {
		reason = "clean-releaser"
	}
	if choice.OverCapacity {
		reason = "over-capacity"
	}
	kind := Place
	if recoveryReceiver {
		kind = Recovery
		reason = "expired-owner-receiver"
	}
	return PlacementDecision{Kind: kind, Ref: choice.Ref, OverCapacity: choice.OverCapacity, Reason: reason}
}

type placementDiagnostics struct {
	mu      sync.Mutex
	hosts   map[string]time.Time
	regions map[string]time.Time
}

// observe bounds decision logs and page throttles independently of lock reads.
func (a *Service) observePlacement(host string, d PlacementDecision, s boxchoice.WakeSnapshot, view *hafresh.View, now time.Time) {
	p := &a.placementLog
	p.mu.Lock()
	if p.hosts == nil {
		p.hosts = map[string]time.Time{}
	}
	last, seen := p.hosts[host]
	write := !seen || now.Sub(last) >= time.Minute
	if write {
		if len(p.hosts) >= holderCacheMax {
			for h, at := range p.hosts {
				if now.Sub(at) >= time.Minute {
					delete(p.hosts, h)
				}
			}
		}
		if len(p.hosts) < holderCacheMax || seen {
			p.hosts[host] = now
		} else {
			write = false
		}
	}
	page := false
	if d.OverCapacity && a.OnHAOverCapacity != nil {
		if p.regions == nil {
			p.regions = map[string]time.Time{}
		}
		at, ok := p.regions[s.Region]
		if !ok || now.Sub(at) >= time.Hour {
			if len(p.regions) >= holderCacheMax {
				for r, t := range p.regions {
					if now.Sub(t) >= time.Hour {
						delete(p.regions, r)
					}
				}
			}
			if len(p.regions) < holderCacheMax || ok {
				p.regions[s.Region] = now
				page = true
			}
		}
	}
	p.mu.Unlock()
	if write {
		var gen int64
		if view != nil {
			gen = view.Lock.Generation
		}
		evidenceRef := d.Ref
		if evidenceRef == "" {
			evidenceRef = s.Self
		}
		generation := ""
		for _, candidate := range s.Serving {
			if candidate.BoxID == evidenceRef {
				generation = candidate.Generation
				break
			}
		}
		log.Printf("activator: HA placement host=%s kind=%s ref=%s reason=%s generation=%s lock_generation=%d", host, d.Kind, d.Ref, d.Reason, generation, gen)
	}
	if page {
		go a.OnHAOverCapacity(s.Region, host, d.Ref)
	}
}
