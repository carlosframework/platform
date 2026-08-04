package prompts

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/ledger/prompts/control"
	"github.com/carlosframework/platform/internal/ledger/prompts/redact"
)

// loadFixture builds a corpus with all three dispositions in it — one ordinary
// session, one tombstone and one omitted — so the aggregate the publish
// derives is exercised over every arithmetic the build does.
func loadFixture(t *testing.T) (*BuildResult, *Corpus) {
	t.Helper()
	root := t.TempDir()
	// A prompt carrying a personal-budget string, so at least one category
	// has a non-zero count to reproduce rather than fourteen zeros.
	writeSession(t, root, sessionOne,
		userLine("2026-08-03T09:14:02Z", "ask ZZPERSONALZZ about the ledger"),
		assistantLine("2026-08-03T09:14:31Z", longReply(), "Bash"),
		userLine("2026-08-03T09:15:02Z", "now write the tests"),
	)
	defaultSession(t, root, sessionTwo)
	defaultSession(t, root, sessionThree)
	o := testOpts(root)
	o.Controls = map[string]control.Control{
		sessionTwo:   {Mode: control.ModeWithhold, Reason: control.Security},
		sessionThree: {Mode: control.ModeOmit},
	}
	o.Personal = control.Personal{Entries: []control.PersonalEntry{{Raw: "ZZPERSONALZZ"}}}
	res := mustBuild(t, newStore(t), o)

	c, err := LoadCorpus(res.Dir)
	if err != nil {
		t.Fatalf("LoadCorpus: %v", err)
	}
	return res, c
}

// TestLoadCorpusReproducesTheBuildsPayload is the load-bearing test of this
// file: the publish appends what the build would have appended, down to the
// per-category counts, having only the corpus on disk to work from. If this
// ever drifts, the chain publishes a row that disagrees with the blobs it
// commits to.
func TestLoadCorpusReproducesTheBuildsPayload(t *testing.T) {
	res, c := loadFixture(t)

	got := c.Payload(res.Payload.GeneratedAt)
	if !reflect.DeepEqual(got, res.Payload) {
		t.Fatalf("payload derived from the corpus:\n  %+v\nbuild's own payload:\n  %+v", got, res.Payload)
	}
	if err := got.Valid(); err != nil {
		t.Fatalf("the derived payload does not validate: %v", err)
	}
	if got.Redactions == 0 || got.Redacted[string(redact.Personal)] == 0 {
		t.Fatalf("the fixture produced no in-line redactions (%+v) — the sum over the index's rows is untested by it", got.Redacted)
	}
	if got.Redacted[string(redact.SessionWithheld)] != 1 {
		t.Fatalf("session-withheld = %d, want 1 — a tombstone's redaction is a whole session and publishes no row counts to sum",
			got.Redacted[string(redact.SessionWithheld)])
	}
}

// TestLoadCorpusHashesTheBytesOnDisk: the shas a publish uploads under are the
// hashes of the bytes it is about to send, never a number copied out of the
// manifest it is checking.
func TestLoadCorpusHashesTheBytesOnDisk(t *testing.T) {
	_, c := loadFixture(t)

	if c.ManifestSHA256 != sha256Hex(c.Files[ManifestFile]) {
		t.Fatal("the manifest sha is not the hash of the manifest bytes")
	}
	for _, name := range c.Names {
		if name == ManifestFile {
			t.Fatal("Names includes the manifest — the manifest is not one of its own files")
		}
		if c.SHAs[name] != sha256Hex(c.Files[name]) {
			t.Fatalf("%s: SHAs disagrees with the bytes", name)
		}
	}
	total := 0
	for _, b := range c.Files {
		total += len(b)
	}
	if c.Bytes != total {
		t.Fatalf("Bytes = %d, want %d (every file, manifest included)", c.Bytes, total)
	}
}

// TestLoadCorpusRefusesAnEditedFile: an edit with no secret in it still moves
// a sha, and a manifest that names bytes nobody has is an entry pointing at
// nothing the moment it is appended.
func TestLoadCorpusRefusesAnEditedFile(t *testing.T) {
	_, c := loadFixture(t)
	path := filepath.Join(c.Dir, sessionOne+sessionExt)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(raw, ' '), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err = LoadCorpus(c.Dir)
	if err == nil {
		t.Fatal("LoadCorpus accepted a corpus whose bytes disagree with its manifest")
	}
	if !strings.Contains(err.Error(), "edited since it was built") {
		t.Fatalf("the refusal does not say what happened:\n%v", err)
	}
}

// TestLoadCorpusRefusesAnUnnamedFile: a corpus directory is not a place to
// keep notes, and a file the manifest does not name is a file the page could
// never fetch and the chain never commits to.
func TestLoadCorpusRefusesAnUnnamedFile(t *testing.T) {
	_, c := loadFixture(t)
	if err := os.WriteFile(filepath.Join(c.Dir, "notes.txt"), []byte("mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := LoadCorpus(c.Dir); err == nil || !strings.Contains(err.Error(), "not in the manifest") {
		t.Fatalf("LoadCorpus accepted an unnamed file (err = %v)", err)
	}
}

// TestLoadCorpusRefusesAMissingFile: the other direction — the manifest names
// a file the corpus does not have.
func TestLoadCorpusRefusesAMissingFile(t *testing.T) {
	_, c := loadFixture(t)
	if err := os.Remove(filepath.Join(c.Dir, sessionOne+sessionExt)); err != nil {
		t.Fatal(err)
	}

	if _, err := LoadCorpus(c.Dir); err == nil || !strings.Contains(err.Error(), "the manifest names") {
		t.Fatalf("LoadCorpus accepted a corpus missing a file its manifest names (err = %v)", err)
	}
}
