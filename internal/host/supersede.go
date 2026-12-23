package host

import "sync"

// supersedeGate places a command's "keeps its build" notice (#2090) between
// its start and its end, once. The activator calls the command's
// OnSuperseded on its own goroutine at a swap's switch, which can be before
// the worker has reported the start or after it has reported the end. A
// notice before the start waits for it; one after the end is dropped.
type supersedeGate struct {
	mu      sync.Mutex
	state   int // gateWaiting, gateLive, gateEnded
	pending *[2]string
	emitted bool
}

const (
	gateWaiting = iota
	gateLive
	gateEnded
)

// notify is the command's OnSuperseded: emit now while the command is
// reported live, keep it for start while it is not yet, drop it after end.
// emit runs under the gate's lock, so end waits for it.
func (g *supersedeGate) notify(kept, live string, emit func(kept, live string)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case g.emitted || g.state == gateEnded:
	case g.state == gateWaiting:
		g.pending = &[2]string{kept, live}
	default:
		g.emitted = true
		emit(kept, live)
	}
}

// start is called once the command's start has been reported: a notice
// that came before it is emitted now.
func (g *supersedeGate) start(emit func(kept, live string)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.state != gateWaiting {
		return
	}
	g.state = gateLive
	if p := g.pending; p != nil && !g.emitted {
		g.emitted = true
		emit(p[0], p[1])
	}
	g.pending = nil
}

// end is called before the command's end is reported: no notice after it.
func (g *supersedeGate) end() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.state, g.pending = gateEnded, nil
}
