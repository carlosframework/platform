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
//     addresses, or an answer whose every address is refused) changes
//     nothing: the name keeps the last addresses it resolved to, and is
//     asked again after MinTTL, doubling to MaxTTL while it keeps failing.
//   - An incomplete answer (A or AAAA failed) never removes a held
//     address: it keeps every address the name holds, adds the answer's
//     new ones only while there is room under egressaddr.MaxPerName, and
//     counts as a failure, reported and retried like one. Every failure
//     keeps the held addresses through one helper (keptHeld), never
//     rebuilding them from what has lingered, so the cap always holds.
//   - An address that leaves an answer stays open for Linger from the
//     first good answer that left it out, so a name whose answers rotate
//     does not close and reopen the same addresses, and a connection to an
//     address that just left is not cut at once. Additions take effect at
//     once. An address that Check or the rules now refuse is dropped at
//     the next good answer, linger or not.
//   - The addresses a row already holds for a name are seeded (Seed)
//     before its first lookup, so an agent restart keeps them and lets
//     them linger like any other.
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

// errNoUsable is a good answer whose every address was refused: kept as a
// failure, so the last good addresses stay.
var errNoUsable = errors.New("no usable address in the answer")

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
	// gone is each address opened, and when a good answer first left it
	// out (zero while the latest answer holds it). Recomputed at each good
	// answer: addresses past Linger are dropped then, never between answers.
	gone     map[netip.Addr]time.Time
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
			e = &entry{gone: map[netip.Addr]time.Time{}}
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
		c.failLocked(e, err, now, minTTL, maxTTL)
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
	// An address held before that is refused now (a box took it, say) is
	// dropped whatever the answer, linger or not.
	for a := range e.gone {
		if c.refuse(a) != "" {
			delete(e.gone, a)
		}
	}
	if len(current) == 0 {
		// Nothing usable: a failure, so the addresses the name holds stay,
		// less any now refused. Never rebuilt from gone, which can hold
		// more than the cap (Astra R3).
		held := keptHeld(e)
		changed := !slices.Equal(held, e.held)
		e.held = held
		e.notes = notes
		c.failLocked(e, errNoUsable, now, minTTL, maxTTL)
		return changed
	}
	if ans.Incomplete {
		return c.applyIncompleteLocked(e, current, notes, ans, now, minTTL, maxTTL)
	}
	for _, a := range current {
		e.gone[a] = time.Time{}
	}
	for a, since := range e.gone {
		switch {
		case slices.Contains(current, a):
		case since.IsZero():
			e.gone[a] = now
		case !now.Before(since.Add(linger)):
			delete(e.gone, a)
		}
	}
	held := heldOf(e.gone, current)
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

// errIncomplete stands in for an incomplete answer that carries no Missing.
var errIncomplete = errors.New("one of the A and AAAA queries failed")

// applyIncompleteLocked records an incomplete answer (one of A and AAAA
// failed) on e. Such an answer says what the name has, never what it
// lacks, so it removes nothing: every address the name holds stays (bar
// one the rules or Check now refuse, dropped by apply before this), the
// answer's new addresses are added only while there is room under
// egressaddr.MaxPerName, and nothing lingers out. It is a failure for the
// report and the retry, with the failed query's error. current is the
// answer's usable addresses, never empty. Callers hold c.mu.
func (c *Cache) applyIncompleteLocked(e *entry, current []netip.Addr, notes []string, ans Answer, now time.Time, minTTL, maxTTL time.Duration) bool {
	held := keptHeld(e)
	for _, a := range current {
		if slices.Contains(held, a) {
			e.gone[a] = time.Time{}
			continue
		}
		if len(held) < egressaddr.MaxPerName {
			held = append(held, a)
			e.gone[a] = time.Time{}
		}
	}
	// What gone holds beyond held was never opened, or was cut by the cap:
	// forget it, so a later answer cannot linger it back in.
	for a := range e.gone {
		if !slices.Contains(held, a) {
			delete(e.gone, a)
		}
	}
	slices.SortFunc(held, netip.Addr.Compare)
	changed := !e.resolved || !slices.Equal(held, e.held)
	e.held, e.resolved, e.notes = held, true, notes
	err := ans.Missing
	if err == nil {
		err = errIncomplete
	}
	c.failLocked(e, err, now, minTTL, maxTTL)
	return changed
}

// keptHeld is what a failure keeps (an all-refused answer, an incomplete
// answer): the addresses e holds, less any apply just dropped from gone as
// now refused. It never adds and never reads the rest of gone, so it stays
// within egressaddr.MaxPerName as e.held does. Callers hold c.mu.
func keptHeld(e *entry) []netip.Addr {
	var held []netip.Addr
	for _, a := range e.held {
		if _, ok := e.gone[a]; ok {
			held = append(held, a)
		}
	}
	return held
}

// failLocked records a failed lookup on e: the error, when the failures
// began, and the next try, MinTTL doubling to MaxTTL. Callers hold c.mu.
func (c *Cache) failLocked(e *entry, err error, now time.Time, minTTL, maxTTL time.Duration) {
	if e.fails == 0 {
		e.failing = now
	}
	e.fails++
	e.err = failureText(err)
	back := minTTL << min(e.fails-1, 16)
	e.next = now.Add(min(back, maxTTL))
}

// Seed gives a name the cache does not know yet the addresses a row
// already holds for it, so they stay open, and linger, across an agent
// restart. Addresses the rules or Check refuse are left out. A name the
// cache knows is left alone.
func (c *Cache) Seed(name string, addrs []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.names == nil {
		c.names = map[string]*entry{}
	}
	if _, ok := c.names[name]; ok {
		return
	}
	e := &entry{gone: map[netip.Addr]time.Time{}}
	for _, s := range addrs {
		a, err := netip.ParseAddr(s)
		if err != nil || c.refuse(a.Unmap()) != "" {
			continue
		}
		e.gone[a.Unmap()] = time.Time{}
	}
	e.held = heldOf(e.gone, nil)
	if len(e.held) > egressaddr.MaxPerName {
		e.held = e.held[:egressaddr.MaxPerName]
	}
	slices.SortFunc(e.held, netip.Addr.Compare)
	c.names[name] = e
}

// heldOf is the addresses gone holds, the current answer's first (in its
// order), then the rest, most recently in an answer first.
func heldOf(gone map[netip.Addr]time.Time, current []netip.Addr) []netip.Addr {
	held := slices.Clone(current)
	var rest []netip.Addr
	for a := range gone {
		if !slices.Contains(current, a) {
			rest = append(rest, a)
		}
	}
	slices.SortFunc(rest, func(a, b netip.Addr) int {
		// Still in an answer (zero) first, then most recently left.
		ga, gb := gone[a], gone[b]
		switch {
		case ga.IsZero() && !gb.IsZero():
			return -1
		case gb.IsZero() && !ga.IsZero():
			return 1
		}
		if c := gb.Compare(ga); c != 0 {
			return c
		}
		return a.Compare(b)
	})
	return append(held, rest...)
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
	case errors.Is(err, errNoUsable):
		return "every address in the answer was left out"
	}
	return fmt.Sprintf("the lookup failed: %s", err)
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
