package edge

// The ordering gate (#1734, round 1 R5). On main the cert mirror refreshed
// before the bind, so the issuer's first orders saw the deployment's
// certificates. Now it refreshes after serving (the home map still refreshes
// before the bind), and an issuer whose own disk is behind the bucket (a
// replaced box, one that was down through renewals) would order again what
// the bucket already holds, or create a second ACME account. So no ACME
// order and no account creation starts until the first cert mirror pass has
// finished, success or not, or orderGateBound has passed since serving
// began (the old boot refresh's bound, so a dead store behaves as on main).
// It gates the wildcard manager's obtain, the cert warm, the pre-issuer,
// the import reconciler and handshake-driven orders (issuerHostPolicy).
// Serving is never gated: cached certificates load and serve from the bind.

import (
	"sync"
	"time"
)

// orderGateBound is the longest the gate stays shut after serving began.
// A var for tests.
var orderGateBound = 20 * time.Second

// orderGate is shut until open. A nil gate is open.
type orderGate struct {
	ready chan struct{}
	once  sync.Once

	// waiting is a test seam, nil in production: Wait calls it when it is
	// about to block.
	waiting func()
}

func newOrderGate() *orderGate { return &orderGate{ready: make(chan struct{})} }

// start opens the gate once every one of done is closed, or at
// orderGateBound. Called once serving begins.
func (g *orderGate) start(done ...<-chan struct{}) {
	if g == nil {
		return
	}
	bound := time.NewTimer(orderGateBound)
	go func() {
		defer bound.Stop()
		for _, d := range done {
			select {
			case <-d:
			case <-bound.C:
				g.open()
				return
			}
		}
		g.open()
	}()
}

func (g *orderGate) open() {
	if g != nil {
		g.once.Do(func() { close(g.ready) })
	}
}

// Ready reports whether orders may start.
func (g *orderGate) Ready() bool {
	if g == nil {
		return true
	}
	select {
	case <-g.ready:
		return true
	default:
		return false
	}
}

// Wait blocks until orders may start.
func (g *orderGate) Wait() {
	if g.Ready() {
		return
	}
	if g.waiting != nil {
		g.waiting()
	}
	<-g.ready
}
