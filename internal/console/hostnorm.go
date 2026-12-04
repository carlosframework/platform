package console

import (
	"log"
	"strings"

	"github.com/carlosframework/platform/internal/provision"
)

// normalizeSteeringHost lowercases, trims and shape-validates the steering
// hostname (Config.SteeringHost). Same posture as normalizeDelegationZone
// below and for the same reason: a value that is not a legal hostname
// degrades to "" — guidance keeps the A-record form, which always works —
// rather than being pasted verbatim into a sentence every member of this
// deployment is shown. Loud, because a deployment that armed steering and
// typo'd the variable would otherwise mislead silently.
func normalizeSteeringHost(raw string) string {
	h := strings.ToLower(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(raw), ".")))
	if h != "" && !provision.ValidHostShape(h) {
		log.Printf("console: steering hostname %q is not a valid domain — custom-domain guidance keeps the A-record form", raw)
		return ""
	}
	return h
}

// normalizeDelegationZone lowercases, trims, and shape-validates raw (from
// CARLOS_ACME_DELEGATION_ZONE): a value that isn't a legal hostname degrades
// to "" — delegation off — rather than being handed to lookupCNAME verbatim
// or failing boot. Mirrors the edge's own validation of the same variable
// (internal/edge/wildcard.go's newWildcardFromEnv), so a zone the edge would
// refuse never gets ACCEPTED here only to make every wildcard-enable request
// dial a garbage DNS query. "" already has a well-defined, honest answer —
// every enable request refuses with "deployment has no delegation zone
// configured" — so a badly-typed zone gets exactly that, not a crash or a
// distinguishable error.
func normalizeDelegationZone(raw string) string {
	zone := strings.ToLower(strings.TrimSpace(raw))
	if zone != "" && !provision.ValidHostShape(zone) {
		log.Printf("console: CARLOS_ACME_DELEGATION_ZONE %q is not a valid domain — delegation off, wildcard-enable requests refuse with \"no delegation zone configured\" until it's fixed", raw)
		return ""
	}
	return zone
}
