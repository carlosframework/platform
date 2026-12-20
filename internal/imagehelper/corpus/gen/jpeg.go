package main

import (
	"bytes"
	_ "embed"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
)

// The upright picture of every orientation file: 160 by 96, a colour in each
// quarter, red at the top left.
const uprightW, uprightH = 160, 96

func quadrantAt(x, y int) color.RGBA {
	switch left, top := x < uprightW/2, y < uprightH/2; {
	case left && top:
		return color.RGBA{220, 30, 30, 255}
	case top:
		return color.RGBA{30, 180, 60, 255}
	case left:
		return color.RGBA{40, 70, 210, 255}
	}
	return color.RGBA{235, 235, 235, 255}
}

// quadrants is that picture as a camera with EXIF orientation o stores it, so
// each one is the same picture once it is turned upright.
func quadrants(o int) image.Image {
	w, h := uprightW, uprightH
	if o >= 5 {
		w, h = h, w
	}
	m := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range uprightH {
		for x := range uprightW {
			sx, sy := x, y
			switch o {
			case 2:
				sx = w - 1 - x
			case 3:
				sx, sy = w-1-x, h-1-y
			case 4:
				sy = h - 1 - y
			case 5:
				sx, sy = y, x
			case 6:
				sx, sy = y, h-1-x
			case 7:
				sx, sy = w-1-y, h-1-x
			case 8:
				sx, sy = w-1-y, x
			}
			m.SetRGBA(sx, sy, quadrantAt(x, y))
		}
	}
	return m
}

// p3Patch is a strong orange in Display P3's own numbers: read as sRGB
// without the profile it comes out duller than it is.
var p3Patch = color.RGBA{230, 120, 40, 255}

func solid(c color.RGBA) image.Image {
	m := image.NewRGBA(image.Rect(0, 0, 96, 96))
	for i := 0; i < len(m.Pix); i += 4 {
		copy(m.Pix[i:], []byte{c.R, c.G, c.B, c.A})
	}
	return m
}

func jpegOf(m image.Image) []byte {
	var b bytes.Buffer
	if err := jpeg.Encode(&b, m, &jpeg.Options{Quality: 92}); err != nil {
		panic(err)
	}
	return b.Bytes()
}

// segment is one marker segment.
func segment(marker byte, body []byte) []byte {
	b := []byte{0xff, marker}
	b = binary.BigEndian.AppendUint16(b, uint16(len(body)+2))
	return append(b, body...)
}

// withSegments puts segs straight after the start of image.
func withSegments(jpg []byte, segs ...[]byte) []byte {
	b := append([]byte(nil), jpg[:2]...)
	for _, s := range segs {
		b = append(b, s...)
	}
	return append(b, jpg[2:]...)
}

// exif is an APP1 segment with an orientation, and a place when gps is set.
func exif(orientation int, gps bool) []byte {
	le := binary.LittleEndian
	entry := func(b []byte, tag, typ uint16, n, value uint32) []byte {
		b = le.AppendUint16(b, tag)
		b = le.AppendUint16(b, typ)
		b = le.AppendUint32(b, n)
		return le.AppendUint32(b, value)
	}
	const short, long, ascii, rational = 3, 4, 2, 5
	b := append([]byte("II*\x00"), 8, 0, 0, 0)
	if !gps {
		b = le.AppendUint16(b, 1)
		b = entry(b, 0x0112, short, 1, uint32(orientation))
		b = le.AppendUint32(b, 0)
		return segment(0xe1, append([]byte("Exif\x00\x00"), b...))
	}
	const gpsAt = 8 + 2 + 2*12 + 4
	b = le.AppendUint16(b, 2)
	b = entry(b, 0x0112, short, 1, uint32(orientation))
	b = entry(b, 0x8825, long, 1, gpsAt)
	b = le.AppendUint32(b, 0)
	const latAt = gpsAt + 2 + 4*12 + 4
	b = le.AppendUint16(b, 4)
	b = entry(b, 1, ascii, 2, uint32('N'))
	b = entry(b, 2, rational, 3, latAt)
	b = entry(b, 3, ascii, 2, uint32('W'))
	b = entry(b, 4, rational, 3, latAt+24)
	b = le.AppendUint32(b, 0)
	for _, v := range []uint32{51, 28, 40, 0, 0, 5} {
		b = le.AppendUint32(b, v)
		b = le.AppendUint32(b, 1)
	}
	return segment(0xe1, append([]byte("Exif\x00\x00"), b...))
}

func xmp() []byte {
	return segment(0xe1, []byte("http://ns.adobe.com/xap/1.0/\x00"+
		`<x:xmpmeta xmlns:x="adobe:ns:meta/"><rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#"><rdf:Description xmlns:dc="http://purl.org/dc/elements/1.1/" dc:creator="corpus xmp"/></rdf:RDF></x:xmpmeta>`))
}

// iptc is an APP13 segment with a caption.
func iptc() []byte {
	caption := "corpus iptc"
	record := append([]byte{0x1c, 2, 120, 0, byte(len(caption))}, caption...)
	b := append([]byte("Photoshop 3.0\x008BIM\x04\x04\x00\x00"), 0, 0, 0, byte(len(record)))
	return segment(0xed, append(b, record...))
}

func comment() []byte { return segment(0xfe, []byte("corpus comment")) }

func icc(profile []byte) []byte {
	return segment(0xe2, append([]byte("ICC_PROFILE\x00\x01\x01"), profile...))
}

// tag is one entry of a colour profile.
type tag struct {
	name string
	body []byte
}

// fixed appends vs as the profile format's 16.16 numbers.
func fixed(b []byte, vs ...float64) []byte {
	for _, v := range vs {
		b = binary.BigEndian.AppendUint32(b, uint32(int32(v*65536+0.5)))
	}
	return b
}

func xyz(x, y, z float64) []byte { return fixed([]byte("XYZ \x00\x00\x00\x00"), x, y, z) }

// profile is a colour profile: kind is its class, its own space and the
// space it converts to.
func profile(version uint32, kind string, tags []tag) []byte {
	be := binary.BigEndian
	table, body := be.AppendUint32(nil, uint32(len(tags))), []byte(nil)
	start := 128 + 4 + 12*len(tags)
	for _, t := range tags {
		table = append(table, t.name...)
		table = be.AppendUint32(table, uint32(start+len(body)))
		table = be.AppendUint32(table, uint32(len(t.body)))
		body = append(body, t.body...)
		for len(body)%4 != 0 {
			body = append(body, 0)
		}
	}
	head := make([]byte, 128)
	be.PutUint32(head, uint32(start+len(body)))
	be.PutUint32(head[8:], version)
	copy(head[12:], kind)
	for i, v := range []uint16{2026, 1, 1} {
		be.PutUint16(head[24+2*i:], v)
	}
	copy(head[36:], "acsp")
	copy(head[68:], fixed(nil, 0.9642, 1, 0.8249))
	return append(append(head, table...), body...)
}

// displayP3 is a version 4 matrix profile: the Display P3 primaries adapted
// to D50, with sRGB's curve.
func displayP3() []byte {
	text := func(s string) []byte {
		b := []byte("mluc\x00\x00\x00\x00\x00\x00\x00\x01\x00\x00\x00\x0cenUS")
		b = binary.BigEndian.AppendUint32(b, uint32(2*len(s)))
		b = binary.BigEndian.AppendUint32(b, 28)
		for _, c := range []byte(s) {
			b = append(b, 0, c)
		}
		return b
	}
	curve := fixed([]byte("para\x00\x00\x00\x00\x00\x03\x00\x00"), 2.4, 1/1.055, 0.055/1.055, 1/12.92, 0.04045)
	return profile(0x04300000, "mntrRGB XYZ ", []tag{
		{"desc", text("Display P3")}, {"cprt", text("CC0")},
		{"wtpt", xyz(0.9642, 1, 0.8249)},
		{"rXYZ", xyz(0.51512, 0.24120, -0.00105)},
		{"gXYZ", xyz(0.29198, 0.69225, 0.04189)},
		{"bXYZ", xyz(0.15710, 0.06657, 0.78407)},
		{"rTRC", curve}, {"gTRC", curve}, {"bTRC", curve},
	})
}

// linearGray is a version 2 profile of grey that is proportional to light.
func linearGray() []byte {
	desc := append([]byte("desc\x00\x00\x00\x00\x00\x00\x00\x05gray\x00"), make([]byte, 78)...)
	return profile(0x02100000, "mntrGRAYXYZ ", []tag{
		{"desc", desc}, {"cprt", []byte("text\x00\x00\x00\x00CC0\x00")},
		{"wtpt", xyz(0.9642, 1, 0.8249)}, {"kTRC", []byte("curv\x00\x00\x00\x00\x00\x00\x00\x01\x01\x00")},
	})
}

// solidInks is the largest JPEG of four inks there is, progressive, one ink
// mix throughout: it takes the most memory any source may, and little room.
func solidInks() []byte {
	b := make(blocks, 675)
	for y := range b {
		for range 912 {
			b[y] = append(b[y], []byte{200, 120, 60, 230})
		}
	}
	return flatJPEG(b, 4, 0, true)
}

// press is a version 2 profile of a plain printing press: the Lab colour of
// each mix of solid inks, about as coated paper shows them, and a straight
// line between them.
func press() []byte {
	desc := append([]byte("desc\x00\x00\x00\x00\x00\x00\x00\x06press\x00"), make([]byte, 78)...)
	lut := fixed([]byte("mft1\x00\x00\x00\x00\x04\x03\x02\x00"), 1, 0, 0, 0, 1, 0, 0, 0, 1)
	straight := make([]byte, 256)
	for i := range straight {
		straight[i] = byte(i)
	}
	lut = append(lut, bytes.Repeat(straight, 4)...)
	mixes := [8][3]int{{100, 0, 0}, {90, -5, 88}, {48, 72, -3}, {47, 66, 46}, {56, -34, -46}, {50, -62, 26}, {26, 18, -44}, {24, 0, 0}} // paper, Y, M, MY, C, CY, CM, CMY
	for _, lab := range mixes {
		lut = append(lut, byte(lab[0]*255/100), byte(128+lab[1]), byte(128+lab[2]))
		lut = append(lut, byte(lab[0]*16*255/10000), 128, 128) // under solid black
	}
	lut = append(lut, bytes.Repeat(straight, 3)...)
	return profile(0x02100000, "prtrCMYKLab ", []tag{
		{"desc", desc}, {"cprt", []byte("text\x00\x00\x00\x00CC0\x00")},
		{"wtpt", xyz(0.9642, 1, 0.8249)}, {"A2B0", lut},
	})
}

// scanStart is where jpg's first scan data begins.
func scanStart(jpg []byte) int {
	i := bytes.Index(jpg, []byte{0xff, 0xda})
	return i + 2 + int(binary.BigEndian.Uint16(jpg[i+2:]))
}

// cutScan is jpg with half of its scan, followed by tail.
func cutScan(jpg, tail []byte) []byte {
	at := scanStart(jpg)
	cut := bytes.TrimRight(jpg[:at+(len(jpg)-at)/2], "\xff")
	return append(append([]byte(nil), cut...), tail...)
}

// scan is jpg's first scan, from its marker to the end of the file.
func scan(jpg []byte) []byte { return jpg[bytes.Index(jpg, []byte{0xff, 0xda}):] }

// claimSize rewrites the size a baseline jpg says it has.
func claimSize(jpg []byte, w, h int) []byte {
	b := append([]byte(nil), jpg...)
	i := bytes.Index(b, []byte{0xff, 0xc0})
	binary.BigEndian.PutUint16(b[i+5:], uint16(h))
	binary.BigEndian.PutUint16(b[i+7:], uint16(w))
	return b
}

// blocks is a picture of 8 by 8 squares of one colour each: blocks[y][x] is
// the samples of its components.
type blocks [][][]byte

// cmykBlocks is eight plain inks in two rows, as Adobe writers store them:
// 255 less the ink.
func cmykBlocks() blocks {
	inks := [][]byte{{255, 0, 0, 0}, {0, 255, 0, 0}, {0, 0, 255, 0}, {0, 0, 0, 0}, {0, 180, 200, 20}, {200, 120, 0, 10}, {160, 0, 200, 30}, {0, 0, 0, 128}}
	out := make(blocks, 12)
	for y := range out {
		for x := range 24 {
			ink := inks[y/6*4+x/6]
			out[y] = append(out[y], []byte{255 - ink[0], 255 - ink[1], 255 - ink[2], 255 - ink[3]})
		}
	}
	return out
}

// blackBlocks is black twice over, square by square: all the black ink, and
// all the others.
func blackBlocks() blocks {
	out := make(blocks, 24)
	for y := range out {
		for x := range 24 {
			s := []byte{255, 255, 255, 0}
			if (x+y)%2 == 0 {
				s = []byte{0, 0, 0, 255}
			}
			out[y] = append(out[y], s)
		}
	}
	return out
}

// ycckBlocks is the same inks with the first three as YCbCr, as Photoshop
// writes them.
func ycckBlocks() blocks {
	out := cmykBlocks()
	for _, row := range out {
		for _, s := range row {
			s[0], s[1], s[2] = color.RGBToYCbCr(255-s[0], 255-s[1], 255-s[2])
		}
	}
	return out
}

// ycbcrBlocks is the orientation files' picture.
func ycbcrBlocks() blocks {
	out := make(blocks, uprightH/8)
	for y := range out {
		for x := range uprightW / 8 {
			c := quadrantAt(8*x, 8*y)
			l, cb, cr := color.RGBToYCbCr(c.R, c.G, c.B)
			out[y] = append(out[y], []byte{l, cb, cr})
		}
	}
	return out
}

// flatJPEG writes b with n components. The standard library's encoder writes
// neither CMYK nor progressive files. Squares of one colour need only their
// DC coefficient, so one DC table does, and an AC table with the end of block
// alone. Four components are marked as Adobe's, with its number for how the
// colours are stored: 0 for CMYK, 2 for YCCK.
func flatJPEG(b blocks, n int, adobe byte, progressive bool) []byte {
	out := []byte{0xff, 0xd8}
	if n == 4 {
		out = append(out, segment(0xee, append([]byte("Adobe\x00\x64\x00\x00\x00\x00"), adobe))...)
	}
	// Dividing the DC coefficient (8 times the sample) by 8 loses nothing.
	out = append(out, segment(0xdb, append([]byte{0}, bytes.Repeat([]byte{8}, 64)...))...)
	sof := []byte{8}
	sof = binary.BigEndian.AppendUint16(sof, uint16(8*len(b)))
	sof = binary.BigEndian.AppendUint16(sof, uint16(8*len(b[0])))
	sof = append(sof, byte(n))
	scan := []byte{byte(n)}
	for c := range n {
		sof = append(sof, byte(c+1), 0x11, 0)
		scan = append(scan, byte(c+1), 0)
	}
	marker := byte(0xc0)
	if progressive {
		marker = 0xc2
	}
	out = append(out, segment(marker, sof)...)
	dcLengths := []byte{0, 1, 5, 1, 1, 1, 1, 1, 1, 0, 0, 0, 0, 0, 0, 0}
	out = append(out, segment(0xc4, append(append([]byte{0x00}, dcLengths...), 0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11))...)
	out = append(out, segment(0xc4, append(append([]byte{0x10}, 1), make([]byte, 16)...))...) // one code, 0, for the end of block

	if progressive {
		out = append(out, segment(0xda, append(scan, 0, 0, 0))...)
		out = append(out, dcScan(b, n, false)...)
		for c := range n {
			out = append(out, segment(0xda, []byte{1, byte(c + 1), 0, 1, 63, 0})...)
			var w msbWriter
			for range len(b) * len(b[0]) {
				w.bits(0, 1)
			}
			out = append(out, w.done()...)
		}
	} else {
		out = append(out, segment(0xda, append(scan, 0, 63, 0))...)
		out = append(out, dcScan(b, n, true)...)
	}
	return append(out, 0xff, 0xd9)
}

// dcCodes is the DC table's code and its length for each size of difference,
// the table of ITU T.81 K.3.
var dcCodes = [9][2]uint32{{0b00, 2}, {0b010, 3}, {0b011, 3}, {0b100, 3}, {0b101, 3}, {0b110, 3}, {0b1110, 4}, {0b11110, 5}, {0b111110, 6}}

func dcScan(b blocks, n int, endOfBlock bool) []byte {
	return dcScanShifted(b, n, endOfBlock, 0)
}

// dcScanShifted is dcScan of each DC coefficient shifted right by al bits,
// the first scan of a DC sent in parts (ITU T.81 G.1.1.1.1).
func dcScanShifted(b blocks, n int, endOfBlock bool, al uint) []byte {
	var w msbWriter
	last := make([]int, n)
	for _, row := range b {
		for _, samples := range row {
			for c, s := range samples {
				dc := (int(s) - 128) >> al
				diff := dc - last[c]
				last[c] = dc
				size, v := 0, diff
				if v < 0 {
					v = -v
				}
				for ; v > 0; v >>= 1 {
					size++
				}
				w.bits(dcCodes[size][0], int(dcCodes[size][1]))
				if diff < 0 {
					diff += 1<<size - 1
				}
				w.bits(uint32(diff), size)
				if endOfBlock {
					w.bits(0, 1)
				}
			}
		}
	}
	return w.done()
}

// msbWriter packs bits as a JPEG scan does, first bit highest, with a zero
// byte after every 0xff.
type msbWriter struct {
	out []byte
	acc uint32
	n   int
}

func (w *msbWriter) bits(v uint32, n int) {
	for i := n - 1; i >= 0; i-- {
		w.acc = w.acc<<1 | v>>i&1
		if w.n++; w.n == 8 {
			w.out = append(w.out, byte(w.acc))
			if byte(w.acc) == 0xff {
				w.out = append(w.out, 0)
			}
			w.acc, w.n = 0, 0
		}
	}
}

// done pads the last byte with ones.
func (w *msbWriter) done() []byte {
	for w.n != 0 {
		w.bits(1, 1)
	}
	return w.out
}

// scansApart is b's three components in a scan each, as a sequential file
// may hold them, and with only the first of those scans when cut: libjpeg
// takes the end marker after it for a whole picture, its colour grey.
func scansApart(b blocks, cut bool) []byte {
	whole := flatJPEG(b, 3, 0, false)
	out := append([]byte(nil), whole[:bytes.Index(whole, []byte{0xff, 0xda})]...)
	for c := range 3 {
		if cut && c > 0 {
			break
		}
		one := make(blocks, len(b))
		for y, row := range b {
			for _, samples := range row {
				one[y] = append(one[y], []byte{samples[c]})
			}
		}
		out = append(out, segment(0xda, []byte{1, byte(c + 1), 0, 0, 63, 0})...)
		out = append(out, dcScan(one, 1, true)...)
	}
	return append(out, 0xff, 0xd9)
}

// withoutScans is a progressive jpg with only the scans before the
// numbered one, then its end.
func withoutScans(jpg []byte, from int) []byte {
	at := 0
	for range from + 1 {
		at += bytes.Index(jpg[at+1:], []byte{0xff, 0xda}) + 1
	}
	return append(append([]byte(nil), jpg[:at]...), 0xff, 0xd9)
}

// dcRefined is a progressive JPEG whose DC comes in two scans: all but its
// lowest bit, then a refinement scan with that bit of every block (ITU T.81
// G.1.2.1), then the AC scans. Lost, the refinement keeps its header and
// loses its data, as a file cut and joined again would: libjpeg reaches the
// next marker with blocks still to refine.
func dcRefined(b blocks, lost bool) []byte {
	whole := flatJPEG(b, 3, 0, true)
	first := bytes.Index(whole, []byte{0xff, 0xda})
	ac := first + 1 + bytes.Index(whole[first+1:], []byte{0xff, 0xda})
	scan := []byte{3, 1, 0, 2, 0, 3, 0}
	out := append([]byte(nil), whole[:first]...)
	out = append(out, segment(0xda, append(scan, 0, 0, 0x01))...) // Ah 0, Al 1
	out = append(out, dcScanShifted(b, 3, false, 1)...)
	out = append(out, segment(0xda, append(scan, 0, 0, 0x10))...) // Ah 1, Al 0
	if !lost {
		var w msbWriter
		for _, row := range b {
			for _, samples := range row {
				for _, s := range samples {
					w.bits(uint32(int(s)-128)&1, 1)
				}
			}
		}
		out = append(out, w.done()...)
	}
	return append(out, whole[ac:]...)
}

// withFrame is jpg with its frame marker replaced: 0xc9 says the scans are
// arithmetic-coded, 0xca progressive and arithmetic-coded. The scans are
// still Huffman-coded, so only a decoder that refuses the frame is right.
func withFrame(jpg []byte, marker byte) []byte {
	out := append([]byte(nil), jpg...)
	for _, sof := range []byte{0xc0, 0xc2} {
		if at := bytes.Index(out, []byte{0xff, sof}); at >= 0 && at < bytes.Index(out, []byte{0xff, 0xda}) {
			out[at+1] = marker
			return out
		}
	}
	panic("withFrame: no frame")
}

// dcUnrefined is dcRefined with no refinement scan at all: the DC's lowest
// bit of every block was never sent. libjpeg decodes it without a word,
// each colour a step off, so only the walk of the scans can refuse it.
func dcUnrefined(b blocks) []byte {
	whole := dcRefined(b, true)
	first := bytes.Index(whole, []byte{0xff, 0xda})
	refine := first + 1 + bytes.Index(whole[first+1:], []byte{0xff, 0xda})
	ac := refine + 1 + bytes.Index(whole[refine+1:], []byte{0xff, 0xda})
	return append(append([]byte(nil), whole[:refine]...), whole[ac:]...)
}

// scanAt is where jpg's scan numbered i (from 0) starts, or its end marker
// when it has fewer.
func scanAt(jpg []byte, i int) int {
	at := -1
	for range i + 1 {
		next := bytes.Index(jpg[at+1:], []byte{0xff, 0xda})
		if next < 0 {
			return bytes.LastIndex(jpg, []byte{0xff, 0xd9})
		}
		at += next + 1
	}
	return at
}

// dcSentTwice is progressive.jpg with a second first scan of the DC, at
// half precision, after the first: every block's difference zero, so every
// DC it sends is zero. libjpeg finds the scan's Ah as it expects, since a
// finished coefficient is at bit 0 as an unsent one is, and overwrites the
// picture with grey without a word.
func dcSentTwice(b blocks) []byte {
	whole := flatJPEG(b, 3, 0, true)
	ac := scanAt(whole, 1)
	grey := make(blocks, len(b))
	for y, row := range b {
		for range row {
			grey[y] = append(grey[y], []byte{128, 128, 128})
		}
	}
	out := append([]byte(nil), whole[:ac]...)
	out = append(out, segment(0xda, []byte{3, 1, 0, 2, 0, 3, 0, 0, 0, 0x01})...) // Ah 0, Al 1
	out = append(out, dcScanShifted(grey, 3, false, 1)...)
	return append(out, whole[ac:]...)
}

// acScan is the AC scan of component c of a flat picture: every block's
// coefficients zero, the end of block alone, at approximation a (Ah<<4|Al).
// A refinement of all-zero coefficients is the same bits (ITU T.81 G.1.2.3).
func acScan(b blocks, c int, a byte) []byte {
	out := segment(0xda, []byte{1, byte(c + 1), 0, 1, 63, a})
	var w msbWriter
	for range len(b) * len(b[0]) {
		w.bits(0, 1)
	}
	return append(out, w.done()...)
}

// acSentTwice is progressive.jpg with the first component's AC scan sent a
// second time, a first scan of coefficients already sent.
func acSentTwice(b blocks) []byte {
	whole := flatJPEG(b, 3, 0, true)
	end := bytes.LastIndex(whole, []byte{0xff, 0xd9})
	out := append([]byte(nil), whole[:end]...)
	out = append(out, acScan(b, 0, 0x00)...)
	return append(out, 0xff, 0xd9)
}

// acRefined is progressive.jpg with every AC coefficient sent in two parts:
// a first scan at Al 1, then a refinement at Ah 1, Al 0, the progression a
// photo's encoder writes.
func acRefined(b blocks) []byte {
	whole := flatJPEG(b, 3, 0, true)
	ac := scanAt(whole, 1)
	out := append([]byte(nil), whole[:ac]...)
	for _, a := range []byte{0x01, 0x10} {
		for c := range 3 {
			out = append(out, acScan(b, c, a)...)
		}
	}
	return append(out, 0xff, 0xd9)
}

// arithmeticSource is orient-1.jpg made arithmetic-coded, once, by
// libjpeg-turbo 3.1.3's jpegtran (-arithmetic -copy none): a real
// arithmetic-coded file (frame 0xc9, one scan), which this package cannot
// write.
//
//go:embed arithmetic-source.jpg
var arithmeticSource []byte

// arithmeticCutShort is jpg, an arithmetic-coded file, with its first
// scan's data cut to half and what follows kept, so the walk of the scans
// finds every component sent. libjpeg reaches the next marker early and, as
// arithmetic coding allows, decodes the rest as zeros without a word; only
// refusing the frame refuses it.
func arithmeticCutShort(jpg []byte) []byte {
	first := bytes.Index(jpg, []byte{0xff, 0xda})
	if first < 0 || !bytes.Contains(jpg[:first], []byte{0xff, 0xc9}) {
		panic("arithmeticCutShort: not an arithmetic-coded file")
	}
	data := first + 2 + (int(jpg[first+2])<<8 | int(jpg[first+3]))
	// The scan's data ends at the next marker that is not a stuffed byte or
	// a restart: here the end of the file.
	end := data
	for !(jpg[end] == 0xff && jpg[end+1] != 0 && (jpg[end+1] < 0xd0 || jpg[end+1] > 0xd7)) {
		end++
	}
	cut := bytes.TrimRight(jpg[:data+(end-data)/2], "\xff")
	return append(append([]byte(nil), cut...), jpg[end:]...)
}

// progressiveSource is orient-1.jpg made progressive, once, by libjpeg-turbo
// 3.1.3's jpegtran (-progressive -copy none): libjpeg's own default script,
// the DC at Al 1, the luma's AC split into bands 1-5 and 6-63 at Al 2 and
// refined twice, as most progressive JPEGs on the web are written. The
// walk must take it whole.
//
//go:embed progressive-source.jpg
var progressiveSource []byte
