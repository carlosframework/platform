package edge

import (
	"slices"
	"time"

	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/registry"
)

const backhaulSuspectTTL = 60 * time.Second
const backhaulSuspectLimit = 50_000

func (m *homeMap) markBackhaulSuspect(box string, now time.Time) {
	if m == nil || box == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.backhaulSuspects == nil {
		m.backhaulSuspects = make(map[string]time.Time)
	}
	if _, exists := m.backhaulSuspects[box]; !exists && len(m.backhaulSuspects) >= backhaulSuspectLimit {
		// Evict the earliest expiry, including any already expired entry.
		var oldest string
		var until time.Time
		for ref, expiry := range m.backhaulSuspects {
			if oldest == "" || expiry.Before(until) {
				oldest, until = ref, expiry
			}
		}
		delete(m.backhaulSuspects, oldest)
	}
	m.backhaulSuspects[box] = now.Add(backhaulSuspectTTL)
}

func (m *homeMap) backhaulSuspect(box string, now time.Time) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	until, ok := m.backhaulSuspects[box]
	if ok && !now.Before(until) {
		delete(m.backhaulSuspects, box)
		return false
	}
	return ok
}

// backhaulAlternative retains namespace authority while excluding a failed
// box from service. All candidates belong to the destination's region view,
// and a refreshed snapshot must still name the expected owner, class and target.
//
// A fleet claim (hub HA spec §3.3) takes the fleet candidate rule instead of
// the holder view (boxInRegionSnapshot): another hub is a candidate when its
// file is in the failed box's region and says fleet_serving, and the claim
// has an address. Admission, headroom, data bucket and placement are tenant
// holder checks; a booting hub, or one in a region with no headroom record,
// still serves fleet names.
func (m *homeMap) backhaulAlternative(host, failed string, expected backhaulOwner, now time.Time) (string, string, bool) {
	if m == nil || m.self == "" {
		return "", "", false
	}
	snap := m.snapshot()
	original := resolveHomeName(host, nil, false, snap.hosts)
	if original.State != edgesfile.NameDialable || !expected.matches(backhaulOwnerOf(original.Authority)) {
		return "", "", false
	}
	owner := original.Authority
	claims := slices.Clone(snap.hosts[owner.Name].claims)
	// A closed wildcard of another owner may have lost to this serving
	// wildcard. Keep that ownership decision when filtering candidates.
	claims = slices.DeleteFunc(claims, func(c edgesfile.NameClaim) bool {
		return c != owner && (c.Name != owner.Name || c.Class != owner.Class ||
			c.Account == "" || c.App == "" || c.Account != owner.Account ||
			c.App != owner.App || c.TargetHost != owner.TargetHost)
	})
	for i := range claims {
		c := &claims[i]
		if owner.Fleet {
			c.Eligible = c.Eligible && c.Box != failed && fleetCandidate(snap, *c, failed)
			continue
		}
		dial, valid := m.boxInRegionSnapshot(snap, c.Box, failed, now)
		c.Eligible = c.Eligible && c.Box != failed && valid
		c.Dial = dial
	}
	// Resolve the matched name literally, including a wildcard, so excluding
	// a box cannot select a different wildcard owner through eligibility.
	chosen := edgesfile.ResolveNameAuthority(original.Authority.Name, nil, claims)
	if chosen.State != edgesfile.NameDialable {
		return "", "", false
	}
	for i := range claims {
		if m.backhaulSuspect(claims[i].Box, now) {
			claims[i].Eligible = false
		}
	}
	if preferred := edgesfile.ResolveNameAuthority(original.Authority.Name, nil, claims); preferred.State == edgesfile.NameDialable {
		chosen = preferred
	}
	return chosen.Serving.Dial, chosen.Serving.Box, true
}

// fleetCandidate is the fleet candidate rule for c, a claim of a fleet
// name (backhaulAlternative, which leaves failed's own claims out): c's
// own file says fleet_serving and is in the region of failed's file,
// which must name one, and c has a dial address (folded from the same
// snapshot, which leaves this box's own file out).
func fleetCandidate(snap *homeSnapshot, c edgesfile.NameClaim, failed string) bool {
	f, ok := snap.files[c.Source]
	if !ok || f.Box != c.Box || c.Dial == "" || !f.fleetServing() {
		return false
	}
	for _, g := range snap.files {
		if g.Box == failed {
			return g.Region != "" && g.Region == f.Region
		}
	}
	return false
}

// handoverAlternative checks the ref a handover answer from destination
// names, for a backhauled request for host with the checked owner (region
// HA §25.5 "Cross-region first boxes"): not this box, a serving claim of
// that owner for the name, and in destination's region view. It answers
// the address to dial.
func (m *homeMap) handoverAlternative(host, ref, destination string, owner backhaulOwner, now time.Time) (string, bool) {
	if m == nil || m.self == "" || ref == "" || ref == m.self {
		return "", false
	}
	snap := m.snapshot()
	original := resolveHomeName(host, nil, false, snap.hosts)
	if original.State != edgesfile.NameDialable || !owner.matches(backhaulOwnerOf(original.Authority)) {
		return "", false
	}
	for _, c := range snap.hosts[original.Authority.Name].claims {
		if c.Box == ref && c.Eligible && owner.matches(backhaulOwnerOf(c)) {
			return m.boxInRegionSnapshot(snap, ref, destination, now)
		}
	}
	return "", false
}

// handoverAuthority is name authority for the ref of a handover answer to
// a front forward for rt, a box already in this box's view (§25.5
// "Release"). When no peer publishes rt's name, the route itself is the
// authority, and every box in view serves its pool. When the name is
// published, its authority must be rt's own (host, account and app) and
// ref must hold a serving claim of that authority. A held name refuses.
func (m *homeMap) handoverAuthority(rt registry.Route, ref string) bool {
	if m == nil || ref == "" {
		return false
	}
	snap := m.snapshot()
	res := resolveHomeName(rt.Host, nil, false, snap.hosts)
	switch res.State {
	case edgesfile.NameAbsent:
		return true
	case edgesfile.NameDialable:
	default:
		return false
	}
	a := res.Authority
	target := a.Name
	if a.Class == edgesfile.NameAlias {
		target = a.TargetHost
	}
	if target != rt.Host || a.Account != registry.EffectiveAccount(rt.Account) || a.App != rt.App {
		return false
	}
	for _, c := range snap.hosts[a.Name].claims {
		if c.Box == ref && c.Eligible && c.Class == a.Class && c.Account == a.Account && c.App == a.App && c.TargetHost == a.TargetHost {
			return true
		}
	}
	return false
}
