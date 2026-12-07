package termfence

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/boxid"
)

const (
	// ConfirmPositiveTTL keeps a "terminated" answer: an instance does not
	// come back, and AWS forgets it within about an hour.
	ConfirmPositiveTTL = 24 * time.Hour
	// ConfirmNegativeTTL keeps every other answer, errors included, so a
	// caller that asks every tick makes about one describe in ten seconds.
	ConfirmNegativeTTL = 10 * time.Second
)

// SameAccountTerminated is Verify's identity and state check for a caller
// that holds no roster entry for the instance: it is another box of this
// box's own account and region, so self supplies both. It returns nil only
// for a describe reply that names iid, in self's account and region, in the
// state terminated. Every refusal wraps ErrNotEvidence.
func SameAccountTerminated(self boxid.Cloud, iid string, o Observation) error {
	switch {
	case !self.Complete():
		return refuse("this box has no proven cloud identity")
	case iid == "":
		return refuse("no instance to confirm")
	case iid == self.InstanceID:
		return refuse("%s is this box", iid)
	case o.Via != ViaDescribe:
		return refuse("source %q is not a describe", o.Via)
	case !o.Found:
		return refuse("the describe said nothing about %s; absence is not termination", iid)
	case o.InstanceID != iid:
		return refuse("observed %s, asked about %s", o.InstanceID, iid)
	case o.Account != self.Account:
		return refuse("observed in account %q, this box is in %q", o.Account, self.Account)
	case o.Region != self.Region:
		return refuse("observed in region %q, this box is in %q", o.Region, self.Region)
	case o.State != stateTerminated:
		return refuse("state is %q; only %q counts", o.State, stateTerminated)
	}
	return nil
}

// Confirmer answers whether another box's instance is terminated, asking
// EC2 in this box's own account and region and nowhere else. One describe
// per instance id per TTL; the cache lives as long as the process.
type Confirmer struct {
	// API builds the EC2 client for region. It is called until it first
	// succeeds, never concurrently, and the client it returns is kept.
	API func(ctx context.Context, region string) (EC2, error)
	// Self is this box's proven cloud identity.
	Self func() boxid.Cloud
	// Now is time.Now when nil.
	Now func() time.Time
	// Logf is log.Printf when nil.
	Logf func(string, ...any)
	// OnConfirmed runs after cache publication, including positive cache hits.
	// A failed journal enqueue is retried by the next caller.
	OnConfirmed func(context.Context, string) error

	apiMu sync.Mutex // serializes client construction; spans every iid
	api   EC2

	// afterRefresh, when set, runs when a Refresh's describe has ended
	// (a test's signal).
	afterRefresh func()

	mu       sync.Mutex // guards the fields below; never held across a call out
	cache    map[string]confirmed
	inflight map[string]*flight
	evident  map[string]bool // instances whose first evidence is logged
}

type confirmed struct {
	observation Observation
	observedAt  time.Time
	until       time.Time
	yes         bool
	err         error
}

// flight is the one describe in progress for an instance id. Waiters take
// its answer; res is written before done is closed.
type flight struct {
	done    chan struct{}
	res     confirmed
	waiters int
}

func (c *Confirmer) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Confirmer) logf(format string, a ...any) {
	if c.Logf != nil {
		c.Logf(format, a...)
		return
	}
	log.Printf(format, a...)
}

// Terminated reports whether the EC2 instance iid is terminated. It
// answers false without error for this box's own instance and for anything
// a describe does not prove: another state, another account or region, an
// instance AWS no longer lists. A describe failure, or a Self that is not
// a complete identity, is an error.
//
// At most one describe per instance id is in flight: callers that arrive
// while one runs wait for it and take its answer, and the answer is cached
// before they are released.
func (c *Confirmer) Terminated(ctx context.Context, iid string) (bool, error) {
	yes, err := c.terminated(ctx, iid)
	if yes && err == nil && c.OnConfirmed != nil {
		err = c.OnConfirmed(ctx, iid)
	}
	return yes, err
}

func (c *Confirmer) terminated(ctx context.Context, iid string) (bool, error) {
	self := c.Self()
	if !self.Complete() {
		return false, errors.New("termfence: this box's cloud identity is incomplete")
	}
	if iid == "" || iid == self.InstanceID {
		return false, nil
	}
	c.mu.Lock()
	if e, ok := c.cache[iid]; ok && c.now().Before(e.until) {
		c.mu.Unlock()
		return e.yes, e.err
	}
	if f, ok := c.inflight[iid]; ok {
		f.waiters++
		c.mu.Unlock()
		select {
		case <-f.done:
			return f.res.yes, f.res.err
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	f := c.beginLocked(iid)
	c.mu.Unlock()
	c.lead(ctx, self, iid, f)
	return f.res.yes, f.res.err
}

// beginLocked puts a new flight for iid in place; c.mu is held.
func (c *Confirmer) beginLocked(iid string) *flight {
	f := &flight{done: make(chan struct{})}
	if c.inflight == nil {
		c.inflight = map[string]*flight{}
	}
	c.inflight[iid] = f
	return f
}

// lead makes f's describe under ctx, then publishes its answer and ends
// the flight, even if the describe panics.
func (c *Confirmer) lead(ctx context.Context, self boxid.Cloud, iid string, f *flight) {
	f.res = confirmed{err: errors.New("termfence: the describe did not finish")}
	defer func() {
		c.publish(ctx, iid, f)
		close(f.done)
	}()
	f.res = c.ask(ctx, self, iid)
}

// publish caches f's answer and ends the flight, in one step under the
// mutex. An unexpired positive answer is never replaced by a negative or an
// error.
func (c *Confirmer) publish(ctx context.Context, iid string, f *flight) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.inflight, iid)
	now := c.now()
	if old, ok := c.cache[iid]; ok && old.yes && now.Before(old.until) && !f.res.yes {
		f.res = old
		return
	}
	if ctx.Err() != nil {
		return
	}
	ttl := ConfirmNegativeTTL
	if f.res.yes {
		ttl = ConfirmPositiveTTL
	}
	f.res.until = now.Add(ttl)
	if c.cache == nil {
		c.cache = map[string]confirmed{}
	}
	c.cache[iid] = f.res
}

// client returns the kept client, building it on first use. Construction is
// serialized across instance ids, the first success is kept, and a failure
// is not: the next call tries again.
func (c *Confirmer) client(ctx context.Context, region string) (EC2, error) {
	c.apiMu.Lock()
	defer c.apiMu.Unlock()
	if c.api != nil {
		return c.api, nil
	}
	api, err := c.API(ctx, region)
	if err != nil {
		return nil, err
	}
	c.api = api
	return api, nil
}

// ask makes one describe and decides. The mutex is not held across it.
func (c *Confirmer) ask(ctx context.Context, self boxid.Cloud, iid string) confirmed {
	api, err := c.client(ctx, self.Region)
	if err != nil {
		c.logf("termfence: describe %s: %v", iid, err)
		return confirmed{err: err}
	}
	out, err := DescribeInstance(ctx, api, boxid.Cloud{Provider: "aws", Account: self.Account, Region: self.Region, InstanceID: iid})
	if err != nil {
		c.logf("termfence: describe %s: %v", iid, err)
		return confirmed{err: err}
	}
	o := FromDescribe(out, iid, self.Region)
	if o.Found {
		c.logf("termfence: describe %s: %s", iid, o.State)
	} else {
		c.logf("termfence: describe %s: not found", iid)
	}
	switch err := SameAccountTerminated(self, iid, o); {
	case err == nil:
		c.mu.Lock()
		first := !c.evident[iid]
		if c.evident == nil {
			c.evident = map[string]bool{}
		}
		c.evident[iid] = true
		c.mu.Unlock()
		if first {
			c.logf("termfence: %s confirmed terminated (first evidence, request %s)", iid, o.RequestID)
		}
		return confirmed{yes: true, observation: o, observedAt: c.now()}
	case errors.Is(err, ErrNotEvidence):
		return confirmed{observation: o, observedAt: c.now()}
	default:
		return confirmed{err: err}
	}
}

// Cached is the unexpired answer cached for iid, with no describe, no wait
// and no OnConfirmed: terminated as Terminated would answer it (an error
// is not terminated), and known false when nothing unexpired is cached.
// The request path asks it (#1765), so a slow EC2 never holds a request.
func (c *Confirmer) Cached(iid string) (terminated, known bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.cache[iid]
	if !ok || !c.now().Before(e.until) {
		return false, false
	}
	return e.yes && e.err == nil, true
}

// Refresh starts one describe of iid in the background and returns at
// once, unless an unexpired answer is cached or a describe is in flight;
// the flight is in place before it returns, so a burst of calls starts
// one. Its answer is cached as Terminated's is; OnConfirmed is not run.
// The describe's own bound is RefreshTimeout, longer than any wake's, so
// a caller that joins the flight is not cut short by it: each waiter
// leaves on its own context. Nothing for this box's own instance, an
// empty iid, or a Self that is not a complete identity.
func (c *Confirmer) Refresh(iid string) {
	self := c.Self()
	if !self.Complete() || iid == "" || iid == self.InstanceID {
		return
	}
	c.mu.Lock()
	e, cached := c.cache[iid]
	_, flying := c.inflight[iid]
	if (cached && c.now().Before(e.until)) || flying {
		c.mu.Unlock()
		return
	}
	f := c.beginLocked(iid)
	c.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), RefreshTimeout)
		defer cancel()
		c.lead(ctx, self, iid, f)
		if c.afterRefresh != nil {
			c.afterRefresh()
		}
	}()
}

// RefreshTimeout bounds a Refresh's describe.
const RefreshTimeout = time.Minute
