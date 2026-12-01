package mail

// Per-(account, app) and per-(account, domain) serialization of instance
// sender address work, Paul's ruling on #1558 (2026-11-30, option (a)).
//
// The production console runs with CARLOS_HOST_CLAIM off, so the mail
// claim gate does not serialize anything there (claimMailStore returns the
// bare store), and three review rounds showed that address ownership
// cannot be made safe lock-free with the store's single-object CAS. This
// package is linked into the console, the one process per deployment
// (server.go, "one console process per deployment") and the only caller
// of these functions, so a process mutex here is the serialization the
// relay writer's relayAppLocks gives its operations (server.go:1641-1650).
//
// Lock order: an app lock, then a domain lock. Nothing takes an app lock
// while holding a domain lock, so the two cannot deadlock. The locks are
// never held across a call that takes them again.

import "sync"

var (
	mailAppLocks    sync.Map // "<acct>/<app>" -> *sync.Mutex
	mailDomainLocks sync.Map // "<acct>/<domain>" -> *sync.Mutex
)

// lockAttemptHook, when set (tests only), is called with the key just before
// a lock is taken, so a test can tell a caller reached the lock.
var lockAttemptHook func(key string)

func lockFrom(m *sync.Map, key string) func() {
	if h := lockAttemptHook; h != nil {
		h(key)
	}
	v, _ := m.LoadOrStore(key, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// lockMailApp serializes every address transition, instance sender create
// and removal, per-instance switch and teardown of one app.
func lockMailApp(acct, app string) func() { return lockFrom(&mailAppLocks, acct+"/"+app) }

// lockMailDomain serializes a domain's address pin with any app joining it.
func lockMailDomain(acct, domain string) func() { return lockFrom(&mailDomainLocks, acct+"/"+domain) }

// LockApp takes the app's lock for a caller outside this package that must
// serialize with instance sender work: the console's instance delete holds
// it from its "no sender" check through the retirement, so a sender cannot
// be created for an instance being retired (whole-branch review R1 P1-1).
// The caller must not call this package's exported functions for the same
// app while holding it.
func LockApp(acct, app string) func() { return lockMailApp(acct, app) }

// SetLockAttemptHook installs lockAttemptHook and returns the restore, for
// tests in other packages. Never called by production code.
func SetLockAttemptHook(h func(key string)) func() {
	prev := lockAttemptHook
	lockAttemptHook = h
	return func() { lockAttemptHook = prev }
}
