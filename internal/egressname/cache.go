package egressname

// Cache is the agent's memory of each granted name (#1732): what it last
// resolved to, when to ask again, and what went wrong. It decides which
// addresses a name opens; the box agent writes them into the rows' name
// tokens (internal/host's names loop) and root holds each to the same
// rules as an address the operator wrote.
//
// The rules it keeps:
//   - A name is asked again when its answer's TTL runs out, never sooner
//     than MinTTL and never later than MaxTTL.
//   - A lookup that fails (a timeout, a server failure, no such name, no
//     addresses) changes nothing: the name keeps the last addresses it
//     resolved to, and is asked again after MinTTL, doubling to MaxTTL
//     while it keeps failing.
//   - An address that leaves an answer stays open for Linger after the
//     answer it was last in, so a name whose answers rotate does not
//     close and reopen the same addresses, and a connection to an address
//     that just left is not cut at once. Additions take effect at once.
//   - Only addresses inside the instance fence are opened: a public one is
//     already reachable and left out, and one Check refuses (loopback, the
//     metadata service, a box of this fleet...) is left out with the
//     reason. At most egressaddr.MaxPerName are opened, the latest answer's
//     first.

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/egressaddr"
)

// Defaults for a zero Cache's knobs.
const (
	DefaultMinTTL = 15 * time.Second
	DefaultMaxTTL = 5 * time.Minute
	DefaultLinger = 5 * time.Minute
	// lookupTimeout bounds one name's lookup, every server and both
	// queries together.
	lookupTimeout = 10 * time.Second
	// parallel is how many names one Refresh looks up at once.
	parallel = 8
)

// Cache holds every name's state. Lookup must be set; the rest have
// defaults. Its methods are safe for concurrent use.
type Cache struct {
	// Lookup resolves one name ((*Resolver).Lookup in production).
	Lookup func(ctx context.Context, name string) (Answer, error)
	// Check refuses an address inside the fence that must not be opened,
	// returning why, or "" to allow it. nil is egressaddr.Allowed alone.
	// egressaddr.Allowed is always applied first.
	Check func(netip.Addr) string
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// MinTTL, MaxTTL and Linger: zero is the default.
	MinTTL, MaxTTL, Linger time.Duration

	mu    sync.Mutex
	names map[string]*entry
}

// entry is one name's state.
type entry struct {
	// seen is each address opened, and the time of the last good answer it
	// was in. Recomputed at each good answer: addresses past Linger are
	// dropped then, never between answers.
	seen     map[netip.Addr]time.Time
	held     []netip.Addr // what the name opens now, sorted
	resolved bool         // at least one good answer since the agent started
	lastOK   time.Time
	err      string
	failing  time.Time // the first failure of the current run of failures
	fails    int
	notes    []string
	next     time.Time
}

// State is one name's state as the box reports it.
type State struct {
	Name string
	// Addrs is what the name opens, sorted. Meaningful only when Resolved.
	Addrs []string
	// Resolved is whether the name has had a good answer since the agent
	// started. Until it has, the agent leaves whatever a row already holds
	// for the name, so a restart never closes an address.
	Resolved bool
	// ResolvedAt is the time of the last good answer.
	ResolvedAt time.Time
	// Error is the last lookup's failure, "" when it succeeded.
	Error string
	// FailingSince is when the current run of failures began; zero when
	// the last lookup succeeded.
	FailingSince time.Time
	// Notes names each address of the last good answer that was left out,
	// and why.
	Notes []string
}

func (c *Cache) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Cache) knobs() (minTTL, maxTTL, linger time.Duration) {
	minTTL, maxTTL, linger = c.MinTTL, c.MaxTTL, c.Linger
	if minTTL <= 0 {
		minTTL = DefaultMinTTL
	}
	if maxTTL <= 0 {
		maxTTL = DefaultMaxTTL
	}
	if maxTTL < minTTL {
		maxTTL = minTTL
	}
	if linger <= 0 {
		linger = DefaultLinger
	}
	return minTTL, maxTTL, linger
}

// Refresh looks up every name in names that is due (new names at once),
// at most parallel at a time, and forgets names not in names. It reports
// whether any name's addresses changed. It returns when every lookup has
// finished or ctx is done.
func (c *Cache) Refresh(ctx context.Context, names []string) bool {
	now := c.now()
	c.mu.Lock()
	if c.names == nil {
		c.names = map[string]*entry{}
	}
	want := map[string]bool{}
	var due []string
	for _, n := range names {
		if want[n] {
			continue
		}
		want[n] = true
		e, ok := c.names[n]
		if !ok {
			e = &entry{seen: map[netip.Addr]time.Time{}}
			c.names[n] = e
		}
		if !e.next.After(now) {
			due = append(due, n)
		}
	}
	for n := range c.names {
		if !want[n] {
			delete(c.names, n)
		}
	}
	c.mu.Unlock()
	slices.Sort(due)

	var (
		wg      sync.WaitGroup
		changed bool
		chMu    sync.Mutex
		sem     = make(chan struct{}, parallel)
	)
	for _, n := range due {
		select {
		case <-ctx.Done():
		case sem <- struct{}{}:
			wg.Add(1)
			go func(name string) {
				defer wg.Done()
				defer func() { <-sem }()
				lctx, cancel := context.WithTimeout(ctx, lookupTimeout)
				ans, err := c.Lookup(lctx, name)
				cancel()
				if c.apply(name, ans, err) {
					chMu.Lock()
					changed = true
					chMu.Unlock()
				}
			}(n)
			continue
		}
		break
	}
	wg.Wait()
	return changed
}

// apply records one lookup's outcome for name and reports whether the
// addresses it opens changed.
func (c *Cache) apply(name string, ans Answer, err error) bool {
	minTTL, maxTTL, linger := c.knobs()
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.names[name]
	if !ok {
		return false // forgotten while it was being looked up
	}
	if err == nil && len(ans.Addrs) == 0 {
		err = ErrNoAddresses
	}
	if err != nil {
		if e.fails == 0 {
			e.failing = now
		}
		e.fails++
		e.err = failureText(err)
		back := minTTL << min(e.fails-1, 16)
		e.next = now.Add(min(back, maxTTL))
		return false
	}
	var current []netip.Addr
	var notes []string
	for _, a := range ans.Addrs {
		a = a.Unmap()
		if why := c.refuse(a); why != "" {
			notes = append(notes, why)
			continue
		}
		current = append(current, a)
	}
	for _, a := range current {
		e.seen[a] = now
	}
	for a, at := range e.seen {
		if !slices.Contains(current, a) && !now.Before(at.Add(linger)) {
			delete(e.seen, a)
		}
	}
	held := heldOf(e.seen, current)
	if len(held) > egressaddr.MaxPerName {
		notes = append(notes, fmt.Sprintf("more than %d addresses; opened the %d most recent", egressaddr.MaxPerName, egressaddr.MaxPerName))
		held = held[:egressaddr.MaxPerName]
	}
	slices.SortFunc(held, netip.Addr.Compare)
	changed := !e.resolved || !slices.Equal(held, e.held)
	e.held, e.resolved, e.lastOK, e.notes = held, true, now, notes
	e.err, e.failing, e.fails = "", time.Time{}, 0
	e.next = now.Add(min(max(ans.TTL, minTTL), maxTTL))
	return changed
}

// heldOf is the addresses seen holds, the current answer's first (in its
// order), then the lingering ones, most recently seen first.
func heldOf(seen map[netip.Addr]time.Time, current []netip.Addr) []netip.Addr {
	held := slices.Clone(current)
	var lingering []netip.Addr
	for a := range seen {
		if !slices.Contains(current, a) {
			lingering = append(lingering, a)
		}
	}
	slices.SortFunc(lingering, func(a, b netip.Addr) int {
		if c := seen[b].Compare(seen[a]); c != 0 {
			return c
		}
		return a.Compare(b)
	})
	return append(held, lingering...)
}

// refuse is why a may not be opened, or "".
func (c *Cache) refuse(a netip.Addr) string {
	if !egressaddr.InsideFence(a) {
		return fmt.Sprintf("%s is a public address and is already reachable", a)
	}
	if err := egressaddr.Allowed(a); err != nil {
		return err.Error()
	}
	if c.Check != nil {
		return c.Check(a)
	}
	return ""
}

// failureText is a lookup error as a person reads it in the box's report.
func failureText(err error) string {
	switch {
	case errors.Is(err, ErrNotFound):
		return "no such name"
	case errors.Is(err, ErrNoAddresses):
		return "the name has no addresses"
	case errors.Is(err, ErrNoServers):
		return "this box has no nameservers"
	case errors.Is(err, context.DeadlineExceeded):
		return "the lookup timed out"
	}
	return "the lookup failed: " + err.Error()
}

// State is name's state, false when the cache does not know it.
func (c *Cache) State(name string) (State, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.names[name]
	if !ok {
		return State{}, false
	}
	st := State{Name: name, Resolved: e.resolved, ResolvedAt: e.lastOK, Error: e.err, FailingSince: e.failing, Notes: slices.Clone(e.notes)}
	for _, a := range e.held {
		st.Addrs = append(st.Addrs, a.String())
	}
	return st, true
}

// NextDue is the earliest time a known name is due, zero with none.
func (c *Cache) NextDue() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	var next time.Time
	for _, e := range c.names {
		if next.IsZero() || e.next.Before(next) {
			next = e.next
		}
	}
	return next
}
