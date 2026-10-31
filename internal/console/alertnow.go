package console

import (
	"sort"
	"sync"
	"time"
)

// What is firing now: the box rules of the alert engine's open incidents,
// their firing members only (alertwatch.go, feedAlertsNow). The operator
// pages read this rather than the incidents or the outbox, which say who
// was told what. A quiet flapping incident shows nothing.
//
// A box whose object cannot be read or parsed keeps its entries, since its
// incidents keep their members; a box whose object is gone drops out as its
// members leave. Until the first pass that commits, the view is unknown.

// FiringAlert is one rule firing on one box, since when.
type FiringAlert struct {
	Box, Rule string
	Since     time.Time
}

// A nil *alertNow is usable: set does nothing and Firing reports nothing
// known, so a Server built as a bare &Server{...} (older tests) runs the
// alert pass as it did before alertsNow existed.
type alertNow struct {
	mu    sync.Mutex
	known bool
	boxes map[string]map[string]time.Time // box -> rule -> since
}

func newAlertNow() *alertNow { return &alertNow{boxes: map[string]map[string]time.Time{}} }

// set replaces every entry with firing and marks the view known: the alert
// engine rebuilds it from the open incidents on each pass that commits.
func (a *alertNow) set(firing []FiringAlert) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.boxes = map[string]map[string]time.Time{}
	for _, f := range firing {
		if a.boxes[f.Box] == nil {
			a.boxes[f.Box] = map[string]time.Time{}
		}
		a.boxes[f.Box][f.Rule] = f.Since
	}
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
	for box, rules := range a.boxes {
		for rule, since := range rules {
			alerts = append(alerts, FiringAlert{Box: box, Rule: rule, Since: since})
		}
	}
	sort.Slice(alerts, func(i, j int) bool {
		if alerts[i].Box != alerts[j].Box {
			return alerts[i].Box < alerts[j].Box
		}
		return alerts[i].Rule < alerts[j].Rule
	})
	return alerts, a.known
}
