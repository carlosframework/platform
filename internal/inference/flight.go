package inference

import (
	"crypto/subtle"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/inference/store"
	"github.com/carlosframework/platform/internal/inference/wire"
)

// flight is one model-plane request from registration until its handler
// returns ("The request lifecycle"). While it is in the registry every cut
// finds it. Each resource it takes has exactly one release, and only
// register, hold, cut, finish and settle take or release one.
type flight struct {
	id     string
	parent Parent
	// generation and keyHash are the app key that authenticated, "" for a
	// task token. Never the secret (F22).
	generation, keyHash string
	gate                *gate  // a task token's grant; nil for an app key
	grant               string // gate's grant id, set at registration; "" for an app key
	tokenHash           string // the admitting task token's hash; "" for an app key
	// deadline is fixed at registration: min(token expiry, grant deadline,
	// start + MaxStream) for a token, start + MaxStream for an app key.
	// Revocation and retirement end it sooner by cutting.
	deadline time.Time
	dw       *downstream // every byte after registration, error envelopes included

	cutCh, done      chan struct{} // closed once, by cut and by finish
	cutOnce, finOnce sync.Once
	cutReason        string // the first cut's reason; written once inside cutOnce
	// held: the hold committed, so the account slot is now settlement's.
	held atomic.Bool
}

// newFlight builds an unregistered flight for the caller c, writing to w.
func (s *Server) newFlight(id string, c caller, w http.ResponseWriter) *flight {
	return &flight{
		id:         id,
		parent:     c.parent,
		generation: c.generation,
		keyHash:    c.hashHex,
		gate:       c.gate,
		tokenHash:  c.tokenHash,
		dw:         newDownstream(w, s.clock.Now),
		cutCh:      make(chan struct{}),
		done:       make(chan struct{}),
	}
}

// cut ends the flight's client stream: it closes cutCh, then takes the
// writer's lock and marks it cut, so it returns only once no write is in
// progress and none will follow. A repeat is a no-op that still waits for
// the writer. It takes no other lock: callers cut after unlocking.
func (f *flight) cut(reason string) {
	f.signal(reason)
	f.dw.Cut()
}

// signal is cut's first half: it closes cutCh once, recording the first
// reason, and does not wait for the writer.
func (f *flight) signal(reason string) {
	f.cutOnce.Do(func() {
		f.cutReason = reason
		close(f.cutCh)
	})
}

// slots are the account in-flight slots (§8.6), keyed by request id so a
// release is idempotent.
type slots struct {
	mu    sync.Mutex
	taken map[string]int    // account -> slots held
	owner map[string]string // request id -> account
}

func newSlots() *slots { return &slots{taken: map[string]int{}, owner: map[string]string{}} }

// take gives id one of account's max slots. It refuses, recording nothing,
// when the account is full or id already holds a slot.
func (c *slots) take(id, account string, max int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.owner[id]; ok || c.taken[account] >= max {
		return false
	}
	c.taken[account]++
	c.owner[id] = account
	return true
}

// give frees id's slot if it holds one; a repeat, or an id that never took
// one, is a no-op.
func (c *slots) give(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	account, ok := c.owner[id]
	if !ok {
		return
	}
	delete(c.owner, id)
	if c.taken[account]--; c.taken[account] <= 0 {
		delete(c.taken, account)
	}
}

// count is how many slots account holds.
func (c *slots) count(account string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.taken[account]
}

// register admits f for alias, or refuses it having released whatever it
// took. For a task token it holds the gate's mutex, then the registry's,
// so the last checks and the registration are one critical section
// against revoke, retirement and CutWhere: a registration either finishes
// before their walk, and is cut by it, or starts after and is refused.
//
// Revalidation, under both locks: the server ready and Serving nil; for an
// app key, the same credential still held and its parent live; for a task
// token, the token still live, the gate open, the parent live and the
// alias allowed. Then the account slot, then the grant slot.
func (s *Server) register(f *flight, alias string) *wire.Error {
	s.pause(func(h *hooks) func() { return h.beforeRegister })
	deadline, e := s.registerLocked(f, alias)
	if e != nil {
		return e
	}
	// Only now, with every mutex released: dw.mu is never taken under the
	// gate's or the registry's. Until it is set the writer refuses all.
	f.dw.setDeadline(deadline)
	return nil
}

// registerLocked is register's critical section: g.mu (a token), then
// reg.mu.
func (s *Server) registerLocked(f *flight, alias string) (time.Time, *wire.Error) {
	if g := f.gate; g != nil {
		g.mu.Lock()
		defer g.mu.Unlock()
	}
	s.reg.mu.Lock()
	defer s.reg.mu.Unlock()
	deadline, e := s.revalidateLocked(f, alias)
	if e != nil {
		return time.Time{}, e
	}
	s.pause(func(h *hooks) func() { return h.afterRevalidate })
	if e := s.enterLocked(f); e != nil {
		return time.Time{}, e
	}
	f.deadline = deadline
	return deadline, nil
}

// revalidateLocked is register's checks, under g.mu (a token) and reg.mu.
// It returns the flight's deadline.
func (s *Server) revalidateLocked(f *flight, alias string) (time.Time, *wire.Error) {
	now := s.clock.Now()
	if e := s.notReadyLocked(); e != nil {
		return time.Time{}, e
	}
	if s.auth.Serving() != nil {
		e := wire.MsgAuthorityStale.Err("")
		e.RetryAfter = retryStale
		return time.Time{}, &e
	}
	invalid := wire.MsgKeyInvalid.Err("")
	deadline := now.Add(s.cfg.MaxStream)
	g := f.gate
	if g == nil {
		c, ok := s.auth.AppCredential(f.parent.Account, f.parent.App, f.generation)
		if !ok || c.Parent != f.parent || subtle.ConstantTimeCompare([]byte(c.HashHex), []byte(f.keyHash)) != 1 ||
			!s.auth.ParentLive(f.parent) {
			return time.Time{}, &invalid
		}
		return deadline, nil
	}
	i := slices.IndexFunc(g.tokens, func(t store.Token) bool { return t.Hash == f.tokenHash })
	if i < 0 {
		return time.Time{}, &invalid // retired since authentication
	}
	tok := g.tokens[i]
	if !now.Before(tok.ExpiresAt) {
		e := wire.MsgTokenExpired.Err("")
		return time.Time{}, &e
	}
	if !g.openAt(now) || !s.auth.ParentLive(g.parent()) {
		return time.Time{}, &invalid
	}
	if len(g.g.Models) > 0 && !slices.Contains(g.g.Models, alias) {
		e := wire.MsgPermissionModel.Err("")
		return time.Time{}, &e
	}
	return minTime(deadline, tok.ExpiresAt, g.g.Deadline), nil
}

// enterLocked takes the account slot, then the grant slot, then the
// registry entry and the admission Drain waits for (D3), under g.mu (a
// token) and reg.mu. On a refusal it gives back what it took. Lock order:
// g.mu, reg.mu, then slots.mu or pumpsMu, never both.
func (s *Server) enterLocked(f *flight) *wire.Error {
	if !s.slots.take(f.id, f.parent.Account, s.cfg.AccountInflight) {
		e := wire.MsgRateAccountInflight.Err("")
		return &e
	}
	grant := ""
	if g := f.gate; g != nil {
		if len(g.flights) >= g.g.MaxInflight {
			s.slots.give(f.id)
			e := wire.MsgRateGrantInflight.Err("")
			return &e
		}
		g.flights[f] = struct{}{}
		grant = g.g.ID
	}
	f.grant = grant
	s.reg.flights[f] = struct{}{}
	s.beginAdmission(f, grant)
	return nil
}

// finish is the handler's one deferred release: it cuts f, so nothing more
// is written, ends its admission if nothing else did, removes it from the
// registry and its grant, gives back the account slot unless the hold
// committed (then it is settlement's), and closes done. A repeat is a
// no-op.
func (s *Server) finish(f *flight) {
	f.finOnce.Do(func() {
		f.cut("finish")
		s.endAdmission(f.id)
		if g := f.gate; g != nil {
			g.mu.Lock()
			defer g.mu.Unlock()
		}
		s.reg.mu.Lock()
		delete(s.reg.flights, f)
		if g := f.gate; g != nil {
			delete(g.flights, f)
		}
		s.reg.mu.Unlock()
		if !f.held.Load() {
			s.slots.give(f.id)
		}
		close(f.done)
	})
}

// cutAll cuts every flight in fs, after the caller has unlocked, and
// returns once it has held every flight's writer lock. It signals them all
// first, then waits for their writers together: a write in progress ends
// within writeTimeout, so the whole walk does too (reading 7), however
// many flights it holds. One after another it would take a writeTimeout
// per flight, and every flight not yet reached would go on writing.
func cutAll(fs []*flight, reason string) {
	for _, f := range fs {
		f.signal(reason)
	}
	if len(fs) == 1 {
		fs[0].dw.Cut()
		return
	}
	var wg sync.WaitGroup
	for _, f := range fs {
		wg.Go(f.dw.Cut)
	}
	wg.Wait()
}

// isCut reports whether f has been cut.
func (f *flight) isCut() bool {
	select {
	case <-f.cutCh:
		return true
	default:
		return false
	}
}

func minTime(t time.Time, ts ...time.Time) time.Time {
	for _, u := range ts {
		if u.Before(t) {
			t = u
		}
	}
	return t
}
