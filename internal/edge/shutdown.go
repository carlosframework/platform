package edge

import "time"

func WithShutdownStarted(started func(time.Time)) RunOption {
	return func(e *Edge) { e.shutdownStarted = started }
}

func (e *Edge) beginShutdown() {
	if e.shutdownStarted != nil {
		e.shutdownStarted(time.Now())
	}
	e.closeTenantAdmission()
}
