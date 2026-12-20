// Command gen writes the image helper's corpus: small files of every shape
// the helper must survive, and MANIFEST.tsv with what the worker answers for
// each (edge image resize plan 2, Task 2).
//
//	go run ./internal/imagehelper/corpus/gen -out internal/imagehelper/testdata/corpus
//
// It uses the standard library alone and reads no clock and no randomness,
// so one Go release always writes the same bytes. Another release's encoders
// may not, so the committed files are the corpus and this is how they were
// made.
package main

import (
	"flag"
	"fmt"
	"image"
	"image/color"
	"log"
	"os"
	"path/filepath"
	"strings"
)

// file is one corpus file and the status the worker answers for it.
type file struct {
	name, want string
	body       []byte
}

const (
	resized     = "resized"
	passthrough = "passthrough"
	tooLarge    = "too-large"
	invalid     = "invalid"
)

func main() {
	out := flag.String("out", "", "directory to write the corpus to")
	flag.Parse()
	if *out == "" {
		log.Fatal("gen: say where with -out")
	}
	if err := write(*out, corpus()); err != nil {
		log.Fatal("gen: ", err)
	}
}

func write(dir string, files []file) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var manifest strings.Builder
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(dir, f.name), f.body, 0o644); err != nil {
			return err
		}
		fmt.Fprintf(&manifest, "%s\t%s\n", f.name, f.want)
	}
	return os.WriteFile(filepath.Join(dir, "MANIFEST.tsv"), []byte(manifest.String()), 0o644)
}

func corpus() []file {
	plain := jpegOf(quadrants(1))
	var files []file
	for o := 1; o <= 8; o++ {
		files = append(files, file{fmt.Sprintf("orient-%d.jpg", o), resized, withSegments(jpegOf(quadrants(o)), exif(o, false))})
	}
	files = append(files,
		file{"metadata.jpg", resized, withSegments(plain, exif(1, true), xmp(), iptc(), comment())},
		file{"display-p3.jpg", resized, withSegments(jpegOf(solid(p3Patch)), icc(displayP3()))},
		file{"cmyk.jpg", resized, flatJPEG(cmykBlocks(), 4, 0, false)},
		file{"cmyk-profile.jpg", resized, withSegments(flatJPEG(cmykBlocks(), 4, 0, false), icc(press()))},
		file{"ycck.jpg", resized, flatJPEG(ycckBlocks(), 4, 2, false)},
		file{"cmyk-blacks.jpg", resized, flatJPEG(blackBlocks(), 4, 0, false)},
		file{"largest-inks.jpg", resized, solidInks()},
		file{"progressive.jpg", resized, flatJPEG(ycbcrBlocks(), 3, 0, true)},
		file{"scans-apart.jpg", resized, scansApart(ycbcrBlocks(), false)},
		file{"no-colour-scans.jpg", invalid, scansApart(ycbcrBlocks(), true)},
		file{"progressive-no-colour-detail.jpg", invalid, withoutScans(flatJPEG(ycbcrBlocks(), 3, 0, true), 2)},
		file{"dc-refined.jpg", resized, dcRefined(ycbcrBlocks(), false)},
		file{"dc-refinement-lost.jpg", invalid, dcRefined(ycbcrBlocks(), true)},
		file{"dc-unrefined.jpg", invalid, dcUnrefined(ycbcrBlocks())},
		file{"arithmetic.jpg", invalid, withFrame(flatJPEG(ycbcrBlocks(), 3, 0, false), 0xc9)},
		file{"arithmetic-cut-short.jpg", invalid, arithmeticCutShort(arithmeticSource)},
		file{"dc-sent-twice.jpg", invalid, dcSentTwice(ycbcrBlocks())},
		file{"ac-sent-twice.jpg", invalid, acSentTwice(ycbcrBlocks())},
		file{"ac-refined.jpg", resized, acRefined(ycbcrBlocks())},
		file{"libjpeg-progressive.jpg", resized, progressiveSource},
		file{"truncated-header.jpg", invalid, plain[:40]},
		file{"truncated-scan.jpg", invalid, plain[:scanStart(plain)+(len(plain)-scanStart(plain))/2]},
		file{"early-end.jpg", invalid, cutScan(plain, []byte{0xff, 0xd9})},
		file{"early-second-scan.jpg", invalid, cutScan(plain, scan(plain))},
		file{"claims-65535.jpg", tooLarge, claimSize(plain, 65535, 65535)},

		file{"rgba.png", resized, pngOf(seeThrough())},
		file{"palette-trns.png", resized, pngOf(paletted())},
		file{"16-bit.png", resized, pngOf(deep())},
		file{"linear.png", resized, pngWith(pngOf(solid(color.RGBA{128, 128, 128, 255})), "IDAT", gama(1))},
		file{"display-p3-chrm.png", resized, pngWith(pngOf(solid(p3Patch)), "IDAT", gama(1/2.2), chrm(0.3127, 0.329, 0.68, 0.32, 0.265, 0.69, 0.15, 0.06))},
		file{"orient-6-after.png", resized, pngWith(pngOf(quadrants(6)), "IEND", pngChunk(nil, "eXIf", exif(6, false)[10:]))},
		file{"animated.png", passthrough, animatedPNG()},
		file{"display-p3-odd-cicp.png", resized, pngWith(pngOf(solid(p3Patch)), "IDAT", cicp(3, 13), iccp(displayP3()))},
		file{"same-srgb.png", resized, pngOf(samePicture(188, false))},
		file{"same-gamma-1.png", resized, pngWith(pngOf(samePicture(128, false)), "IDAT", gama(1))},
		file{"same-cicp-linear.png", resized, pngWith(pngOf(samePicture(128, false)), "IDAT", cicp(1, 8))},
		file{"same-gray-profile.png", resized, pngWith(pngOf(samePicture(128, true)), "IDAT", iccp(linearGray()))},
		file{"same-gray-cicp-linear.png", resized, pngWith(pngOf(samePicture(128, true)), "IDAT", cicp(1, 8))},
		file{"narrow-range.png", invalid, pngWith(pngOf(samePicture(128, false)), "IDAT", narrowCICP(1, 13))},
		file{"high-dynamic-range.png", invalid, pngWith(pngOf(samePicture(128, false)), "IDAT", cicp(9, 16))},
		file{"same-gray-gamma-1.png", resized, pngWith(pngOf(samePicture(128, true)), "IDAT", gama(1))},
		file{"same-gray-alpha-gamma-1.png", resized, pngWith(grayAlphaPNG(samePicture(128, true).(*image.Gray)), "IDAT", gama(1))},
		file{"tall-1000x10000.png", resized, grayPNG(1000, 10000)},
		file{"wide-10000x1000.png", resized, grayPNG(10000, 1000)},
		file{"side-20000.png", tooLarge, grayPNG(20000, 20000)},
		file{"42-megapixels.png", tooLarge, grayPNG(7000, 6000)},
		file{"bad-crc.png", invalid, breakCRC(pngOf(seeThrough()))},

		file{"lossless.webp", resized, webp(chunk("VP8L", vp8l(64, 64)))},
		file{"animated.webp", passthrough, animatedWebP()},
		file{"larger-than-its-canvas.webp", invalid, lyingWebP()},
		file{"chunk-past-the-end.webp", invalid, overlongWebP()},

		// The edge passes these through and never sends them.
		file{"animated.gif", invalid, animatedGIF()},
		file{"drawing.svg", invalid, []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="8" height="8"><rect width="8" height="8" fill="#c00"/></svg>` + "\n")},
		file{"empty.bin", invalid, nil},
		file{"noise.bin", invalid, noise(64)},
	)
	return files
}

// noise is n bytes that start no format: a fixed xorshift sequence.
func noise(n int) []byte {
	b, x := make([]byte, n), uint32(2463534242)
	for i := range b {
		x ^= x << 13
		x ^= x >> 17
		x ^= x << 5
		b[i] = byte(x)
	}
	return b
}
