package console

import (
	"context"
	"sync"
	"time"
)

// keyedLocks is a refcounted mutex per string key: storelock.go's shape with
// the key built by the caller. Entries drop at zero references, so an app
// locked once does not hold a mutex for the life of the process. The zero
// value is ready, which keeps &Server{} literals in tests safe.
//
// IN-PROCESS ONLY, like storeWalkLocks: temporary static sites spec §2 assumes
// one console per deployment bucket, which is how every deployment runs.
type keyedLocks struct {
	mu sync.Mutex
	m  map[string]*keyedLock
	// released, when set (tests only), is called with each key as its
	// hold is released, still inside the hold.
	released func(key string)
}

type keyedLock struct {
	mu   sync.Mutex
	refs int
}

// lock blocks until key's mutex is held and returns the release:
//
//	defer s.lockApp(acct.Sqid, app)()
func (l *keyedLocks) lock(key string) func() {
	l.mu.Lock()
	if l.m == nil {
		l.m = make(map[string]*keyedLock)
	}
	e := l.m[key]
	if e == nil {
		e = &keyedLock{}
		l.m[key] = e
	}
	e.refs++
	l.mu.Unlock()

	e.mu.Lock()
	return func() {
		if l.released != nil {
			l.released(key)
		}
		e.mu.Unlock()
		l.mu.Lock()
		e.refs--
		if e.refs == 0 {
			delete(l.m, key)
		}
		l.mu.Unlock()
	}
}

// lockAccount is the per-account lock: a count and the write it bounds run
// under it, so a cap is exact. It began with the temporary-app cap
// (/new-temporary and restoreApp, spec §3, §6); planLock's capped doors,
// store and mail doors and a platform's customer rename take it too.
//
// LOCK ORDER: account before app, never the other way round. It sits
// between the platform lifecycle lock and the billing hold
// (lockPlatformLifecycle).
//
// It emits lockEvent("account", sqid, ...) like lockApp, so a test can
// watch the order (platform accounts plan, Task 9).
func (s *Server) lockAccount(sqid string) func() {
	lockEvent("account", sqid, lockWaiting)
	unlock := s.acctLocks.lock(sqid)
	lockEvent("account", sqid, lockHeld)
	return func() {
		lockEvent("account", sqid, lockReleased)
		unlock()
	}
}

// lockApp is the per-app mutex every lifecycle transition takes: keep, ttl,
// restore, trash, the purge door and each step of the expiry pass (spec §5).
//
// LOCK ORDER: the account lock, then this one, then withHostname
// (lifetimes.go's lock table). Never the other way round.
func (s *Server) lockApp(sqid, app string) func() {
	key := sqid + "/" + app
	lockEvent("app", key, lockWaiting)
	unlock := s.appLocks.lock(key)
	lockEvent("app", key, lockHeld)
	return func() {
		lockEvent("app", key, lockReleased)
		unlock()
	}
}

// lockPlatformLifecycle is the platform lifecycle lock (platform accounts,
// Astra r1-3, r2-1), keyed by the platform account's sqid. Customer
// creation takes it from its re-read of the platform to its 201, finishing
// a platform's pending mints runs under it, and account deletion
// (handleDeleteAccount) takes it for the account being deleted, so no
// customer, pending or live, can appear between a deletion's last check and
// its tombstone. A managed fleet reservation (reserveManagedFleetChecked)
// takes it for its own account, before the fleet lock, for the same reason:
// no managed box can appear in that window. Nothing else takes it, and it
// is not re-entrant.
//
// LOCK ORDER (Astra r2-1): platform lifecycle, then account/plan
// (lockAccount, planLock), then the billing hold (holdBilling). Never take
// a lock earlier in this list while holding a later one. Deletion takes
// lifecycle, then billing (retireForDeletion), and no account/plan lock:
// deleteAccountNow and its callees take none. A domain purchase
// (startDomainPurchase) takes account/plan, then billing, and never
// lifecycle. Customer creation takes lifecycle only.
// TestLockOrderLifecycleAccountBilling watches it.
func (s *Server) lockPlatformLifecycle(sqid string) func() {
	lockEvent("platform", sqid, lockWaiting)
	unlock := s.platformLocks.lock(sqid)
	lockEvent("platform", sqid, lockHeld)
	return func() {
		lockEvent("platform", sqid, lockReleased)
		unlock()
	}
}

// held reports whether key's mutex is held now, by anyone. The serving
// judgement (judgeServing) asserts with it that its caller holds the app
// lock: it cannot say whose hold it sees, but a caller that forgot the
// lock is caught whenever no other request holds it.
func (l *keyedLocks) held(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.m[key]
	if e == nil {
		return false
	}
	if e.mu.TryLock() {
		e.mu.Unlock()
		return false
	}
	return true
}

// lockUntil is lock bounded by ctx: tryLock every signinWaitEvery until it
// holds key's mutex or ctx ends (ok false, nothing held).
func (l *keyedLocks) lockUntil(ctx context.Context, key string) (func(), bool) {
	if unlock, ok := l.tryLock(key); ok {
		return unlock, true
	}
	t := time.NewTicker(signinWaitEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, false
		case <-t.C:
			if unlock, ok := l.tryLock(key); ok {
				return unlock, true
			}
		}
	}
}

// tryLock avoids reversing app-before-fleet order in a background pass.
// A busy app is retried on the existing fleet pass.
func (l *keyedLocks) tryLock(key string) (func(), bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.m == nil {
		l.m = make(map[string]*keyedLock)
	}
	e := l.m[key]
	if e == nil {
		e = &keyedLock{}
		l.m[key] = e
	}
	if !e.mu.TryLock() {
		return nil, false
	}
	e.refs++
	return func() {
		e.mu.Unlock()
		l.mu.Lock()
		e.refs--
		if e.refs == 0 {
			delete(l.m, key)
		}
		l.mu.Unlock()
	}, true
}
