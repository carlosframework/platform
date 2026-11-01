//go:build !darwin

package fileacl

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExtendedElsewhereReportsNone(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if got, err := Extended(f); got || err != nil {
		t.Fatalf("Extended = %v, %v", got, err)
	}
}
