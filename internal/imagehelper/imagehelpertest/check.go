package imagehelpertest

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/jpeg"
	"image/png"
	"testing"
)

// What the helper makes, read back: its picture, its size from its header,
// and anything it carries besides the picture.

// Decode reads a JPEG or PNG output.
func Decode(t testing.TB, mediaType string, body []byte) image.Image {
	t.Helper()
	read := map[string]func() (image.Image, error){
		"image/jpeg": func() (image.Image, error) { return jpeg.Decode(bytes.NewReader(body)) },
		"image/png":  func() (image.Image, error) { return png.Decode(bytes.NewReader(body)) },
	}[mediaType]
	if read == nil {
		t.Fatalf("type %q, want JPEG or PNG", mediaType)
	}
	m, err := read()
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// Size reads an output's width and height from its header.
func Size(t testing.TB, mediaType string, b []byte) (w, h int) {
	t.Helper()
	switch mediaType {
	case "image/webp":
		for i := 12; i+8 <= len(b); {
			n := int(binary.LittleEndian.Uint32(b[i+4:]))
			c := b[i+8:]
			switch string(b[i : i+4]) {
			case "VP8 ":
				return int(binary.LittleEndian.Uint16(c[6:])) & 0x3fff, int(binary.LittleEndian.Uint16(c[8:])) & 0x3fff
			case "VP8X":
				u24 := func(p []byte) int { return int(p[0]) | int(p[1])<<8 | int(p[2])<<16 }
				return u24(c[4:]) + 1, u24(c[7:]) + 1
			}
			i += 8 + n + n%2
		}
	case "image/avif":
		if i := bytes.Index(b, []byte("ispe")); i > 0 {
			return int(binary.BigEndian.Uint32(b[i+8:])), int(binary.BigEndian.Uint32(b[i+12:]))
		}
	default:
		m := Decode(t, mediaType, b).Bounds()
		return m.Dx(), m.Dy()
	}
	t.Fatalf("no size in a %s of %d bytes", mediaType, len(b))
	return 0, 0
}

// Metadata names what an output carries besides its picture.
func Metadata(mediaType string, b []byte) (found []string) {
	switch mediaType {
	case "image/jpeg":
		for i := 2; i+4 <= len(b) && b[i] == 0xff && b[i+1] != 0xda; i += 2 + int(binary.BigEndian.Uint16(b[i+2:])) {
			if m := b[i+1]; m > 0xe0 && m <= 0xef || m == 0xfe {
				found = append(found, string(b[i+4:min(len(b), i+16)]))
			}
		}
	case "image/png":
		for i := 8; i+8 <= len(b); i += 12 + int(binary.BigEndian.Uint32(b[i:])) {
			if c := string(b[i+4 : i+8]); c != "IHDR" && c != "IDAT" && c != "IEND" {
				found = append(found, c)
			}
		}
	case "image/webp":
		for i := 12; i+8 <= len(b); {
			n := int(binary.LittleEndian.Uint32(b[i+4:]))
			if c := string(b[i : i+4]); c != "VP8 " && c != "VP8L" && c != "VP8X" && c != "ALPH" {
				found = append(found, c)
			}
			i += 8 + n + n%2
		}
	}
	if mediaType == "image/avif" {
		found = avifMetadata(b)
	}
	for _, s := range []string{"Exif", "corpus", "adobe", "xmpmeta", "ICC_PROFILE"} {
		if bytes.Contains(b, []byte(s)) {
			found = append(found, s)
		}
	}
	return found
}

// avifMetadata names the items of an AVIF that are no picture, and the colour
// profiles among its properties. Four numbers that name the colour space
// (nclx) are no profile.
func avifMetadata(b []byte) (found []string) {
	for len(b) >= 8 {
		n := int(binary.BigEndian.Uint32(b))
		if n == 0 {
			n = len(b)
		}
		if n < 8 || n > len(b) {
			return append(found, "a box of no known length")
		}
		name, body := string(b[4:8]), b[8:n]
		b = b[n:]
		switch {
		case name == "meta":
			found = append(found, avifMetadata(body[4:])...)
		case name == "iprp" || name == "ipco":
			found = append(found, avifMetadata(body)...)
		case name == "iinf" && body[0] == 0:
			found = append(found, avifMetadata(body[6:])...)
		case name == "iinf":
			found = append(found, avifMetadata(body[8:])...)
		case name == "infe" && len(body) >= 12:
			if kind := string(body[8:12]); kind != "av01" {
				found = append(found, "an item "+kind)
			}
		case name == "colr" && len(body) >= 4:
			if kind := string(body[:4]); kind != "nclx" {
				found = append(found, "a profile "+kind)
			}
		case name == "udta" || name == "uuid":
			found = append(found, name)
		}
	}
	return found
}
