package vet

import (
	"bytes"
	"debug/elf"
	"fmt"
	"strings"
)

// DebugSectionBytes opens path as an ELF binary and totals the bytes its
// DWARF debug sections and symbol table occupy — exactly the sections
// `go build -ldflags="-s -w"` removes. ok is false whenever path is not a
// binary debug/elf can parse (wrong magic, truncated, a Mach-O/PE from
// another platform, a missing file) or debug/elf returns any other error:
// never surfaced to the caller as an error, on purpose — this is a guess
// about someone else's build, and a false alarm is worse than silence.
func DebugSectionBytes(path string) (n int64, ok bool) {
	f, err := elf.Open(path)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	return sumDebugSections(f), true
}

// DebugSectionBytesFromData is DebugSectionBytes for a binary whose bytes
// are already in memory, so a caller holding a shipped artifact's bytes
// (ship's direct-bucket path, vet's manifest loop) never reads the file
// twice.
func DebugSectionBytesFromData(data []byte) (n int64, ok bool) {
	f, err := elf.NewFile(bytes.NewReader(data))
	if err != nil {
		return 0, false
	}
	defer f.Close()
	return sumDebugSections(f), true
}

// sumDebugSections totals the sections isDebugSection names. It never
// counts .gopclntab or .go.buildinfo — a Go binary carries both whether or
// not it was built with -s -w, so counting them would overstate every
// binary's saving and misreport an already-stripped build as unstripped.
func sumDebugSections(f *elf.File) int64 {
	var total int64
	for _, sec := range f.Sections {
		if isDebugSection(sec.Name) {
			total += int64(sec.Size)
		}
	}
	return total
}

// isDebugSection names the two groups -s/-w removes: DWARF debug info
// (.debug_* — .zdebug_* is the compressed spelling some toolchains emit)
// and the symbol table plus its string table (.symtab, .strtab).
func isDebugSection(name string) bool {
	if strings.HasPrefix(name, ".debug_") || strings.HasPrefix(name, ".zdebug_") {
		return true
	}
	return name == ".symtab" || name == ".strtab"
}

// DebugAdvisory renders the human-readable note for a target named name
// whose ELF binary carries n bytes of stripped-by -s/-w sections. The
// wording is owned here, once, so it reads identically wherever it fires —
// `carlos ship` (both direct and API mode) and `carlos vet`.
func DebugAdvisory(name string, n int64) string {
	return fmt.Sprintf("%s carries %s of debug sections — rebuilding with -ldflags=\"-s -w\" would cut the upload. Not an error.", name, humanMB(n))
}

func humanMB(n int64) string {
	return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
}
