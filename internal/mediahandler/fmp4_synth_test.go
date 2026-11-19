package mediahandler

import (
	"bytes"
	"encoding/binary"
	"math"
	"slices"
	"strings"
	"testing"
)

// A small fragmented-MP4 builder, for readFMP4's refusals and the
// parsing paths Debian's ffmpeg does not take (trex defaults, tfhd
// defaults, a version 0 tfdt, an audio track first). What the real
// encodes write is tested against testdata/fmp4 only (fmp4_test.go).

func u32b(v uint32) []byte { return binary.BigEndian.AppendUint32(nil, v) }
func u64b(v uint64) []byte { return binary.BigEndian.AppendUint64(nil, v) }

// mkbox is a box of typ around parts.
func mkbox(typ string, parts ...[]byte) []byte {
	body := slices.Concat(parts...)
	return slices.Concat(u32b(uint32(8+len(body))), []byte(typ), body)
}

// full is a full box's body: version, flags, then parts.
func full(v byte, flags uint32, parts ...[]byte) []byte {
	return slices.Concat([]byte{v, byte(flags >> 16), byte(flags >> 8), byte(flags)}, slices.Concat(parts...))
}

type sTrack struct {
	id        uint32
	handler   string
	timescale uint32
	// trex defaults; noTrex leaves the track out of mvex.
	trexDur, trexSize uint32
	noTrex            bool
}

type sTrun struct {
	flags       uint32 // besides trunDataOffset, always set unless noDataOffset
	count       uint32 // when there are no per-sample entries
	durs, sizes []uint32
	// dataOffsetDelta moves the computed data offset.
	dataOffsetDelta int32
	noDataOffset    bool
}

type sTraf struct {
	track     uint32
	tfhdFlags uint32 // 0 is tfhdDefaultBaseIsMoof
	defDur    uint32 // written when tfhdFlags has tfhdDefaultDuration
	defSize   uint32 // written when tfhdFlags has tfhdDefaultSize
	tfdt      uint64
	tfdtV0    bool
	noTfdt    bool
	twoTfdt   bool // a second tfdt after the first
	tfdtFirst bool // the tfdt before the tfhd
	truns     []sTrun
}

type sFile struct {
	tracks []sTrack
	frags  [][]sTraf
}

// goodSynth is three fragments of one video track at timescale 1000:
// 4 s, 4 s and 1 s, each two samples with per-sample durations and
// sizes.
func goodSynth() sFile {
	frag := func(start uint64, d uint32) []sTraf {
		return []sTraf{{track: 1, tfdt: start, truns: []sTrun{{flags: trunSampleDuration | trunSampleSize, durs: []uint32{d, d}, sizes: []uint32{10, 12}}}}}
	}
	return sFile{
		tracks: []sTrack{{id: 1, handler: "vide", timescale: 1000}},
		frags:  [][]sTraf{frag(0, 2000), frag(4000, 2000), frag(8000, 500)},
	}
}

func (f sFile) bytes() []byte {
	var moov [][]byte
	moov = append(moov, mkbox("mvhd", full(0, 0, make([]byte, 96))))
	var trex [][]byte
	for _, t := range f.tracks {
		moov = append(moov, mkbox("trak",
			mkbox("tkhd", full(0, 3, u32b(0), u32b(0), u32b(t.id), make([]byte, 68))),
			mkbox("mdia",
				mkbox("mdhd", full(0, 0, u32b(0), u32b(0), u32b(t.timescale), u32b(0), make([]byte, 4))),
				mkbox("hdlr", full(0, 0, u32b(0), []byte(t.handler), make([]byte, 13))))))
		if !t.noTrex {
			trex = append(trex, mkbox("trex", full(0, 0, u32b(t.id), u32b(1), u32b(t.trexDur), u32b(t.trexSize), u32b(0))))
		}
	}
	moov = append(moov, mkbox("mvex", trex...))
	out := slices.Concat(mkbox("ftyp", []byte("iso5"), u32b(512), []byte("iso5iso6mp41")), mkbox("moov", moov...))
	for i, trafs := range f.frags {
		moofLen := len(f.moof(i, trafs, 0))
		out = append(out, f.moof(i, trafs, moofLen)...)
		out = append(out, mkbox("mdat", make([]byte, f.dataLen(trafs)))...)
	}
	return out
}

// sampleSize is a trun's default sample size: the traf's, else trex's.
func (f sFile) sampleSize(tr sTraf) uint32 {
	if tr.tfhdFlags&tfhdDefaultSize != 0 {
		return tr.defSize
	}
	for _, t := range f.tracks {
		if t.id == tr.track && !t.noTrex {
			return t.trexSize
		}
	}
	return 0
}

// runLen is the bytes of sample data one trun claims.
func (f sFile) runLen(tr sTraf, r sTrun) int {
	if r.flags&trunSampleSize != 0 {
		n := 0
		for _, s := range r.sizes {
			n += int(s)
		}
		return n
	}
	count := uint64(r.count)
	if r.flags&trunSampleDuration != 0 {
		count = uint64(len(r.durs))
	}
	return int(min(count*uint64(f.sampleSize(tr)), 1<<20))
}

func (f sFile) dataLen(trafs []sTraf) int {
	n := 0
	for _, tr := range trafs {
		for _, r := range tr.truns {
			n += f.runLen(tr, r)
		}
	}
	return n
}

// moof is fragment i's moof, its data offsets from moofLen (the
// moof's own length, then the mdat header).
func (f sFile) moof(i int, trafs []sTraf, moofLen int) []byte {
	parts := [][]byte{mkbox("mfhd", full(0, 0, u32b(uint32(i+1))))}
	at := moofLen + 8
	for _, tr := range trafs {
		flags := tr.tfhdFlags
		if flags == 0 {
			flags = tfhdDefaultBaseIsMoof
		}
		tfhd := full(0, flags, u32b(tr.track))
		if flags&tfhdDefaultDuration != 0 {
			tfhd = append(tfhd, u32b(tr.defDur)...)
		}
		if flags&tfhdDefaultSize != 0 {
			tfhd = append(tfhd, u32b(tr.defSize)...)
		}
		boxes := [][]byte{mkbox("tfhd", tfhd)}
		if !tr.noTfdt {
			tfdt := mkbox("tfdt", full(1, 0, u64b(tr.tfdt)))
			if tr.tfdtV0 {
				tfdt = mkbox("tfdt", full(0, 0, u32b(uint32(tr.tfdt))))
			}
			boxes = append(boxes, tfdt)
			if tr.twoTfdt {
				boxes = append(boxes, tfdt)
			}
			if tr.tfdtFirst {
				boxes[0], boxes[1] = boxes[1], boxes[0]
			}
		}
		for _, r := range tr.truns {
			flags := r.flags | trunDataOffset
			if r.noDataOffset {
				flags &^= trunDataOffset
			}
			count := r.count
			if r.flags&(trunSampleDuration|trunSampleSize) != 0 {
				count = uint32(max(len(r.durs), len(r.sizes)))
			}
			body := full(0, flags, u32b(count))
			if !r.noDataOffset {
				body = append(body, u32b(uint32(int32(at)+r.dataOffsetDelta))...)
			}
			for k := range int(count) * min(1, int(r.flags&(trunSampleDuration|trunSampleSize))) {
				if r.flags&trunSampleDuration != 0 {
					body = append(body, u32b(r.durs[k])...)
				}
				if r.flags&trunSampleSize != 0 {
					body = append(body, u32b(r.sizes[k])...)
				}
			}
			boxes = append(boxes, mkbox("trun", body))
			at += f.runLen(tr, r)
		}
		parts = append(parts, mkbox("traf", boxes...))
	}
	return mkbox("moof", parts...)
}

// TestReadFMP4Synthetic: the paths ffmpeg's files do not take, read
// right. Each case's fragments and duration.
func TestReadFMP4Synthetic(t *testing.T) {
	for name, c := range map[string]struct {
		edit       func(*sFile)
		durs       []float64
		durationMS int64
	}{
		"per-sample durations": {func(*sFile) {}, []float64{4, 4, 1}, 9000},
		"a version 0 tfdt": {func(f *sFile) {
			for i := range f.frags {
				f.frags[i][0].tfdtV0 = true
			}
		}, []float64{4, 4, 1}, 9000},
		"trex defaults": {func(f *sFile) {
			f.tracks[0].trexDur, f.tracks[0].trexSize = 250, 3
			f.frags[2][0].truns[0] = sTrun{count: 4}
		}, []float64{4, 4, 1}, 9000},
		"tfhd defaults over trex": {func(f *sFile) {
			f.tracks[0].trexDur, f.tracks[0].trexSize = 7, 7
			f.frags[2][0].tfhdFlags = tfhdDefaultBaseIsMoof | tfhdDefaultDuration | tfhdDefaultSize
			f.frags[2][0].defDur, f.frags[2][0].defSize = 500, 5
			f.frags[2][0].truns[0] = sTrun{count: 3}
		}, []float64{4, 4, 1.5}, 9500},
		"two truns": {func(f *sFile) {
			f.frags[2][0].truns = append(f.frags[2][0].truns, f.frags[2][0].truns[0])
		}, []float64{4, 4, 2}, 10000},
		// Fragments are cut at the video's tfdt, whichever track comes
		// first; the file ends where the last track ends (fix 1): the
		// audio here runs 4 s a fragment, 4.5 s in the last, to 12.5 s,
		// past the video's 9 s.
		"audio first": {func(f *sFile) {
			f.tracks = []sTrack{{id: 2, handler: "soun", timescale: 48000}, f.tracks[0]}
			for i := range f.frags {
				d := uint32(4 * 48000)
				if i == 2 {
					d = 216000
				}
				f.frags[i] = append([]sTraf{{track: 2, tfdt: uint64(i) * 4 * 48000, truns: []sTrun{{flags: trunSampleDuration | trunSampleSize, durs: []uint32{d}, sizes: []uint32{4}}}}}, f.frags[i]...)
			}
		}, []float64{4, 4, 4.5}, 12500},
		// An audio track that ends before the video changes nothing.
		"audio shorter": {func(f *sFile) {
			f.tracks = append(f.tracks, sTrack{id: 2, handler: "soun", timescale: 48000})
			for i := range f.frags {
				f.frags[i] = append(f.frags[i], sTraf{track: 2, tfdt: uint64(i) * 48000, truns: []sTrun{{flags: trunSampleDuration | trunSampleSize, durs: []uint32{48000}, sizes: []uint32{4}}}})
			}
		}, []float64{4, 4, 1}, 9000},
		// No video track: the first track's timeline.
		"audio only": {func(f *sFile) {
			f.tracks[0].handler = "soun"
		}, []float64{4, 4, 1}, 9000},
		// A fraction of a millisecond rounds up: 25,501 ticks of 3,000.
		"rounded up": {func(f *sFile) {
			f.tracks[0].timescale = 3000
			for i := range f.frags {
				f.frags[i][0].tfdt *= 3
			}
			f.frags[2][0].truns[0].durs = []uint32{1500, 1}
		}, []float64{4, 4, 1501.0 / 3000}, 8501},
	} {
		f := goodSynth()
		c.edit(&f)
		b := f.bytes()
		initLen, frags, durationMS, err := readFMP4(bytes.NewReader(b), int64(len(b)))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		var got []float64
		for _, fr := range frags {
			got = append(got, fr.DurationS)
		}
		if !slices.EqualFunc(got, c.durs, func(a, b float64) bool { return math.Abs(a-b) < 1e-6 }) || durationMS != c.durationMS || !fragmentsValid(initLen, frags, int64(len(b))) {
			t.Errorf("%s: %v, %d ms, valid %v; want %v, %d ms", name, got, durationMS, fragmentsValid(initLen, frags, int64(len(b))), c.durs, c.durationMS)
		}
	}
}

// TestReadFMP4SyntheticRefusals: each guard, one at a time, on an
// otherwise valid file; the error names the reason.
func TestReadFMP4SyntheticRefusals(t *testing.T) {
	huge := func(f *sFile) {
		// Every sample the default: count 2^32-1 of 2^32-1 ticks, no bytes.
		last := &f.frags[2][0]
		last.tfhdFlags = tfhdDefaultBaseIsMoof | tfhdDefaultDuration | tfhdDefaultSize
		last.defDur, last.defSize = math.MaxUint32, 0
		last.truns = []sTrun{{count: math.MaxUint32}}
	}
	for name, c := range map[string]struct {
		edit func(*sFile)
		raw  func([]byte) []byte
		want string
	}{
		"no track":    {edit: func(f *sFile) { f.tracks = nil; f.frags = [][]sTraf{} }, want: "no track"},
		"timescale 0": {edit: func(f *sFile) { f.tracks[0].timescale = 0 }, want: "timescale is 0"},
		"another track's timescale 0": {edit: func(f *sFile) {
			f.tracks = append(f.tracks, sTrack{id: 2, handler: "soun"})
		}, want: "timescale is 0"},
		"two tracks with one id": {edit: func(f *sFile) {
			f.tracks = append(f.tracks, sTrack{id: 1, handler: "soun", timescale: 48000})
		}, want: "one track_ID"},
		"a traf for no track": {edit: func(f *sFile) { f.frags[1][0].track = 9 }, want: "does not declare"},
		"no traf for the track": {edit: func(f *sFile) {
			f.tracks = append(f.tracks, sTrack{id: 2, handler: "soun", timescale: 48000})
			f.frags[1][0].track = 2
		}, want: "no traf for the timeline's track"},
		"another traf with no tfdt": {edit: func(f *sFile) {
			f.tracks = append(f.tracks, sTrack{id: 2, handler: "soun", timescale: 48000})
			f.frags[1] = append(f.frags[1], sTraf{track: 2, noTfdt: true, truns: []sTrun{{flags: trunSampleDuration | trunSampleSize, durs: []uint32{1}, sizes: []uint32{1}}}})
		}, want: "a traf has no tfdt"},
		"another traf with no durations": {edit: func(f *sFile) {
			f.tracks = append(f.tracks, sTrack{id: 2, handler: "soun", timescale: 48000, noTrex: true})
			f.frags[1] = append(f.frags[1], sTraf{track: 2, tfdt: 48000, truns: []sTrun{{flags: trunSampleSize, sizes: []uint32{1}}}})
		}, want: "no sample duration"},
		// A round-up that would wrap 2^64-1 µs to 0 (fix 2).
		"a round-up that wraps": {edit: wrapSynth, want: "implausible"},
		// 2e15 ticks of 1,000 is 2e18 µs: under 2^64, over the bound.
		"a tfdt past the bound": {edit: func(f *sFile) { f.frags[2][0].tfdt = 2e15 }, want: "implausible"},
		"two trafs for it":      {edit: func(f *sFile) { f.frags[1] = append(f.frags[1], f.frags[1][0]) }, want: "two trafs"},
		"no tfdt":               {edit: func(f *sFile) { f.frags[1][0].noTfdt = true }, want: "has no tfdt"},
		"base data offset": {edit: func(f *sFile) {
			f.frags[0][0].tfhdFlags = tfhdDefaultBaseIsMoof | tfhdBaseDataOffset
		}, want: "not default-base-is-moof"},
		"no data offset":     {edit: func(f *sFile) { f.frags[0][0].truns[0].noDataOffset = true }, want: "no data offset"},
		"data before mdat":   {edit: func(f *sFile) { f.frags[0][0].truns[0].dataOffsetDelta = -1 }, want: "outside its mdat"},
		"data past mdat":     {edit: func(f *sFile) { f.frags[0][0].truns[0].dataOffsetDelta = 1 }, want: "outside its mdat"},
		"data far past mdat": {edit: func(f *sFile) { f.frags[0][0].truns[0].dataOffsetDelta = 1 << 20 }, want: "outside its mdat"},
		"tfdt before tfhd":   {edit: func(f *sFile) { f.frags[1][0].tfdtFirst = true }, want: "does not start with tfhd"},
		"two tfdt":           {edit: func(f *sFile) { f.frags[1][0].twoTfdt = true }, want: "two tfdt"},
		"no sample duration": {edit: func(f *sFile) {
			f.frags[2][0].truns[0] = sTrun{flags: trunSampleSize, sizes: []uint32{1}}
			f.tracks[0].noTrex = true
		}, want: "no sample duration"},
		"no sample size": {edit: func(f *sFile) {
			f.frags[2][0].truns[0] = sTrun{flags: trunSampleDuration, durs: []uint32{1}}
			f.tracks[0].noTrex = true
		}, want: "no sample size"},
		"tfdt goes back":          {edit: func(f *sFile) { f.frags[2][0].tfdt = 4000 }, want: "tfdt does not increase"},
		"the last lasts nothing":  {edit: func(f *sFile) { f.frags[2][0].truns[0].durs = []uint32{0, 0} }, want: "has no duration"},
		"an implausible duration": {edit: huge, want: "implausible"},
		"two truns overflow": {edit: func(f *sFile) {
			huge(f)
			f.frags[2][0].truns = append(f.frags[2][0].truns, f.frags[2][0].truns[0])
		}, want: "duration overflows"},
		"a traf's end overflows": {edit: func(f *sFile) {
			huge(f)
			f.frags[2][0].tfdt = math.MaxUint64 - 1<<31
		}, want: "end overflows"},
		"a moov over the bound": {raw: func(b []byte) []byte {
			moov := topBoxesOf(b)[1]
			pad := mkbox("free", make([]byte, maxHeaderBox))
			grown := slices.Concat(u32b(uint32(moov.size)+uint32(len(pad))), []byte("moov"), b[moov.off+8:moov.off+moov.size], pad)
			return slices.Concat(b[:moov.off], grown, b[moov.off+moov.size:])
		}, want: "is over"},
		"a 64-bit size past the file": {raw: func(b []byte) []byte {
			last := topBoxesOf(b)[len(topBoxesOf(b))-1]
			grown := slices.Concat(u32b(1), []byte("mdat"), u64b(uint64(last.size)+8+1), b[last.off+8:last.off+last.size])
			return slices.Concat(b[:last.off], grown)
		}, want: "does not fit"},
		"a child past its parent": {raw: func(b []byte) []byte { return growChild(b, "tfdt", 4) }, want: "does not fit its parent"},
		"a cut-short tkhd":        {raw: func(b []byte) []byte { return shrinkChild(b, "tkhd", 4) }, want: ""},
		"a cut-short mdhd":        {raw: func(b []byte) []byte { return shrinkChild(b, "mdhd", 12) }, want: ""},
		"a cut-short hdlr":        {raw: func(b []byte) []byte { return shrinkChild(b, "hdlr", 10) }, want: ""},
		"a cut-short trex":        {raw: func(b []byte) []byte { return shrinkChild(b, "trex", 4) }, want: ""},
		"a cut-short tfhd":        {raw: func(b []byte) []byte { return shrinkChild(b, "tfhd", 4) }, want: ""},
		"a cut-short tfdt":        {raw: func(b []byte) []byte { return shrinkChild(b, "tfdt", 4) }, want: ""},
		"a cut-short trun":        {raw: func(b []byte) []byte { return shrinkChild(b, "trun", 12) }, want: ""},
	} {
		f := goodSynth()
		if c.edit != nil {
			c.edit(&f)
		}
		b := f.bytes()
		if c.raw != nil {
			b = c.raw(b)
		}
		_, _, _, err := readFMP4(bytes.NewReader(b), int64(len(b)))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want an error containing %q", name, err, c.want)
		}
	}
	// The good file itself is read.
	b := goodSynth().bytes()
	if _, _, _, err := readFMP4(bytes.NewReader(b), int64(len(b))); err != nil {
		t.Fatalf("the good file: %v", err)
	}
}

// topBoxesOf is topBoxes without a testing.T.
func topBoxesOf(b []byte) []topBoxEntry {
	var out []topBoxEntry
	for off := int64(0); off+8 <= int64(len(b)); {
		size := int64(binary.BigEndian.Uint32(b[off:]))
		if size == 1 {
			size = int64(binary.BigEndian.Uint64(b[off+8:]))
		}
		if size < 8 {
			break
		}
		out = append(out, topBoxEntry{string(b[off+4 : off+8]), off, size})
		off += size
	}
	return out
}

// shrinkChild cuts the first box of typ (at any depth) to cut bytes of
// body, and every box around it by as much, so the file stays whole
// and only that box is short.
func shrinkChild(b []byte, typ string, cut int) []byte {
	var walk func(b []byte, base int) []byte
	walk = func(b []byte, base int) []byte {
		for off := 0; off+8 <= len(b); {
			size := int(binary.BigEndian.Uint32(b[off:]))
			if size < 8 || off+size > len(b) {
				return b
			}
			name := string(b[off+4 : off+8])
			if name == typ {
				body := b[off+8 : off+size]
				short := slices.Concat(u32b(uint32(8+cut)), []byte(name), body[:cut])
				return slices.Concat(b[:off], short, b[off+size:])
			}
			switch name {
			case "moov", "trak", "mdia", "mvex", "moof", "traf":
				inner := walk(b[off+8:off+size], base+off+8)
				if len(inner) != size-8 {
					return slices.Concat(b[:off], u32b(uint32(8+len(inner))), []byte(name), inner, b[off+size:])
				}
			}
			off += size
		}
		return b
	}
	return walk(b, 0)
}

// growChild adds n to the size field of the first box of typ inside
// the first moof's first traf, and nothing else: it then claims bytes
// past its parent's end.
func growChild(b []byte, typ string, n uint32) []byte {
	b = bytes.Clone(b)
	moof := topBoxesOf(b)[2]
	i := bytes.Index(b[moof.off:moof.off+moof.size], []byte(typ))
	at := int(moof.off) + i - 4
	binary.BigEndian.PutUint32(b[at:], binary.BigEndian.Uint32(b[at:])+n)
	return b
}

// wrapSynth makes the last fragment end at 23,408,918,229,537,421
// ticks of 1,269: 2^64-1 µs and a remainder, which a round-up after the
// bound check wrapped to 0 (fix 2's reviewer case).
func wrapSynth(f *sFile) {
	f.tracks[0].timescale = 1269
	f.frags[1][0].tfdt = 4 * 1269
	f.frags[2][0].tfdt = 23408918229537421 - 2
	f.frags[2][0].truns[0].durs = []uint32{1, 1}
}

// TestTicksToMicros: rounded up or down, in 128-bit arithmetic; a
// quotient at or past the bound is refused before any round-up, so
// nothing wraps.
func TestTicksToMicros(t *testing.T) {
	bound := uint64(maxDurationMS) * 1000
	for _, c := range []struct {
		ticks uint64
		ts    uint32
		up    bool
		want  int64
		err   bool
	}{
		{1269, 1269, true, 1_000_000, false},
		{1, 3, true, 333_334, false},
		{1, 3, false, 333_333, false},
		{0, 1000, true, 0, false},
		{23408918229537421, 1269, true, 0, true},  // q = 2^64-1, r > 0: wrapped to 0
		{23408918229537421, 1269, false, 0, true}, // past the bound either way
		{bound, 1_000_000, false, 0, true},        // exactly the bound
		{bound - 1, 1_000_000, true, int64(bound - 1), false},
		{math.MaxUint64, 1, false, 0, true}, // over 2^64 µs
	} {
		got, err := ticksToMicros(c.ticks, c.ts, c.up)
		if got != c.want || (err != nil) != c.err {
			t.Errorf("%d ticks of %d, up %v: %d, %v", c.ticks, c.ts, c.up, got, err)
		}
	}
}
