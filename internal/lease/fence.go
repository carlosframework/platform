package lease

import (
	"encoding/binary"
	"errors"
	"iter"
	"time"

	"github.com/superfly/ltx"
)

// ErrReplicaStale is the write fence's event: a write has waited longer
// than fenceLimit to be proven in the store. It is not ErrLost; the lease
// itself may still be held.
var ErrReplicaStale = errors.New("lease: a write has waited too long to reach storage (write fence)")

const (
	// fenceTick is how often the fence samples the replicator.
	fenceTick = time.Second
	// fenceLimit is how long the oldest unproven write may wait. With the
	// 1 s tick, the oldest lost write is at most 32 s old at the fence line.
	fenceLimit = 30 * time.Second
	// walHeaderSize is SQLite's WAL file header; a WAL no longer than this
	// has no frames.
	walHeaderSize = 32
	// walFrameHeaderSize is the header in front of each WAL frame's page.
	walFrameHeaderSize = 24
)

// walState is what one stat of the -wal file shows. A missing WAL is
// {exists: false}, a state like any other, not a failed stat.
type walState struct {
	exists bool
	size   int64
	mod    time.Time
}

// fenceSample is one tick's look at the replicator: litestream's local
// TXID L (lOK false when it could not be read), the highest TXID the
// replica reports stored R, and the WAL. statErr is a stat failure other
// than os.ErrNotExist; W is meaningless when it is set.
type fenceSample struct {
	L       uint64
	lOK     bool
	R       uint64
	W       walState
	statErr error
}

// fenceObligation is a write not yet proven stored: seen at t, and once
// known, contained in transactions up to txid. TXID 0 is a real value,
// so known is kept apart from txid.
type fenceObligation struct {
	t     time.Time
	txid  uint64
	known bool
}

// fenceQueue tracks the age of the oldest write not yet proven
// replicated. It is pure: the caller samples and steps it once per tick.
// Each step appends at most one obligation and the caller stops at the
// first trip, so the queue stays near fenceLimit/fenceTick entries.
type fenceQueue struct {
	ob    []fenceObligation
	w     walState
	haveW bool
	l, r  uint64
}

// step folds one sample taken at now into the queue and reports whether
// the oldest obligation is older than fenceLimit. covered is called only
// on a run whose stat succeeded, whose local TXID was read (lOK: covered
// can answer with L, and an unread L is 0, which would discharge without
// proof) and that has unknown obligations; it reports the TXID that
// captures the WAL as it is now, if it does.
//
// Residual (d): litestream's own deferred checkpoint (a PASSIVE
// checkpoint once the database has gone a minute since the last one with
// something synced) writes its _litestream_seq row into the WAL. If the
// store went out within about a minute of an instance's last write, that
// bookkeeping write is an obligation like any other, and an instance idle
// since is fenced about 31 s after it.
func (q *fenceQueue) step(now time.Time, s fenceSample, covered func() (uint64, bool)) bool {
	if s.R > q.r { // a failed sync zeroes Replica.Pos; keep the highest seen
		q.r = s.R
	}
	first := !q.haveW && s.statErr == nil
	changed := s.statErr != nil || (q.haveW && s.W != q.w)
	if s.statErr == nil {
		q.w, q.haveW = s.W, true
	}
	advanced := s.lOK && s.L > q.l
	if advanced {
		// Rule A: obligations from EARLIER runs are in transactions up
		// to L. This run's change is appended below, after this, so a
		// write and its capture in the same run is left to rule C.
		//
		// Residual (a): a write that lands between a capture's WAL read
		// and the next sample, when that capture finishes after the
		// sample, is resolved here to an L that does not contain it. If
		// capture then stalls and no further write arrives, it is not
		// fenced.
		for i := range q.ob {
			if !q.ob[i].known {
				q.ob[i].txid, q.ob[i].known = s.L, true
			}
		}
		q.l = s.L
	}
	if changed || (first && s.W.exists && s.W.size > walHeaderSize) { // P1-1: frames at the first look are unproven
		q.ob = append(q.ob, fenceObligation{t: now})
	}
	if s.statErr == nil && s.lOK && q.anyUnknown() {
		// Rule C: the WAL as it is now is all captured, by the newest
		// LTX file's range and salts (walCovered), never by size alone.
		// Frames past the captured end that end no transaction (a
		// spill still running, or rolled back) are not writes anyone
		// was told were stored, so they count as covered.
		if txid, ok := covered(); ok {
			for i := range q.ob {
				if !q.ob[i].known {
					q.ob[i].txid, q.ob[i].known = txid, true
				}
			}
		}
	}
	for len(q.ob) > 0 && q.ob[0].known && q.r >= q.ob[0].txid {
		q.ob = q.ob[1:]
	}
	if len(q.ob) == 0 && q.l > q.r { // captured, not yet stored
		q.ob = append(q.ob, fenceObligation{t: now, txid: q.l, known: true})
	}
	return len(q.ob) > 0 && now.Sub(q.ob[0].t) > fenceLimit
}

// oldest is the time of the oldest obligation, if any.
func (q *fenceQueue) oldest() (time.Time, bool) {
	if len(q.ob) == 0 {
		return time.Time{}, false
	}
	return q.ob[0].t, true
}

// positions is the highest local TXID and highest stored TXID seen.
func (q *fenceQueue) positions() (l, r uint64) {
	return q.l, q.r
}

// anyUnknown reports whether any obligation has no TXID yet.
func (q *fenceQueue) anyUnknown() bool {
	for _, o := range q.ob {
		if !o.known {
			return true
		}
	}
	return false
}

// walCovered decides whether the WAL as it is now is all captured, and by
// which TXID. walHdr is the WAL file's header (page size big-endian at
// bytes 8..11, salts at 16..23; shorter than walHeaderSize is never
// covered). pastEnd yields the frame headers past the newest LTX file's
// captured end (h.WALOffset+h.WALSize), in order, each as read: a frame
// header carries the commit size at bytes 4..7 (0 for a frame that ends
// no transaction) and the salts at 8..15, and a short one is the end of
// the file. h is that LTX file's header, nil if there is none. l is the
// local TXID, returned when the WAL holds no frames.
//
// Frames past the captured end that belong to this WAL generation but end
// no transaction are covered: uncommitted work (a spilled transaction
// still running, or one rolled back) is not an acknowledged write. A
// commit frame of this generation there is a transaction not yet
// captured.
func walCovered(w walState, walHdr []byte, pastEnd iter.Seq[[]byte], h *ltx.Header, l uint64) (txid uint64, ok bool) {
	if !w.exists || w.size <= walHeaderSize {
		return l, true
	}
	if h == nil || len(walHdr) < walHeaderSize {
		return 0, false // no LTX file, or a WAL header cut short (truncated since the stat)
	}
	salt1 := binary.BigEndian.Uint32(walHdr[16:20])
	salt2 := binary.BigEndian.Uint32(walHdr[20:24])
	if salt1 != h.WALSalt1 || salt2 != h.WALSalt2 {
		return 0, false // the WAL restarted since the capture: its frames are unproven
	}
	if w.size <= h.WALOffset+h.WALSize {
		return uint64(h.MaxTXID), true
	}
	if walFrameSize(walHdr) == 0 {
		// No page size SQLite writes, so no stride to find the frames
		// past the captured end by: nothing proves they commit nothing
		// (Astra branch R2 P2). The one guard: readCoverage steps by
		// the same walFrameSize and is never asked for a frame here.
		return 0, false
	}
	if pastEnd == nil {
		return uint64(h.MaxTXID), true
	}
	for frame := range pastEnd {
		if len(frame) < walFrameHeaderSize ||
			binary.BigEndian.Uint32(frame[8:12]) != salt1 ||
			binary.BigEndian.Uint32(frame[12:16]) != salt2 {
			// The end of the file, or bytes left from before a WAL
			// restart: nothing of this generation follows.
			break
		}
		if binary.BigEndian.Uint32(frame[4:8]) != 0 {
			return 0, false // a committed transaction past the capture
		}
	}
	return uint64(h.MaxTXID), true
}

// walFrameSize is one WAL frame's size (its header and a page) by the WAL
// header's page size, 0 when the header is short or the page size is not
// one SQLite writes (a power of two from 512 to 65536).
func walFrameSize(walHdr []byte) int64 {
	if len(walHdr) < walHeaderSize {
		return 0
	}
	ps := binary.BigEndian.Uint32(walHdr[8:12])
	if ps < 512 || ps > 65536 || ps&(ps-1) != 0 {
		return 0
	}
	return walFrameHeaderSize + int64(ps)
}
