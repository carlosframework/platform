package inference

import (
	"fmt"
	"sync"
)

// readiness is the server's one readiness state ("Readiness"): starting →
// recovering → ready → draining, and starting or recovering → draining. It
// never goes backwards except a failed recovery, recovering → starting.
// draining is terminal. Only ready admits a request.
type readiness int

const (
	starting readiness = iota
	recovering
	ready
	draining
)

func (r readiness) String() string {
	switch r {
	case starting:
		return "starting"
	case recovering:
		return "recovering"
	case ready:
		return "ready"
	case draining:
		return "draining"
	}
	return fmt.Sprintf("readiness(%d)", int(r))
}

// registry holds the readiness state and every registered flight, under
// one mutex, so a registration and a cut's walk are ordered. state changes
// only under mu.
type registry struct {
	mu      sync.Mutex
	state   readiness
	flights map[*flight]struct{}
}

// state reads the readiness state under reg.mu.
func (s *Server) state() readiness {
	s.reg.mu.Lock()
	defer s.reg.mu.Unlock()
	return s.reg.state
}
