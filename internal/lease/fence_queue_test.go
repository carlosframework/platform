package lease

import (
	"encoding/binary"
	"errors"
	"iter"
	"slices"
	"testing"
	"time"

	"github.com/superfly/ltx"
)

// fenceT0 is the baseline tick of every queue scenario.
var fenceT0 = time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC)

// frameSize is one WAL frame for a 4096-byte page: a 24-byte frame
// header and the page.
const frameSize = 24 + 4096

// run steps q at tick k (k seconds after t0).
func run(q *fenceQueue, t0 time.Time, k int, s fenceSample, covered func() (uint64, bool)) bool {
	return q.step(t0.Add(time.Duration(k)*time.Second), s, covered)
}

// frameless is a WAL with only its header.
func frameless() walState {
	return walState{exists: true, size: walHeaderSize, mod: fenceT0}
}

// walAt is a WAL that has grown by one frame per tick up to k: every
// call with a new k is a write.
func walAt(k int) walState {
	return walState{exists: true, size: walHeaderSize + int64(k+1)*frameSize, mod: fenceT0.Add(time.Duration(k) * time.Second)}
}

func coveredAt(txid uint64) func() (uint64, bool) {
	return func() (uint64, bool) { return txid, true }
}

func notCovered() (uint64, bool) { return 0, false }

// firstTrip runs ticks 0..max through sample and returns the first
// tick that tripped, or -1.
func firstTrip(t *testing.T, max int, sample func(k int) (fenceSample, func() (uint64, bool))) int {
	t.Helper()
	q := &fenceQueue{}
	for k := 0; k <= max; k++ {
		s, cov := sample(k)
		if run(q, fenceT0, k, s, cov) {
			return k
		}
	}
	return -1
}

func wantFirstTrip(t *testing.T, got, want int) {
	t.Helper()
	if got != want {
		t.Fatalf("first trip at k=%d, want k=%d (-1 is never)", got, want)
	}
}

func TestFenceQueueErrReplicaStaleIsNotLost(t *testing.T) {
	if errors.Is(ErrReplicaStale, ErrLost) {
		t.Fatal("ErrReplicaStale must be distinct from ErrLost")
	}
	if fenceTick != time.Second || fenceLimit != 30*time.Second || walHeaderSize != 32 {
		t.Fatalf("fence constants: tick %v limit %v header %d", fenceTick, fenceLimit, walHeaderSize)
	}
}

func TestFenceQueueFailingUploadTrips(t *testing.T) {
	q := &fenceQueue{}
	for k := 0; k <= 32; k++ {
		w := frameless()
		L := uint64(1)
		if k >= 1 {
			w, L = walAt(k), uint64(1+k)
		}
		trip := run(q, fenceT0, k, fenceSample{L: L, lOK: true, R: 1, W: w}, coveredAt(L))
		if k <= 31 && trip {
			t.Fatalf("tripped at k=%d, want first at k=32", k)
		}
		if k == 32 && !trip {
			t.Fatal("no trip at k=32")
		}
		if k == 1 {
			if l, r := q.positions(); l != 2 || r != 1 {
				t.Fatalf("positions at k=1 = (%d, %d), want (2, 1)", l, r)
			}
		}
	}
	if ot, ok := q.oldest(); !ok || !ot.Equal(fenceT0.Add(time.Second)) {
		t.Fatalf("oldest = %v %v, want the k=1 write", ot, ok)
	}
	if q.anyUnknown() {
		t.Fatal("every obligation was covered, none should be unknown")
	}
}

func TestFenceQueueNoWritesNeverTrips(t *testing.T) {
	w := walAt(3) // frames, captured: the first-sample obligation resolves at once
	got := firstTrip(t, 300, func(k int) (fenceSample, func() (uint64, bool)) {
		return fenceSample{L: 5, lOK: true, R: 5, W: w}, coveredAt(5)
	})
	wantFirstTrip(t, got, -1)
}

// G6-1.2: uploads slow, then hang; rule A resolves earlier runs' writes
// to the L that captured them, so the R=3 upload clears only the first.
func TestFenceQueueSlowThenHung(t *testing.T) {
	got := firstTrip(t, 60, func(k int) (fenceSample, func() (uint64, bool)) {
		s := fenceSample{L: 1, lOK: true, R: 1, W: frameless()}
		if k >= 1 {
			s.W, s.L = walAt(k), uint64(1+k)
		}
		if k >= 29 {
			s.R = 3
		}
		if k == 0 {
			return s, coveredAt(1)
		}
		return s, notCovered
	})
	wantFirstTrip(t, got, 33)
}

// G6-2.1: writes continue and nothing captures them.
func TestFenceQueueContinuousWritesCaptureBlocked(t *testing.T) {
	got := firstTrip(t, 60, func(k int) (fenceSample, func() (uint64, bool)) {
		s := fenceSample{L: 5, lOK: true, R: 5, W: frameless()}
		if k >= 1 {
			s.W = walAt(k)
			return s, notCovered
		}
		return s, coveredAt(5)
	})
	wantFirstTrip(t, got, 32)
}

// G6-2.1: one write, captured late (k=29), never uploaded.
func TestFenceQueueDelayedCaptureThenHungUpload(t *testing.T) {
	got := firstTrip(t, 60, func(k int) (fenceSample, func() (uint64, bool)) {
		s := fenceSample{L: 5, lOK: true, R: 5, W: frameless()}
		if k >= 1 {
			s.W = walAt(1)
		}
		if k >= 29 {
			s.L = 6
			return s, coveredAt(6)
		}
		return s, notCovered
	})
	wantFirstTrip(t, got, 32)
}

// Fable F2: the write and its capture land in the same run; rule A
// must not resolve it (it covers earlier runs only).
func TestFenceQueueSameRunWrite(t *testing.T) {
	sample := func(cov func(k int) func() (uint64, bool)) func(k int) (fenceSample, func() (uint64, bool)) {
		return func(k int) (fenceSample, func() (uint64, bool)) {
			s := fenceSample{L: 5, lOK: true, R: 5, W: frameless()}
			if k >= 1 {
				s.W, s.L = walAt(1), 6
			}
			if k >= 2 {
				s.R = 6
			}
			return s, cov(k)
		}
	}
	t.Run("uncovered", func(t *testing.T) {
		got := firstTrip(t, 60, sample(func(int) func() (uint64, bool) { return notCovered }))
		wantFirstTrip(t, got, 32)
	})
	t.Run("covered", func(t *testing.T) {
		got := firstTrip(t, 120, sample(func(k int) func() (uint64, bool) {
			if k >= 1 {
				return coveredAt(6)
			}
			return notCovered
		}))
		wantFirstTrip(t, got, -1)
	})
}

func TestFenceQueueFailedStatIsAChange(t *testing.T) {
	statErr := errors.New("stat: input/output error")
	q := &fenceQueue{}
	first := -1
	for k := 0; k <= 60 && first < 0; k++ {
		s := fenceSample{L: 5, lOK: true, R: 5, W: frameless()}
		cov := coveredAt(5)
		if k >= 1 {
			s = fenceSample{L: 5, lOK: true, R: 5, statErr: statErr}
			cov = func() (uint64, bool) {
				t.Fatalf("covered called at k=%d, a run whose stat failed", k)
				return 0, false
			}
		}
		if run(q, fenceT0, k, s, cov) {
			first = k
		}
	}
	wantFirstTrip(t, first, 32)
}

func TestFenceQueueMissingWALIsAState(t *testing.T) {
	t.Run("missing throughout", func(t *testing.T) {
		got := firstTrip(t, 120, func(int) (fenceSample, func() (uint64, bool)) {
			return fenceSample{L: 0, lOK: true, R: 0, W: walState{exists: false}}, coveredAt(0)
		})
		wantFirstTrip(t, got, -1)
	})
	t.Run("frameless then missing", func(t *testing.T) {
		got := firstTrip(t, 120, func(k int) (fenceSample, func() (uint64, bool)) {
			w := frameless()
			if k >= 1 {
				w = walState{exists: false}
			}
			return fenceSample{L: 0, lOK: true, R: 0, W: w}, coveredAt(0)
		})
		wantFirstTrip(t, got, -1)
	})
}

func TestFenceQueueCapturedBeforeFirstSample(t *testing.T) {
	t.Run("never stored", func(t *testing.T) {
		got := firstTrip(t, 60, func(int) (fenceSample, func() (uint64, bool)) {
			return fenceSample{L: 7, lOK: true, R: 5, W: frameless()}, coveredAt(7)
		})
		wantFirstTrip(t, got, 31)
	})
	t.Run("stored at k=3", func(t *testing.T) {
		got := firstTrip(t, 120, func(k int) (fenceSample, func() (uint64, bool)) {
			s := fenceSample{L: 7, lOK: true, R: 5, W: frameless()}
			if k >= 3 {
				s.R = 7
			}
			return s, coveredAt(7)
		})
		wantFirstTrip(t, got, -1)
	})
}

// Plan P1-1: frames already in the WAL at the first look are unproven.
func TestFenceQueueUncapturedBeforeFirstSample(t *testing.T) {
	framed := walState{exists: true, size: walHeaderSize + 2*frameSize, mod: fenceT0}
	cases := []struct {
		name string
		w    walState
		cov  func() (uint64, bool)
		want int
	}{
		{"uncovered frames", framed, notCovered, 31},
		{"covered frames", framed, coveredAt(0), -1},
		{"missing WAL", walState{exists: false}, notCovered, -1},
		{"frameless WAL", walState{exists: true, size: walHeaderSize, mod: fenceT0}, notCovered, -1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := firstTrip(t, 120, func(int) (fenceSample, func() (uint64, bool)) {
				return fenceSample{L: 0, lOK: true, R: 0, W: c.w}, c.cov
			})
			wantFirstTrip(t, got, c.want)
		})
	}
}

func TestFenceQueueOutageUnder30s(t *testing.T) {
	got := firstTrip(t, 120, func(k int) (fenceSample, func() (uint64, bool)) {
		L := uint64(1 + k)
		s := fenceSample{L: L, lOK: true, R: L, W: walAt(k)}
		if k >= 1 && k <= 20 {
			s.R = 1
		}
		return s, coveredAt(L)
	})
	wantFirstTrip(t, got, -1)
}

// Fable P2-4: with DB.Pos unreadable (lOK false, L 0), coverage is not
// consulted; a frameless WAL would answer "covered at 0", and R >= 0
// would discharge every unknown obligation without proof.
func TestFenceQueueUnreadLNeverDischarges(t *testing.T) {
	got := firstTrip(t, 60, func(k int) (fenceSample, func() (uint64, bool)) {
		switch {
		case k == 0:
			return fenceSample{L: 5, lOK: true, R: 5, W: frameless()}, coveredAt(5)
		case k == 1: // a write, not yet captured
			return fenceSample{L: 5, lOK: true, R: 5, W: walAt(1)}, notCovered
		default: // DB.Pos fails from here; the WAL is frameless again
			return fenceSample{L: 0, lOK: false, R: 5, W: frameless()}, coveredAt(0)
		}
	})
	wantFirstTrip(t, got, 32)
}

// A failed sync zeroes Replica.Pos: a falling R is not a loss of what
// was stored, so the queue keeps the highest R and does not trip.
func TestFenceQueueFallingRControl(t *testing.T) {
	w := walAt(3)
	q := &fenceQueue{}
	for k := 0; k <= 120; k++ {
		R := uint64(5)
		if k >= 1 {
			R = 0
		}
		if run(q, fenceT0, k, fenceSample{L: 5, lOK: true, R: R, W: w}, coveredAt(5)) {
			t.Fatalf("tripped at k=%d", k)
		}
	}
	if l, r := q.positions(); l != 5 || r != 5 {
		t.Fatalf("positions = (%d, %d), want (5, 5)", l, r)
	}
}

// A WAL whose size is unchanged but whose mtime moved has changed (a
// write that reused the WAL's space).
func TestFenceQueueMtimeOnlyChange(t *testing.T) {
	sample := func(cov func() (uint64, bool)) func(k int) (fenceSample, func() (uint64, bool)) {
		return func(k int) (fenceSample, func() (uint64, bool)) {
			w := walAt(3)
			if k >= 1 {
				w.mod = w.mod.Add(time.Second) // same size, new mtime
				return fenceSample{L: 5, lOK: true, R: 5, W: w}, cov
			}
			return fenceSample{L: 5, lOK: true, R: 5, W: w}, coveredAt(5)
		}
	}
	t.Run("capture blocked", func(t *testing.T) {
		wantFirstTrip(t, firstTrip(t, 60, sample(notCovered)), 32)
	})
	t.Run("covered", func(t *testing.T) {
		wantFirstTrip(t, firstTrip(t, 120, sample(coveredAt(5))), -1)
	})
}

// walHeader is a WAL header for 4096-byte pages (frameSize) with the
// given salts.
func walHeader(salt1, salt2 uint32) []byte {
	b := make([]byte, walHeaderSize)
	binary.BigEndian.PutUint32(b[8:], 4096)
	binary.BigEndian.PutUint32(b[16:], salt1)
	binary.BigEndian.PutUint32(b[20:], salt2)
	return b
}

// withPageSize is a copy of a WAL header with its page size set.
func withPageSize(hdr []byte, ps uint32) []byte {
	b := slices.Clone(hdr)
	binary.BigEndian.PutUint32(b[8:], ps)
	return b
}

// frameHeader is a frame header that ends no transaction (commit size 0).
func frameHeader(salt1, salt2 uint32) []byte {
	b := make([]byte, 24)
	binary.BigEndian.PutUint32(b[8:], salt1)
	binary.BigEndian.PutUint32(b[12:], salt2)
	return b
}

// commitHeader is a frame header that commits a transaction (the
// database's size in pages after it, at bytes 4..7).
func commitHeader(salt1, salt2 uint32) []byte {
	b := frameHeader(salt1, salt2)
	binary.BigEndian.PutUint32(b[4:], 7)
	return b
}

// frames is the frame headers past the captured end, as walCovered reads them.
func frames(f ...[]byte) iter.Seq[[]byte] { return slices.Values(f) }

func TestWalCovered(t *testing.T) {
	const l = 9
	h := &ltx.Header{MaxTXID: 12, WALOffset: walHeaderSize, WALSize: 3 * frameSize, WALSalt1: 0xAAAA0001, WALSalt2: 0xBBBB0002}
	end := h.WALOffset + h.WALSize
	cur := walHeader(h.WALSalt1, h.WALSalt2)
	framed := walState{exists: true, size: end + frameSize}
	cases := []struct {
		name   string
		w      walState
		hdr    []byte
		frames iter.Seq[[]byte]
		h      *ltx.Header
		want   uint64
		wantOK bool
	}{
		{"WAL missing", walState{exists: false}, nil, nil, nil, l, true},
		{"no frames", walState{exists: true, size: walHeaderSize}, cur, nil, nil, l, true},
		{"empty file", walState{exists: true, size: 0}, nil, nil, nil, l, true},
		{"frames, no LTX header", framed, cur, nil, nil, 0, false},
		{"WAL header too short", framed, cur[:20], nil, h, 0, false},
		{"WAL header of 24 bytes (salts present, header incomplete)", framed, cur[:24], nil, h, 0, false},
		{"WAL header of 31 bytes", framed, cur[:31], nil, h, 0, false},
		{"salt 1 differs (WAL restarted since the capture)", framed, walHeader(h.WALSalt1+1, h.WALSalt2), nil, h, 0, false},
		{"salt 2 differs", framed, walHeader(h.WALSalt1, h.WALSalt2+1), nil, h, 0, false},
		{"WAL ends at the captured end", walState{exists: true, size: end}, cur, nil, h, 12, true},
		{"WAL shorter than the captured end", walState{exists: true, size: end - frameSize}, cur, nil, h, 12, true},
		{"a commit frame at the end with the current salts", framed, cur, frames(commitHeader(h.WALSalt1, h.WALSalt2)), h, 0, false},
		{"a commit frame at the end with other salts (left from before a restart)", framed, cur, frames(commitHeader(1, 2)), h, 12, true},
		{"frame at end shorter than a frame header", framed, cur, frames(commitHeader(h.WALSalt1, h.WALSalt2)[:23]), h, 12, true},
		{"no frame at end", framed, cur, nil, h, 12, true},
		{"no frame read at end", framed, cur, frames(), h, 12, true},
		// P2-3: uncommitted work is not an acknowledged write.
		{"uncommitted frames of this generation (a spill)", framed, cur, frames(frameHeader(h.WALSalt1, h.WALSalt2), frameHeader(h.WALSalt1, h.WALSalt2)), h, 12, true},
		{"uncommitted frames, then a commit", framed, cur, frames(frameHeader(h.WALSalt1, h.WALSalt2), frameHeader(h.WALSalt1, h.WALSalt2), commitHeader(h.WALSalt1, h.WALSalt2)), h, 0, false},
		{"uncommitted frames, then stale ones", framed, cur, frames(frameHeader(h.WALSalt1, h.WALSalt2), commitHeader(1, 2)), h, 12, true},
		{"a stale frame, then a commit with the current salts", framed, cur, frames(commitHeader(1, 2), commitHeader(h.WALSalt1, h.WALSalt2)), h, 12, true},
		// Astra branch R2 P2: no valid page size, no stride: not covered,
		// whatever the frames say.
		{"page size 0", framed, withPageSize(cur, 0), frames(frameHeader(h.WALSalt1, h.WALSalt2), commitHeader(h.WALSalt1, h.WALSalt2)), h, 0, false},
		{"page size not a power of two", framed, withPageSize(cur, 1000), frames(frameHeader(h.WALSalt1, h.WALSalt2)), h, 0, false},
		{"page size past 65536", framed, withPageSize(cur, 131072), frames(frameHeader(h.WALSalt1, h.WALSalt2)), h, 0, false},
		{"page size 0, no frame read", framed, withPageSize(cur, 0), nil, h, 0, false},
		{"page size 0, WAL ends at the captured end", walState{exists: true, size: end}, withPageSize(cur, 0), nil, h, 12, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := walCovered(c.w, c.hdr, c.frames, c.h, l)
			if got != c.want || ok != c.wantOK {
				t.Fatalf("walCovered = (%d, %v), want (%d, %v)", got, ok, c.want, c.wantOK)
			}
		})
	}
}
