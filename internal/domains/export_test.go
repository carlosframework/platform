package domains

import "time"

// MintedRoute is mintedRoute, for the external tests that drive a minted
// row through the edge (rootfs_apex_test.go): package edge imports this one,
// so only an external test package can import both.
var MintedRoute = mintedRoute

// SetFreshPassMax shrinks the per-pass fresh-lookup bound for a test and
// returns the restore.
func SetFreshPassMax(n int) (restore func()) {
	old := freshPassMax
	freshPassMax = n
	return func() { freshPassMax = old }
}

// PublicNameserver is publicNameserver, the fresh lookup's destination
// policy.
var PublicNameserver = publicNameserver

// RegistrableDomain is registrableDomain, where the fresh walk starts.
var RegistrableDomain = registrableDomain

// ErrFreshNoData and ErrFreshBackingOff are the fresh lookup's "exists, no
// A record" and "answered from the backoff".
var (
	ErrFreshNoData     = errNoData
	ErrFreshBackingOff = errBackingOff
)

// SetFreshPassTime changes the per-pass fresh time budget for a test and
// returns the restore.
func SetFreshPassTime(d time.Duration) (restore func()) {
	old := freshPassTime
	freshPassTime = d
	return func() { freshPassTime = old }
}

// FreshStrikeState is r's two-strike entry for name: 0 none, 1 a pending
// first strike, 2 a second strike taken.
func FreshStrikeState(r *FreshResolver, name string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.struck[name]
}

// FreshMaxBackoff and FreshMaxNSHosts are the resolver's map and
// nameserver-host bounds.
const (
	FreshMaxBackoff = freshMaxBackoff
	FreshMaxNSHosts = freshMaxNSHosts
)
