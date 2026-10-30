package edge

import (
	"context"
	"io"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
)

// The forward scene (forwardha_test.go) for forwardha_wiring_test.go, the
// guard test that drives the real activator through the real edge. It must
// be package edge_test, because the activator imports this package; these
// names exist only in this package's test build.

// HAForwardHost is the born-HA host both boxes of the scene serve.
const HAForwardHost = fwHost

// HAForwardHolder is the holder box's ref in the scene.
const HAForwardHolder = "betty"

// HAForwardScene is a forward scene whose forwarding box (annie) runs act,
// with every forward dial counted at the dial seam.
type HAForwardScene struct {
	x     *fwScene
	dials atomic.Int64
	stall atomic.Bool
}

// NewHAForwardScene is newFwScene with act as annie's activator.
func NewHAForwardScene(t *testing.T, act Activator) *HAForwardScene {
	t.Helper()
	s := &HAForwardScene{x: newFwScene(t, fwOpts{aAct: act})}
	addr := s.x.b.tlsAddr
	old := forwardDial
	forwardDial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		s.dials.Add(1)
		if s.stall.Load() {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
	t.Cleanup(func() { forwardDial = old })
	return s
}

// Dials is the number of forward dials to the holder so far.
func (s *HAForwardScene) Dials() int64 { return s.dials.Load() }

// Get is one visitor GET of path on HAForwardHost through annie.
func (s *HAForwardScene) Get(path string) (status int, retryAfter, body string, err error) {
	resp, err := s.x.a.client.Get("https://" + fwHost + path)
	if err != nil {
		return 0, "", "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Retry-After"), string(b), err
}

// HolderDown is the holder box gone: its door's listener closed and its
// connections cut, and annie's idle forward connections dropped. With
// blackholed, a dial to it also stalls until its deadline, as a dial to a
// terminated box's address does, rather than being refused at once.
func (s *HAForwardScene) HolderDown(blackholed bool) {
	s.stall.Store(blackholed)
	s.x.b.door.Listener.Close()
	s.x.b.door.CloseClientConnections()
	s.x.a.edge.forwardTransports.Range(func(_, v any) bool {
		v.(*http.Transport).CloseIdleConnections()
		return true
	})
}
