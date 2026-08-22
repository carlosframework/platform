package vet

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// buildFixture compiles a trivial main package in t.TempDir(), with or
// without -ldflags="-s -w", and returns the resulting binary's path.
// Skips the test when no Go toolchain is on PATH (mirrors buildEchoapp in
// vet_test.go).
func buildFixture(t *testing.T, stripped bool) string {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go toolchain on PATH")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	if err := os.WriteFile(src, []byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatalf("write fixture source: %v", err)
	}
	out := filepath.Join(dir, "bin")
	args := []string{"build", "-o", out}
	if stripped {
		args = append(args, `-ldflags=-s -w`)
	}
	args = append(args, src)
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build (stripped=%v): %v\n%s", stripped, err, b)
	}
	return out
}

func TestDebugSectionBytes_UnstrippedReportsPositive(t *testing.T) {
	path := buildFixture(t, false)
	n, ok := DebugSectionBytes(path)
	if !ok {
		t.Fatalf("DebugSectionBytes(%s) ok = false, want true (valid ELF)", path)
	}
	if n <= 0 {
		t.Fatalf("DebugSectionBytes(%s) = %d bytes, want > 0 for an unstripped build", path, n)
	}
}

func TestDebugSectionBytes_StrippedReportsZero(t *testing.T) {
	path := buildFixture(t, true)
	n, ok := DebugSectionBytes(path)
	if !ok {
		t.Fatalf("DebugSectionBytes(%s) ok = false, want true (valid ELF)", path)
	}
	if n != 0 {
		t.Fatalf("DebugSectionBytes(%s) = %d bytes, want 0 for a -s -w build (gopclntab/buildinfo must not count)", path, n)
	}
}

func TestDebugSectionBytesFromData_MatchesPathEntryPoint(t *testing.T) {
	path := buildFixture(t, false)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	nPath, okPath := DebugSectionBytes(path)
	nData, okData := DebugSectionBytesFromData(data)
	if !okPath || !okData {
		t.Fatalf("ok mismatch: path=%v data=%v, want both true", okPath, okData)
	}
	if nPath != nData {
		t.Fatalf("byte-count mismatch between entry points: path=%d data=%d", nPath, nData)
	}
}

func TestDebugSectionBytes_NonELFIsSilent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "notelf")
	if err := os.WriteFile(path, []byte("this is definitely not an ELF binary, just plain text"), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	n, ok := DebugSectionBytes(path)
	if ok || n != 0 {
		t.Fatalf("DebugSectionBytes(non-ELF) = (%d, %v), want (0, false)", n, ok)
	}
}

func TestDebugSectionBytes_TruncatedIsSilent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "truncated")
	// ELF magic plus a partial header — not enough for elf.Open to parse.
	if err := os.WriteFile(path, []byte{0x7f, 'E', 'L', 'F', 2, 1, 1, 0}, 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	n, ok := DebugSectionBytes(path)
	if ok || n != 0 {
		t.Fatalf("DebugSectionBytes(truncated) = (%d, %v), want (0, false)", n, ok)
	}
}

func TestDebugSectionBytes_MissingFileIsSilent(t *testing.T) {
	n, ok := DebugSectionBytes(filepath.Join(t.TempDir(), "does-not-exist"))
	if ok || n != 0 {
		t.Fatalf("DebugSectionBytes(missing file) = (%d, %v), want (0, false)", n, ok)
	}
}

func TestDebugSectionBytesFromData_EmptyIsSilent(t *testing.T) {
	if n, ok := DebugSectionBytesFromData(nil); ok || n != 0 {
		t.Fatalf("DebugSectionBytesFromData(nil) = (%d, %v), want (0, false)", n, ok)
	}
	if n, ok := DebugSectionBytesFromData([]byte{}); ok || n != 0 {
		t.Fatalf("DebugSectionBytesFromData(empty) = (%d, %v), want (0, false)", n, ok)
	}
}

func TestDebugSectionBytesFromData_GarbageIsSilent(t *testing.T) {
	garbage := []byte("not an ELF file at all, just some random bytes padded out further")
	if n, ok := DebugSectionBytesFromData(garbage); ok || n != 0 {
		t.Fatalf("DebugSectionBytesFromData(garbage) = (%d, %v), want (0, false)", n, ok)
	}
}
