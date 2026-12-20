package imagehelper

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image/color"
	"image/jpeg"
	"io"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/imagewire"
)

// The memory guard (plan 2, Paul's ruling of 2026-12-15): the helper caps
// its own memory, and that one limit is what bounds every job. The largest
// sources there are still resize under it, and files made to take more end
// at it, in time. The edge answers a job that ends with no reply as invalid.

func TestTheLargestSourcesResizeUnderTheCap(t *testing.T) {
	t.Parallel()
	// largest-inks.jpg must be the largest four-ink JPEG the limits take, or
	// this proves the cap on an easier file (branch review R3 P2-2).
	if cfg, err := jpeg.DecodeConfig(bytes.NewReader(corpusFile(t, "largest-inks.jpg"))); err != nil || cfg.Width != 7296 || cfg.Height != 5400 || cfg.ColorModel != color.CMYKModel {
		t.Fatalf("largest-inks.jpg is %+v, %v; want 7296 by 5400 CMYK", cfg, err)
	}
	for name, src := range map[string][]byte{"16-bit RGBA PNG": bigPNG(7300, 5400), "progressive JPEG of inks": corpusFile(t, "largest-inks.jpg")} {
		for _, class := range []string{"webp", "avif"} {
			if status, peak := peakMiB(t, class, src); status != imagewire.StatusResized || peak > 480 {
				t.Errorf("%s to %s: %q, peak %d MiB, want resized under 480", name, class, status, peak)
			}
		}
	}
}

func TestHostileFilesEndAtTheCap(t *testing.T) {
	t.Parallel()
	for name, src := range map[string][]byte{
		"Huffman tables of 640 MiB": huffmanGroups(65536),
		"a profile of 240 MiB":      withProfile(corpusFile(t, "16-bit.png"), 240<<20),
		"larger than its canvas":    corpusFile(t, "larger-than-its-canvas.webp"),
	} {
		if status, peak := peakMiB(t, "webp", src); peak > 480 {
			t.Errorf("%s: %q, peak %d MiB, want under 480", name, status, peak)
		}
	}
	// The guard would mean nothing if the bomb did not reach the cap.
	if _, peak := peakMiB(t, "webp", huffmanGroups(65536)); peak < 400 {
		t.Errorf("the Huffman file took only %d MiB", peak)
	}
}

// peakMiB is the status of one job over src, "" for none, and the most
// memory it held. The job must end before the edge would give it up, and a
// reply must be whole.
func peakMiB(t *testing.T, class string, src []byte) (status string, peak int64) {
	t.Helper()
	began := time.Now()
	w := start(t)
	q := imagewire.Request{V: imagewire.Version, Op: imagewire.OpTransform, Options: "w=4096", Class: class, SrcLen: int64(len(src))}
	if err := imagewire.WriteRequest(w.in, q, bytes.NewReader(src)); err != nil {
		t.Fatal(err)
	}
	rep, err := imagewire.ReadReply(w.out)
	switch {
	case errors.Is(err, io.EOF):
	case err != nil:
		t.Fatalf("%v; it said %q", err, w.said())
	default:
		n, err := io.Copy(io.Discard, w.out)
		if err != nil {
			t.Fatal(err)
		}
		if n != rep.Len {
			t.Errorf("%q with %d bytes of %d", rep.Status, n, rep.Len)
		}
	}
	w.ends(t, imagewire.JobTimeout)
	// A reply is only whole if the helper then ends well.
	if rep.Status != "" && !w.cmd.ProcessState.Success() {
		t.Errorf("%q, then %v; it said %q", rep.Status, w.cmd.ProcessState, w.said())
	}
	took := time.Since(began)
	if took >= imagewire.JobTimeout {
		t.Errorf("took %v", took)
	}
	peak = w.cmd.ProcessState.SysUsage().(*syscall.Rusage).Maxrss >> 10
	t.Logf("%d bytes to %s: %q, peak %d MiB, %v", len(src), class, rep.Status, peak, took.Round(time.Millisecond))
	return rep.Status, peak
}

// withProfile is a PNG with a colour profile of n zeros.
func withProfile(b []byte, n int) []byte {
	z := bytes.NewBufferString("iCCPzeros\x00\x00")
	zw := zlib.NewWriter(z)
	for zeros := make([]byte, 1<<20); n > 0; n -= len(zeros) {
		_, _ = zw.Write(zeros)
	}
	_ = zw.Close()
	c := binary.BigEndian.AppendUint32(nil, uint32(z.Len()-4))
	c = binary.BigEndian.AppendUint32(append(c, z.Bytes()...), crc32.ChecksumIEEE(z.Bytes()))
	at := bytes.Index(b, []byte("IDAT")) - 4
	return bytes.Join([][]byte{b[:at], c, b[at:]}, nil)
}

// huffmanGroups is a lossless WebP of 4 by 4 pixels whose one block names
// prefix code group n-1, so a reader builds n groups of five codes, each with
// a table of 1024 entries (RFC 9649, and Astra's round 2 on plan 2's helper).
func huffmanGroups(n int) []byte {
	var b lsb
	b.put(0x2f, 8)
	b.put(3, 14)
	b.put(3, 14)
	b.put(0, 4) // no alpha, version 0
	b.put(0, 1) // no transform
	b.put(0, 1) // no colour cache
	b.put(1, 1) // codes chosen by block
	b.put(0, 3) // blocks of 4 by 4: one
	// That block's picture, one pixel: its group in green and red.
	b.put(0, 1) // no colour cache
	one := func(symbol uint32) { b.put(1, 1); b.put(0, 1); b.put(1, 1); b.put(symbol, 8) }
	one(uint32(n-1) & 0xff)
	one(uint32(n-1) >> 8)
	one(0)
	one(0)
	one(0)
	// Code lengths are themselves coded: 3 bits for 0 to 3, and 4 for 4 to
	// 10 and for 18, a run of zeros. Canonical codes, first bit first.
	codes := map[int][2]uint32{18: {15, 4}}
	for sym := range 11 {
		if sym < 4 {
			codes[sym] = [2]uint32{uint32(sym), 3}
		} else {
			codes[sym] = [2]uint32{uint32(sym + 4), 4}
		}
	}
	code := func(sym int) {
		c := codes[sym]
		for i := int(c[1]) - 1; i >= 0; i-- {
			b.put(c[0]>>i&1, 1)
		}
	}
	long := func(alphabet int) {
		b.put(0, 1)  // not simple
		b.put(10, 4) // fourteen lengths of lengths, in the RFC's order
		for _, sym := range []int{17, 18, 0, 1, 2, 3, 4, 5, 16, 6, 7, 8, 9, 10} {
			b.put(codes[sym][1], 3)
		}
		b.put(0, 1) // every symbol has a length
		for sym := range 11 {
			code(min(sym+1, 10)) // 1, 2, ... 10, 10: a whole tree
		}
		for zeros := alphabet - 11; zeros > 0; zeros -= 138 {
			code(18)
			b.put(uint32(min(zeros, 138)-11), 7)
		}
	}
	for range n {
		for _, alphabet := range []int{280, 256, 256, 256, 40} {
			long(alphabet)
		}
	}
	for range 16 * 4 {
		b.put(0, 1) // symbol 0, whose code is one bit
	}
	vp8l := b.out
	body := append([]byte("WEBPVP8L"), binary.LittleEndian.AppendUint32(nil, uint32(len(vp8l)))...)
	body = append(body, vp8l...)
	if len(vp8l)%2 == 1 {
		body = append(body, 0)
	}
	return append(binary.LittleEndian.AppendUint32([]byte("RIFF"), uint32(len(body))), body...)
}

// lsb packs bits as VP8L does, first bit lowest.
type lsb struct {
	out []byte
	n   int
}

func (w *lsb) put(v uint32, n int) {
	for i := range n {
		if w.n%8 == 0 {
			w.out = append(w.out, 0)
		}
		w.out[len(w.out)-1] |= byte(v>>i&1) << (w.n % 8)
		w.n++
	}
}
