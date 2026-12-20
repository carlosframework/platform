package imagehelpertest

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"
)

// TestAVIFMetadataIsFound: Metadata sees what it is there to see.
func TestAVIFMetadataIsFound(t *testing.T) {
	t.Parallel()
	box := func(name string, parts ...[]byte) []byte {
		body := bytes.Join(parts, nil)
		return append(append(binary.BigEndian.AppendUint32(nil, uint32(len(body)+8)), name...), body...)
	}
	item := func(kind string) []byte { return box("infe", []byte{2, 0, 0, 0, 0, 1, 0, 0}, []byte(kind), []byte{0}) }
	file := func(kind, colour string) []byte {
		return bytes.Join([][]byte{box("ftyp", []byte("avif")), box("meta", make([]byte, 4),
			box("iinf", make([]byte, 4), []byte{0, 2}, item("av01"), item(kind)),
			box("iprp", box("ipco", box("colr", []byte(colour), make([]byte, 7)))))}, nil)
	}
	for _, tc := range []struct{ kind, colour, want string }{
		{"av01", "nclx", ""}, {"Exif", "nclx", "an item Exif"}, {"mime", "nclx", "an item mime"}, {"av01", "prof", "a profile prof"}, {"av01", "rICC", "a profile rICC"},
	} {
		if got := strings.Join(avifMetadata(file(tc.kind, tc.colour)), ", "); got != tc.want {
			t.Errorf("%s and %s: %q, want %q", tc.kind, tc.colour, got, tc.want)
		}
	}
}

func TestPinnedMismatch(t *testing.T) {
	pins := []Pinned{{"linux-amd64", "aa", "carlos-image-1.0.0"}, {"linux-arm64", "bb", "carlos-image-1.0.0"}}
	for _, c := range []struct {
		platform, sum, engine string
		dev, bad              bool
	}{
		{"linux-amd64", "aa", "carlos-image-1.0.0", false, false},
		{"linux-amd64", "aa", "carlos-image-0.9.0", false, true},    // compiled from another version than pinned
		{"linux-amd64", "cc", "carlos-image-1.0.0", false, true},    // not the published file
		{"linux-amd64", "bb", "carlos-image-1.0.0", false, true},    // the other platform's file
		{"linux-amd64", "cc", "carlos-image-1.1.0", true, false},    // a build of one's own, said so
		{"linux-amd64", "aa", "carlos-image-0.9.0", true, true},     // dev does not excuse the published file
		{"linux-riscv64", "cc", "carlos-image-0.9.0", false, false}, // no pin for the platform
	} {
		if why := PinnedMismatch(c.platform, c.sum, c.engine, pins, c.dev); (why != "") != c.bad {
			t.Errorf("%s %s naming %s, dev %v: %q", c.platform, c.sum, c.engine, c.dev, why)
		}
	}
}
