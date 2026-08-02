// Canary TTL — the pipelines spec's second guard rail (§5 "Canaries
// expire"). Every canary/* channel carries a default 7-day lease, measured
// from the pointer's own PromotedAt: the pointer already carries that
// field, so this needs no new storage, and re-promoting a canary refreshes
// the lease, which is the right semantic — an actively-updated canary never
// expires, however old the branch it started from.
//
// Expiry is visibility, not enforcement, matching §5's "prod-wired" guard
// rail right above it: nothing here stops a route serving, nothing deletes
// a pointer, and promotion to or from an expired canary stays allowed. The
// hazard §5 names is not a canary in production — it's one that outlives
// the branch it was testing and quietly becomes permanent infrastructure
// nobody remembers deploying. Every caller that needs to know computes it
// fresh from the pointer already in hand; nothing persists an "expired" bit
// anywhere.
package release

import (
	"strings"
	"time"
)

// CanaryTTL is a canary/* channel's default lease length before it is
// flagged expired. Spec §5: "default 7 days".
const CanaryTTL = 7 * 24 * time.Hour

// CanaryExpired reports whether p is a canary/* channel pointer whose lease
// (PromotedAt + CanaryTTL) has passed as of now. Always false for a channel
// outside canary/* — edge, beta and stable carry no TTL — and false for a
// nil pointer or a zero PromotedAt (an unpromoted or not-yet-read pointer):
// unknown age is never treated as proof of age. Exactly CanaryTTL old is
// NOT yet expired; the TTL names the lease's length.
func CanaryExpired(p *ChannelPointer, now time.Time) bool {
	if p == nil || !strings.HasPrefix(p.Channel, RungCanary+"/") {
		return false
	}
	if p.PromotedAt.IsZero() {
		return false
	}
	return now.Sub(p.PromotedAt) > CanaryTTL
}
