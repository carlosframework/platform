// The wake signal for a hibernating sidecar: one tiny CAS-guarded object per
// sidecar, watched by etag, exactly one door over from restartgen.go's
// restart signal and appconfig's config-gen object — the same mechanism a
// third time, because "tell a box to act, with no push channel and no box
// access" is one problem no matter what the box is being told to do.
//
// Bucket layout addition:
//
//	apps/<acct>/<app>/sidecar-wake/<name>.json   CAS-guarded, schema-1
//
// It is a SIBLING prefix under the app, deliberately not a key under
// sidecars/: provision.ParseSidecarKey treats anything but exactly one
// non-empty segment after "sidecars/" as not-a-record, and a wake object
// living inside that prefix would either have to be taught to that parser
// (widening what it accepts) or silently misparse as a sidecar name of
// "<name>.json" — either way the family's "exactly one segment" rule stops
// meaning what it says. A sibling prefix costs nothing and keeps that rule
// exactly as strict as it reads.
package release

// SidecarWake is the object a wake request touches. Change detection is by
// ETAG, never by Generation: a monotonic counter that resets — a bucket
// restored from backup, an object rewritten by a script that does not know
// the current value — must not wedge a box's cache into believing every
// future request lands on a value it has "already seen". Generation, At, By
// and Reason exist so a human debugging "why did this sidecar wake?" has an
// answer; a box reading this object for its own purposes reads only its
// etag and never unmarshals the body at all.
//
// It carries no authority: the worst a forged touch can do is wake a
// sidecar that was going to run under its own signed release anyway. Waking
// is not deciding what runs, the same way a restart-generation touch isn't.
type SidecarWake struct {
	Schema     int    `json:"schema"` // 1
	Generation int    `json:"generation"`
	At         string `json:"at"`
	By         string `json:"by"`
	Reason     string `json:"reason"`
}

// SidecarWakeKey is the bucket key of name's wake object within app, derived
// from AppPrefix like every other per-app key.
func SidecarWakeKey(acct, app, name string) string {
	return AppPrefix(acct, app) + "sidecar-wake/" + name + ".json"
}
