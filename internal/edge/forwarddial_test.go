package edge

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
)

type forwardDialFunc = func(ctx context.Context, network, addr string) (net.Conn, error)

// testForwardDial is the dial the running test chose. A transport's dial can
// outlive the request, and the test, that started it, so forwardDial itself
// is written once, before any test runs, and a test changes only this.
var testForwardDial atomic.Pointer[forwardDialFunc]

func init() {
	real := forwardDial
	testForwardDial.Store(&real)
	forwardDial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		return (*testForwardDial.Load())(ctx, network, addr)
	}
}

// setForwardDial makes dial every forward's dial until the test ends.
func setForwardDial(t *testing.T, dial forwardDialFunc) {
	t.Helper()
	old := testForwardDial.Swap(&dial)
	t.Cleanup(func() { testForwardDial.Store(old) })
}
