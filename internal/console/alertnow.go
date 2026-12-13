package console

import (
	"slices"
	"sort"
	"sync"
	"time"
)

// What is firing now: the firing members of the alert engine's open
// fleet incidents (alertengine_pass.go, feedAlertsNow), box rules and the
// console's own rules alike. The dashboard leaves out a member its callout
// already names for the same condition (alertsNotSaid). The operator pages
// read this rather than the incidents or the outbox, which say who was told
// what. A quiet flapping incident shows nothing.
//
// A box whose object cannot be read or parsed keeps its entries, since its
// incidents keep their members; a box whose object is gone drops out as its
// members leave. Until the first pass that commits, the view is unknown.

// FiringAlert is one rule firing on one member, since when. Box is the
// incident's member: a box for box rules and box-scoped console rules, a
// hostname for cert_expiring, a copy key for copy_unhealthy.
type FiringAlert struct {
	Box, Rule  string
	Since      time.Time
	IncidentID int64
	Level      string
	Value      float64
	HasValue   bool
}

// A nil *alertNow is usable: set does nothing and Firing reports nothing
// known, so a Server built as a bare &Server{...} (older tests) runs the
// alert pass as it did before alertsNow existed.
type alertNow struct {
	mu     sync.Mutex
	known  bool
	firing []FiringAlert // sorted by box, rule, incident ID
}

func newAlertNow() *alertNow { return &alertNow{} }

// set replaces every entry with firing and marks the view known: the alert
// engine rebuilds it from the open incidents on each pass that commits.
func (a *alertNow) set(firing []FiringAlert) {
	if a == nil {
		return
	}
	next := slices.Clone(firing)
	sort.Slice(next, func(i, j int) bool {
		if next[i].Box != next[j].Box {
			return next[i].Box < next[j].Box
		}
		if next[i].Rule != next[j].Rule {
			return next[i].Rule < next[j].Rule
		}
		return next[i].IncidentID < next[j].IncidentID
	})
	a.mu.Lock()
	defer a.mu.Unlock()
	a.firing = next
	a.known = true
}

// Firing is every firing rule, sorted by box then rule, as a copy; known is
// false until the first pass whose listing succeeded.
func (a *alertNow) Firing() (alerts []FiringAlert, known bool) {
	if a == nil {
		return nil, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.firing), a.known
}
