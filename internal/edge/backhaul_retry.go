package edge

import (
	"slices"
	"time"

	"github.com/carlosframework/platform/internal/edgesfile"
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
