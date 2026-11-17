package console

import (
	"context"
	"log"
	"time"
)

// Last seen: when each person was last active in the console, for the
// operator people pages. A person is seen when a gate has passed for them: a
// browser session resolves (session), a person's CLI token resolves
// (cliRoute for PrincipalUser, cliUser), or they sign in (finishSignin).
// Service credentials are not people and are never seen.
//
// AT MOST ONCE AN HOUR PER PERSON. The first request in a person's hour
// reserves it in memory and makes one indexed UPDATE; every other request in
// that hour costs a map lookup under seenMu and nothing else. The reservation
// is taken and checked under one lock, so a burst of requests after the hour
// writes once, and the write runs after the lock is released, so a slow
// database never holds up anyone else's reservation check.
//
// A FAILED WRITE NEVER FAILS THE REQUEST. It is logged and the reservation
// stays, so a failing database is retried an hour later, not on every
// request. A person with no users row gets no row: TouchLastSeen never
// creates one.
//
// The map holds one entry per address that has passed a gate since the
// process started, so it is bounded by the people who use this console, not
// by anything an unauthenticated caller can send.
//
// A last_seen write is not an app write: it touches no bucket object, so the
// app-tab frame cache (appframe.go) is not cleared by it.

// lastSeenEvery is how long a reservation stands: at most one last_seen write
// per person per lastSeenEvery.
const lastSeenEvery = time.Hour

// reserveSeen reports whether addr's last_seen should be written at now: true
// at most once per lastSeenEvery per address, and the hour is reserved in the
// same critical section that checks it.
func (s *Server) reserveSeen(addr string, now time.Time) bool {
	s.seenMu.Lock()
	defer s.seenMu.Unlock()
	if at, ok := s.seen[addr]; ok && now.Sub(at) < lastSeenEvery {
		return false
	}
	if s.seen == nil { // a bare &Server{...} in a test
		s.seen = map[string]time.Time{}
	}
	s.seen[addr] = now
	return true
}

// noteSeen records that addr was seen at now, when its hour is not already
// reserved. Called only after a gate has passed for addr as a person. The
// write runs under the request's ctx: a request that has gone away does not
// queue it.
func (s *Server) noteSeen(ctx context.Context, addr string, now time.Time) {
	if !s.reserveSeen(addr, now) {
		return
	}
	s.lastSeenWrites.Add(1)
	if err := s.store.TouchLastSeen(ctx, addr, now); err != nil {
		log.Printf("console: last seen %s: %v", addr, err)
	}
}
