package console

import (
	"slices"
	"sync"
	"time"
)

// platformSeams is the platform accounts plan's one addition to Server
// (pre-flight C1): the platform lifecycle lock's table, the held-promise
// backoff and the plan's test seams, embedded in Server with a single line. Later tasks of the plan add
// their seams here; nothing else of the plan becomes a Server field. Every
// field's zero value is ready, so &Server{} literals in tests stay safe.
//
// The test seams are unexported func fields, nil in production, the
// lapseBeforeConverge precedent (plangracepass.go).
type platformSeams struct {
	// platformLocks is the platform lifecycle lock's table
	// (lockPlatformLifecycle, applocks.go), keyed by the platform's sqid.
	platformLocks keyedLocks
	// platformMintStep, when set (tests only), is called with "lock" just
	// before customer create takes the platform lifecycle lock, "mint"
	// before MintLinkedAccount and "finish" before CreateLinkedAccount
	// (both in create and when a pending mint is finished). A non-nil error
	// is treated as that step failing. A test may block in it to
	// interleave.
	platformMintStep func(step string) error
	// deleteNowEnter, when set (tests only), is the first statement of
	// deleteAccountNow, before its re-run of deletionRefused: the deletion
	// holds the platform lifecycle lock and, with billing on, the billing
	// hold, and nothing else (Astra r3-2).
	deleteNowEnter func()
	// deleteBeforeTombstone, when set (tests only), is called after
	// deleteAccountNow's re-run of deletionRefused passed, before the
	// bucket's tombstone, under the same locks.
	deleteBeforeTombstone func()
	// updateBeforePlan, when set (tests only), is called by the customer
	// update door after its operator-row pre-check and before the plan
	// change, with no lock held: a test may assign an operator's plan there.
	updateBeforePlan func()
	// platformCredentialBeforeInsert, when set (tests only), is called by
	// the per-customer credential door after its checks (and after it has
	// finished pending mints), before the mint's insert transaction
	// begins, with no lock held: a test may revoke or re-grant there.
	platformCredentialBeforeInsert func()
	// platformHostBeforeCreate, when set (tests only), is called by the
	// platform-host door after its reads (the head, the domain, the
	// manifest and the HA row), just before it hands the request to the
	// create handler, with no lock held: a test may recreate the app there.
	platformHostBeforeCreate func()
	// platformClock, when set (tests only), is the clock the held-promise
	// backoff reads (platformNow); nil is time.Now.
	platformClock func() time.Time
	// mintBackoff is the held-promise backoff (finishPlatformMintPaced):
	// a pending mint found held is not tried again, and its operator line
	// not logged again, until its entry's time. Keyed by mint id, guarded
	// by mintBackoffMu; nil until the first held promise.
	mintBackoffMu sync.Mutex
	mintBackoff   map[string]mintBackoffEntry
	// mintPruneEnter, when set (tests only), is the first statement of
	// pruneMintBackoff, after its caller read the pending mints: a test may
	// pause the prune there.
	mintPruneEnter func()
}

// platformMintHeldRetry is how long a held pending mint is left alone
// before the next platform request tries it again. Each try scans every
// account manifest in the bucket and logs the operator's line.
const platformMintHeldRetry = 5 * time.Minute

// mintBackoffEntry is one held pending mint: its platform, and when it is
// tried again.
type mintBackoffEntry struct {
	platform string
	until    time.Time
}

// platformNow is the held-promise backoff's clock.
func (s *platformSeams) platformNow() time.Time {
	if s.platformClock != nil {
		return s.platformClock()
	}
	return time.Now()
}

// mintBackedOff reports whether the pending mint was found held less than
// platformMintHeldRetry ago. An entry whose time has come is dropped: it
// would mean the same as no entry.
func (s *platformSeams) mintBackedOff(mintID string) bool {
	s.mintBackoffMu.Lock()
	defer s.mintBackoffMu.Unlock()
	e, ok := s.mintBackoff[mintID]
	if !ok {
		return false
	}
	if s.platformNow().Before(e.until) {
		return true
	}
	delete(s.mintBackoff, mintID)
	return false
}

// backOffMint records the pending mint as held, to be tried again after
// platformMintHeldRetry. It also drops every entry whose time has come, so
// the map holds only promises found held in the last window.
func (s *platformSeams) backOffMint(platform, mintID string) {
	s.mintBackoffMu.Lock()
	defer s.mintBackoffMu.Unlock()
	now := s.platformNow()
	for id, e := range s.mintBackoff {
		if !now.Before(e.until) {
			delete(s.mintBackoff, id)
		}
	}
	if s.mintBackoff == nil {
		s.mintBackoff = map[string]mintBackoffEntry{}
	}
	s.mintBackoff[mintID] = mintBackoffEntry{platform: platform, until: now.Add(platformMintHeldRetry)}
}

// forgetMint drops the pending mint's backoff entry, if it has one.
func (s *platformSeams) forgetMint(mintID string) {
	s.mintBackoffMu.Lock()
	defer s.mintBackoffMu.Unlock()
	delete(s.mintBackoff, mintID)
}

// mintBackoffFor reports whether any of the platform's held promises has a
// backoff entry.
func (s *platformSeams) mintBackoffFor(platform string) bool {
	s.mintBackoffMu.Lock()
	defer s.mintBackoffMu.Unlock()
	for _, e := range s.mintBackoff {
		if e.platform == platform {
			return true
		}
	}
	return false
}

// pruneMintBackoff drops the platform's entries for promises no longer
// pending (finished, or removed by an operator). pending is every pending
// mint of the platform, read under the platform lifecycle lock, which the
// caller still holds: every backoff is set under that lock, so a list read
// outside it could be older than an entry and erase it.
func (s *platformSeams) pruneMintBackoff(platform string, pending []PendingMint) {
	if s.mintPruneEnter != nil {
		s.mintPruneEnter()
	}
	s.mintBackoffMu.Lock()
	defer s.mintBackoffMu.Unlock()
	for id, e := range s.mintBackoff {
		if e.platform != platform {
			continue
		}
		if !slices.ContainsFunc(pending, func(m PendingMint) bool { return m.MintID == id }) {
			delete(s.mintBackoff, id)
		}
	}
}

// platformStep runs the platformMintStep seam, if one is set.
func (s *platformSeams) platformStep(step string) error {
	if s.platformMintStep == nil {
		return nil
	}
	return s.platformMintStep(step)
}
