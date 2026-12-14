package ops

// Both drills compare SQLite main-file change counters. A lower
// restored counter after the grace period is a failure. Equal counters
// cannot establish database identity or account for WAL-only commits.

import (
	"encoding/binary"
	"fmt"
	"io"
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
// mirrors. The source time comes from the same descriptor as its counter.
func replicaFreshness(srcPath, restoredPath string) (freshness, string) {
	restored, _, err := drillHeader(restoredPath)
	if err != nil {
		return freshnessUnknown, fmt.Sprintf("restored header unreadable: %v", err)
	}
	return replicaFreshnessCounter(srcPath, restored.Counter)
}

// replicaFreshnessCounter is replicaFreshness for a caller that already holds
// the restored copy's counter and no longer has the file — which is the
// hibernation drill, where lease.VerifyReplica reads the counter and then
// sweeps its throwaway copy in the same call.
func replicaFreshnessCounter(srcPath string, restoredCounter uint32) (freshness, string) {
	src, srcModTime, err := drillHeader(srcPath)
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

// drillHeader checks the fixed SQLite header and file extent before
// trusting the counter. This is not a page integrity or identity check.
// Keep the original open error so callers can distinguish a missing file.
func drillHeader(path string) (lease.Header, time.Time, error) {
	f, err := os.Open(path)
	if err != nil {
		return lease.Header{}, time.Time{}, err
	}
	defer f.Close()

	var header [100]byte
	if _, err := io.ReadFull(f, header[:]); err != nil {
		return lease.Header{}, time.Time{}, fmt.Errorf("read header: %w", err)
	}
	if string(header[:16]) != "SQLite format 3\x00" {
		return lease.Header{}, time.Time{}, fmt.Errorf("not a SQLite database")
	}
	info, err := f.Stat()
	if err != nil {
		return lease.Header{}, time.Time{}, err
	}
	if !info.Mode().IsRegular() || !validSQLiteHeader(header, info.Size()) {
		return lease.Header{}, time.Time{}, fmt.Errorf("invalid SQLite database header or file size")
	}
	return lease.Header{Counter: binary.BigEndian.Uint32(header[24:28]), Mode: [2]byte{header[18], header[19]}}, info.ModTime(), nil
}

// The database size in pages is authoritative only when the change
// counter matches version-valid-for. WAL checkpointing can leave the
// physical extent larger than the committed image (SQLite format §1.3).
func validSQLiteHeader(h [100]byte, size int64) bool {
	page := int64(binary.BigEndian.Uint16(h[16:18]))
	if page == 1 {
		page = 65536
	}
	if page < 512 || page&(page-1) != 0 || page-int64(h[20]) < 480 || size < page || size%page != 0 {
		return false
	}
	if h[21] != 64 || h[22] != 32 || h[23] != 32 || binary.BigEndian.Uint32(h[44:48]) > 4 ||
		binary.BigEndian.Uint32(h[56:60]) > 3 || [20]byte(h[72:92]) != [20]byte{} {
		return false
	}
	pages := binary.BigEndian.Uint32(h[28:32])
	return binary.BigEndian.Uint32(h[24:28]) != binary.BigEndian.Uint32(h[92:96]) || int64(pages) <= size/page
}
