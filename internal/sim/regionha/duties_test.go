package regionha

import (
	"testing"
)

func TestI6DurableDepartureWork(t *testing.T) {
	for _, scenario := range []string{"held", "released", "scanner-death", "duplicate-import", "lost-event", "unsynced", "future", "sequential", "coverage", "pool", "missing-edges", "interim", "delete-denied", "inventory", "fixed"} {
		t.Run(scenario, func(t *testing.T) {
			w := newWitness()
			runDutyScenario(w, scenario, 7)
			if len(w.violations) != 0 {
				t.Fatal(w.violations)
			}
			if w.events["duty-delivered"] == 0 {
				t.Fatal("I6: durable once-timer never delivered without a visitor")
			}
		})
	}
}

func TestI6SequentialSplitAdopters(t *testing.T) {
	w := newWitness()
	runDutyScenario(w, "sequential", 151)
	if len(w.violations) > 0 {
		t.Fatal(w.violations)
	}
}
