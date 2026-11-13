package lease

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log"
	"os"
	"time"

	"github.com/superfly/ltx"
)

// fenceTicks is the fence's clock: a 1 s ticker and its stop. A test
// seam (SetFenceTicksForTest).
var fenceTicks = func() (<-chan time.Time, func()) {
	t := time.NewTicker(fenceTick)
	return t.C, t.Stop
}

// fenceSampled, when set, is told after each sample whether it tripped
// (a test seam; nil in production).
var fenceSampled chan<- bool

// fenceNudgeAfter is how old the oldest obligation gets before the fence
// asks for a replica sync itself, each tick (Fable branch R1 P2-1).
const fenceNudgeAfter = 5 * time.Second

// fenceTripEntryHook runs as a trip begins, before it is ordered against
// the finalization; fenceTripMarkedHook runs once the trip has marked
// itself first, before it acts. Test seams for the two orderings (Astra
// branch R1 P1).
var (
	fenceTripEntryHook  = func() {}
	fenceTripMarkedHook = func() {}
)

// runFence is an armed replicator's write fence (G6): every tick it
// samples litestream's local TXID, the replica's stored TXID and the WAL,
// steps the obligation queue, and at the first trip fires the event
// (tripFence) and returns. It ends with the replicator (r.done). It holds
// none of the renewer's, the finalization's or litestream's locks while
// it waits, and nothing joins it.
//
// The fence does not leave the retries to litestream. Its replica
// monitor waits a tick plus a doubling backoff (1, 2, 4, 8, 16 s) after
// each failed sync, so after a short outage of fast-failing requests its
// next attempt can come well after the store is back, and the fence
// would trip on a schedule it does not own. So while the oldest
// obligation is older than fenceNudgeAfter and something captured is not
// yet stored, each tick starts one Replica.Sync if none of its own is
// running. That sync is an ordinary replica call: admitted by the gate
// (cancelled at the event or the finalization, refused after), never the
// finalization's. During an outage it adds one attempt a second.
//
// Residual (c): a wake whose first replica sync cannot reach the store
// within fenceLimit is fenced even if nothing new is written, when its
// WAL holds frames no LTX file has proven (obligations from the first
// look, plan P1-1), and also when it holds none but litestream has
// captured anything: the replica's position is 0 until its first sync,
// so L > R appends an obligation.
func (r *Replicator) runFence(walPath string, ticks <-chan time.Time, stop func(), sampled chan<- bool) {
	defer stop()
	q := &fenceQueue{}
	nudgeCtx, cancelNudge := context.WithCancel(context.Background())
	defer cancelNudge()
	nudging := make(chan struct{}, 1) // a token: one nudge of the fence's own at a time
	for {
		var now time.Time
		select {
		case <-r.done:
			return
		case now = <-ticks:
		}
		s := r.fenceSample(walPath)
		trip := q.step(now, s, func() (uint64, bool) {
			return readCoverage(walPath, s.W, s.L, r.newestL0Header)
		})
		if trip {
			select {
			case <-r.done: // finalized meanwhile: nothing left to fence
				return
			default:
			}
			r.tripFence(q, now)
		} else if t, ok := q.oldest(); ok && now.Sub(t) > fenceNudgeAfter {
			if l, stored := q.positions(); l > stored {
				select {
				case nudging <- struct{}{}:
					go func() {
						defer func() { <-nudging }()
						_ = r.db.Replica.Sync(nudgeCtx)
					}()
				default: // the last nudge is still running
				}
			}
		}
		if sampled != nil {
			if trip {
				sampled <- true // a trip is always answered: the goroutine ends here
			} else {
				select {
				case sampled <- false:
				case <-r.done:
					return
				}
			}
		}
		if trip {
			return
		}
	}
}

// fenceSample is one look at the replicator. A missing WAL is a state
// (walState{}), not a failed stat.
func (r *Replicator) fenceSample(walPath string) fenceSample {
	var s fenceSample
	if pos, err := r.db.Pos(); err == nil {
		s.L, s.lOK = uint64(pos.TXID), true
	}
	s.R = uint64(r.db.Replica.Pos().TXID)
	fi, err := os.Stat(walPath)
	switch {
	case err == nil:
		s.W = walState{exists: true, size: fi.Size(), mod: fi.ModTime()}
	case errors.Is(err, fs.ErrNotExist):
	default:
		s.statErr = err
	}
	return s
}

// tripFence fires the write-fence event, once: Fenced() closes, the
// replica client's gate closes (in-flight calls cancelled, later ones
// refused but the finalization's), and the renewer latches
// ErrReplicaStale if it has nothing latched yet. The event does not
// depend on the renewer: it fires after a renewal failure too (plan
// P1-2), and it is what frees a finalization waiting behind a hung
// upload.
//
// A trip and the finalization's terminal decision (decideFinal) are
// ordered under stateMu. A trip that comes after the decision does
// nothing: that finalization already answered, so its marker stands as
// it decided. A trip that marks first poisons the decision.
func (r *Replicator) tripFence(q *fenceQueue, now time.Time) {
	r.fenceOnce.Do(func() {
		fenceTripEntryHook()
		r.stateMu.Lock()
		if r.finalDecided {
			r.stateMu.Unlock()
			return
		}
		r.fenceFired = true
		r.stateMu.Unlock()
		fenceTripMarkedHook()
		close(r.fenced)
		r.gate.close()
		rn := r.rn
		rn.mu.Lock()
		if rn.err == nil && !rn.stopped {
			rn.loseLocked(ErrReplicaStale)
		}
		rn.mu.Unlock()
		var age time.Duration
		if t, ok := q.oldest(); ok {
			age = now.Sub(t)
		}
		l, stored := q.positions()
		log.Printf("lease: %s: a write has waited %s to reach storage (local %d, stored %d); standing down (write fence)",
			r.leaser.Path, age.Round(time.Second), l, stored)
	})
}

// readCoverage reads what walCovered decides from: the WAL header and
// the frame headers past the newest L0 LTX file's captured end. It does
// file I/O only. w is the sample's stat: a WAL that is missing or has no
// frames is answered without any read. The frame headers are read one at
// a time as walCovered asks for them, at the WAL header's frame stride,
// and never past w.size; a frame header that meets EOF is passed on short
// (the file ends there), as is a WAL header cut short after the stat. Any
// other open or read error, and an LTX header that cannot be read, is not
// covered.
func readCoverage(walPath string, w walState, l uint64, header func() (*ltx.Header, error)) (uint64, bool) {
	if !w.exists || w.size <= walHeaderSize {
		return walCovered(w, nil, nil, nil, l)
	}
	h, err := header()
	if err != nil {
		return 0, false
	}
	if h == nil {
		return walCovered(w, nil, nil, nil, l)
	}
	f, err := os.Open(walPath)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	hdr, ok := readAtMost(f, walHeaderSize, 0)
	if !ok {
		return 0, false
	}
	stride := walFrameSize(hdr)
	failed := false
	pastEnd := func(yield func([]byte) bool) {
		for off := h.WALOffset + h.WALSize; off < w.size; off += stride {
			frame, ok := readAtMost(f, walFrameHeaderSize, off)
			if !ok {
				failed = true
				return
			}
			if !yield(frame) || len(frame) < walFrameHeaderSize || stride == 0 {
				// walCovered has decided, or the file ended. (walCovered
				// answers an invalid stride itself without asking for a
				// frame; stride == 0 only keeps this loop finite.)
				return
			}
		}
	}
	txid, covered := walCovered(w, hdr, pastEnd, h, l)
	if failed {
		return 0, false
	}
	return txid, covered
}

// readAtMost reads up to n bytes at off; EOF short of n is not an error.
func readAtMost(f *os.File, n int, off int64) ([]byte, bool) {
	b := make([]byte, n)
	got, err := f.ReadAt(b, off)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, false
	}
	return b[:got], true
}

// newestL0Header is the header of the newest L0 LTX file in litestream's
// local metadata, nil when there is none yet.
func (r *Replicator) newestL0Header() (*ltx.Header, error) {
	minTXID, maxTXID, err := r.db.MaxLTX()
	if err != nil {
		return nil, err
	}
	if minTXID == 0 {
		return nil, nil
	}
	f, err := os.Open(r.db.LTXPath(0, minTXID, maxTXID))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	dec := ltx.NewDecoder(f)
	if err := dec.DecodeHeader(); err != nil {
		return nil, err
	}
	h := dec.Header()
	return &h, nil
}
