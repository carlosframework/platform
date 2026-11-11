//go:build linux

package host

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/ingresshealth"
)

// The fixed box's socket over the real listener: the same peer rule as a
// group member's (SO_PEERCRED, the agent's user only), the ingress routes
// served, the group drain's routes 404.
func TestIngressDrainSocketOnAFixedBox(t *testing.T) {
	f := newIngressFixture(t, healthyUntil(4*time.Second, ingresshealth.StateUnhealthy, ingresshealth.StateUnhealthy))
	dir, err := os.MkdirTemp("", "hi")
	must(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "s", "drain.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); serveHADrainSocket(ctx, path, &haDrainSocket{ingress: f.d}) }()
	t.Cleanup(func() { cancel(); <-done })
	waitSocket(t, path)
	c := newDrainClient(path)

	setDrainPeer(t, func(uint32) bool { return false })
	var st ingressStatus
	if err := c.call(context.Background(), http.MethodGet, "/v1/ingress/status", nil, &st); err == nil {
		t.Fatal("a refused peer was served the status")
	}
	if err := c.call(context.Background(), http.MethodPost, "/v1/ingress/drain", nil, nil); err == nil || f.d.snapshot() != nil {
		t.Fatalf("a refused peer started a drain: %v", err)
	}

	drainPeerSeam.Store(nil) // production's rule: this test's user is the agent's
	if err := c.call(context.Background(), http.MethodGet, "/v1/ingress/status", nil, &st); err != nil || st.Armed != ingressArmed {
		t.Fatalf("status: %+v %v", st, err)
	}
	if _, err := c.status(context.Background()); err == nil || err.Error() != "drain socket answered 404" {
		t.Fatalf("group drain status on a fixed box: %v", err)
	}
	if _, err := c.step(context.Background(), "withdraw", "t1", []string{}); err == nil || err.Error() != "drain socket answered 404" {
		t.Fatalf("group withdraw on a fixed box: %v", err)
	}

	cctx, ccancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer ccancel()
	var rep ingressReport
	if err := c.call(cctx, http.MethodPost, "/v1/ingress/drain", nil, &rep); err != nil || rep.Result != "done" || rep.Verdict != ingressWithdrawn {
		t.Fatalf("drain: %+v %v", rep, err)
	}
}
