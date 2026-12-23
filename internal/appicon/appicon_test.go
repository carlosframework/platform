package appicon

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"math/rand/v2"
	"strings"
	"testing"
)

var red = color.NRGBA{0xe0, 0x20, 0x20, 0xff}

func fill(w, h int, c color.Color) *image.NRGBA {
	m := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			m.Set(x, y, c)
		}
	}
	return m
}

func pngOf(t *testing.T, m image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, m); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// read is Normalize's answer, decoded, with what every answer must be.
func read(t *testing.T, in []byte) image.Image {
	t.Helper()
	out, err := Normalize(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) > MaxOutput {
		t.Errorf("%d bytes, over %d", len(out), MaxOutput)
	}
	m, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	if b := m.Bounds(); b.Dx() != b.Dy() || b.Dx() > Side {
		t.Errorf("%v is not a square of at most %d", b, Side)
	}
	return m
}

func near(t *testing.T, m image.Image, x, y int, want color.NRGBA) {
	t.Helper()
	got := color.NRGBAModel.Convert(m.At(x, y)).(color.NRGBA)
	d := func(a, b uint8) int { return max(int(a)-int(b), int(b)-int(a)) }
	if d(got.A, want.A) > 6 || want.A != 0 && max(d(got.R, want.R), d(got.G, want.G), d(got.B, want.B)) > 6 {
		t.Errorf("pixel %d,%d is %v, want %v", x, y, got, want)
	}
}

func TestNormalizeReadsEachFormat(t *testing.T) {
	src := fill(200, 200, red)
	var j, g bytes.Buffer
	if err := jpeg.Encode(&j, src, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	if err := gif.Encode(&g, src, nil); err != nil {
		t.Fatal(err)
	}
	// A 1x1 lossless WebP, opaque.
	w, err := base64.StdEncoding.DecodeString("UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA==")
	if err != nil {
		t.Fatal(err)
	}
	for name, in := range map[string][]byte{"png": pngOf(t, src), "jpeg": j.Bytes(), "gif": g.Bytes()} {
		t.Run(name, func(t *testing.T) {
			m := read(t, in)
			if m.Bounds().Dx() != Side {
				t.Errorf("side %d, want %d", m.Bounds().Dx(), Side)
			}
			if name != "gif" { // its palette rounds the colour
				near(t, m, 48, 48, red)
			}
		})
	}
	t.Run("webp", func(t *testing.T) { read(t, w) })
}

func TestNormalizeKeepsTheShape(t *testing.T) {
	m := read(t, pngOf(t, fill(200, 100, red)))
	near(t, m, 48, 48, red)
	near(t, m, 48, 5, color.NRGBA{})
	near(t, m, 48, 90, color.NRGBA{})
	if got := read(t, pngOf(t, fill(16, 16, red))).Bounds().Dx(); got != 16 {
		t.Errorf("a 16 px icon came back at %d", got)
	}
	read(t, pngOf(t, fill(MaxSide, 1, red)))
}

func TestNormalizeFitsNoise(t *testing.T) {
	m := image.NewNRGBA(image.Rect(0, 0, 300, 300))
	r := rand.New(rand.NewPCG(1, 2))
	for i := range m.Pix {
		m.Pix[i] = byte(r.UintN(256))
	}
	read(t, pngOf(t, m))
}

// pngClaiming is a real PNG whose header claims another size.
func pngClaiming(t *testing.T, w, h uint32) []byte {
	b := pngOf(t, fill(1, 1, red))
	binary.BigEndian.PutUint32(b[16:], w)
	binary.BigEndian.PutUint32(b[20:], h)
	binary.BigEndian.PutUint32(b[29:], crc32.ChecksumIEEE(b[12:29]))
	return b
}

func TestNormalizeRefuses(t *testing.T) {
	var j bytes.Buffer
	if err := jpeg.Encode(&j, fill(8, 8, red), nil); err != nil {
		t.Fatal(err)
	}
	whole := pngOf(t, fill(64, 64, red))
	for name, c := range map[string]struct {
		in   []byte
		want error
	}{
		"nothing":             {nil, ErrUnreadable},
		"text":                {[]byte("hello"), ErrUnreadable},
		"a page":              {[]byte("<!doctype html><html></html>"), ErrUnreadable},
		"svg":                 {[]byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), ErrUnreadable},
		"cut short":           {whole[:len(whole)-30], ErrUnreadable},
		"over the file limit": {append(bytes.Clone(whole), make([]byte, MaxInput)...), ErrTooBig},
		"a pixel too wide":    {pngOf(t, fill(MaxSide+1, 1, red)), ErrTooWide},
		"claims to be vast":   {pngClaiming(t, 60000, 60000), ErrTooWide},
		"claims to be empty":  {pngClaiming(t, 0, 1), ErrUnreadable},
		"scan after scan":     {append(bytes.Clone(j.Bytes()), bytes.Repeat([]byte{0xff, 0xda}, maxScans)...), ErrUnreadable},
		"an empty ico":        {make([]byte, 22), ErrUnreadable},
	} {
		if _, err := Normalize(c.in); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
}

// ico wraps pictures in a directory, each entry's width taken from ws.
func ico(ws []int, pics ...[]byte) []byte {
	b := []byte{0, 0, 1, 0, byte(len(pics)), 0}
	off := icoHeader + icoEntry*len(pics)
	for i, p := range pics {
		e := make([]byte, icoEntry)
		e[0], e[1] = byte(ws[i]), byte(ws[i])
		binary.LittleEndian.PutUint32(e[8:], uint32(len(p)))
		binary.LittleEndian.PutUint32(e[12:], uint32(off))
		b, off = append(b, e...), off+len(p)
	}
	return append(b, bytes.Join(pics, nil)...)
}

// dib is a w by w bitmap of one colour at bits a pixel. The mask clears the
// top row.
func dib(w, bits int, a byte) []byte {
	b := make([]byte, dibHeader)
	binary.LittleEndian.PutUint32(b, dibHeader)
	binary.LittleEndian.PutUint32(b[4:], uint32(w))
	binary.LittleEndian.PutUint32(b[8:], uint32(w*2))
	binary.LittleEndian.PutUint16(b[14:], uint16(bits))
	if bits <= 8 {
		p := make([]byte, 4<<bits)
		copy(p[4:], []byte{red.B, red.G, red.R, 0})
		b = append(b, p...)
	}
	for range w {
		row := make([]byte, (w*bits+31)/32*4)
		for x := range w {
			switch bits {
			case 32:
				copy(row[x*4:], []byte{red.B, red.G, red.R, a})
			case 24:
				copy(row[x*3:], []byte{red.B, red.G, red.R})
			default:
				row[x*bits/8] |= 1 << (8 - bits - x*bits%8)
			}
		}
		b = append(b, row...)
	}
	for y := range w { // bottom up, so the last row is the top one
		row := make([]byte, (w+31)/32*4)
		if y == w-1 {
			for i := range row {
				row[i] = 0xff
			}
		}
		b = append(b, row...)
	}
	return b
}

func TestNormalizeSurvivesADecoderPanic(t *testing.T) {
	defer func(c []codec) { codecs = c }(codecs)
	codecs = []codec{{magic: prefix("boom"), config: func(io.Reader) (image.Config, error) { panic("decoder") }}}
	if out, err := Normalize([]byte("boom")); out != nil || !errors.Is(err, ErrUnreadable) {
		t.Errorf("%v, %v", out, err)
	}
}

func TestICO(t *testing.T) {
	blue := pngOf(t, fill(16, 16, color.NRGBA{0, 0, 0xff, 0xff}))
	t.Run("the widest wins", func(t *testing.T) {
		m := read(t, ico([]int{16, 48, 32}, blue, pngOf(t, fill(48, 48, red)), blue))
		if m.Bounds().Dx() != 48 {
			t.Errorf("side %d", m.Bounds().Dx())
		}
		near(t, m, 24, 24, red)
	})
	for _, bits := range []int{1, 4, 8, 24, 32} {
		m := read(t, ico([]int{32}, dib(32, bits, 0)))
		near(t, m, 16, 16, red)
		near(t, m, 16, 0, color.NRGBA{})
	}
	t.Run("alpha beats the mask", func(t *testing.T) {
		near(t, read(t, ico([]int{32}, dib(32, 32, 0xff))), 16, 0, red)
	})
	t.Run("no mask", func(t *testing.T) {
		d := dib(32, 24, 0)
		near(t, read(t, ico([]int{32}, d[:len(d)-4*32])), 16, 0, red)
	})
}

// A damaged file is refused or read, never a panic.
func TestDamagedFilesDoNotPanic(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	var j bytes.Buffer
	if err := jpeg.Encode(&j, fill(32, 32, red), nil); err != nil {
		t.Fatal(err)
	}
	for _, whole := range [][]byte{ico([]int{32}, dib(32, 8, 0)), ico([]int{32}, dib(32, 32, 9)), ico([]int{16}, pngOf(t, fill(16, 16, red))), j.Bytes()} {
		for range 400 {
			b := bytes.Clone(whole)
			for range 1 + r.IntN(4) {
				b[r.IntN(min(len(b), 90))] = byte(r.UintN(256))
			}
			_, _ = Normalize(b[:1+r.IntN(len(b))])
			_, _ = Normalize(b)
		}
	}
}

func TestIsSVG(t *testing.T) {
	for in, want := range map[string]bool{
		`<svg xmlns="http://www.w3.org/2000/svg"></svg>`:                                            true,
		"\ufeff<?xml version=\"1.0\" encoding=\"ISO-8859-1\"?>\n<!-- made by hand -->\n<svg></svg>": true,
		`<!DOCTYPE svg PUBLIC "-//W3C//DTD SVG 1.1//EN" "x.dtd"><svg:svg xmlns:svg="s"/>`:           true,
		`<!doctype html><html><body><svg></svg></body></html>`:                                      false,
		`<html><svg/></html>`: false,
		"\x89PNG\r\n":         false,
		"":                    false,
		"svg":                 false,
	} {
		if got := IsSVG([]byte(in)); got != want {
			t.Errorf("IsSVG(%q) = %v", in, got)
		}
	}
	if IsSVG([]byte("<svg>" + strings.Repeat(" ", MaxInput))) {
		t.Error("over the file limit")
	}
}
