package ops

// Both drills compare SQLite main-file change counters. A lower
// restored counter after the grace period is a failure. Equal counters
// cannot establish database identity or account for WAL-only commits.

import (
	"fmt"
	"os"
	"time"

	"github.com/carlosframework/platform/internal/lease"
)

// Allow recent writes time to replicate before failing a lower counter.
const staleGrace = 15 * time.Minute

type freshness int

const (
	// Only the counter ordering is known, even for rollback journals.
	freshnessNotBehind freshness = iota
	// A lower counter after the grace period.
	freshnessStale
	// freshnessNoSource: the config names a database that is not on disk. The
	// replica cannot ever advance again, and nothing is watching the gap.
	freshnessNoSource
	// freshnessUnknown: the comparison proves nothing either way. One of the
	// two headers could not be read, the source is in WAL mode (its counter
	// moves only at a checkpoint, so "level" is no evidence) or names no mode
	// this code recognises, or the replica is behind a source written within
	// staleGrace. Say so; never let "could not tell" read as "fine".
	freshnessUnknown
)

func (f freshness) String() string {
	switch f {
	case freshnessNotBehind:
		return "not behind"
	case freshnessStale:
		return "behind"
	case freshnessNoSource:
		return "no-source"
	default:
		return "unknown"
	}
}

// ChangeCounter is lease.ChangeCounter — one definition of the freshness
// signal, shared by both drills. Kept exported here because this package's
// tests and callers are its documented door.
func ChangeCounter(path string) (uint32, error) { return lease.ChangeCounter(path) }

// replicaFreshness compares a restored replica against the live database it
// mirrors. srcModTime is the source's last-modified time, passed in so the
// caller stats once and tests can drive the grace window.
func replicaFreshness(srcPath, restoredPath string, srcModTime time.Time) (freshness, string) {
	restoredCounter, err := ChangeCounter(restoredPath)
	if err != nil {
		return freshnessUnknown, fmt.Sprintf("restored header unreadable: %v", err)
	}
	return replicaFreshnessCounter(srcPath, restoredCounter, srcModTime)
}

// replicaFreshnessCounter is replicaFreshness for a caller that already holds
// the restored copy's counter and no longer has the file — which is the
// hibernation drill, where lease.VerifyReplica reads the counter and then
// sweeps its throwaway copy in the same call.
func replicaFreshnessCounter(srcPath string, restoredCounter uint32, srcModTime time.Time) (freshness, string) {
	src, err := lease.ReadHeader(srcPath)
	srcCounter, mode := src.Counter, src.Mode
	if os.IsNotExist(err) {
		return freshnessNoSource, "source database is not on disk — this replica can never advance again"
	}
	if err != nil {
		return freshnessUnknown, fmt.Sprintf("source header unreadable: %v", err)
	}
	if mode != [2]byte{1, 1} && mode != [2]byte{2, 2} {
		return freshnessUnknown, fmt.Sprintf("journal mode not recognised: header bytes 18 and 19 are %d and %d", mode[0], mode[1])
	}
	if restoredCounter >= srcCounter {
		if mode == [2]byte{2, 2} {
			// A level main-file counter can miss every uncheckpointed write.
			return freshnessUnknown, "WAL mode, where the change counter does not track writes"
		}
		return freshnessNotBehind, ""
	}
	if quiet := time.Since(srcModTime); quiet <= staleGrace {
		// Behind, but the source was written within the grace window. That
		// is ordinary lag or the start of a stall, and the next pass will
		// judge it; either way the copy is behind, so it is not current.
		return freshnessUnknown, fmt.Sprintf("behind a write made in the last %d minutes", int(staleGrace/time.Minute))
	}
	return freshnessStale, fmt.Sprintf(
		"backup change counter %d, live file %d, live file unchanged since %s",
		restoredCounter, srcCounter, srcModTime.UTC().Format(time.RFC3339))
}

// sourceModTime is the source database's mtime, or the zero time when it
// cannot be stated (which replicaFreshness will treat through its own paths).
func sourceModTime(path string) time.Time {
	fi, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return fi.ModTime()
}
