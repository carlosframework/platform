package rootfsimage

import (
	"archive/tar"
	"encoding/binary"
	"errors"
	"strings"
	"testing"
)

// elfHeader is the 64 bytes of a little-endian ELF64 header with the given
// e_machine (offset 18).
func elfHeader(machine uint16) string {
	h := make([]byte, 64)
	copy(h, "\x7fELF")
	h[4], h[5], h[6] = 2, 1, 1               // 64-bit, little-endian, version 1
	binary.LittleEndian.PutUint16(h[16:], 2) // ET_EXEC
	binary.LittleEndian.PutUint16(h[18:], machine)
	return string(h)
}

const (
	emX8664   = 62
	emAArch64 = 183
	emARM     = 40
)

func archTree(t *testing.T, es ...tEntry) *Tree {
	t.Helper()
	tr := NewTree(t.TempDir())
	apply(t, tr, layerTar(t, es...))
	return tr
}

func TestCheckProgramsArch(t *testing.T) {
	ok := archTree(t,
		tEntry{name: "usr/bin/ruby", typ: tar.TypeReg, mode: 0o755, body: elfHeader(emAArch64)},
		tEntry{name: "usr/lib/libfoo.so", typ: tar.TypeReg, mode: 0o644, body: elfHeader(emX8664)}, // no exec bit
		tEntry{name: "app/run", typ: tar.TypeReg, mode: 0o755, body: "#!/bin/sh\nexec ruby app.rb\n"},
		tEntry{name: "app/tiny", typ: tar.TypeReg, mode: 0o755, body: "x"},
		tEntry{name: "app/empty", typ: tar.TypeReg, mode: 0o755},
		tEntry{name: "app/ruby", typ: tar.TypeSymlink, link: "/usr/bin/ruby"},
	)
	if err := CheckProgramsArch(ok); err != nil {
		t.Errorf("a clean tree: %v", err)
	}

	for _, c := range []struct {
		name     string
		body     string
		platform string
	}{
		{"x86-64 ELF", elfHeader(emX8664), "linux/amd64"},
		{"32-bit ARM ELF", elfHeader(emARM), "linux/arm"},
		{"Mach-O 64 (arm64)", "\xcf\xfa\xed\xfe\x0c\x00\x00\x01" + strings.Repeat("\x00", 24), "macOS"},
		{"Mach-O 64 (big-endian magic)", "\xfe\xed\xfa\xcf" + strings.Repeat("\x00", 28), "macOS"},
		{"Mach-O fat", "\xca\xfe\xba\xbe\x00\x00\x00\x02" + strings.Repeat("\x00", 24), "macOS"},
		{"Mach-O fat (swapped)", "\xbe\xba\xfe\xca\x02\x00\x00\x00" + strings.Repeat("\x00", 24), "macOS"},
	} {
		t.Run(c.name, func(t *testing.T) {
			tr := archTree(t, tEntry{name: "usr/bin/ruby", typ: tar.TypeReg, mode: 0o755, body: c.body})
			var pe ProgramArchError
			if err := CheckProgramsArch(tr); !errors.As(err, &pe) || pe != (ProgramArchError{"usr/bin/ruby", c.platform}) {
				t.Errorf("err = %v, want ProgramArchError{usr/bin/ruby, %s}", err, c.platform)
			}
		})
	}
}

func TestCheckProgramsArchLeavesJavaClassesAlone(t *testing.T) {
	// A Java class file starts with the same four bytes as a fat Mach-O; its
	// next four are a version, never a small architecture count.
	class := "\xca\xfe\xba\xbe\x00\x00\x00\x34" + strings.Repeat("\x00", 24)
	tr := archTree(t, tEntry{name: "app/Main.class", typ: tar.TypeReg, mode: 0o755, body: class})
	if err := CheckProgramsArch(tr); err != nil {
		t.Errorf("a Java class file: %v", err)
	}
}

func TestCheckProgramsArchNamesTheFirstInPathOrder(t *testing.T) {
	tr := archTree(t,
		tEntry{name: "usr/bin/b", typ: tar.TypeReg, mode: 0o755, body: elfHeader(emX8664)},
		tEntry{name: "app/a", typ: tar.TypeReg, mode: 0o755, body: "\xcf\xfa\xed\xfe" + strings.Repeat("\x00", 28)},
	)
	var pe ProgramArchError
	if err := CheckProgramsArch(tr); !errors.As(err, &pe) || pe != (ProgramArchError{"app/a", "macOS"}) {
		t.Errorf("err = %v, want ProgramArchError{app/a, macOS}", err)
	}
}

func TestProgramArchErrorSpeaksTheDeck(t *testing.T) {
	got := ProgramArchError{"usr/bin/ruby", "linux/amd64"}.Error()
	want := "usr/bin/ruby is a program built for linux/amd64, and boxes run linux/arm64. build the directory's programs for linux/arm64"
	if got != want {
		t.Errorf("%q\nwant %q", got, want)
	}
}
