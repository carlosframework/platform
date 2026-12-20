package imagehelper

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"hash/crc32"
	"image/color"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/imagehelper/imagehelpertest"
)

// TestCorpusAnswersItsManifest: every shape of file gets the status the
// manifest gives it, and the worker outlives none of them.
func TestCorpusAnswersItsManifest(t *testing.T) {
	t.Parallel()
	for _, line := range strings.Split(strings.TrimSpace(string(corpusFile(t, "MANIFEST.tsv"))), "\n") {
		name, want, _ := strings.Cut(line, "\t")
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := corpusFile(t, name)
			if name == "empty.bin" { // the wire has no empty source
				if len(src) != 0 {
					t.Fatalf("empty.bin has %d bytes", len(src))
				}
				return
			}
			if len(src) == 0 {
				t.Fatal("an empty file: only empty.bin may be")
			}
			rep, body := transform(t, "w=80", "legacy", src)
			if rep.Status != want {
				t.Fatalf("%s, want %s", rep.Status, want)
			}
			if rep.Status != "resized" {
				return
			}
			if m := imagehelpertest.Decode(t, rep.Type, body); m.Bounds().Dx() > 80 {
				t.Errorf("%v wide, want at most 80", m.Bounds().Dx())
			}
		})
	}
}

func TestEveryResizedOutputIsMetadataFree(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"metadata.jpg", "display-p3.jpg", "cmyk-profile.jpg", "display-p3-chrm.png", "rgba.png", "lossless.webp"} {
		for _, class := range []string{"avif", "webp", "jpeg", "png", "legacy"} {
			t.Run(name+"/"+class, func(t *testing.T) {
				t.Parallel()
				src := corpusFile(t, name)
				rep, body := transform(t, "w=80", class, src)
				if rep.Status != "resized" {
					t.Fatal(rep.Status)
				}
				if found := imagehelpertest.Metadata(rep.Type, body); len(found) > 0 {
					t.Errorf("carries %q", found)
				}
			})
		}
	}
	if len(imagehelpertest.Metadata("image/jpeg", corpusFile(t, "metadata.jpg"))) < 4 {
		t.Error("the check misses a file's own metadata")
	}
}

func TestExplicitFormats(t *testing.T) {
	t.Parallel()
	for _, class := range []string{"avif", "webp", "jpeg", "png"} {
		rep, body := transform(t, "w=100,h=100,fit=cover,q=60,f="+class, class, corpusFile(t, "orient-1.jpg"))
		if rep.Status != "resized" || rep.Type != "image/"+class {
			t.Errorf("%s: %+v", class, rep)
			continue
		}
		if w, h := imagehelpertest.Size(t, rep.Type, body); w != 96 || h != 96 { // the source is 96 high
			t.Errorf("%s: %d by %d, want 96 by 96", class, w, h)
		}
	}
}

func TestEveryOrientation(t *testing.T) {
	t.Parallel()
	names := []string{"orient-6-after.png"} // it says so after its picture
	for o := '1'; o <= '8'; o++ {
		names = append(names, "orient-"+string(o)+".jpg")
	}
	for _, name := range names {
		rep, body := transform(t, "w=80", "png", corpusFile(t, name))
		m := imagehelpertest.Decode(t, rep.Type, body)
		if b := m.Bounds(); b.Dx() != 80 || b.Dy() != 48 {
			t.Errorf("%s: %v, want 80 by 48", name, b)
		}
		imagehelpertest.WantUpright(t, m)
	}
}

// Review Focus 5: the crop is of the upright picture.
func TestOrientationAppliesBeforeCover(t *testing.T) {
	t.Parallel()
	rep, body := transform(t, "w=120,h=40,fit=cover", "png", corpusFile(t, "orient-6.jpg"))
	m := imagehelpertest.Decode(t, rep.Type, body)
	if b := m.Bounds(); b.Dx() != 120 || b.Dy() != 40 {
		t.Fatalf("%v, want 120 by 40", b)
	}
	imagehelpertest.WantUpright(t, m)
}

func TestSizes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, options string
		w, h          int
	}{
		{"orient-1.jpg", "w=400", 160, 96}, // never larger than the source
		{"orient-1.jpg", "w=80,h=80", 80, 48},
		{"orient-6.jpg", "h=48", 80, 48},
		{"orient-1.jpg", "w=40,h=80,fit=cover", 40, 80},
		{"orient-1.jpg", "w=400,h=200,fit=cover", 160, 80}, // the box shrinks in shape
		{"tall-1000x10000.png", "w=800", 410, 4096},        // the open side stops at 4096
		{"wide-10000x1000.png", "h=800", 4096, 410},
	} {
		rep, body := transform(t, tc.options, "webp", corpusFile(t, tc.name))
		if rep.Status != "resized" {
			t.Errorf("%s %s: %s", tc.name, tc.options, rep.Status)
			continue
		}
		if w, h := imagehelpertest.Size(t, rep.Type, body); w != tc.w || h != tc.h {
			t.Errorf("%s %s: %d by %d, want %d by %d", tc.name, tc.options, w, h, tc.w, tc.h)
		}
	}
}

// Review Focus 1: inks keep the colours a person sees in the source, and are
// never inverted. An untagged file shows as browsers show one, the light each
// ink leaves; a tagged one as its profile says, here as LittleCMS reads it. That
// profile has two points an ink, so readers differ over the mixes between.
func TestCMYKJpegKeepsItsColours(t *testing.T) {
	t.Parallel()
	untagged := [8]color.NRGBA{{0, 255, 255, 255}, {255, 0, 255, 255}, {255, 255, 0, 255}, {255, 255, 255, 255}, {235, 69, 51, 255}, {53, 130, 245, 255}, {84, 225, 49, 255}, {127, 127, 127, 255}}
	press := [8]color.NRGBA{{0, 151, 213, 255}, {213, 15, 121, 255}, {249, 226, 0, 255}, {255, 255, 255, 255}, {215, 107, 79, 255}, {75, 115, 171, 255}, {93, 158, 94, 255}, {138, 138, 138, 255}}
	for name, want := range map[string][8]color.NRGBA{"cmyk.jpg": untagged, "ycck.jpg": untagged, "cmyk-profile.jpg": press} {
		tolerance := 4.0
		if want == press {
			tolerance = 16
		}
		rep, body := transform(t, "w=192", "png", corpusFile(t, name))
		m := imagehelpertest.Decode(t, rep.Type, body)
		for i, c := range want {
			if x, y := 24+48*(i%4), 24+48*(i/4); !imagehelpertest.Near(m, x, y, c, tolerance) {
				t.Errorf("%s: ink %d is %v, want %v", name, i, m.At(x, y), c)
			}
		}
	}
}

// Two kinds of black beside each other stay black when they are averaged.
func TestInksAreMixedAsColours(t *testing.T) {
	t.Parallel()
	rep, body := transform(t, "w=50", "png", corpusFile(t, "cmyk-blacks.jpg"))
	m := imagehelpertest.Decode(t, rep.Type, body)
	for x := range 50 {
		if !imagehelpertest.Near(m, x, 20, color.NRGBA{0, 0, 0, 255}, 2) {
			t.Fatalf("%d across is %v, want black", x, m.At(x, 20))
		}
	}
}

// Review Focus 2: the patch is (230, 120, 40) in Display P3, which is
// (248, 112, 0) in sRGB.
func TestDisplayP3ConvertsToSRGB(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"display-p3.jpg", "display-p3-chrm.png", "display-p3-odd-cicp.png"} {
		rep, body := transform(t, "w=48", "png", corpusFile(t, name))
		if m := imagehelpertest.Decode(t, rep.Type, body); !imagehelpertest.Near(m, 24, 24, color.NRGBA{248, 112, 0, 255}, 8) {
			t.Errorf("%s: the patch is %v", name, m.At(24, 24))
		}
	}
}

// TestOneColourStep is the colour guard (plan 2, Paul's ruling of
// 2026-12-15): every picture becomes sRGB at full size before it is resized,
// so one picture in several encodings gives one small copy. The checkerboard
// mixes to the same grey only if it is mixed after the conversion.
func TestOneColourStep(t *testing.T) {
	t.Parallel()
	_, body := transform(t, "w=48", "png", corpusFile(t, "same-srgb.png"))
	want := imagehelpertest.Decode(t, "image/png", body)
	for _, name := range []string{"same-gamma-1.png", "same-cicp-linear.png", "same-gray-profile.png", "same-gray-cicp-linear.png", "same-gray-gamma-1.png", "same-gray-alpha-gamma-1.png"} {
		rep, body := transform(t, "w=48", "png", corpusFile(t, name))
		got := imagehelpertest.Decode(t, rep.Type, body)
		for y := range 48 {
			for x := range 48 {
				if !imagehelpertest.Near(got, x, y, color.NRGBAModel.Convert(want.At(x, y)).(color.NRGBA), 3) {
					t.Fatalf("%s: at %d, %d %v, want %v as from sRGB", name, x, y, got.At(x, y), want.At(x, y))
				}
			}
		}
	}
}

// Half the light is 188 in sRGB.
func TestPNGGammaIsApplied(t *testing.T) {
	t.Parallel()
	rep, body := transform(t, "w=48", "png", corpusFile(t, "linear.png"))
	if m := imagehelpertest.Decode(t, rep.Type, body); !imagehelpertest.Near(m, 24, 24, color.NRGBA{188, 188, 188, 255}, 2) {
		t.Errorf("the patch is %v", m.At(24, 24))
	}
}

// Review Focus 4, and which of its two formats legacy picks.
func TestLegacyKeepsTransparency(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{"palette-trns.png": "image/png", "rgba.png": "image/png", "16-bit.png": "image/jpeg", "orient-1.jpg": "image/jpeg"} {
		rep, body := transform(t, "w=48", "legacy", corpusFile(t, name))
		if rep.Type != want {
			t.Errorf("%s: %q, want %q", name, rep.Type, want)
		} else if name == "palette-trns.png" {
			if _, _, _, a := imagehelpertest.Decode(t, rep.Type, body).At(1, 1).RGBA(); a != 0 {
				t.Errorf("%s: the clear corner has alpha %d", name, a)
			}
		}
	}
}

func TestJpegFromTransparentIsFlattenedOnWhite(t *testing.T) {
	t.Parallel()
	rep, body := transform(t, "w=128,f=jpeg", "jpeg", corpusFile(t, "rgba.png"))
	m := imagehelpertest.Decode(t, rep.Type, body)
	if !imagehelpertest.Near(m, 1, 48, color.NRGBA{254, 253, 253, 255}, 8) || !imagehelpertest.Near(m, 126, 48, color.NRGBA{200, 41, 91, 255}, 12) {
		t.Errorf("clear end %v, solid end %v", m.At(1, 48), m.At(126, 48))
	}
}

func TestSixteenBitPNG(t *testing.T) {
	t.Parallel()
	rep, body := transform(t, "w=128", "png", corpusFile(t, "16-bit.png"))
	if m := imagehelpertest.Decode(t, rep.Type, body); !imagehelpertest.Near(m, 64, 48, color.NRGBA{129, 129, 129, 255}, 3) {
		t.Errorf("the middle is %v", m.At(64, 48))
	}
}

// Review Focus 3, for the formats the corpus has no such file of: a picture
// cut short anywhere, in a file that is otherwise whole, is refused.
func TestCutPicturesAreRefused(t *testing.T) {
	t.Parallel()
	_, lossy := transform(t, "w=160", "webp", corpusFile(t, "orient-1.jpg"))
	_, clear := transform(t, "w=128", "webp", corpusFile(t, "rgba.png"))
	for name, src := range map[string][]byte{"lossy": lossy, "with alpha": clear, "lossless": corpusFile(t, "lossless.webp")} {
		at := bytes.LastIndex(src, []byte("VP8"))
		n := int(binary.LittleEndian.Uint32(src[at+4:]))
		for _, part := range []int{2, 3, 5} {
			keep := n * (part - 1) / part &^ 1
			cut := append([]byte(nil), src[:at+8+keep]...)
			binary.LittleEndian.PutUint32(cut[4:], uint32(len(cut)-8))
			binary.LittleEndian.PutUint32(cut[at+4:], uint32(keep))
			if rep, _ := transform(t, "w=80", "png", cut); rep.Status != "invalid" {
				t.Errorf("WebP %s, %d of %d bytes: %s", name, keep, n, rep.Status)
			}
		}
	}
	src := corpusFile(t, "16-bit.png")
	at := bytes.Index(src, []byte("IDAT"))
	n := int(binary.BigEndian.Uint32(src[at-4:]))
	chunk := func(name string, body []byte) []byte {
		b := append(binary.BigEndian.AppendUint32(nil, uint32(len(body))), name...)
		b = append(b, body...)
		return binary.BigEndian.AppendUint32(b, crc32.ChecksumIEEE(b[4:]))
	}
	cut := bytes.Join([][]byte{src[:at-4], chunk("IDAT", src[at+4:at+4+n/2]), chunk("IEND", nil)}, nil)
	if rep, _ := transform(t, "w=80", "png", cut); rep.Status != "invalid" {
		t.Errorf("PNG: %s", rep.Status)
	}
}

// The same source and options give the same bytes, so the ETag holds.
func TestOutputIsDeterministic(t *testing.T) {
	t.Parallel()
	for _, class := range []string{"avif", "webp", "jpeg", "png"} {
		// Two refusals would be equal too, both empty: each run must be a
		// picture of the class asked for.
		var bodies [2][]byte
		for i := range bodies {
			rep, body := transform(t, "w=100", class, corpusFile(t, "rgba.png"))
			if rep.Status != "resized" || rep.Type != "image/"+class || len(body) == 0 {
				t.Fatalf("%s: %s %s with %d bytes", class, rep.Status, rep.Type, len(body))
			}
			bodies[i] = body
		}
		if !bytes.Equal(bodies[0], bodies[1]) {
			t.Errorf("%s: two runs differ", class)
		}
	}
}

// bigPNG is w by h of 16-bit RGBA, clear black: the most memory a PNG of its
// size can take, and little on the wire.
func bigPNG(w, h int) []byte {
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	row := make([]byte, 1+8*w)
	for range h {
		_, _ = zw.Write(row)
	}
	_ = zw.Close()
	b := []byte("\x89PNG\r\n\x1a\n")
	chunk := func(name string, body []byte) {
		b = binary.BigEndian.AppendUint32(b, uint32(len(body)))
		at := len(b)
		b = append(append(b, name...), body...)
		b = binary.BigEndian.AppendUint32(b, crc32.ChecksumIEEE(b[at:]))
	}
	head := binary.BigEndian.AppendUint32(nil, uint32(w))
	head = binary.BigEndian.AppendUint32(head, uint32(h))
	chunk("IHDR", append(head, 16, 6, 0, 0, 0))
	chunk("IDAT", z.Bytes())
	chunk("IEND", nil)
	return b
}
