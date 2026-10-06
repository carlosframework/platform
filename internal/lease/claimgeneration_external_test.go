package lease_test

import (
	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/lease"
	"testing"
)

func TestBindGenerationAcceptsRealGenerationPrefix(t *testing.T) {
	h := hostclaim.Holder{Location: "instances/x.example/inc", Generation: "one", Session: 1}
	prefix, err := hostbox.GenerationPrefix(h)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.GenerationTestBinding(h.Location, prefix); err != nil {
		t.Fatalf("real prefix %q: %v", prefix, err)
	}
}
