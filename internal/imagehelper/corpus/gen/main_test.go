package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const committed = "../../testdata/corpus"

// TestCorpusIsReproducible: the generator writes the same files each time, and
// the committed corpus has exactly its files and its manifest. The bytes are
// not compared with the committed ones, as another Go release's encoders may
// differ.
func TestCorpusIsReproducible(t *testing.T) {
	t.Parallel()
	files, again := corpus(), corpus()
	var manifest strings.Builder
	names := map[string]bool{"MANIFEST.tsv": true}
	for i, f := range files {
		if !bytes.Equal(f.body, again[i].body) {
			t.Errorf("%s: two runs differ", f.name)
		}
		if names[f.name] {
			t.Errorf("%s: listed twice", f.name)
		}
		names[f.name] = true
		manifest.WriteString(f.name + "\t" + f.want + "\n")
	}
	got, err := os.ReadFile(filepath.Join(committed, "MANIFEST.tsv"))
	if err != nil || string(got) != manifest.String() {
		t.Errorf("the committed manifest is not the generator's (%v): run the command in main.go", err)
	}
	entries, err := os.ReadDir(committed)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !names[e.Name()] {
			t.Errorf("%s: in the corpus and not in the generator", e.Name())
		}
		delete(names, e.Name())
	}
	for name := range names {
		t.Errorf("%s: not in the committed corpus", name)
	}
}

// TestCommittedCorpusIsWhole: no committed file is empty but empty.bin, so a
// file emptied by accident cannot pass every test without reaching the
// helper. Where this Go writes the stdlib's JPEGs and PNGs as the committed
// corpus was written, every committed file is the generator's byte for byte,
// so a damaged fixture is damaged only as the generator says. (Encoders
// change between Go releases: compress/flate did in 1.27.)
func TestCommittedCorpusIsWhole(t *testing.T) {
	t.Parallel()
	files := corpus()
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join(committed, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	same := true
	for _, sentinel := range []string{"orient-1.jpg", "rgba.png"} {
		f, ok := byName(files, sentinel)
		if !ok {
			t.Fatalf("the generator has no %s", sentinel)
		}
		same = same && bytes.Equal(read(sentinel), f.body)
	}
	for _, f := range files {
		got := read(f.name)
		if (len(got) == 0) != (f.name == "empty.bin") {
			t.Errorf("%s: %d bytes", f.name, len(got))
		}
		switch {
		case same || ownEncoded[f.name]:
			if !bytes.Equal(got, f.body) {
				t.Errorf("%s: the committed bytes are not the generator's: run the command in main.go", f.name)
			}
		case strings.HasSuffix(f.name, ".jpg"):
			// Another encoder's bytes, but the same damage: the same
			// segments and scans in the same order, ending as it did.
			if g, w := jpegShape(got), jpegShape(f.body); g != w {
				t.Errorf("%s: committed as %s, generated as %s: run the command in main.go", f.name, g, w)
			}
		}
	}
	if !same {
		t.Log("this Go's JPEG or PNG encoder differs from the one that wrote the corpus; only this package's own JPEGs compared byte for byte")
	}
}

// ownEncoded are the files this package writes without the standard
// library's encoders (flatJPEG and what is made from it), so they are the
// same bytes under every Go.
var ownEncoded = map[string]bool{
	"cmyk.jpg": true, "cmyk-profile.jpg": true, "largest-inks.jpg": true, "ycck.jpg": true, "cmyk-blacks.jpg": true, "progressive.jpg": true,
	"scans-apart.jpg": true, "no-colour-scans.jpg": true, "progressive-no-colour-detail.jpg": true,
	"dc-refined.jpg": true, "dc-refinement-lost.jpg": true, "dc-unrefined.jpg": true,
	"arithmetic.jpg": true, "arithmetic-cut-short.jpg": true,
	"dc-sent-twice.jpg": true, "ac-sent-twice.jpg": true, "ac-refined.jpg": true, "libjpeg-progressive.jpg": true,
}

// jpegShape is a JPEG's markers in order, each scan with its header, then
// how it ends: "eoi", or "cut" when the bytes stop first.
func jpegShape(b []byte) string {
	var out []string
	at := 2
	for at+4 <= len(b) && b[at] == 0xff {
		m := b[at+1]
		if m == 0xd9 {
			return strings.Join(append(out, "eoi"), " ")
		}
		end := at + 2 + (int(b[at+2])<<8 | int(b[at+3]))
		if end > len(b) {
			break
		}
		if m == 0xda {
			out = append(out, fmt.Sprintf("sos%x", b[at+4:end]))
			at = end
			for at+1 < len(b) && !(b[at] == 0xff && b[at+1] != 0 && (b[at+1] < 0xd0 || b[at+1] > 0xd7)) {
				at++
			}
			continue
		}
		out = append(out, fmt.Sprintf("%x", m))
		at = end
	}
	if at+2 <= len(b) && b[at] == 0xff && b[at+1] == 0xd9 {
		return strings.Join(append(out, "eoi"), " ")
	}
	return strings.Join(append(out, "cut"), " ")
}

// byName is the generator's file called name.
func byName(files []file, name string) (file, bool) {
	for _, f := range files {
		if f.name == name {
			return f, true
		}
	}
	return file{}, false
}

// TestJPEGShapeTellsTheDamageApart: the shape that stands in for the bytes
// under another Go tells each damaged file from the whole one it was made
// from, so a fixture replaced by the wrong damage fails.
func TestJPEGShapeTellsTheDamageApart(t *testing.T) {
	t.Parallel()
	files := corpus()
	shape := func(name string) string {
		f, ok := byName(files, name)
		if !ok {
			t.Fatalf("the generator has no %s", name)
		}
		return jpegShape(f.body)
	}
	whole := shape("orient-1.jpg")
	if !strings.HasSuffix(whole, " eoi") || strings.Count(whole, "sos") != 1 {
		t.Fatalf("orient-1.jpg has the shape %s", whole)
	}
	seen := map[string]string{"orient-1.jpg": whole}
	for _, name := range []string{"truncated-header.jpg", "truncated-scan.jpg", "early-end.jpg", "early-second-scan.jpg"} {
		s := shape(name)
		for other, o := range seen {
			if s == o {
				t.Errorf("%s and %s have one shape, %s", name, other, s)
			}
		}
		seen[name] = s
	}
}

// TestCommittedCutsAreHalfAScan: the committed files cut from the plain
// JPEG hold the first half of the very scan metadata.jpg holds whole, under
// whichever Go wrote them, so none can be swapped for a whole picture or a
// cut elsewhere and keep its shape.
func TestCommittedCutsAreHalfAScan(t *testing.T) {
	t.Parallel()
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join(committed, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	whole := firstScanData(read("metadata.jpg"))
	if len(whole) < 64 {
		t.Fatalf("metadata.jpg's scan is %d bytes", len(whole))
	}
	for _, name := range []string{"truncated-scan.jpg", "early-end.jpg", "early-second-scan.jpg"} {
		got := firstScanData(read(name))
		half := len(whole) / 2
		if !bytes.HasPrefix(whole, got) || len(got) < half-8 || len(got) > half+1 {
			t.Errorf("%s: its scan is %d bytes, not the first half of metadata.jpg's %d", name, len(got), len(whole))
		}
	}
}

// firstScanData is the entropy-coded bytes of b's first scan, to the next
// marker that is not a stuffed byte or a restart, or to the end.
func firstScanData(b []byte) []byte {
	at := bytes.Index(b, []byte{0xff, 0xda})
	if at < 0 || at+4 > len(b) {
		return nil
	}
	start := at + 2 + (int(b[at+2])<<8 | int(b[at+3]))
	end := start
	for end+1 < len(b) && !(b[end] == 0xff && b[end+1] != 0 && (b[end+1] < 0xd0 || b[end+1] > 0xd7)) {
		end++
	}
	if end+1 >= len(b) {
		end = len(b)
	}
	return b[start:end]
}
