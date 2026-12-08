package inference

import (
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/inference/creds"
	"github.com/carlosframework/platform/internal/inference/store"
	"github.com/carlosframework/platform/internal/inference/wire"
)

// gateState is a grant's in-memory state (§4.2, "One gate per grant").
type gateState int

const (
	// gateOpen admits, renews and revokes.
	gateOpen gateState = iota
	// gateClosing is revocation's tombstone: set before the revoke is
	// durable and never cleared by a failed commit. Nothing is admitted or
	// renewed.
	gateClosing
	// gateClosed is revoked (g.RevokedAt set) or past its deadline.
	gateClosed
)

// tokenGrace is how long an expired token is kept, so a late caller reads
// token_expired (reading 11). The store's sweep uses the same window.
const tokenGrace = 15 * time.Minute

// gate is one grant's record, guarded by mu. Admission, mint, renew and
// revoke all take mu; a cut is never made while holding it.
type gate struct {
	mu    sync.Mutex
	g     store.Grant
	state gateState
	// tokens are the grant's token hashes, newest last: live ones, and
	// expired ones until tokenGrace has passed.
	tokens []store.Token
	// flights are the grant slots: registered flights whose handler has
	// not returned.
	flights map[*flight]struct{}
}

func newGate(g store.Grant, tokens []store.Token) *gate {
	st := gateOpen
	if !g.RevokedAt.IsZero() {
		st = gateClosed
	}
	return &gate{g: g, state: st, tokens: tokens, flights: map[*flight]struct{}{}}
}

// openAt reports, under g.mu, whether the grant is open at now: state open
// and now before the deadline. An open gate at or past its deadline
// becomes closed here, the moment anyone looks, not only when the sweeper
// runs.
func (g *gate) openAt(now time.Time) bool {
	if g.state == gateOpen && !now.Before(g.g.Deadline) {
		g.state = gateClosed
	}
	return g.state == gateOpen
}

// parent is the grant's parent identity, recorded at mint.
func (g *gate) parent() Parent {
	return Parent{Account: g.g.Account, App: g.g.App, Incarnation: g.g.Incarnation}
}

// ownedBy reports whether the app p minted the grant. The incarnation is
// not part of ownership: an app re-enabled under a new incarnation may
// still read and revoke what its earlier life minted.
func ownedBy(g store.Grant, p Parent) bool { return g.Account == p.Account && g.App == p.App }

// gateFor is grant id's gate, or nil when none is in memory.
func (s *Server) gateFor(id string) *gate {
	s.gatesMu.Lock()
	defer s.gatesMu.Unlock()
	return s.gates[id]
}

// installGate makes g the gate for its grant.
func (s *Server) installGate(g *gate) {
	s.gatesMu.Lock()
	defer s.gatesMu.Unlock()
	s.gates[g.g.ID] = g
}

// loadGates installs one open gate per live grant, replacing whatever was
// held, so a retried recovery starts clean. A grant not loaded here (revoked
// or past its deadline) has no gate, so its tokens are refused. It installs
// only in recovering, under reg.mu: once a Drain has landed, a DELETE is
// served and revokes through the store (D5), so grants read before it must
// not come back as open gates. Nothing is admitted while draining, so no
// gate is needed.
func (s *Server) loadGates(grants []store.GrantState) {
	m := make(map[string]*gate, len(grants))
	for _, gs := range grants {
		m[gs.Grant.ID] = newGate(gs.Grant, gs.Tokens)
	}
	s.reg.mu.Lock()
	defer s.reg.mu.Unlock()
	if s.reg.state != recovering {
		return
	}
	s.gatesMu.Lock()
	defer s.gatesMu.Unlock()
	s.gates = m
}

// authToken authenticates a task token before the body is read: steps 1-3
// of admission under the gate's mutex. register runs them again with the
// rest.
func (s *Server) authToken(tok creds.TaskToken) (*gate, *wire.Error) {
	g, _, e := s.tokenAuth(tok)
	return g, e
}

// tokenAuth is authToken, also returning the matched token's hash. Under
// g.mu: (1) the secret matches a token of the grant, and that token has
// not expired (else token_expired); (2) the grant is open; (3) its parent
// is live. A grant with no gate, an unknown secret, and steps 2 and 3 are
// all the same 401 invalid_api_key.
func (s *Server) tokenAuth(tok creds.TaskToken) (*gate, string, *wire.Error) {
	invalid := wire.MsgKeyInvalid.Err("")
	g := s.gateFor(tok.Grant)
	if g == nil {
		return nil, "", &invalid
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := s.clock.Now()
	var match *store.Token
	for i := range g.tokens {
		// Every row is compared, in constant time, whichever matches.
		if creds.Equal(g.tokens[i].Hash, tok.Secret) {
			match = &g.tokens[i]
		}
	}
	if match == nil {
		return nil, "", &invalid
	}
	if !now.Before(match.ExpiresAt) {
		e := wire.MsgTokenExpired.Err("")
		return nil, "", &e
	}
	if !g.openAt(now) || !s.auth.ParentLive(g.parent()) {
		return nil, "", &invalid
	}
	return g, match.Hash, nil
}

// liveTokens is the tokens live at now, oldest first, under g.mu. Live is
// now < ExpiresAt, the store's own test (AddToken: expires_at > created).
func (g *gate) liveTokens(now time.Time) []store.Token {
	var live []store.Token
	for _, t := range g.tokens {
		if now.Before(t.ExpiresAt) {
			live = append(live, t)
		}
	}
	return live
}

// swapTokens records a committed renewal under g.mu: add, the retired
// hash removed, and expired rows past tokenGrace dropped. It returns the
// flights the retired token admitted, to cut after unlocking (F4).
func (g *gate) swapTokens(add store.Token, retired string, now time.Time) []*flight {
	keep := g.tokens[:0:0]
	for _, t := range g.tokens {
		if t.Hash == retired || !now.Before(t.ExpiresAt.Add(tokenGrace)) {
			continue
		}
		keep = append(keep, t)
	}
	g.tokens = append(keep, add)
	var cut []*flight
	if retired != "" {
		for f := range g.flights {
			if f.tokenHash == retired {
				cut = append(cut, f)
			}
		}
	}
	return cut
}

// snapshotFlights is every registered flight of the grant, under g.mu.
func (g *gate) snapshotFlights() []*flight {
	fs := make([]*flight, 0, len(g.flights))
	for f := range g.flights {
		fs = append(fs, f)
	}
	return fs
}

// mintLimiter is §4.2's 20 mints per second per app, grant creations and
// renewals counted together (reading 13): a token bucket per (account,
// app) holding rate tokens and refilling rate per second, on the server
// clock.
type mintLimiter struct {
	mu      sync.Mutex
	buckets map[[2]string]*bucket
}

// bucket counts in nano-tokens (one mint is 1e9), so refills are exact
// integers.
type bucket struct {
	level int64
	last  time.Time
}

// maxBuckets bounds the limiter's memory: past it, full buckets (apps
// idle a second or more) are dropped, which forgets nothing that matters.
const maxBuckets = 4096

// allow takes one mint for account/app at now, or reports false.
func (l *mintLimiter) allow(now time.Time, rate int, account, app string) bool {
	const one = int64(time.Second)
	full := int64(rate) * one
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.buckets == nil {
		l.buckets = map[[2]string]*bucket{}
	}
	k := [2]string{account, app}
	b := l.buckets[k]
	if b == nil {
		if len(l.buckets) >= maxBuckets {
			l.pruneLocked(now, rate)
		}
		b = &bucket{level: full, last: now}
		l.buckets[k] = b
	}
	b.refill(now, rate, full)
	if b.level < one {
		return false
	}
	b.level -= one
	return true
}

func (b *bucket) refill(now time.Time, rate int, full int64) {
	if d := now.Sub(b.last); d > 0 {
		// A second refills the bucket, so cap d first: no overflow.
		b.level = min(full, b.level+int64(min(d, time.Second))*int64(rate))
		b.last = now
	}
}

func (l *mintLimiter) pruneLocked(now time.Time, rate int) {
	full := int64(rate) * int64(time.Second)
	for k, b := range l.buckets {
		b.refill(now, rate, full)
		if b.level >= full {
			delete(l.buckets, k)
		}
	}
}
