package provision

import "time"

// CopySince is when the instance's current copy began (member backups
// slice 2b, B-1): the later of its last move's close (LastMove.At: done,
// rolled back or aborted) and its last re-home outside a guarded move
// (RegionChangedAt: the legacy move's cut and placement's
// SetRecordRegion), or zero when neither happened. Every other start of a
// new copy changes the identity instead: a restore or recreate writes a new
// record with a new CreatedAt, so a new incarnation. The console accepts a
// restore test by it, and the drill keys a daily copy by it.
// TestCopySincePathInventory (internal/console) pins every write of these
// fields; a new kind of copy change extends this function.
func CopySince(rec Record) time.Time {
	since := rec.RegionChangedAt
	if rec.LastMove != nil && rec.LastMove.At.After(since) {
		since = rec.LastMove.At
	}
	return since
}
