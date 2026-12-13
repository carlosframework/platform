package lease

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"testing"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"
	_ "modernc.org/sqlite"
)

// replicatedLTX is one LTX file a real litestream replication wrote.
type replicatedLTX struct {
	info  *ltx.FileInfo
	path  string
	data  []byte
	pages int
}

// multiPageReplica replicates a database through litestream to a file
// replica in two syncs, each writing rows that do not compress away, and
// returns the replica directory and its level-0 files in TXID order. Both
// the snapshot and the file after it span several pages.
func multiPageReplica(t *testing.T) (string, []replicatedLTX) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "source.db")
	writer, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { writer.Close() })
	if _, err := writer.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Exec(`CREATE TABLE t (id INTEGER PRIMARY KEY, body TEXT)`); err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewSource(1443))
	insert := func(n int) {
		for i := 0; i < n; i++ {
			body := make([]byte, 400)
			rng.Read(body)
			if _, err := writer.Exec(`INSERT INTO t (body) VALUES (?)`, fmt.Sprintf("%x", body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	insert(12)

	replica := t.TempDir()
	client := lsfile.NewReplicaClient(replica)
	db := litestream.NewDB(path)
	db.MonitorInterval = 0
	db.Replica = litestream.NewReplicaWithClient(db, client)
	db.Replica.MonitorEnabled = false
	if err := db.Open(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	if err := db.SyncAndWait(context.Background()); err != nil {
		t.Fatal(err)
	}
	insert(12)
	if err := db.SyncAndWait(context.Background()); err != nil {
		t.Fatal(err)
	}

	itr, err := client.LTXFiles(context.Background(), 0, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	defer itr.Close()
	var files []replicatedLTX
	for itr.Next() {
		info := itr.Item()
		p := client.LTXFilePath(0, info.MinTXID, info.MaxTXID)
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		dec := ltx.NewDecoder(bytes.NewReader(data))
		if err := dec.Verify(); err != nil {
			t.Fatalf("fixture: %s does not verify whole: %v", p, err)
		}
		files = append(files, replicatedLTX{info: info, path: p, data: data, pages: dec.PageN()})
	}
	if err := itr.Close(); err != nil {
		t.Fatal(err)
	}
	if len(files) < 2 {
		t.Fatalf("fixture: %d level-0 files, want at least 2", len(files))
	}
	last, prev := files[len(files)-1], files[len(files)-2]
	if prev.pages < 3 || last.pages < 3 {
		t.Fatalf("fixture: the last two files hold %d and %d pages, want at least 3 each", prev.pages, last.pages)
	}
	return replica, files
}

// decodeAll runs one prefix through the Decoder as a restore of a single
// file would (Verify: header, every page, page index, trailer), turning a
// panic into a test failure that names the cut.
func decodeAll(t *testing.T, what string, r io.Reader) (err error) {
	t.Helper()
	defer func() {
		if p := recover(); p != nil {
			t.Fatalf("%s: decoder panicked: %v", what, p)
		}
	}()
	return ltx.NewDecoder(r).Verify()
}

// compactAll runs inputs through ltx.NewCompactor and Compact as
// litestream's restore does (replica.go), turning a panic into a test
// failure that names the cut.
func compactAll(t *testing.T, what string, inputs ...io.Reader) (err error) {
	t.Helper()
	defer func() {
		if p := recover(); p != nil {
			t.Fatalf("%s: compactor panicked: %v", what, p)
		}
	}()
	c, err := ltx.NewCompactor(io.Discard, inputs)
	if err != nil {
		return err
	}
	c.HeaderFlags = ltx.HeaderFlagNoChecksum
	return c.Compact(context.Background())
}

// An LTX file cut anywhere is a file that ended early, and says so:
// io.ErrUnexpectedEOF in the chain, from the decoder and from the
// compactor, alone and beside a whole second input. It never panics (a
// cut in the 8 bytes after the page block's terminator used to panic
// Decoder.Close, inside the restore's compactor goroutine) and never
// passes (a cut at a page boundary used to read as the end of the pages).
func TestTruncatedLTXNeverPanicsOrPasses(t *testing.T) {
	_, files := multiPageReplica(t)
	prev, last := files[len(files)-2], files[len(files)-1]
	if !ltx.IsContiguous(prev.info.MaxTXID, last.info.MinTXID, last.info.MaxTXID) {
		t.Fatalf("fixture: %s then %s are not contiguous", prev.path, last.path)
	}

	// The whole files pass every path: the sweep below fails for the cut,
	// not for the fixture.
	if err := compactAll(t, "whole", bytes.NewReader(prev.data), bytes.NewReader(last.data)); err != nil {
		t.Fatalf("compacting the whole files: %v", err)
	}

	for _, f := range []replicatedLTX{prev, last} {
		for cut := 0; cut < len(f.data); cut++ {
			short := f.data[:cut]
			what := fmt.Sprintf("txids %s-%s cut to %d of %d bytes", f.info.MinTXID, f.info.MaxTXID, cut, len(f.data))
			if err := decodeAll(t, what, bytes.NewReader(short)); !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("%s: decode = %v, want io.ErrUnexpectedEOF", what, err)
			}
			if err := compactAll(t, what, bytes.NewReader(short)); !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("%s: compact alone = %v, want io.ErrUnexpectedEOF", what, err)
			}
			inputs := []io.Reader{bytes.NewReader(prev.data), bytes.NewReader(short)}
			if f.path == prev.path {
				inputs = []io.Reader{bytes.NewReader(short), bytes.NewReader(last.data)}
			}
			if err := compactAll(t, what, inputs...); !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("%s: compact beside a whole file = %v, want io.ErrUnexpectedEOF", what, err)
			}
		}
	}
}

// failingReader gives its data and then err: a transfer that broke. By
// default err comes in a read of its own, again on every later read. With
// withLast it comes in the same read as the last bytes, as a reader may
// return it, and every later read is io.EOF: a decoder that took the bytes
// and dropped the error would see only an early end.
type failingReader struct {
	data     []byte
	err      error
	withLast bool
	sent     bool
}

func (r *failingReader) Read(p []byte) (int, error) {
	if r.withLast && r.sent {
		return 0, io.EOF
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	if len(r.data) > 0 {
		return n, nil
	}
	if r.withLast {
		r.sent = true
		return n, r.err
	}
	if n > 0 {
		return n, nil
	}
	return 0, r.err
}

// assertReadErrorKept decodes and compacts data[:cut] through a reader
// that then fails with its own error, and requires that error in the
// chain, never io.ErrUnexpectedEOF.
func assertReadErrorKept(t *testing.T, data []byte, cut int, withLast bool, what string) {
	t.Helper()
	reset := errors.New("connection reset by peer")
	err := decodeAll(t, what, &failingReader{data: data[:cut], err: reset, withLast: withLast})
	if !errors.Is(err, reset) || errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("%s: decode = %v, want the read's own error and no io.ErrUnexpectedEOF", what, err)
	}
	err = compactAll(t, what, &failingReader{data: data[:cut], err: reset, withLast: withLast})
	if !errors.Is(err, reset) || errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("%s: compact = %v, want the read's own error and no io.ErrUnexpectedEOF", what, err)
	}
}

// A read that fails partway through a file keeps its own error: the
// decoder names an early end only when the input itself ended, so a broken
// transfer is never mistaken for a short file, wherever it breaks and
// whichever read delivers the error. The two boundaries are named first: a
// read that fills a field exactly (the file header, the zero page header
// that ends the page block) and returns the error with those bytes.
func TestLTXReadErrorIsKept(t *testing.T) {
	_, files := multiPageReplica(t)
	f := files[len(files)-1]
	for name, cut := range map[string]int{
		"file header":      ltx.HeaderSize,
		"zero page header": pageBlockEnd(t, f.data),
	} {
		assertReadErrorKept(t, f.data, cut, true, fmt.Sprintf("error with the last byte of the %s (%d bytes)", name, cut))
	}
	for cut := 0; cut < len(f.data); cut++ {
		assertReadErrorKept(t, f.data, cut, false, fmt.Sprintf("read failing after %d of %d bytes", cut, len(f.data)))
		assertReadErrorKept(t, f.data, cut, true, fmt.Sprintf("read failing with byte %d of %d", cut, len(f.data)))
	}
}

// A decode call that stops early never reports success over a read error:
// DecodeHeader alone (a caller such as genselect.checkRoot reads only the
// header and closes the stream) returns an error that came in the same read
// as the header's last bytes; DecodePage returns one that came with the
// zero page header's last bytes rather than the page block's end, and one
// that came with the last bytes of a page's lz4 frame (#1685) rather than
// the page, which is what a caller that stops at the first page it wants
// (litestream's lastPageMatch) would otherwise take as good. An input that
// simply ends with the header or the page (a ranged read of just that) is
// still good, whichever read says io.EOF.
func TestLTXDecodeStopsOnAHeldReadError(t *testing.T) {
	_, files := multiPageReplica(t)
	f := files[len(files)-1]
	head := f.data[:ltx.HeaderSize]
	reset := errors.New("connection reset by peer")

	if err := ltx.NewDecoder(&failingReader{data: head, err: reset, withLast: true}).DecodeHeader(); !errors.Is(err, reset) {
		t.Fatalf("header with a reset in its last read: DecodeHeader = %v, want the reset", err)
	}
	if err := ltx.NewDecoder(&failingReader{data: head, err: io.EOF, withLast: true}).DecodeHeader(); err != nil {
		t.Fatalf("header with io.EOF in its last read: DecodeHeader = %v, want nil", err)
	}
	if err := ltx.NewDecoder(bytes.NewReader(head)).DecodeHeader(); err != nil {
		t.Fatalf("header alone: DecodeHeader = %v, want nil", err)
	}

	end := pageBlockEnd(t, f.data)
	dec := ltx.NewDecoder(&failingReader{data: f.data[:end], err: reset, withLast: true})
	if err := dec.DecodeHeader(); err != nil {
		t.Fatal(err)
	}
	var hdr ltx.PageHeader
	data := make([]byte, dec.Header().PageSize)
	for i := 0; ; i++ {
		err := dec.DecodePage(&hdr, data)
		if err == nil {
			continue
		}
		if err == io.EOF || !errors.Is(err, reset) {
			t.Fatalf("page %d, reset with the zero page header: DecodePage = %v, want the reset", i, err)
		}
		break
	}

	// #1685: the reset comes with the last bytes of the first page's lz4
	// frame, at its indexed Offset+Size. The lz4 reader completes the frame
	// and says io.EOF; that single DecodePage must still return the reset.
	whole := ltx.NewDecoder(bytes.NewReader(f.data))
	if err := whole.Verify(); err != nil {
		t.Fatal(err)
	}
	first := ltx.PageIndexElem{Offset: -1}
	for _, elem := range whole.PageIndex() {
		if first.Offset < 0 || elem.Offset < first.Offset {
			first = elem
		}
	}
	if first.Offset != ltx.HeaderSize {
		t.Fatalf("fixture: first page at offset %d, want %d", first.Offset, ltx.HeaderSize)
	}
	pageEnd := int(first.Offset + first.Size)
	for _, tc := range []struct {
		name string
		err  error
	}{{"reset", reset}, {"io.EOF", io.EOF}} {
		dec := ltx.NewDecoder(&failingReader{data: f.data[:pageEnd], err: tc.err, withLast: true})
		if err := dec.DecodeHeader(); err != nil {
			t.Fatalf("%s with the first page's last bytes: DecodeHeader = %v", tc.name, err)
		}
		err := dec.DecodePage(&hdr, data)
		if tc.err == reset {
			if !errors.Is(err, reset) {
				t.Fatalf("reset with the first page's last bytes (%d): DecodePage = %v, want the reset", pageEnd, err)
			}
		} else if err != nil {
			t.Fatalf("io.EOF with the first page's last bytes (%d): DecodePage = %v, want nil", pageEnd, err)
		}
	}

	// A frame the lz4 reader rejects (its last checksum byte flipped) whose
	// last bytes came with the reset still names the reset: the page fails
	// either way, but a caller deciding whether to retry needs the cause.
	bad := append([]byte(nil), f.data[:pageEnd]...)
	bad[pageEnd-1] ^= 0xff
	clean := ltx.NewDecoder(bytes.NewReader(bad))
	if err := clean.DecodeHeader(); err != nil {
		t.Fatal(err)
	}
	if err := clean.DecodePage(&hdr, data); err == nil {
		t.Fatal("fixture: a flipped lz4 checksum byte decoded clean")
	}
	dec = ltx.NewDecoder(&failingReader{data: bad, err: reset, withLast: true})
	if err := dec.DecodeHeader(); err != nil {
		t.Fatal(err)
	}
	if err := dec.DecodePage(&hdr, data); !errors.Is(err, reset) {
		t.Fatalf("bad checksum with a reset in its last bytes: DecodePage = %v, want the reset", err)
	}
}

// pageBlockEnd is the offset just past an LTX file's page block: the file
// ends with the page index, its 8-byte size, and the trailer.
func pageBlockEnd(t *testing.T, data []byte) int {
	t.Helper()
	tail := len(data) - ltx.TrailerSize - 8
	if tail < ltx.HeaderSize {
		t.Fatalf("fixture: %d bytes is too short to be an LTX file", len(data))
	}
	return tail - int(binary.BigEndian.Uint64(data[tail:tail+8]))
}

// A replica whose newest file was cut just past its page block (the cut
// that panicked Decoder.Close inside litestream's compactor goroutine,
// taking down the agent on a wake, the console on a seed, or the drill)
// fails the real pinned verify restore with an error naming the early
// end, and leaves nothing behind.
func TestTruncatedReplicaFileRestoreFailsWithoutPanic(t *testing.T) {
	replica, files := multiPageReplica(t)
	last := files[len(files)-1]
	cut := pageBlockEnd(t, last.data) + 4
	if err := os.WriteFile(last.path, last.data[:cut], 0o600); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	_, err := VerifyClientAt(context.Background(), lsfile.NewReplicaClient(replica), "hib/x.example.com", dir, uint64(last.info.MaxTXID))
	if err == nil {
		t.Fatal("a restore through a truncated file passed")
	}
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("restore = %v, want io.ErrUnexpectedEOF in the chain", err)
	}
	if errors.Is(err, ErrCheckFailed) {
		t.Fatalf("restore = %v: a short file is not a failed check", err)
	}
	assertEmptyDir(t, dir)
}
