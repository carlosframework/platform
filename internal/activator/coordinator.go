package activator

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/replicas"
)

// errReleaseTermNotHeld is ReleaseState's own refusal before any request:
// this client does not hold the term (lost, expired, another term, or the
// client closed). It is replicas.ErrFenced to every caller.
var errReleaseTermNotHeld = fmt.Errorf("%w: this box does not hold the coordinator term", replicas.ErrFenced)

var ErrReplicaReleaseUnknown = errors.New("the release command's result is unknown, so the deploy stopped and the previous build keeps serving. deploy again to retry the command")

type CoordinatorClient interface {
	Acquire(context.Context, replicas.Identity) (replicas.Authority, error)
	ReleaseState(context.Context, replicas.Identity, replicas.ReleaseChange) (replicas.Deploy, error)
}

type CoordinatorExchange func(context.Context, replicas.Identity, replicas.CoordinatorChange) (replicas.CoordinatorReply, error)
type ReleaseExchange func(context.Context, replicas.Identity, replicas.ReleaseChange) (replicas.Deploy, error)

type CoordinationClient struct {
	mu        sync.Mutex
	opMu      sync.Mutex
	box, boot string
	exchange  CoordinatorExchange
	release   ReleaseExchange
	now       func() time.Time
	wake      chan struct{}
	cancel    context.CancelFunc
	done      chan struct{}
	closed    bool
	held      map[replicas.Identity]*coordinatorAuthority
	retry     map[replicas.Identity]time.Time
}

func NewCoordinatorClient(box, boot string, exchange CoordinatorExchange, release ReleaseExchange) *CoordinationClient {
	return &CoordinationClient{box: box, boot: boot, exchange: exchange, release: release, now: time.Now, held: make(map[replicas.Identity]*coordinatorAuthority), retry: make(map[replicas.Identity]time.Time)}
}

// Held returns only a currently held authority for this exact lifetime.
// It performs no acquisition or network request.
func (c *CoordinationClient) Held(id replicas.Identity) replicas.Authority {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	if a := c.held[id]; a != nil && a.errLocked() == nil {
		return a
	}
	return nil
}

// HeldTerm is the term of a currently held authority for this exact
// lifetime, or "". Swap transitions name it; it performs no request.
func (c *CoordinationClient) HeldTerm(id replicas.Identity) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return ""
	}
	if a := c.held[id]; a != nil && a.errLocked() == nil {
		return a.term
	}
	return ""
}

// HeldForHost refuses ambiguous lifetimes rather than selecting authority
// from a different incarnation of a hostname.
func (c *CoordinationClient) HeldForHost(host string) replicas.Authority {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	var result replicas.Authority
	for id, a := range c.held {
		if id.Host != host || a.errLocked() != nil {
			continue
		}
		if result != nil {
			return nil
		}
		result = a
	}
	return result
}

// Start owns the renewal worker until Close or ctx cancellation.
func (c *CoordinationClient) Start(ctx context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.done != nil {
		return
	}
	ctx, c.cancel = context.WithCancel(ctx)
	c.wake = make(chan struct{}, 1)
	c.done = make(chan struct{})
	go func() {
		defer close(c.done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-c.wake:
				c.Tick(ctx)
			}
		}
	}()
}

// SignalTick coalesces agent ticks without waiting for a console request.
func (c *CoordinationClient) SignalTick() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.wake == nil {
		return
	}
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// Tick renews only held terms. Production calls it on the renewal worker.
func (c *CoordinationClient) Tick(ctx context.Context) {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	c.mu.Lock()
	pending := make([]*coordinatorAuthority, 0, len(c.held))
	if !c.closed {
		for id, a := range c.held {
			if a.errLocked() != nil {
				delete(c.held, id)
				continue
			}
			if !c.now().Before(a.renewAt) {
				pending = append(pending, a)
			}
		}
	}
	c.mu.Unlock()
	for _, a := range pending {
		c.mu.Lock()
		if c.closed || a.errLocked() != nil {
			c.mu.Unlock()
			continue
		}
		oldUntil := a.until
		c.mu.Unlock()
		rctx, cancel := context.WithDeadline(ctx, oldUntil)
		_, until, err := c.request(rctx, a.id, "renew", a.term)
		cancel()
		c.mu.Lock()
		var held *replicas.CoordinatorHeldError
		definitive := errors.Is(err, replicas.ErrFenced) || errors.Is(err, replicas.ErrInvalid) || errors.As(err, &held)
		if definitive || c.closed || a.errLocked() != nil {
			a.loseLocked()
			delete(c.held, a.id)
		} else if err == nil {
			a.until = until
			a.renewAt = c.now().Add(replicas.CoordinatorRenewAfter)
		}
		c.mu.Unlock()
	}
}

func (c *CoordinationClient) request(ctx context.Context, id replicas.Identity, op, term string) (replicas.CoordinatorReply, time.Time, error) {
	if c.box == "" || c.boot == "" || c.exchange == nil {
		return replicas.CoordinatorReply{}, time.Time{}, replicas.ErrFenced
	}
	start := c.now()
	r, err := c.exchange(ctx, id, replicas.CoordinatorChange{Op: op, Term: term, Box: c.box, BootID: c.boot})
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return r, time.Time{}, err
	}
	if op == "release" {
		return r, time.Time{}, nil
	}
	if r.RemainingMS <= replicas.CoordinatorSafetyMargin.Milliseconds() || r.RemainingMS > replicas.CoordinatorTTL.Milliseconds() || r.Lease.Term == "" || (term != "" && r.Lease.Term != term) || r.Lease.Box != c.box || r.Lease.BootID != c.boot {
		return r, time.Time{}, replicas.ErrFenced
	}
	until := start.Add(time.Duration(r.RemainingMS)*time.Millisecond - replicas.CoordinatorSafetyMargin)
	if !c.now().Before(until) {
		return r, time.Time{}, replicas.ErrFenced
	}
	return r, until, nil
}

func (c *CoordinationClient) Acquire(ctx context.Context, id replicas.Identity) (replicas.Authority, error) {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, replicas.ErrFenced
	}
	if a := c.held[id]; a != nil && a.errLocked() == nil {
		c.mu.Unlock()
		return a, nil
	}
	if at := c.retry[id]; c.now().Before(at) {
		c.mu.Unlock()
		return nil, &replicas.CoordinatorHeldError{RetryAt: at}
	}
	c.mu.Unlock()
	r, until, err := c.request(ctx, id, "acquire", "")
	c.mu.Lock()
	if err != nil {
		var held *replicas.CoordinatorHeldError
		if errors.As(err, &held) {
			c.retry[id] = held.RetryAt
		}
		c.mu.Unlock()
		return nil, err
	}
	if c.closed {
		c.mu.Unlock()
		_, _, _ = c.request(ctx, id, "release", r.Lease.Term)
		return nil, replicas.ErrFenced
	}
	a := &coordinatorAuthority{client: c, id: id, term: r.Lease.Term, until: until, renewAt: c.now().Add(replicas.CoordinatorRenewAfter), lost: make(chan struct{})}
	c.held[id] = a
	delete(c.retry, id)
	c.mu.Unlock()
	return a, nil
}

func (c *CoordinationClient) ReleaseState(ctx context.Context, id replicas.Identity, change replicas.ReleaseChange) (replicas.Deploy, error) {
	c.mu.Lock()
	a := c.held[id]
	if change.Term == "" && a != nil {
		change.Term = a.term
	}
	if c.closed || a == nil || a.errLocked() != nil || a.term != change.Term || c.release == nil {
		c.mu.Unlock()
		return replicas.Deploy{}, errReleaseTermNotHeld
	}
	c.mu.Unlock()
	d, err := c.release(ctx, id, change)
	if err != nil {
		return d, err
	}
	if err = a.Err(); err != nil {
		return replicas.Deploy{}, err
	}
	phase := change.Op
	if phase == "begin" {
		phase = "pending"
	}
	// A lost success reply replayed after the swap finished reads done.
	if (d.Phase != phase && !(phase == "released" && d.Phase == "done")) || d.ID != change.ID || d.Term != change.Term || d.Incarnation != id.Incarnation || d.Target != change.Target {
		return replicas.Deploy{}, replicas.ErrFenced
	}
	return d, nil
}

func (c *CoordinationClient) Close(ctx context.Context) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	if c.cancel != nil {
		c.cancel()
	}
	done := c.done
	pending := make([]*coordinatorAuthority, 0, len(c.held))
	for id, a := range c.held {
		a.loseLocked()
		pending = append(pending, a)
		delete(c.held, id)
	}
	c.mu.Unlock()
	if done != nil {
		<-done
	}
	c.opMu.Lock()
	defer c.opMu.Unlock()
	for _, a := range pending {
		_, _, _ = c.request(ctx, a.id, "release", a.term)
	}
}

type coordinatorAuthority struct {
	client         *CoordinationClient
	id             replicas.Identity
	term           string
	until, renewAt time.Time
	lost           chan struct{}
	ended          bool
}

func (a *coordinatorAuthority) loseLocked() {
	if !a.ended {
		a.ended = true
		close(a.lost)
	}
}
func (a *coordinatorAuthority) errLocked() error {
	if a.ended || !a.client.now().Before(a.until) {
		a.loseLocked()
		return replicas.ErrFenced
	}
	return nil
}
func (a *coordinatorAuthority) Err() error {
	a.client.mu.Lock()
	defer a.client.mu.Unlock()
	return a.errLocked()
}
func (a *coordinatorAuthority) Lost() <-chan struct{} { _ = a.Err(); return a.lost }
func (a *coordinatorAuthority) SafeUntil() (time.Time, error) {
	a.client.mu.Lock()
	defer a.client.mu.Unlock()
	return a.until, a.errLocked()
}
func (a *coordinatorAuthority) Release(ctx context.Context) error {
	c := a.client
	c.opMu.Lock()
	defer c.opMu.Unlock()
	c.mu.Lock()
	if err := a.errLocked(); err != nil {
		c.mu.Unlock()
		return err
	}
	a.loseLocked()
	delete(c.held, a.id)
	c.mu.Unlock()
	_, _, err := c.request(ctx, a.id, "release", a.term)
	return err
}
