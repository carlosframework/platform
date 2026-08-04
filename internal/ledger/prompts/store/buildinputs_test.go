package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestBuildInputsRoundTrip: the record a publish re-scans against survives a
// write and a read, schema and all, and an absent control file records as an
// empty path rather than as nothing at all.
func TestBuildInputsRoundTrip(t *testing.T) {
	st, _ := openTestStore(t, "contributor")

	if _, err := st.BuildInputs(); !os.IsNotExist(err) {
		t.Fatalf("BuildInputs on a fresh store = %v, want an os.IsNotExist error — a corpus that predates the record is a REBUILD, and only that shape lets a caller say so", err)
	}

	in := BuildInputs{
		Personal:  InputFile{},
		Terms:     InputFile{Path: "/repo/docs/ledgers/prompts-crownjewels.txt", SHA256: strings.Repeat("a", 64)},
		Sentinels: strings.Repeat("b", 64),
		Threshold: 3,
	}
	if err := st.SaveBuildInputs(in); err != nil {
		t.Fatalf("SaveBuildInputs: %v", err)
	}

	got, err := st.BuildInputs()
	if err != nil {
		t.Fatalf("BuildInputs: %v", err)
	}
	if got.Schema != buildInputsSchema {
		t.Errorf("schema = %d, want %d — SaveBuildInputs stamps it so a later binary can refuse rather than guess", got.Schema, buildInputsSchema)
	}
	in.Schema = buildInputsSchema
	if got != in {
		t.Errorf("BuildInputs = %+v, want %+v", got, in)
	}
	if got.Personal.Path != "" {
		t.Errorf("personal path = %q, want the empty recorded value", got.Personal.Path)
	}
}

// TestBuildInputsHoldsNoContent: this file sits beside a corpus directory that
// is uploaded wholesale, so it records where the control files were and what
// they hashed to, and never a single one of their strings.
func TestBuildInputsHoldsNoContent(t *testing.T) {
	st, _ := openTestStore(t, "contributor")
	if err := st.SaveBuildInputs(BuildInputs{
		Personal: InputFile{Path: "/home/ada/prompts-personal.txt", SHA256: strings.Repeat("c", 64)},
		Terms:    InputFile{Path: "/repo/terms.txt", SHA256: strings.Repeat("d", 64)},
	}); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(filepath.Join(st.slugDir(), "build-inputs.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"literals", "entries", "terms\":[", "personal\":["} {
		if strings.Contains(string(raw), key) {
			t.Fatalf("build-inputs.json carries %q — this file records paths and hashes, never content:\n%s", key, raw)
		}
	}
	fi, err := os.Stat(filepath.Join(st.slugDir(), "build-inputs.json"))
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != fileMode {
		t.Fatalf("build-inputs.json is mode %04o, want %04o", perm, fileMode)
	}
}
