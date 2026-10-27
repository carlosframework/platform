package console

import (
	"sort"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/metrics"
)

// What is firing now, as the alert watcher last read it from
// alerts/boxes/*.json (alertPass). The operator pages read this rather than
// alert_seen, which is per-recipient delivery history: a row there says who
// was told what, and stays "firing" for an operator who lost their grant
// before the clear was mailed. The projection is rebuilt from the objects
// on every pass, so it reads nothing the watcher does not already read.
//
// A box whose object cannot be read or parsed keeps its last entries (the
// run is marked Failed); a box whose object is gone drops out. Until the
// first pass whose listing succeeds, the projection is unknown.

// FiringAlert is one rule firing on one box, since when.
type FiringAlert struct {
	Box, Rule string
	Since     time.Time
}

// A nil *alertNow is usable: its setters do nothing and Firing reports
// nothing known, so a Server built as a bare &Server{...} (older tests) runs
// the alert pass as it did before alertsNow existed.
type alertNow struct {
	mu    sync.Mutex
	known bool
	boxes map[string]map[string]time.Time // box -> rule -> since
}

func newAlertNow() *alertNow { return &alertNow{boxes: map[string]map[string]time.Time{}} }

// setBox replaces box's entries with its rules that are firing. Since is the
// rule's FiredAt, or, without one, the since it already had while firing,
// else now.
func (a *alertNow) setBox(box string, rules map[string]metrics.RuleState, now time.Time) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	prev := a.boxes[box]
	next := map[string]time.Time{}
	for rule, rs := range rules {
		if !rs.Firing {
			continue
		}
		since := rs.FiredAt
		if since.IsZero() {
			if p, ok := prev[rule]; ok {
				since = p
			} else {
				since = now
			}
		}
		next[rule] = since
	}
	if len(next) == 0 {
		delete(a.boxes, box)
		return
	}
	if a.boxes == nil {
		a.boxes = map[string]map[string]time.Time{}
	}
	a.boxes[box] = next
}

// keepOnly drops the boxes not in boxes: their object is gone.
func (a *alertNow) keepOnly(boxes map[string]bool) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for box := range a.boxes {
		if !boxes[box] {
			delete(a.boxes, box)
		}
	}
}

// markKnown records that a pass has listed the alert objects.
func (a *alertNow) markKnown() {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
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
