package main

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/png"
)

func pngOf(m image.Image) []byte {
	var b bytes.Buffer
	if err := png.Encode(&b, m); err != nil {
		panic(err)
	}
	return b.Bytes()
}

// seeThrough fades from clear at the left to solid at the right.
func seeThrough() image.Image {
	m := image.NewNRGBA(image.Rect(0, 0, 128, 96))
	for y := range 96 {
		for x := range 128 {
			m.SetNRGBA(x, y, color.NRGBA{200, 40, 90, uint8(2 * x)})
		}
	}
	return m
}

// paletted is an icon of three colours on a clear background.
func paletted() image.Image {
	m := image.NewPaletted(image.Rect(0, 0, 96, 96), color.Palette{
		color.NRGBA{0, 0, 0, 0}, color.NRGBA{20, 120, 220, 255}, color.NRGBA{250, 200, 30, 255}, color.NRGBA{30, 30, 30, 255}})
	for y := 16; y < 80; y++ {
		for x := 16; x < 80; x++ {
			m.SetColorIndex(x, y, uint8(1+(x/22+y/22)%3))
		}
	}
	return m
}

// deep is a gradient of 16 bits a channel.
func deep() image.Image {
	m := image.NewNRGBA64(image.Rect(0, 0, 128, 96))
	for y := range 96 {
		for x := range 128 {
			m.SetNRGBA64(x, y, color.NRGBA64{uint16(x * 516), uint16(y * 689), 0x8123, 0xffff})
		}
	}
	return m
}

func pngChunk(b []byte, name string, body []byte) []byte {
	b = binary.BigEndian.AppendUint32(b, uint32(len(body)))
	at := len(b)
	b = append(append(b, name...), body...)
	return binary.BigEndian.AppendUint32(b, crc32.ChecksumIEEE(b[at:]))
}

// pngWith is b with more chunks, whole, before the first one of that name.
func pngWith(b []byte, before string, chunks ...[]byte) []byte {
	at := bytes.Index(b, []byte(before)) - 4
	return bytes.Join([][]byte{b[:at], bytes.Join(chunks, nil), b[at:]}, nil)
}

// gama and chrm are a PNG's own account of its colours, without a profile.
func gama(v float64) []byte {
	return pngChunk(nil, "gAMA", binary.BigEndian.AppendUint32(nil, uint32(v*100000+0.5)))
}

func chrm(vs ...float64) []byte {
	var b []byte
	for _, v := range vs {
		b = binary.BigEndian.AppendUint32(b, uint32(v*100000+0.5))
	}
	return pngChunk(nil, "cHRM", b)
}

// animatedPNG blinks: its second frame is the first one's picture again.
func animatedPNG() []byte {
	b := pngOf(solid(color.RGBA{200, 40, 90, 255}))
	be := binary.BigEndian
	frame := func(seq uint32) []byte {
		f := be.AppendUint32(nil, seq)
		f = be.AppendUint32(f, 96)
		f = be.AppendUint32(f, 96)
		return pngChunk(nil, "fcTL", append(f, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 10, 0, 0))
	}
	i := bytes.Index(b, []byte("IDAT"))
	data := b[i+4 : i+4+int(be.Uint32(b[i-4:]))]
	b = pngWith(b, "IEND", frame(1), pngChunk(nil, "fdAT", append([]byte{0, 0, 0, 2}, data...)))
	return pngWith(b, "IDAT", pngChunk(nil, "acTL", []byte{0, 0, 0, 2, 0, 0, 0, 0}), frame(0))
}

// samePicture is one picture for the colour guard: on the left a
// checkerboard of single black and white pixels, which looks mid grey, and
// on the right a patch of v, which is mid grey stored in the file's own
// encoding. Black and white are the same numbers in every encoding here.
func samePicture(v uint8, gray bool) image.Image {
	px := func(x, y int) uint8 {
		if x >= 48 {
			return v
		}
		return uint8((x + y) % 2 * 255)
	}
	if gray {
		m := image.NewGray(image.Rect(0, 0, 96, 96))
		for y := range 96 {
			for x := range 96 {
				m.SetGray(x, y, color.Gray{px(x, y)})
			}
		}
		return m
	}
	m := image.NewRGBA(image.Rect(0, 0, 96, 96))
	for y := range 96 {
		for x := range 96 {
			c := px(x, y)
			m.SetRGBA(x, y, color.RGBA{c, c, c, 255})
		}
	}
	return m
}

// iccp is a PNG's colour profile chunk.
func iccp(profile []byte) []byte {
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	if _, err := zw.Write(profile); err != nil {
		panic(err)
	}
	if err := zw.Close(); err != nil {
		panic(err)
	}
	return pngChunk(nil, "iCCP", append([]byte("icc\x00\x00"), z.Bytes()...))
}

// cicp names a PNG's colours by four numbers of ITU-T H.273: primaries,
// transfer, matrix and full range.
func cicp(primaries, transfer byte) []byte {
	return pngChunk(nil, "cICP", []byte{primaries, transfer, 0, 1})
}

// narrowCICP is cicp for samples in video's narrow range, black at 16.
func narrowCICP(primaries, transfer byte) []byte {
	return pngChunk(nil, "cICP", []byte{primaries, transfer, 0, 0})
}

// grayPNG is w by h pixels of 1 bit, in bands of 64 rows. It is written row
// by row, as the bombs are far larger decoded than on disk.
func grayPNG(w, h int) []byte {
	var z bytes.Buffer
	zw, err := zlib.NewWriterLevel(&z, zlib.BestCompression)
	if err != nil {
		panic(err)
	}
	rows := [2][]byte{make([]byte, 1+(w+7)/8), append([]byte{0}, bytes.Repeat([]byte{0xff}, (w+7)/8)...)}
	for y := range h {
		if _, err := zw.Write(rows[y/64%2]); err != nil {
			panic(err)
		}
	}
	if err := zw.Close(); err != nil {
		panic(err)
	}
	head := binary.BigEndian.AppendUint32(nil, uint32(w))
	head = binary.BigEndian.AppendUint32(head, uint32(h))
	b := pngChunk([]byte("\x89PNG\r\n\x1a\n"), "IHDR", append(head, 1, 0, 0, 0, 0))
	b = pngChunk(b, "IDAT", z.Bytes())
	return pngChunk(b, "IEND", nil)
}

// breakCRC changes the checksum of the first IDAT chunk.
func breakCRC(b []byte) []byte {
	b = append([]byte(nil), b...)
	i := bytes.Index(b, []byte("IDAT"))
	end := i + 4 + int(binary.BigEndian.Uint32(b[i-4:]))
	b[end] ^= 0xff
	return b
}

func animatedGIF() []byte {
	p := color.Palette{color.Black, color.White}
	g := &gif.GIF{Delay: []int{10, 10}}
	for i := range 2 {
		m := image.NewPaletted(image.Rect(0, 0, 16, 16), p)
		for j := range m.Pix {
			m.Pix[j] = uint8(i)
		}
		g.Image = append(g.Image, m)
	}
	var b bytes.Buffer
	if err := gif.EncodeAll(&b, g); err != nil {
		panic(err)
	}
	return b.Bytes()
}

// chunk is one RIFF chunk, padded to an even length.
func chunk(name string, body []byte) []byte {
	b := binary.LittleEndian.AppendUint32([]byte(name), uint32(len(body)))
	b = append(b, body...)
	if len(body)%2 != 0 {
		b = append(b, 0)
	}
	return b
}

func webp(chunks ...[]byte) []byte {
	return chunk("RIFF", append([]byte("WEBP"), bytes.Join(chunks, nil)...))
}

// vp8l is a lossless picture (RFC 9649) of w by h: stripes 8 pixels wide of
// two greens over one red and blue. Each prefix code has one symbol, which
// takes no bits, or for green two, which take one bit a pixel.
func vp8l(w, h int) []byte {
	var b lsbWriter
	b.bits(0x2f, 8)
	b.bits(uint32(w-1), 14)
	b.bits(uint32(h-1), 14)
	b.bits(0, 1+3) // no alpha, version 0
	b.bits(0, 3)   // no transform, no colour cache, one group of codes
	one := func(symbol uint32) { b.bits(1, 1); b.bits(0, 1); b.bits(1, 1); b.bits(symbol, 8) }
	b.bits(1, 1)
	b.bits(1, 1)
	b.bits(1, 1)
	b.bits(60, 8)
	b.bits(200, 8) // green
	one(180)       // red
	one(40)        // blue
	one(255)       // alpha
	one(0)         // distance, unused
	for range h {
		for x := range w {
			b.bits(uint32(x/8%2), 1)
		}
	}
	return b.done()
}

func animatedWebP() []byte {
	u24 := func(v int) []byte { return []byte{byte(v), byte(v >> 8), byte(v >> 16)} }
	const side = 32
	frame := bytes.Join([][]byte{u24(0), u24(0), u24(side - 1), u24(side - 1), u24(100), {0}, chunk("VP8L", vp8l(side, side))}, nil)
	return webp(
		chunk("VP8X", bytes.Join([][]byte{{0x02, 0, 0, 0}, u24(side - 1), u24(side - 1)}, nil)),
		chunk("ANIM", []byte{0, 0, 0, 0, 0, 0}),
		chunk("ANMF", frame), chunk("ANMF", frame))
}

// lyingWebP is a small canvas with a picture of the largest size there is, as
// far as its first bytes say.
func lyingWebP() []byte {
	vp8 := append([]byte{0x10, 0, 0, 0x9d, 0x01, 0x2a, 0xff, 0x3f, 0xff, 0x3f}, make([]byte, 64)...)
	return webp(chunk("VP8X", []byte{0, 0, 0, 0, 63, 0, 0, 63, 0, 0}), chunk("VP8 ", vp8))
}

// overlongWebP has a picture chunk that says it is longer than the file.
func overlongWebP() []byte {
	b := webp(chunk("VP8L", vp8l(64, 64)))
	binary.LittleEndian.PutUint32(b[16:], 1<<20)
	return b[:len(b)-100]
}

// lsbWriter packs bits as VP8L does, first bit lowest.
type lsbWriter struct {
	out []byte
	n   int
}

func (w *lsbWriter) bits(v uint32, n int) {
	for i := range n {
		if w.n%8 == 0 {
			w.out = append(w.out, 0)
		}
		w.out[len(w.out)-1] |= byte(v>>i&1) << (w.n % 8)
		w.n++
	}
}

func (w *lsbWriter) done() []byte { return w.out }

// grayAlphaPNG is m as grey with alpha, which the standard library's encoder
// does not write, every pixel opaque.
func grayAlphaPNG(m *image.Gray) []byte {
	w, h := m.Bounds().Dx(), m.Bounds().Dy()
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	for y := range h {
		row := []byte{0}
		for x := range w {
			row = append(row, m.GrayAt(x, y).Y, 255)
		}
		if _, err := zw.Write(row); err != nil {
			panic(err)
		}
	}
	if err := zw.Close(); err != nil {
		panic(err)
	}
	ihdr := binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, uint32(w)), uint32(h))
	b := pngChunk([]byte("\x89PNG\r\n\x1a\n"), "IHDR", append(ihdr, 8, 4, 0, 0, 0))
	b = pngChunk(b, "IDAT", z.Bytes())
	return pngChunk(b, "IEND", nil)
}
