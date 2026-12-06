package edge

import "time"

func WithShutdownStarted(started func(time.Time)) RunOption {
	return func(e *Edge) { e.shutdownStarted = started }
}

func (e *Edge) beginShutdown() {
	// First, so no handoff (ArmUnlessStopping) lands once it has begun.
	e.handoffMu.Lock()
	e.stopping = true
	e.handoffMu.Unlock()
	if e.shutdownStarted != nil {
		e.shutdownStarted(time.Now())
	}
	e.closeTenantAdmission()
}
