package release

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func jitBinaryManifest() *Manifest {
	return &Manifest{Schema: 1, App: "shop", Version: "0.1.0-1", Kind: "binary",
		Artifacts: map[string]Artifact{"linux-arm64": {File: "linux-arm64", SHA256: strings.Repeat("a", 64), Size: 1}}}
}

// TestValidateJITKinds: jit belongs to binary and rootfs releases, through
// validateManifest itself, and hibernate stays rootfs-only.
func TestValidateJITKinds(t *testing.T) {
	bin := jitBinaryManifest()
	bin.JIT = true
	if err := validateManifest(bin); err != nil {
		t.Errorf("binary with jit: %v", err)
	}
	rootfs := rootfsManifest()
	rootfs.JIT = true
	if err := validateManifest(rootfs); err != nil {
		t.Errorf("rootfs with jit: %v", err)
	}
	static := &Manifest{Schema: 1, App: "shop", Version: "0.1.0-1", Kind: "static", JIT: true,
		Artifacts: map[string]Artifact{"site.tar.gz": {File: "site.tar.gz", SHA256: strings.Repeat("a", 64), Size: 1}}}
	if err := validateManifest(static); !errors.Is(err, ErrJITKind) {
		t.Errorf("static with jit: err = %v, want ErrJITKind", err)
	}
	if err := ValidateJIT(&Manifest{Kind: "static"}); err != nil {
		t.Errorf("static without jit: %v", err)
	}
	hib := jitBinaryManifest()
	hib.Hibernate = true
	if err := validateManifest(hib); !errors.Is(err, ErrRootfsFieldsOnly) {
		t.Errorf("binary with hibernate: err = %v, want ErrRootfsFieldsOnly", err)
	}
}

// TestBinaryManifestJITAbsentMeansNo is a compatibility test, and passes
// before the change: a binary manifest without jit names no jit key, and
// the bytes of one written before the field parse as no jit.
func TestBinaryManifestJITAbsentMeansNo(t *testing.T) {
	raw, err := json.Marshal(jitBinaryManifest())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "jit") {
		t.Fatalf("a binary manifest without jit names it: %s", raw)
	}
	old := `{"schema":1,"app":"shop","version":"0.1.0-1","kind":"binary","artifacts":{"linux-arm64":{"file":"linux-arm64","sha256":"` + strings.Repeat("a", 64) + `","size":1}}}`
	var m Manifest
	if err := json.Unmarshal([]byte(old), &m); err != nil {
		t.Fatal(err)
	}
	if m.JIT {
		t.Fatal("an old binary manifest parses with jit")
	}
	if err := validateManifest(&m); err != nil {
		t.Fatalf("an old binary manifest refused: %v", err)
	}
}
