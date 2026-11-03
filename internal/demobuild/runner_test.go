package demobuild

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func arm64ELF() []byte {
	b := make([]byte, 120)
	copy(b, "\x7fELF\x02\x01\x01")
	binary.LittleEndian.PutUint16(b[16:], 2)
	binary.LittleEndian.PutUint16(b[18:], 183)
	binary.LittleEndian.PutUint32(b[20:], 1)
	binary.LittleEndian.PutUint64(b[24:], 0x400000)
	binary.LittleEndian.PutUint64(b[32:], 64)
	binary.LittleEndian.PutUint16(b[52:], 64)
	binary.LittleEndian.PutUint16(b[54:], 56)
	binary.LittleEndian.PutUint16(b[56:], 1)
	binary.LittleEndian.PutUint32(b[64:], 1)
	binary.LittleEndian.PutUint32(b[68:], 5)
	binary.LittleEndian.PutUint64(b[80:], 0x400000)
	binary.LittleEndian.PutUint64(b[96:], uint64(len(b)))
	binary.LittleEndian.PutUint64(b[104:], uint64(len(b)))
	return b
}

func TestDemoBuildOutput(t *testing.T) {
	good := arm64ELF()
	if _, err := ValidateOutput(bytes.NewReader(good)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		b    []byte
	}{
		{"text", []byte("not an executable")},
		{"other-os", func() []byte { b := bytes.Clone(good); b[7] = 9; return b }()},
		{"oversized", make([]byte, BinaryMaxBytes+1)},
		{"amd64", func() []byte { b := bytes.Clone(good); binary.LittleEndian.PutUint16(b[18:], 62); return b }()},
		{"interpreter", func() []byte { b := bytes.Clone(good); binary.LittleEndian.PutUint32(b[64:], 3); return b }()},
		{"truncated-segment", good[:100]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ValidateOutput(bytes.NewReader(tc.b)); err == nil {
				t.Fatal("accepted invalid output")
			}
		})
	}
}

func TestDemoBuildLimits(t *testing.T) {
	if MemoryMax != 1073741824 || WorkMax != 536870912 || TasksMax != 128 || BuildStopSeconds != 5 {
		t.Fatal("resource contract changed")
	}
	for n := 1; n <= 4; n++ {
		s := SliceProperties(n)
		if s["MemoryMax"] != int64(n)*MemoryMax || s["TasksMax"] != int64(n)*TasksMax || s["CPUQuota"] != int64(n)*50 {
			t.Fatal(s)
		}
	}
}

func TestDemoOfflineBuild(t *testing.T) {
	env := strings.Join(BuildEnvironment(), "\n")
	for _, want := range []string{"CGO_ENABLED=0", "GOOS=linux", "GOARCH=arm64", "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off", "GOWORK=off", "GOENV=off", "GOFLAGS="} {
		if !strings.Contains("\n"+env+"\n", "\n"+want+"\n") {
			t.Error(want)
		}
	}
	if _, err := Run(context.Background(), "/caller/chosen/path", testLock(t)); err == nil {
		t.Fatal("accepted caller path")
	}
}

func TestDemoBuildCleanupSymlinkSource(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "src")); err != nil {
		t.Fatal(err)
	}
	src, _, err := ValidateSource(bytes.NewReader(archive(t, starter(t))), testLock(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := extractSource(dir, src); err == nil {
		t.Fatal("followed symlink source")
	}
	files, err := os.ReadDir(outside)
	if err != nil || len(files) != 0 {
		t.Fatalf("outside job modified: %v %v", files, err)
	}
}

func TestDemoBuildDiagnosticTruncation(t *testing.T) {
	for _, raw := range []string{strings.Repeat("main.go:1: failure\n", 51), "main.go:1: " + strings.Repeat("界", 10000), strings.Repeat("x", 65537)} {
		_, cut := TrimDiagnosticsWithStatus([]byte(raw))
		if !cut {
			t.Fatal("missing truncation signal")
		}
	}
	d, cut := TrimDiagnosticsWithStatus([]byte("main.go:1: undefined: item\n"))
	if cut || len(d) != 1 {
		t.Fatal(d, cut)
	}
}

func TestDemoBuildProbeSource(t *testing.T) {
	l := testLock(t)
	src, err := probeSource(l)
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := ValidateSource(bytes.NewReader(src.Archive), l)
	if err != nil || got.SHA256 != src.SHA256 || len(got.Files) != 3 {
		t.Fatal(got, err)
	}
}
