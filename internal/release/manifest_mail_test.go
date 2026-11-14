package release

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestManifestMailField pins the additive mail declaration (platform mail
// submission, decision 10): "" and "submit" are valid, anything else is
// refused on ship and on every read, and a manifest without the key parses
// as "" and marshals byte-identically to before.
func TestManifestMailField(t *testing.T) {
	const sha = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	base := func(mail string) *Manifest {
		return &Manifest{Schema: 1, App: "km", Version: "v1", Kind: "binary", Mail: mail,
			Artifacts: map[string]Artifact{"linux-arm64": {File: "linux-arm64", SHA256: sha, Size: 1}}}
	}

	t.Run("validate", func(t *testing.T) {
		for _, ok := range []string{"", MailSubmit} {
			if err := validateManifest(base(ok)); err != nil {
				t.Errorf("mail %q refused: %v", ok, err)
			}
		}
		for _, bad := range []string{"smtp", "Submit", " submit", "submit,smtp"} {
			if err := validateManifest(base(bad)); err == nil {
				t.Errorf("mail %q accepted", bad)
			}
		}
	})

	t.Run("ship", func(t *testing.T) {
		s := NewDirStore(t.TempDir())
		ctx := context.Background()
		m := Manifest{App: "km", Version: "v2", Kind: "binary", Mail: "smtp",
			Artifacts: map[string]Artifact{"linux-arm64": {}}}
		if err := Ship(ctx, s, "bab", m, map[string][]byte{"linux-arm64": []byte("b")}); err == nil || !strings.Contains(err.Error(), "mail") {
			t.Fatalf("ship of mail=smtp: err = %v, want a mail refusal", err)
		}
		m.Mail = MailSubmit
		if err := Ship(ctx, s, "bab", m, map[string][]byte{"linux-arm64": []byte("b")}); err != nil {
			t.Fatalf("ship of mail=submit: %v", err)
		}
		got, err := GetManifest(ctx, s, "bab", "km", "v2")
		if err != nil {
			t.Fatalf("GetManifest: %v", err)
		}
		if got.Mail != MailSubmit {
			t.Fatalf("read back mail %q, want %q", got.Mail, MailSubmit)
		}
	})

	t.Run("read", func(t *testing.T) {
		// A bucket object and a staged sibling that carry a value this binary
		// does not know are refused on read, as an unknown capability is.
		dir := t.TempDir()
		s := NewDirStore(dir)
		ctx := context.Background()
		raw, err := json.Marshal(base("smtp"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Put(ctx, ManifestKey("bab", "km", "v1"), raw, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := GetManifest(ctx, s, "bab", "km", "v1"); err == nil || !strings.Contains(err.Error(), "mail") {
			t.Fatalf("GetManifest of mail=smtp: err = %v, want a mail refusal", err)
		}

		opt := t.TempDir()
		p := StagedManifestPath(opt, "bab", "v1", "km")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadStagedManifest(opt, "bab", "v1", "km"); err == nil || !strings.Contains(err.Error(), "mail") {
			t.Fatalf("ReadStagedManifest of mail=smtp: err = %v, want a mail refusal", err)
		}
		declared, err := json.Marshal(base(MailSubmit))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, declared, 0o644); err != nil {
			t.Fatal(err)
		}
		m, err := ReadStagedManifest(opt, "bab", "v1", "km")
		if err != nil || m == nil || m.Mail != MailSubmit {
			t.Fatalf("ReadStagedManifest of mail=submit = %+v, %v", m, err)
		}
	})

	t.Run("additive", func(t *testing.T) {
		old := []byte(`{"schema":1,"app":"km","version":"v1","kind":"binary","artifacts":{"linux-arm64":{"file":"linux-arm64","sha256":"` + sha + `","size":1}}}`)
		var m Manifest
		if err := json.Unmarshal(old, &m); err != nil {
			t.Fatalf("old manifest no longer parses: %v", err)
		}
		if m.Mail != "" {
			t.Fatalf("absent mail decoded as %q", m.Mail)
		}
		if err := validateManifest(&m); err != nil {
			t.Fatalf("old manifest refused: %v", err)
		}
		out, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(out, old) {
			t.Fatalf("an undeclared manifest no longer marshals byte-identically:\n got %s\nwant %s", out, old)
		}
	})
}
