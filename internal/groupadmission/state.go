package groupadmission

import (
	"context"
	"errors"
	"sync"
)

type Facts struct{ EnvLoaded, Reconciled, RolePublished, TerminationStarted bool }

func (f Facts) Ready() bool {
	return f.EnvLoaded && f.Reconciled && f.RolePublished && f.TerminationStarted
}

type Launch struct{ Group, Hook, Instance string }
type Completer interface {
	Complete(context.Context, Launch) error
}

var ErrNotReady = errors.New("admission_not_ready")
var ErrClosed = errors.New("admission_closed")

// State latches successful startup facts. Close permanently wins over an
// in-flight completion; no cloud call holds the state lock.
type State struct {
	mu               sync.Mutex
	facts            Facts
	closed, admitted bool
	flight           chan struct{}
}

func (s *State) Observe(f Facts) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.facts.EnvLoaded = s.facts.EnvLoaded || f.EnvLoaded
	s.facts.Reconciled = s.facts.Reconciled || f.Reconciled
	s.facts.RolePublished = s.facts.RolePublished || f.RolePublished
	s.facts.TerminationStarted = s.facts.TerminationStarted || f.TerminationStarted
}
func (s *State) Facts() Facts   { s.mu.Lock(); defer s.mu.Unlock(); return s.facts }
func (s *State) Ready() bool    { s.mu.Lock(); defer s.mu.Unlock(); return !s.closed && s.facts.Ready() }
func (s *State) Admitted() bool { s.mu.Lock(); defer s.mu.Unlock(); return !s.closed && s.admitted }
func (s *State) Close()         { s.mu.Lock(); defer s.mu.Unlock(); s.closed = true; s.admitted = false }
func (s *State) Admit(ctx context.Context, launch *Launch, complete Completer, healthy func() bool) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return ErrClosed
	}
	if s.admitted {
		s.mu.Unlock()
		return nil
	}
	if s.flight != nil {
		done := s.flight
		s.mu.Unlock()
		select {
		case <-done:
			if s.Admitted() {
				return nil
			}
			return ErrNotReady
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if !s.facts.Ready() || ctx.Err() != nil || healthy == nil || !healthy() {
		s.mu.Unlock()
		return ErrNotReady
	}
	s.flight = make(chan struct{})
	s.mu.Unlock()
	var err error
	if launch != nil {
		if complete == nil {
			err = ErrNotReady
		} else {
			err = complete.Complete(ctx, *launch)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	defer func() { close(s.flight); s.flight = nil }()
	if s.closed {
		return ErrClosed
	}
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !healthy() {
		return ErrNotReady
	}
	s.admitted = true
	return nil
}
