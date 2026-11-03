package instancectl

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demobuild"
)

type retryDemoBuilder struct {
	startupBuilder
	calls     atomic.Int32
	recovered chan struct{}
}

func (b *retryDemoBuilder) Initialize(context.Context) error {
	if b.calls.Add(1) == 1 {
		return demobuild.ErrBuild
	}
	b.ready.Store(true)
	close(b.recovered)
	return nil
}
func TestDemoInitializationServiceRetries(t *testing.T) {
	builder := &retryDemoBuilder{recovered: make(chan struct{})}
	s := &Server{DemoBox: true, DemoBuilder: builder, PeerOK: func(net.Conn) error { return nil }}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, ln) }()
	defer func() {
		cancel()
		ln.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-builder.recovered:
	case <-time.After(8 * time.Second):
		t.Fatal("service never retried transient initialization failure")
	}
	if ready, err := builder.Readiness(ctx); err != nil || ready.Capability != "anonymous-demo-v1" || builder.calls.Load() != 2 {
		t.Fatal("worker did not recover", ready, err)
	}
}
