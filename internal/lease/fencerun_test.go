package lease

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/superfly/ltx"
)

// TestReadCoverage covers readCoverage's file I/O only; which bytes mean
// covered is walCovered's (TestWalCovered).
func TestReadCoverage(t *testing.T) {
	const l = 9
	h := &ltx.Header{MaxTXID: 12, WALOffset: walHeaderSize, WALSize: 3 * frameSize, WALSalt1: 0xAAAA0001, WALSalt2: 0xBBBB0002}
	end := h.WALOffset + h.WALSize
	cur := walHeader(h.WALSalt1, h.WALSalt2)
	// file writes hdr, zeros up to the captured end, then tail; it
	// returns the path and the stat a sample would have taken.
	file := func(t *testing.T, content []byte) (string, walState) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "app.db-wal")
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return path, walState{exists: true, size: fi.Size(), mod: fi.ModTime()}
	}
	upToEnd := func(tail []byte) []byte {
		b := make([]byte, end, end+int64(len(tail)))
		copy(b, cur)
		return append(b, tail...)
	}
	// fullFrame is a committing frame, page included; spillFrame one
	// that ends no transaction.
	fullFrame := func(salt1, salt2 uint32) []byte {
		return append(commitHeader(salt1, salt2), make([]byte, frameSize-24)...)
	}
	spillFrame := func() []byte {
		return append(frameHeader(h.WALSalt1, h.WALSalt2), make([]byte, frameSize-24)...)
	}
	spill := func(n int) []byte {
		var b []byte
		for range n {
			b = append(b, spillFrame()...)
		}
		return b
	}
	headerIs := func(hh *ltx.Header, err error) (func() (*ltx.Header, error), *int) {
		n := 0
		return func() (*ltx.Header, error) { n++; return hh, err }, &n
	}

	t.Run("no read without frames", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "app.db-wal")
		empty, wEmpty := file(t, nil)
		bare, wBare := file(t, cur)
		for _, c := range []struct {
			name string
			path string
			w    walState
		}{
			{"WAL missing", missing, walState{exists: false}},
			{"WAL of 0 bytes", empty, wEmpty},
			{"WAL of 32 bytes", bare, wBare},
		} {
			hdr, n := headerIs(h, nil)
			if got, ok := readCoverage(c.path, c.w, l, hdr); got != l || !ok {
				t.Fatalf("%s: (%d, %v), want (%d, true)", c.name, got, ok, l)
			}
			if *n != 0 {
				t.Fatalf("%s: the LTX header was read", c.name)
			}
		}
	})

	cases := []struct {
		name    string
		content []byte
		hh      *ltx.Header
		herr    error
		want    uint64
		wantOK  bool
	}{
		{"frames, no L0 LTX file", upToEnd(fullFrame(h.WALSalt1, h.WALSalt2)), nil, nil, 0, false},
		{"a commit frame past the captured end with the current salts", upToEnd(fullFrame(h.WALSalt1, h.WALSalt2)), h, nil, 0, false},
		{"a long uncommitted spill past the captured end", upToEnd(spill(200)), h, nil, 12, true},
		{"a spill, then a commit frame", upToEnd(append(spill(50), fullFrame(h.WALSalt1, h.WALSalt2)...)), h, nil, 0, false},
		{"a spill, then stale frames", upToEnd(append(spill(5), fullFrame(1, 2)...)), h, nil, 12, true},
		{"a spill cut inside its last frame header", upToEnd(append(spill(3), commitHeader(h.WALSalt1, h.WALSalt2)[:10]...)), h, nil, 12, true},
		{"a stale-salt frame at the end", upToEnd(fullFrame(1, 2)), h, nil, 12, true},
		{"the file ends exactly at the captured end", upToEnd(nil), h, nil, 12, true},
		{"EOF inside the trailing frame header", upToEnd(frameHeader(h.WALSalt1, h.WALSalt2)[:10]), h, nil, 12, true},
		{"the LTX header cannot be read", upToEnd(fullFrame(h.WALSalt1, h.WALSalt2)), nil, errors.New("ltx: bad header"), 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path, w := file(t, c.content)
			hdr, _ := headerIs(c.hh, c.herr)
			if got, ok := readCoverage(path, w, l, hdr); got != c.want || ok != c.wantOK {
				t.Fatalf("(%d, %v), want (%d, %v)", got, ok, c.want, c.wantOK)
			}
		})
	}

	for _, size := range []int64{10, 24, 31} {
		t.Run(fmt.Sprintf("WAL truncated to %d bytes after the stat", size), func(t *testing.T) {
			path, w := file(t, upToEnd(fullFrame(1, 2))) // covered as it was stat'd
			if err := os.Truncate(path, size); err != nil {
				t.Fatal(err)
			}
			hdr, _ := headerIs(h, nil)
			if got, ok := readCoverage(path, w, l, hdr); ok {
				t.Fatalf("(%d, true), want not covered", got)
			}
		})
	}

	t.Run("WAL removed after the stat", func(t *testing.T) {
		path, w := file(t, upToEnd(fullFrame(1, 2)))
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		hdr, _ := headerIs(h, nil)
		if got, ok := readCoverage(path, w, l, hdr); ok {
			t.Fatalf("(%d, true), want not covered", got)
		}
	})

	// Astra branch R2 P2: matching salts, an invalid page size, an
	// uncommitted frame at the captured end and a commit one stride (at
	// 4096-byte pages) later. With no stride the tail cannot be walked,
	// so it is not covered, and the obligation the WAL change made stays.
	t.Run("an invalid page size proves nothing", func(t *testing.T) {
		for _, ps := range []uint32{0, 1000, 131072} {
			content := upToEnd(append(spill(1), fullFrame(h.WALSalt1, h.WALSalt2)...))
			binary.BigEndian.PutUint32(content[8:], ps)
			path, w := file(t, content)
			hdr, _ := headerIs(h, nil)
			if got, ok := readCoverage(path, w, l, hdr); ok {
				t.Fatalf("page size %d: (%d, true), want not covered", ps, got)
			}
			q := &fenceQueue{}
			cov := func() (uint64, bool) { return readCoverage(path, w, l, hdr) }
			first := -1
			for k := 0; k <= 60 && first < 0; k++ {
				if q.step(fenceT0.Add(time.Duration(k)*time.Second), fenceSample{L: l, lOK: true, R: l, W: w}, cov) {
					first = k
				}
				if k == 0 && !q.anyUnknown() {
					t.Fatalf("page size %d: the first look's obligation was discharged", ps)
				}
			}
			if first != 31 {
				t.Fatalf("page size %d: first trip at %d, want 31 (the obligation stays)", ps, first)
			}
		}
	})

	t.Run("a read error", func(t *testing.T) {
		dir := t.TempDir() // reads of a directory fail with EISDIR
		hdr, _ := headerIs(h, nil)
		w := walState{exists: true, size: end + frameSize}
		if got, ok := readCoverage(dir, w, l, hdr); ok {
			t.Fatalf("(%d, true), want not covered", got)
		}
	})
}
