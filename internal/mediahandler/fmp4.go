package mediahandler

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/bits"
)

// fragment is one moof and its mdat: the byte range a playlist entry
// names, and its duration.
type fragment struct {
	Offset, Length int64
	DurationS      float64
}

// Bounds on what readFMP4 reads into memory or keeps.
const (
	maxFragments = 1_000_000
	// maxHeaderBox bounds a moov or a moof read whole: the encodes'
	// are a few KiB (a 4 s fragment of 60 fps video is under 4 KiB).
	maxHeaderBox = 4 << 20
)

// errNoFragments is a file with a header and no fragment: the encode
// wrote no sample at all.
var errNoFragments = errors.New("no fragment")

// readFMP4 reads the fragmented MP4 the encodes write (videoArgs,
// audioArgs) and answers the header's length, every fragment and the
// duration in milliseconds, rounded up.
//
// The file must be exactly a top-level ftyp, a moov, then one or more
// moof/mdat pairs, every box inside the file: the sequence these
// arguments make with skip_trailer (no mfra, no free; testdata/fmp4,
// made by Debian 13's ffmpeg 7.1.5). The timeline is the first video
// track's (its hdlr is "vide"), else the first track's, in its mdhd
// timescale: fragments are cut at its tfdt, so each fragment's
// duration but the last is the next fragment's tfdt less its own,
// strictly increasing. The file ends at the latest end of any traf (its
// tfdt plus its trun sample durations, in its own track's timescale,
// to the microsecond), so a track that outlasts the timeline's (audio
// past the video) is counted: the last fragment runs from its timeline
// tfdt to that end, and the duration from the first fragment's
// timeline tfdt to it (plan 3 Task 4 fix 1). Each traf must use default-base-is-moof (and no
// base_data_offset) and carry its trun data offset, and every sample's
// bytes must lie inside the fragment's own mdat, so a byte range names
// whole samples. Anything else (another box or order, a box past the
// file or its parent, a 64-bit size that does not fit, a zero-sized or
// to-the-end box, over maxFragments fragments, a duration that
// overflows) is an error. No error quotes the file's bytes.
func readFMP4(r io.ReaderAt, size int64) (initLen int64, frags []fragment, durationMS int64, err error) {
	if size <= 0 {
		return 0, nil, 0, errors.New("empty file")
	}
	ftyp, err := topBox(r, 0, size, "ftyp")
	if err != nil {
		return 0, nil, 0, err
	}
	moov, err := topBox(r, ftyp.end(), size, "moov")
	if err != nil {
		return 0, nil, 0, err
	}
	body, err := readBody(r, moov)
	if err != nil {
		return 0, nil, 0, err
	}
	tl, err := parseMoov(body)
	if err != nil {
		return 0, nil, 0, err
	}
	initLen = moov.end()
	var starts []uint64 // each fragment's tfdt on the timeline
	var endUS int64     // the latest end of any traf, in microseconds
	for off := initLen; off < size; {
		if len(frags) == maxFragments {
			return 0, nil, 0, fmt.Errorf("over %d fragments", maxFragments)
		}
		moof, err := topBox(r, off, size, "moof")
		if err != nil {
			return 0, nil, 0, err
		}
		mdat, err := topBox(r, moof.end(), size, "mdat")
		if err != nil {
			return 0, nil, 0, err
		}
		body, err := readBody(r, moof)
		if err != nil {
			return 0, nil, 0, err
		}
		start, end, err := parseMoof(body, moof, mdat, tl)
		if err != nil {
			return 0, nil, 0, fmt.Errorf("fragment %d: %w", len(frags), err)
		}
		if n := len(starts); n > 0 && start <= starts[n-1] {
			return 0, nil, 0, fmt.Errorf("fragment %d: tfdt does not increase", len(frags))
		}
		starts, endUS = append(starts, start), max(endUS, end)
		frags = append(frags, fragment{Offset: moof.off, Length: mdat.end() - moof.off})
		off = mdat.end()
	}
	if len(frags) == 0 {
		return 0, nil, 0, errNoFragments
	}
	// The timeline's starts are under the ends (ticksToMicros bounds
	// both), so neither conversion fails here.
	firstUS, _ := ticksToMicros(starts[0], tl.timescale, false)
	lastUS, _ := ticksToMicros(starts[len(starts)-1], tl.timescale, false)
	if endUS <= lastUS {
		return 0, nil, 0, errors.New("the last fragment has no duration")
	}
	ts := float64(tl.timescale)
	for i := range frags[:len(frags)-1] {
		frags[i].DurationS = float64(starts[i+1]-starts[i]) / ts
	}
	frags[len(frags)-1].DurationS = float64(endUS-lastUS) / 1e6
	return initLen, frags, (endUS - firstUS + 999) / 1000, nil
}

// ticksToMicros is ticks/timescale seconds in microseconds, rounded up
// (or down), in 128-bit arithmetic; an error past maxDurationMS.
func ticksToMicros(ticks uint64, timescale uint32, up bool) (int64, error) {
	ts := uint64(timescale)
	hi, lo := bits.Mul64(ticks, 1_000_000)
	if hi >= ts {
		return 0, errors.New("the duration is implausible")
	}
	q, r := bits.Div64(hi, lo, ts)
	// Refused before the round-up, which could otherwise wrap a
	// quotient of 2^64-1 to 0 (fix 2).
	if q >= uint64(maxDurationMS)*1000 {
		return 0, errors.New("the duration is implausible")
	}
	if up && r > 0 {
		q++
	}
	return int64(q), nil
}

// fileBox is one top-level box: its offset, header length and size.
type fileBox struct {
	typ       string
	off, size int64
	hdr       int64
}

func (b fileBox) end() int64 { return b.off + b.size }

// topBox reads the box header at off, which must be of type want and lie
// inside [off, limit).
func topBox(r io.ReaderAt, off, limit int64, want string) (fileBox, error) {
	if limit-off < 8 {
		return fileBox{}, fmt.Errorf("want %s at %d: the file ends", want, off)
	}
	var h [16]byte
	if _, err := r.ReadAt(h[:8], off); err != nil {
		return fileBox{}, fmt.Errorf("reading the box at %d: %w", off, errRead(err))
	}
	b := fileBox{typ: string(h[4:8]), off: off, hdr: 8}
	if b.typ != want {
		return fileBox{}, fmt.Errorf("want %s at %d, found another box", want, off)
	}
	size := uint64(binary.BigEndian.Uint32(h[:4]))
	if size == 1 {
		if limit-off < 16 {
			return fileBox{}, fmt.Errorf("%s at %d: the file ends", want, off)
		}
		if _, err := r.ReadAt(h[8:16], off+8); err != nil {
			return fileBox{}, fmt.Errorf("reading the box at %d: %w", off, errRead(err))
		}
		size, b.hdr = binary.BigEndian.Uint64(h[8:16]), 16
	}
	if size < uint64(b.hdr) || size > uint64(limit-off) {
		return fileBox{}, fmt.Errorf("%s at %d: its size does not fit the file", want, off)
	}
	b.size = int64(size)
	return b, nil
}

// errRead keeps a read error's kind and nothing of the file.
func errRead(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return errors.New("short read")
	}
	return err
}

// readBody reads a box's body, at most maxHeaderBox bytes.
func readBody(r io.ReaderAt, b fileBox) ([]byte, error) {
	n := b.size - b.hdr
	if n > maxHeaderBox {
		return nil, fmt.Errorf("%s at %d is over %d bytes", b.typ, b.off, maxHeaderBox)
	}
	buf := make([]byte, n)
	if _, err := r.ReadAt(buf, b.off+b.hdr); err != nil {
		return nil, fmt.Errorf("reading %s at %d: %w", b.typ, b.off, errRead(err))
	}
	return buf, nil
}

// child is one box inside a parent's body.
type child struct {
	typ  string
	off  int64 // from the start of the parent's body
	body []byte
}

// children splits a body into its boxes: they must fill it exactly.
func children(b []byte) ([]child, error) {
	var out []child
	for off := 0; off < len(b); {
		if len(b)-off < 8 {
			return nil, errors.New("a box header is cut short")
		}
		size, hdr := uint64(binary.BigEndian.Uint32(b[off:])), 8
		if size == 1 {
			if len(b)-off < 16 {
				return nil, errors.New("a box header is cut short")
			}
			size, hdr = binary.BigEndian.Uint64(b[off+8:]), 16
		}
		if size < uint64(hdr) || size > uint64(len(b)-off) {
			return nil, errors.New("a box's size does not fit its parent")
		}
		end := off + int(size)
		out = append(out, child{typ: string(b[off+4 : off+8]), off: int64(off), body: b[off+hdr : end]})
		off = end
	}
	return out, nil
}

// timeline is what readFMP4 needs from the moov: the chosen track, its
// timescale, every track's timescale, and each track's trex defaults.
type timeline struct {
	track      uint32
	timescale  uint32
	timescales map[uint32]uint32
	trex       map[uint32]trexDefaults
}

type trexDefaults struct{ duration, size uint32 }

// track is one trak's facts.
type track struct {
	id, timescale uint32
	handler       string
}

// parseMoov reads the tracks and the trex defaults and chooses the
// timeline's track: the first video track, else the first track.
func parseMoov(b []byte) (timeline, error) {
	boxes, err := children(b)
	if err != nil {
		return timeline{}, fmt.Errorf("moov: %w", err)
	}
	tl := timeline{trex: map[uint32]trexDefaults{}, timescales: map[uint32]uint32{}}
	var tracks []track
	for _, c := range boxes {
		switch c.typ {
		case "trak":
			t, err := parseTrak(c.body)
			if err != nil {
				return timeline{}, err
			}
			if t.timescale == 0 {
				return timeline{}, errors.New("a track's timescale is 0")
			}
			if _, dup := tl.timescales[t.id]; dup {
				return timeline{}, errors.New("two tracks with one track_ID")
			}
			tl.timescales[t.id] = t.timescale
			tracks = append(tracks, t)
		case "mvex":
			if err := parseMvex(c.body, tl.trex); err != nil {
				return timeline{}, err
			}
		}
	}
	if len(tracks) == 0 {
		return timeline{}, errors.New("moov has no track")
	}
	chosen := tracks[0]
	for _, t := range tracks {
		if t.handler == "vide" {
			chosen = t
			break
		}
	}
	tl.track, tl.timescale = chosen.id, chosen.timescale
	return tl, nil
}

// parseTrak reads a trak's tkhd track_ID, mdhd timescale and hdlr type.
func parseTrak(b []byte) (track, error) {
	var t track
	var haveID, haveTS bool
	boxes, err := children(b)
	if err != nil {
		return t, fmt.Errorf("trak: %w", err)
	}
	for _, c := range boxes {
		switch c.typ {
		case "tkhd":
			// version, flags, then creation and modification times (32 or
			// 64 bits each), then track_ID.
			at := 12
			if len(c.body) > 0 && c.body[0] == 1 {
				at = 20
			}
			if len(c.body) < at+4 {
				return t, errors.New("tkhd is cut short")
			}
			t.id, haveID = binary.BigEndian.Uint32(c.body[at:]), true
		case "mdia":
			if err := parseMdia(c.body, &t, &haveTS); err != nil {
				return t, err
			}
		}
	}
	if !haveID || !haveTS || t.handler == "" {
		return t, errors.New("trak lacks tkhd, mdhd or hdlr")
	}
	return t, nil
}

func parseMdia(b []byte, t *track, haveTS *bool) error {
	boxes, err := children(b)
	if err != nil {
		return fmt.Errorf("mdia: %w", err)
	}
	for _, c := range boxes {
		switch c.typ {
		case "mdhd":
			at := 12
			if len(c.body) > 0 && c.body[0] == 1 {
				at = 20
			}
			if len(c.body) < at+4 {
				return errors.New("mdhd is cut short")
			}
			t.timescale, *haveTS = binary.BigEndian.Uint32(c.body[at:]), true
		case "hdlr":
			// version, flags, pre_defined, then handler_type.
			if len(c.body) < 12 {
				return errors.New("hdlr is cut short")
			}
			t.handler = string(c.body[8:12])
		}
	}
	return nil
}

// parseMvex reads every trex's default sample duration and size.
func parseMvex(b []byte, into map[uint32]trexDefaults) error {
	boxes, err := children(b)
	if err != nil {
		return fmt.Errorf("mvex: %w", err)
	}
	for _, c := range boxes {
		if c.typ != "trex" {
			continue
		}
		// version, flags, track_ID, sample description index, duration,
		// size, flags.
		if len(c.body) < 24 {
			return errors.New("trex is cut short")
		}
		into[binary.BigEndian.Uint32(c.body[4:])] = trexDefaults{
			duration: binary.BigEndian.Uint32(c.body[12:]),
			size:     binary.BigEndian.Uint32(c.body[16:]),
		}
	}
	return nil
}

// tfhd and trun flags (ISO/IEC 14496-12).
const (
	tfhdBaseDataOffset    = 0x000001
	tfhdSampleDescription = 0x000002
	tfhdDefaultDuration   = 0x000008
	tfhdDefaultSize       = 0x000010
	tfhdDefaultFlags      = 0x000020
	tfhdDefaultBaseIsMoof = 0x020000

	trunDataOffset       = 0x000001
	trunFirstSampleFlags = 0x000004
	trunSampleDuration   = 0x000100
	trunSampleSize       = 0x000200
	trunSampleFlags      = 0x000400
	trunSampleCTO        = 0x000800
)

// parseMoof reads one moof: the timeline track's tfdt, and the latest
// end of any of its trafs in microseconds (rounded up); and, for every
// traf, that its samples lie inside mdat's body.
func parseMoof(b []byte, moof, mdat fileBox, tl timeline) (start uint64, endUS int64, err error) {
	boxes, err := children(b)
	if err != nil {
		return 0, 0, fmt.Errorf("moof: %w", err)
	}
	found := false
	for _, c := range boxes {
		if c.typ != "traf" {
			continue
		}
		id, tfdt, hasTfdt, d, err := parseTraf(c.body, moof, mdat, tl)
		if err != nil {
			return 0, 0, err
		}
		if !hasTfdt {
			return 0, 0, errors.New("a traf has no tfdt")
		}
		end, carry := bits.Add64(tfdt, d, 0)
		if carry != 0 {
			return 0, 0, errors.New("a traf's end overflows")
		}
		us, err := ticksToMicros(end, tl.timescales[id], true)
		if err != nil {
			return 0, 0, err
		}
		endUS = max(endUS, us)
		if id != tl.track {
			continue
		}
		if found {
			return 0, 0, errors.New("two trafs for the timeline's track")
		}
		found, start = true, tfdt
	}
	if !found {
		return 0, 0, errors.New("no traf for the timeline's track")
	}
	return start, endUS, nil
}

// parseTraf reads one traf of a track the moov declares: its track,
// tfdt, and the sum of its sample durations, checking that every
// trun's samples lie inside mdat's body.
func parseTraf(b []byte, moof, mdat fileBox, tl timeline) (id uint32, tfdt uint64, hasTfdt bool, dur uint64, err error) {
	boxes, err := children(b)
	if err != nil {
		return 0, 0, false, 0, fmt.Errorf("traf: %w", err)
	}
	if len(boxes) == 0 || boxes[0].typ != "tfhd" {
		return 0, 0, false, 0, errors.New("traf does not start with tfhd")
	}
	h, err := parseTfhd(boxes[0].body, tl)
	if err != nil {
		return 0, 0, false, 0, err
	}
	if _, ok := tl.timescales[h.id]; !ok {
		return 0, 0, false, 0, errors.New("a traf for a track the moov does not declare")
	}
	for _, c := range boxes[1:] {
		switch c.typ {
		case "tfdt":
			if hasTfdt {
				return 0, 0, false, 0, errors.New("two tfdt in a traf")
			}
			if tfdt, err = parseTfdt(c.body); err != nil {
				return 0, 0, false, 0, err
			}
			hasTfdt = true
		case "trun":
			d, err := parseTrun(c.body, h, moof, mdat)
			if err != nil {
				return 0, 0, false, 0, err
			}
			var carry uint64
			if dur, carry = bits.Add64(dur, d, 0); carry != 0 {
				return 0, 0, false, 0, errors.New("a fragment's duration overflows")
			}
		}
	}
	return h.id, tfdt, hasTfdt, dur, nil
}

// tfhd is a traf header with its defaults resolved against trex.
type tfhd struct {
	id                   uint32
	duration, size       uint32
	hasDuration, hasSize bool
}

func parseTfhd(b []byte, tl timeline) (tfhd, error) {
	if len(b) < 8 {
		return tfhd{}, errors.New("tfhd is cut short")
	}
	flags := binary.BigEndian.Uint32(b) & 0xffffff
	if flags&tfhdBaseDataOffset != 0 || flags&tfhdDefaultBaseIsMoof == 0 {
		return tfhd{}, errors.New("tfhd is not default-base-is-moof")
	}
	h := tfhd{id: binary.BigEndian.Uint32(b[4:])}
	if d, ok := tl.trex[h.id]; ok {
		h.duration, h.size, h.hasDuration, h.hasSize = d.duration, d.size, true, true
	}
	at := 8
	field := func() (uint32, error) {
		if len(b) < at+4 {
			return 0, errors.New("tfhd is cut short")
		}
		v := binary.BigEndian.Uint32(b[at:])
		at += 4
		return v, nil
	}
	if flags&tfhdSampleDescription != 0 {
		if _, err := field(); err != nil {
			return tfhd{}, err
		}
	}
	if flags&tfhdDefaultDuration != 0 {
		v, err := field()
		if err != nil {
			return tfhd{}, err
		}
		h.duration, h.hasDuration = v, true
	}
	if flags&tfhdDefaultSize != 0 {
		v, err := field()
		if err != nil {
			return tfhd{}, err
		}
		h.size, h.hasSize = v, true
	}
	if flags&tfhdDefaultFlags != 0 {
		if _, err := field(); err != nil {
			return tfhd{}, err
		}
	}
	return h, nil
}

func parseTfdt(b []byte) (uint64, error) {
	switch {
	case len(b) >= 12 && b[0] == 1:
		return binary.BigEndian.Uint64(b[4:]), nil
	case len(b) >= 8 && b[0] == 0:
		return uint64(binary.BigEndian.Uint32(b[4:])), nil
	}
	return 0, errors.New("tfdt is cut short or of an unknown version")
}

// parseTrun sums one trun's sample durations and checks
// that its samples' bytes, from moof's start plus its data offset, lie
// inside mdat's body.
func parseTrun(b []byte, h tfhd, moof, mdat fileBox) (uint64, error) {
	if len(b) < 8 {
		return 0, errors.New("trun is cut short")
	}
	flags := binary.BigEndian.Uint32(b) & 0xffffff
	count := uint64(binary.BigEndian.Uint32(b[4:]))
	if flags&trunDataOffset == 0 {
		return 0, errors.New("trun has no data offset")
	}
	at := 8
	if len(b) < at+4 {
		return 0, errors.New("trun is cut short")
	}
	dataOff := int64(int32(binary.BigEndian.Uint32(b[at:])))
	at += 4
	if flags&trunFirstSampleFlags != 0 {
		at += 4
	}
	per := 0
	for _, f := range []uint32{trunSampleDuration, trunSampleSize, trunSampleFlags, trunSampleCTO} {
		if flags&f != 0 {
			per += 4
		}
	}
	if uint64(len(b)) < uint64(at) || (uint64(len(b))-uint64(at)) < count*uint64(per) {
		return 0, errors.New("trun's samples run past it")
	}
	if flags&trunSampleDuration == 0 && !h.hasDuration {
		return 0, errors.New("no sample duration")
	}
	if flags&trunSampleSize == 0 && !h.hasSize {
		return 0, errors.New("no sample size")
	}
	var dur, length uint64
	if per == 0 {
		// Every sample takes the defaults: no loop over a count the
		// trun's length does not bound. Each product is under 2^64.
		dur, length = count*uint64(h.duration), count*uint64(h.size)
	} else {
		// count <= len(b)/4 < 2^21 (the moof is at most maxHeaderBox),
		// and each value is under 2^32: the sums cannot overflow.
		for i := uint64(0); i < count; i++ {
			d, s := uint64(h.duration), uint64(h.size)
			p := at
			if flags&trunSampleDuration != 0 {
				d = uint64(binary.BigEndian.Uint32(b[p:]))
				p += 4
			}
			if flags&trunSampleSize != 0 {
				s = uint64(binary.BigEndian.Uint32(b[p:]))
			}
			at += per
			dur += d
			length += s
		}
	}
	start := moof.off + dataOff
	if start < mdat.off+mdat.hdr || start > mdat.end() || length > uint64(mdat.end()-start) {
		return 0, errors.New("a trun's samples lie outside its mdat")
	}
	return dur, nil
}
