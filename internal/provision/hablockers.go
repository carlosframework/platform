package provision

import (
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/registry"
)

// The reasons a record gives for an ordinary instance not converting to HA
// (HA conversion and moves design §5.1). They are wire words: the readiness
// report prints a sentence for each, and the conversion's own check refuses
// on them.
const (
	HAAlwaysOn    = "always-on"
	HAAddress     = "address"
	HARuntime     = "runtime"
	HAUnit        = "unit"
	HAFleet       = "fleet"
	HACopies      = "copies"
	HASignIn      = "sign-in"
	HADemo        = "demo"
	HASeeded      = "seeded"
	HAInvalid     = "invalid"
	HAMoving      = "moving"
	HARunning     = "running"
	HASeeding     = "seeding"
	HAMaintenance = "maintenance"
	// HASidecar is an ordinary sidecar of the instance's app, with its own
	// record: HABlockers cannot see one, so its caller adds it.
	HASidecar = "sidecar"
)

// HABlocker is one reason an instance can't convert to HA. Wait means it
// ends on its own: ask again later.
type HABlocker struct {
	Reason string
	Wait   bool
}

// HABlockers is every reason rec gives for not converting to HA, sorted by
// reason, nil when there is none. It judges the record alone. What only the
// instance's box knows (its layout, its replication class, files HA can't
// store) is not here, so nil does not mean ready. It is asked about a live
// ordinary instance: not HA already, not retired, and of kind instance.
// TestHABlockersCoverRecord makes every new Record field a decision.
func HABlockers(rec Record) []HABlocker {
	var out []HABlocker
	add := func(when bool, reason string, wait bool) {
		if when {
			out = append(out, HABlocker{Reason: reason, Wait: wait})
		}
	}
	addressed := len(rec.AddrsOrDefault()) > 0
	_, fleet := registry.FleetPlacement(rec.Region)
	add(addressed, HAAddress, false)
	// An address is always on by definition: one fact, one reason.
	add(!addressed && !rec.HibernateOrDefault(), HAAlwaysOn, false)
	add(rec.Runtime != "", HARuntime, false)
	add(rec.Unit != "", HAUnit, false)
	add(fleet || rec.FleetBox != "", HAFleet, false)
	add(rec.Role != "" || len(rec.Replicas) > 0 || rec.ReplicaAssignment != nil || rec.Coordinator != nil || rec.ReplicaDeploy != nil, HACopies, false)
	add(rec.SignIn != nil, HASignIn, false)
	add(rec.Demo != nil || rec.DemoClaim != nil, HADemo, false)
	add(rec.Seed.Unfinished(), HASeeding, true)
	// A finished seed still blocks: the record keeps the seed's source, and
	// an HA wake refuses one.
	add(rec.Seed != nil && !rec.Seed.Unfinished(), HASeeded, false)
	add(rec.Move != nil, HAMoving, true)
	add(rec.ActiveRun != nil || rec.Interactive != nil, HARunning, true)
	add(len(rec.Maintenance) > 0, HAMaintenance, true)
	// HAIngressRoutesFromRecords refuses a bad host or no channel, and a
	// wake a record that is no lifetime.
	_, lifetimeErr := LifetimeEntryOf(rec)
	add(ValidateShape(rec) != nil || lifetimeErr != nil || !ValidHostShape(rec.Host) || rec.Channel == "", HAInvalid, false)
	slices.SortFunc(out, func(a, b HABlocker) int { return strings.Compare(a.Reason, b.Reason) })
	return out
}
