package rollout

import (
	"testing"

	"github.com/carlosframework/platform/internal/replicas"
)

// heldAct is a replica activator that says it holds replica state for one
// host (activator.Service.ReplicaHeld).
type heldAct struct {
	*replicaAct
	held string
}

func (a heldAct) ReplicaHeld(host string) bool { return host == a.held }

// ReplicaHeld (S3 polling part 4, rule 5) answers true exactly while the
// manager keeps a noted deploy or an outcome for the host, or its activator
// keeps replica state for it, so the agent's filtered reconcile still
// judges, and observes, that host's records.
func TestReplicaHeldFollowsTheNotes(t *testing.T) {
	h, ra := newReplicaHarness(t)
	if h.m.ReplicaHeld(replicaHost) {
		t.Fatal("held before any observation")
	}
	noteReplica(h, deployOf("v2", "v1", "released", replicas.Swap{Order: []string{"box-1"}, ActiveBox: "box-1", Permit: 3}))
	if !h.m.ReplicaHeld(replicaHost) {
		t.Fatal("a noted deploy is not held")
	}
	h.m.replicaMu.Lock()
	h.m.replicaOutcomes = map[string]replicaOutcome{"answered.example.com": {id: "x", permit: 1}}
	h.m.replicaMu.Unlock()
	if !h.m.ReplicaHeld("answered.example.com") {
		t.Fatal("a kept outcome is not held")
	}
	noteReplica(h, nil) // the record no longer carries a deploy: forgotten
	if h.m.ReplicaHeld(replicaHost) {
		t.Fatal("held after the observation that forgets the host")
	}
	h.m.d.Act = heldAct{replicaAct: ra, held: "fenced.example.com"}
	if !h.m.ReplicaHeld("fenced.example.com") || h.m.ReplicaHeld("other.example.com") {
		t.Fatal("the activator's replica state is not consulted")
	}
}
