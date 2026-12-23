package appicon

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
)

// An ICO is a directory of pictures. Each is a whole PNG, or a bitmap with no
// file header whose stated height is doubled to cover a one-bit mask that
// follows the colours.

const (
	icoHeader = 6
	icoEntry  = 16
	dibHeader = 40
	// maxEntries is how many pictures a directory is read for. Icons in use
	// hold ten or fewer.
	maxEntries = 32
)

func isICO(b []byte) bool {
	return len(b) >= icoHeader+icoEntry && b[0] == 0 && b[1] == 0 && b[2] == 1 && b[3] == 0
}

// decodeICO decodes the widest picture in the directory, the deepest in
// colour when two are as wide.
func decodeICO(b []byte) (image.Image, error) {
	n := min(int(binary.LittleEndian.Uint16(b[4:])), maxEntries)
	var best []byte
	var bestW, bestDepth int
	for i := range n {
		at := icoHeader + i*icoEntry
		if at+icoEntry > len(b) {
			break
		}
		e := b[at : at+icoEntry]
		w, depth := int(e[0]), int(binary.LittleEndian.Uint16(e[6:]))
		if w == 0 {
			w = 256
		}
		size, off := uint64(binary.LittleEndian.Uint32(e[8:])), uint64(binary.LittleEndian.Uint32(e[12:]))
		if size == 0 || off+size > uint64(len(b)) {
			continue
		}
		if w > bestW || w == bestW && depth > bestDepth {
			best, bestW, bestDepth = b[off:off+size], w, depth
		}
	}
	if best == nil {
		return nil, ErrUnreadable
	}
	if bytes.HasPrefix(best, []byte("\x89PNG")) {
		return decodePlain(best)
	}
	return decodeDIB(best)
}

// decodeDIB decodes an icon's bitmap: 1, 4 or 8 bits a pixel with a palette,
// 24, or 32 with alpha. Rows run bottom up, each padded to four bytes.
func decodeDIB(b []byte) (image.Image, error) {
	if len(b) < dibHeader || binary.LittleEndian.Uint32(b) != dibHeader {
		return nil, ErrUnreadable
	}
	w, h2 := int(int32(binary.LittleEndian.Uint32(b[4:]))), int(int32(binary.LittleEndian.Uint32(b[8:])))
	bits, compression := int(binary.LittleEndian.Uint16(b[14:])), binary.LittleEndian.Uint32(b[16:])
	h := h2 / 2
	if err := checkSize(w, h); err != nil {
		return nil, err
	}
	if compression != 0 {
		return nil, ErrUnreadable
	}
	rest := b[dibHeader:]
	var palette []byte
	switch bits {
	case 1, 4, 8:
		n := int(binary.LittleEndian.Uint32(b[32:]))
		if n <= 0 || n > 1<<bits {
			n = 1 << bits
		}
		if len(rest) < n*4 {
			return nil, ErrUnreadable
		}
		palette, rest = rest[:n*4], rest[n*4:]
	case 24, 32:
	default:
		return nil, ErrUnreadable
	}
	stride, maskStride := (w*bits+31)/32*4, (w+31)/32*4
	if len(rest) < stride*h {
		return nil, ErrUnreadable
	}
	// Some writers leave the mask off; the picture is then all there.
	pixels, mask := rest[:stride*h], rest[stride*h:]
	if len(mask) < maskStride*h {
		mask = nil
	}

	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	alpha := false // a 32-bit icon with no alpha at all is an old one that uses the mask
	for y := range h {
		row := pixels[(h-1-y)*stride:]
		for x := range w {
			var c color.NRGBA
			switch bits {
			case 32:
				c = color.NRGBA{row[x*4+2], row[x*4+1], row[x*4], row[x*4+3]}
				alpha = alpha || c.A != 0
			case 24:
				c = color.NRGBA{row[x*3+2], row[x*3+1], row[x*3], 0xff}
			default:
				i := int(row[x*bits/8]>>(8-bits-x*bits%8)) & (1<<bits - 1)
				if i*4+4 > len(palette) {
					return nil, ErrUnreadable
				}
				c = color.NRGBA{palette[i*4+2], palette[i*4+1], palette[i*4], 0xff}
			}
			img.SetNRGBA(x, y, c)
		}
	}
	if alpha {
		return img, nil
	}
	for y := range h {
		for x := range w {
			clear := mask != nil && mask[(h-1-y)*maskStride+x/8]>>(7-x%8)&1 == 1
			c := img.NRGBAAt(x, y)
			c.A = 0xff
			if clear {
				c = color.NRGBA{}
			}
			img.SetNRGBA(x, y, c)
		}
	}
	return img, nil
}
