// Package appicon turns an untrusted picture into the small PNG the console
// shows beside an app. The bytes that come in are never kept: a picture is
// measured, decoded, scaled down and written out again.
package appicon

import (
	"bytes"
	"encoding/xml"
	"errors"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"

	"golang.org/x/image/draw"
	"golang.org/x/image/webp"
)

const (
	// MaxInput is the largest file read, in bytes.
	MaxInput = 512 << 10
	// MaxSide is the largest width or height decoded.
	MaxSide = 2048
	// Side is the width and height of a stored icon, unless the picture is
	// smaller or does not fit MaxOutput.
	Side = 96
	// MaxOutput is the largest PNG handed back, in bytes.
	MaxOutput = 24 << 10
	// maxScans bounds a progressive JPEG's passes over the whole picture:
	// each costs a decode's worth of work for a few bytes of file. Encoders
	// write about ten.
	maxScans = 64
)

var (
	// ErrTooBig is a file over MaxInput.
	ErrTooBig = errors.New("appicon: file too big")
	// ErrTooWide is a picture over MaxSide either way.
	ErrTooWide = errors.New("appicon: picture too wide or tall")
	// ErrUnreadable is anything that is not a picture this package reads.
	ErrUnreadable = errors.New("appicon: not a picture this reads")
)

// Normalize reads a PNG, JPEG, GIF (its first frame), WebP or ICO and
// returns it as a square PNG of at most Side pixels and MaxOutput bytes. A
// picture that is not square is centred on a clear background, and a small
// one is not enlarged.
func Normalize(data []byte) (out []byte, err error) {
	// The decoders are other people's and the bytes are anyone's: a panic in
	// one is a picture that cannot be read, not the end of the process.
	defer func() {
		if recover() != nil {
			out, err = nil, ErrUnreadable
		}
	}()
	if len(data) > MaxInput {
		return nil, ErrTooBig
	}
	img, err := decode(data)
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	side := min(max(b.Dx(), b.Dy()), Side)
	for _, s := range []int{side, 72, 48} {
		if s > side {
			continue
		}
		out, err := encode(img, s)
		if err != nil {
			return nil, err
		}
		if len(out) <= MaxOutput {
			return out, nil
		}
	}
	return nil, ErrUnreadable // 48 px of raw RGBA is 9 KB, so never reached
}

// codec is one format: how to measure it and how to decode it.
type codec struct {
	magic  func([]byte) bool
	config func(io.Reader) (image.Config, error)
	decode func(io.Reader) (image.Image, error)
}

func prefix(s string) func([]byte) bool {
	return func(b []byte) bool { return bytes.HasPrefix(b, []byte(s)) }
}

// The codecs are named here rather than registered with package image, so
// nothing else linked into the program can widen what is accepted.
var codecs = []codec{
	{prefix("\x89PNG\r\n\x1a\n"), png.DecodeConfig, png.Decode},
	{prefix("\xff\xd8\xff"), jpeg.DecodeConfig, jpeg.Decode},
	{prefix("GIF8"), gif.DecodeConfig, gif.Decode},
	{func(b []byte) bool { return len(b) >= 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP" }, webp.DecodeConfig, webp.Decode},
}

func decode(data []byte) (image.Image, error) {
	if isICO(data) {
		return decodeICO(data)
	}
	return decodePlain(data)
}

// decodePlain decodes one of the codecs, measuring first: the size in the
// header is what bounds the memory a decode takes.
func decodePlain(data []byte) (image.Image, error) {
	for _, c := range codecs {
		if !c.magic(data) {
			continue
		}
		if bytes.Count(data, []byte{0xff, 0xda}) > maxScans && data[0] == 0xff {
			return nil, ErrUnreadable
		}
		cfg, err := c.config(bytes.NewReader(data))
		if err != nil {
			return nil, ErrUnreadable
		}
		if err := checkSize(cfg.Width, cfg.Height); err != nil {
			return nil, err
		}
		img, err := c.decode(bytes.NewReader(data))
		if err != nil {
			return nil, ErrUnreadable
		}
		// A GIF's first frame may be smaller than the size its header gave,
		// and no picture may decode to nothing.
		if err := checkSize(img.Bounds().Dx(), img.Bounds().Dy()); err != nil {
			return nil, err
		}
		return img, nil
	}
	return nil, ErrUnreadable
}

func checkSize(w, h int) error {
	switch {
	case w < 1 || h < 1:
		return ErrUnreadable
	case w > MaxSide || h > MaxSide:
		return ErrTooWide
	}
	return nil
}

// encode draws img centred on a clear square of side pixels.
func encode(img image.Image, side int) ([]byte, error) {
	b := img.Bounds()
	long := max(b.Dx(), b.Dy())
	w, h := max(1, b.Dx()*side/long), max(1, b.Dy()*side/long)
	x, y := (side-w)/2, (side-h)/2
	dst := image.NewNRGBA(image.Rect(0, 0, side, side))
	draw.CatmullRom.Scale(dst, image.Rect(x, y, x+w, y+h), img, b, draw.Src, nil)
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	if err := enc.Encode(&buf, dst); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// IsSVG reports whether data is an SVG document: its first element is svg.
// An HTML page with a drawing in it is not one.
func IsSVG(data []byte) bool {
	if len(data) > MaxInput {
		return false
	}
	d := xml.NewDecoder(bytes.NewReader(data))
	// Only the root element's name matters, so an encoding this cannot
	// convert is read as it is.
	d.CharsetReader = func(_ string, in io.Reader) (io.Reader, error) { return in, nil }
	for {
		t, err := d.Token()
		if err != nil {
			return false
		}
		if e, ok := t.(xml.StartElement); ok {
			return e.Name.Local == "svg"
		}
	}
}
