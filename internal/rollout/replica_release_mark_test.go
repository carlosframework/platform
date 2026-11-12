package rollout

import (
	"errors"
	"testing"

	"github.com/carlosframework/platform/internal/replicas"
)

// TestReplicaReleaseMarkSurvivesRestart is #511 F11 fix round 3: the box's
// own evidence of a release attempt it moved to releasing is durable when
// the mark returns, belongs to one lifetime, and a failed save leaves the
// earlier mark in force.
func TestReplicaReleaseMarkSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	b, err := OpenFailureBook(dir)
	if err != nil {
		t.Fatal(err)
	}
	id := replicas.Identity{Account: "bab", App: "shop", Host: "example.com", Incarnation: "lifetime"}
	written := replicas.ReleaseMark{ID: "deploy", Term: "term"}
	if err := b.MarkReplicaRelease(id, written); err != nil {
		t.Fatal(err)
	}
	b.write = func([]byte) error { return errors.New("save refused") }
	if err := b.MarkReplicaRelease(id, replicas.ReleaseMark{ID: "deploy", Term: "term", Started: true}); err == nil {
		t.Fatal("unsaved mark accepted")
	}
	if got, ok := b.ReplicaReleaseMark(id); !ok || got != written {
		t.Fatalf("failed save changed the mark: %+v %v", got, ok)
	}
	b.write = nil
	b, err = OpenFailureBook(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := b.ReplicaReleaseMark(id); !ok || got != written {
		t.Fatalf("after restart: %+v %v", got, ok)
	}
	other := id
	other.Incarnation = "another"
	if _, ok := b.ReplicaReleaseMark(other); ok {
		t.Fatal("another lifetime read this mark")
	}
	if err := b.MarkReplicaRelease(id, replicas.ReleaseMark{ID: "deploy"}); !errors.Is(err, replicas.ErrInvalid) {
		t.Fatalf("mark without a term: %v", err)
	}
}
