package activator

import (
	"testing"

	"github.com/carlosframework/platform/internal/replicas"
)

// ReplicaHeld (S3 polling part 4, rule 5): a replica policy or a kept
// answer's fence is state SetReplicaDeploy with an empty deploy changes,
// so the agent's filtered reconcile must still judge that host.
func TestReplicaHeldPolicyAndKeptFence(t *testing.T) {
	const host, other = "blog.example.com", "other.example.com"
	a := &Service{}
	if a.ReplicaHeld(host) {
		t.Fatal("held with nothing observed")
	}
	a.SetReplicaDeploy(host, replicas.Deploy{ID: "d1", Revision: 1}, "box-1")
	if !a.ReplicaHeld(host) || a.ReplicaHeld(other) {
		t.Fatal("an observed policy is not held, or another host is")
	}
	a.SetReplicaDeploy(host, replicas.Deploy{}, "box-1")
	if a.ReplicaHeld(host) {
		t.Fatal("held after the empty deploy forgets the host")
	}
	a.mu.Lock()
	a.fences = map[string]uint64{other: 4}
	a.fenceOwners = map[string]string{other: replicaKeptOwner(keptSecrets, "d1", 4), host: "maintenance"}
	a.mu.Unlock()
	if !a.ReplicaHeld(other) {
		t.Fatal("a kept replica fence is not held")
	}
	if a.ReplicaHeld(host) {
		t.Fatal("a fence of another owner counts as replica state")
	}
}
