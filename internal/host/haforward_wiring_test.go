package host

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
)

// The activator RunAgent hands the edge forwards born-HA requests (region HA
// P1b-2): the edge finds the forwarder by a type assertion on its Activator,
// so the value the agent assigns must satisfy it, built over the same
// SplitBackend composition, and a box with no activator hands the edge none.
// RunAgent is not callable from a test, so the agent's half is syntactic (like
// TestAgentWiresTheHAWake); the Service half runs against the same shape.
func TestAgentActivatorForwards(t *testing.T) {
	src, err := os.ReadFile("agent.go")
	if err != nil {
		t.Fatal(err)
	}
	body := string(src)
	for _, want := range []string{
		"var act edge.Activator",
		"svc = activator.New(*cfg, &activator.SplitBackend{",
		"act = svc\n",
		"edge.RunWithActivatorReady(args, act, ",
	} {
		if strings.Count(body, want) != 1 {
			t.Fatalf("agent.go has %d of %q, want exactly one", strings.Count(body, want), want)
		}
	}
	if strings.Count(body, "act = ") != 1 {
		t.Fatal("the edge's activator is assigned somewhere other than the one place the Service is built")
	}

	// What the agent assigns: a Service over a SplitBackend.
	svc := activator.New(activator.Config{Bucket: "hib", Idle: time.Hour}, &activator.SplitBackend{
		Exec: &activator.ExecBackend{ServedPools: testSharedPoolEvidence},
		Unit: &activator.UnitBackend{},
	}, nil)
	var act edge.Activator = svc
	fw, ok := act.(edge.HAForwarder)
	if !ok {
		t.Fatal("the activator the agent hands the edge is not an edge.HAForwarder")
	}
	if got := fw.ForwardTarget(context.Background(), registry.Route{Host: "shop.example.com"}, nil); got != (edge.ForwardDecision{}) {
		t.Fatalf("a host that is not born HA forwards with %+v, want served here", got)
	}

	// No activator configured: act stays an interface with no value, and the
	// edge's assertion finds nothing to forward with.
	var none edge.Activator
	if _, ok := none.(edge.HAForwarder); ok {
		t.Fatal("a box with no activator hands the edge a forwarder")
	}
}
