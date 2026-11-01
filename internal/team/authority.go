package team

import (
	"context"
	"sync"
	"time"
)

// AdmissionRequest asks the Authority whether a grant currently permits an
// operation for an account. The store builds it from stored job fields,
// never from a worker's arguments.
type AdmissionRequest struct {
	Grant     string
	Account   AccountID
	Target    TargetBinding
	Operation Operation
}

// Admission is the Authority's positive answer: the grant's current version
// and the authority's epoch, valid until ExpiresAt (at most five seconds
// after IssuedAt under the default policy). The store compares Version and
// Epoch with the job's stored snapshot inside the admission transaction.
type Admission struct {
	Grant     string
	Version   int64
	Epoch     int64
	IssuedAt  time.Time
	ExpiresAt time.Time
}

// Authority is the online grant check. The console owns grants; this
// package only sees Introspect. Errors: ErrGrantRevoked when the grant is
// revoked, unknown, or does not cover the request; ErrAuthorityUnavailable
// when no answer could be obtained. The second never counts as revocation.
type Authority interface {
	Introspect(ctx context.Context, req AdmissionRequest) (Admission, error)
}

// Grant is a FakeAuthority entry.
type Grant struct {
	Account    AccountID
	Operations map[Operation]bool
	Repository string // "" matches any repository target
	Subject    string // "" matches any business target
	Version    int64
	Revoked    bool
}

// FakeAuthority is the deterministic in-memory Authority used by tests and
// the fixture. Versions and the epoch move only through its methods; it
// can be made unavailable to exercise fail-closed paths.
type FakeAuthority struct {
	mu          sync.Mutex
	clock       Clock
	ttl         time.Duration
	epoch       int64
	grants      map[string]*Grant
	unavailable bool
	calls       int
}

// NewFakeAuthority returns an authority issuing admissions valid for ttl.
func NewFakeAuthority(clock Clock, ttl time.Duration) *FakeAuthority {
	return &FakeAuthority{clock: clock, ttl: ttl, epoch: 1, grants: map[string]*Grant{}}
}

// Issue records a grant under ref at version 1.
func (a *FakeAuthority) Issue(ref string, g Grant) {
	a.mu.Lock()
	defer a.mu.Unlock()
	ops := map[Operation]bool{}
	for k, v := range g.Operations {
		ops[k] = v
	}
	g.Operations = ops
	g.Version = 1
	g.Revoked = false
	a.grants[ref] = &g
}

// Revoke marks the grant revoked and bumps its version.
func (a *FakeAuthority) Revoke(ref string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if g, ok := a.grants[ref]; ok {
		g.Revoked = true
		g.Version++
	}
}

// Amend bumps the grant's version without revoking it, the way a console
// edit would. Stored snapshots then read as stale until revalidated.
func (a *FakeAuthority) Amend(ref string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if g, ok := a.grants[ref]; ok {
		g.Version++
	}
}

// RotateEpoch invalidates every stored snapshot, as a console restore does.
func (a *FakeAuthority) RotateEpoch() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.epoch++
}

// SetUnavailable makes Introspect answer ErrAuthorityUnavailable.
func (a *FakeAuthority) SetUnavailable(v bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.unavailable = v
}

// Calls counts Introspect calls, so a test can pin that admission went
// online exactly once per dispatch.
func (a *FakeAuthority) Calls() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.calls
}

// Introspect implements Authority.
func (a *FakeAuthority) Introspect(ctx context.Context, req AdmissionRequest) (Admission, error) {
	if err := ctx.Err(); err != nil {
		return Admission{}, fail(CodeAuthorityUnavailable, "%v", err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls++
	if a.unavailable {
		return Admission{}, fail(CodeAuthorityUnavailable, "fake authority offline")
	}
	g, ok := a.grants[req.Grant]
	if !ok || g.Revoked {
		return Admission{}, fail(CodeGrantRevoked, "grant %q", req.Grant)
	}
	if g.Account != req.Account || !g.Operations[req.Operation] {
		return Admission{}, fail(CodeGrantRevoked, "grant %q does not cover %s for %s", req.Grant, req.Operation, req.Account)
	}
	switch req.Target.Kind {
	case TargetRepository:
		if g.Repository != "" && g.Repository != req.Target.Repository {
			return Admission{}, fail(CodeGrantRevoked, "grant %q does not cover repository %s", req.Grant, req.Target.Repository)
		}
	case TargetBusiness:
		if g.Subject != "" && g.Subject != req.Target.Subject {
			return Admission{}, fail(CodeGrantRevoked, "grant %q does not cover subject %s", req.Grant, req.Target.Subject)
		}
	default:
		return Admission{}, fail(CodeUnknownKind, "target kind %q", req.Target.Kind)
	}
	now := a.clock.Now()
	return Admission{Grant: req.Grant, Version: g.Version, Epoch: a.epoch, IssuedAt: now, ExpiresAt: now.Add(a.ttl)}, nil
}
