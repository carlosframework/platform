package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDeployArtifactPreflight(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "hello")
	if err := os.WriteFile(binary, []byte("artifact"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, kind, target string
		paths              []string
		ok                 bool
	}{
		{"binary", "binary", "linux-arm64", []string{binary}, true},
		{"site", "static", "", []string{dir}, true},
		{"missing", "binary", "linux-arm64", []string{filepath.Join(dir, "missing")}, false},
		{"directory binary", "binary", "linux-arm64", []string{dir}, false},
		{"file site", "static", "", []string{binary}, false},
		{"invalid target", "binary", "bad", []string{binary}, false},
		{"unknown kind", "other", "linux-arm64", []string{binary}, false},
		{"empty", "binary", "linux-arm64", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := deployArtifactPreflight(tc.paths, tc.kind, tc.target)
			if (err == nil) != tc.ok {
				t.Fatalf("got %v; want success %v", err, tc.ok)
			}
		})
	}
}

func TestDeployEnvFlagNeverFormatsValues(t *testing.T) {
	var f deployEnvFlag
	if err := f.Set("TOKEN=do-not-print"); err != nil {
		t.Fatal(err)
	}
	if f.String() != "" {
		t.Fatal("flag formatting exposes environment values")
	}
}
