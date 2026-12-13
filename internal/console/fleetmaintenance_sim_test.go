package console

import (
	"fmt"
	"math/rand"
	"slices"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/replicas"
)

// TestMaintenanceFloorSimulation is the randomized check of the one rule
// maintenance placement keeps (#1900, A1): through boxes going silent and
// coming back, copies stopping serving, count changes and retirement
// proofs, every placement of a record while a box is in maintenance has at
// least maintenanceFloor(ordinary, n) copies, where ordinary is what the
// same placement gives with no maintenance; the box in maintenance never
// gains a copy; an end that has not cleared the box's drain mark yet
// retires no copy there; and once the maintenance ends (the row is gone),
// ordinary placement refills the record to its count wherever boxes can
// take it, so nothing waits on maintenance bookkeeping.
func TestMaintenanceFloorSimulation(t *testing.T) {
	const runs, steps = 3000, 40
	for seed := int64(0); seed < runs; seed++ {
		simulateMaintenance(t, rand.New(rand.NewSource(seed)), seed, steps)
	}
}

type maintenanceSim struct {
	labels  []string
	fresh   map[string]bool
	fits    map[string]bool
	healthy map[string]bool
	n       int
	current replicas.Assignment
	m       *fleetMaintenance
}

const simBox = "b1" // the box in maintenance

func (sim *maintenanceSim) view(rec provision.Record) fleetView {
	v := fleetView{Maintenance: sim.m, CopyHealthy: map[string]map[string]bool{replicaRecordKey(rec): sim.healthy}}
	for _, l := range sim.labels {
		v.Boxes = append(v.Boxes, fleetBoxView{Label: l, Fresh: sim.fresh[l], Draining: sim.m != nil && l == simBox})
	}
	return v
}

func (sim *maintenanceSim) candidates(r *rand.Rand) []replicas.Candidate {
	var out []replicas.Candidate
	for _, l := range sim.labels {
		draining := sim.m != nil && l == simBox
		out = append(out, replicas.Candidate{Label: l, Load: r.Intn(4), Eligible: sim.fresh[l] && sim.fits[l] && !draining})
	}
	return out
}

func simulateMaintenance(t *testing.T, r *rand.Rand, seed int64, steps int) {
	t.Helper()
	k := 2 + r.Intn(5)
	sim := &maintenanceSim{fresh: map[string]bool{}, fits: map[string]bool{}, healthy: map[string]bool{}}
	for i := 1; i <= k; i++ {
		l := fmt.Sprintf("b%d", i)
		sim.labels = append(sim.labels, l)
		sim.fresh[l], sim.fits[l], sim.healthy[l] = true, r.Intn(5) > 0, true
	}
	sim.fits[simBox] = true
	sim.n = 1 + r.Intn(min(k, 4))
	start := slices.Clone(sim.labels[1:])
	r.Shuffle(len(start), func(i, j int) { start[i], start[j] = start[j], start[i] })
	sim.current = replicas.Assignment{Revision: 1, Desired: sim.n, Boxes: append([]string{simBox}, start[:sim.n-1]...)}
	slices.Sort(sim.current.Boxes)
	sim.m = &fleetMaintenance{Fleet: "f", Label: simBox, Phase: maintenanceStarted}
	rec := provision.Record{Account: "acct", App: "app", Host: "h.example.com"}
	key := replicaRecordKey(rec)
	endAt := steps/2 + r.Intn(steps/2)
	// An end whose drain clear has not happened yet (it failed, lost a
	// race, or the console died after writing the phase) leaves the row
	// ending with the box still draining, for a few passes.
	endingAt := endAt - r.Intn(4)
	fail := func(step int, format string, args ...any) {
		t.Helper()
		t.Fatalf("seed %d step %d (n %d, fresh %v, fits %v, healthy %v, owed %v): %s", seed, step, sim.n, sim.fresh, sim.fits, sim.healthy, sim.m != nil && sim.m.owes(key), fmt.Sprintf(format, args...))
	}
	for step := 0; step < steps; step++ {
		if step == endingAt && sim.m != nil {
			sim.m.Phase, sim.m.DrainingSince = maintenanceEnding, 1
		}
		if step == endAt {
			sim.m = nil // maintenance end: the row is deleted
			sim.fresh[simBox], sim.fits[simBox] = true, true
		}
		other := sim.labels[r.Intn(k)]
		switch e := r.Intn(10); {
		case e < 2 && (other != simBox || sim.m != nil):
			sim.fresh[other] = !sim.fresh[other]
		case e < 4:
			sim.healthy[other] = !sim.healthy[other]
		case e < 5:
			sim.n = 1 + r.Intn(min(k, 4))
		case e < 7 && len(sim.current.Retiring) > 0:
			// The box proves its copy stopped (RecordReplicaRetired).
			sim.current.Retiring = slices.Delete(slices.Clone(sim.current.Retiring), 0, 1)
		}
		current := sim.current
		current.Desired = sim.n
		rec.ReplicaAssignment = &sim.current
		cands := sim.candidates(r)
		ordinary, err := replicas.Place(current, cands)
		if err != nil {
			fail(step, "ordinary placement: %v", err)
		}
		v := sim.view(rec)
		mp := maintenancePlacementFor(rec, current, v, sim.n, cands)
		next, err := placeWithMaintenance(current, cands, mp)
		if err != nil {
			fail(step, "placement: %v", err)
		}
		if floor := maintenanceFloor(len(ordinary.Boxes), sim.n); len(next.Boxes) < floor {
			fail(step, "%v from %v has %d copies; ordinary placement gives %v, floor %d", next, current, len(next.Boxes), ordinary.Boxes, floor)
		}
		if sim.m != nil && next.Contains(simBox) && !current.Contains(simBox) {
			fail(step, "the box in maintenance gained a copy: %v from %v", next, current)
		}
		if sim.m != nil && sim.m.Phase == maintenanceEnding && current.Contains(simBox) && !next.Contains(simBox) {
			fail(step, "an ending with its drain mark still set retired the copy on the box: %v from %v", next, current)
		}
		if sim.m == nil && !slices.Equal(next.Boxes, ordinary.Boxes) {
			fail(step, "after the end placement is not ordinary: %v, ordinary %v", next, ordinary)
		}
		if sim.m != nil && sim.m.Phase == maintenanceStarted && current.Contains(simBox) && !next.Contains(simBox) {
			sim.m.Owed = addKey(sim.m.Owed, key) // applyReplicaAction owes it first
		}
		sim.current = next
		sim.current.Revision++
	}
	// After the end, with every box up and able, placement reaches the
	// count wherever boxes are free (no retiring box can take one).
	for _, l := range sim.labels {
		sim.fresh[l], sim.fits[l] = true, true
	}
	sim.current.Retiring = nil
	current := sim.current
	current.Desired = sim.n
	next, err := placeWithMaintenance(current, sim.candidates(r), maintenancePlacement{})
	if err != nil || len(next.Boxes) != sim.n {
		t.Fatalf("seed %d: after the end %v from %v (%v); want %d copies", seed, next, current, err, sim.n)
	}
}
