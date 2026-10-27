// rootfsRemovalOwners renamed away: refused, since the guard cannot vouch
// for an allowlist it cannot read.
package instancectl

var removalOwners = map[string]bool{"startRootfs": true}
