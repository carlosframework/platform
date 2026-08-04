package store

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/ledger/prompts/transcript"
)

// idUUID and idAgent are the two real session-id shapes transcript.Discover
// hands this package: a top-level session's file is a UUID; 92%+ of files on
// a real machine are subagent transcripts under <session>/subagents/*.jsonl,
// and their basenames are agent-<hex> (control's sessions_test.go carries the
// same two constants for the same reason).
const (
	idUUID  = "aaaaaaaa-0000-0000-0000-000000000001"
	idAgent = "agent-a2ec7bbf8b7cac75c"
)

func openTestStore(t *testing.T, contributor string) (*Store, string) {
	t.Helper()
	// t.TempDir() itself already exists at whatever mode the harness's
	// umask left it (0775 under this sandbox) — not the 0700 Open demands
	// of an EXISTING root, and rightly so (TestStoreRefusesAWorldReadableExistingDir
	// exercises exactly that refusal). A nested, not-yet-existing "prompts"
	// directory is what a real first run sees too: Open creates and chmods
	// it itself.
	dir := filepath.Join(t.TempDir(), "prompts")
	st, err := Open(dir, contributor)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return st, dir
}

func TestOpenCreatesStateAndSlug(t *testing.T) {
	st, dir := openTestStore(t, "Ada Lovelace")

	statePath := filepath.Join(dir, "state.json")
	fi, err := os.Stat(statePath)
	if err != nil {
		t.Fatalf("state.json missing: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("state.json mode = %04o, want 0600", fi.Mode().Perm())
	}

	slugDir := filepath.Join(dir, st.Slug)
	sfi, err := os.Stat(slugDir)
	if err != nil {
		t.Fatalf("slug dir missing: %v", err)
	}
	if !sfi.IsDir() || sfi.Mode().Perm() != 0o700 {
		t.Errorf("slug dir mode = %v, want a 0700 directory", sfi.Mode())
	}
	if st.Slug != "ada-lovelace" {
		t.Errorf("Slug = %q, want %q", st.Slug, "ada-lovelace")
	}

	data, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var sf stateFile
	if err := json.Unmarshal(data, &sf); err != nil {
		t.Fatalf("decoding state.json: %v", err)
	}
	if sf.Schema != stateSchema || sf.Contributor != "Ada Lovelace" || sf.Slug != "ada-lovelace" || sf.CreatedAt == "" {
		t.Errorf("state.json = %+v", sf)
	}

	// A second Open on the same directory is idempotent: it must not reset
	// created_at, and Exists() must now report true.
	st2, err := Open(dir, "Ada Lovelace")
	if err != nil {
		t.Fatalf("second Open: %v", err)
	}
	if st2.Slug != st.Slug {
		t.Errorf("slug drifted across opens: %q vs %q", st2.Slug, st.Slug)
	}
	data2, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var sf2 stateFile
	if err := json.Unmarshal(data2, &sf2); err != nil {
		t.Fatal(err)
	}
	if sf2.CreatedAt != sf.CreatedAt {
		t.Errorf("created_at changed on re-open: %q -> %q", sf.CreatedAt, sf2.CreatedAt)
	}
	if !st2.Exists() {
		t.Error("Exists() should be true after Open")
	}
}

func TestStoreDirIs0700AndFilesAre0600(t *testing.T) {
	st, dir := openTestStore(t, "Grace Hopper")

	turns := []transcript.Turn{{N: 1, Role: "user", TS: "2026-08-04T00:00:00Z", Text: "hello"}}
	if err := st.SaveSession(idUUID, turns); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}
	if err := st.SaveSummaries(map[string]string{idUUID + ":1": "did a thing"}); err != nil {
		t.Fatalf("SaveSummaries: %v", err)
	}
	if err := st.SaveGists(idUUID, map[string]string{"1": "a reply gist"}); err != nil {
		t.Fatalf("SaveGists: %v", err)
	}
	if err := st.RecordPublish(PublishedEntry{
		TS:             "2026-08-04T00:00:00Z",
		ManifestSHA256: strings.Repeat("a", 64),
		Files:          map[string]string{"index.json": strings.Repeat("b", 64)},
	}); err != nil {
		t.Fatalf("RecordPublish: %v", err)
	}

	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == dir {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil // a live-build pointer, not a directory or a file of state
		}
		perm := info.Mode().Perm()
		if d.IsDir() {
			if perm != 0o700 {
				t.Errorf("%s: dir mode = %04o, want 0700", p, perm)
			}
		} else if perm != 0o600 {
			t.Errorf("%s: file mode = %04o, want 0600", p, perm)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
}

func TestStoreRefusesAWorldReadableExistingDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := Open(dir, "someone")
	if err == nil {
		t.Fatal("want error opening a world-readable existing directory, got nil")
	}
	if !strings.Contains(err.Error(), "0700") {
		t.Errorf("error does not name the required mode: %v", err)
	}
}

// TestStoreRefusesAWorldReadableSessionFile is not one of the 14 named
// tests, but the brief is explicit that carbon/source.go's "refuse on READ
// too" posture for 0600 local state applies here as well; this exercises it
// at the file granularity rather than the directory one.
func TestStoreRefusesAWorldReadableSessionFile(t *testing.T) {
	st, _ := openTestStore(t, "contributor")
	turns := []transcript.Turn{{N: 1, Role: "user", TS: "t", Text: "hi"}}
	if err := st.SaveSession(idUUID, turns); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}
	path := filepath.Join(st.Root, st.Slug, "sessions", idUUID+".jsonl")
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LoadSession(idUUID); err == nil {
		t.Fatal("want error loading a world-readable session file, got nil")
	}
}

func TestSlugifyKebabsAContributorName(t *testing.T) {
	cases := map[string]string{
		"Ada Lovelace":      "ada-lovelace",
		"  Grace_Hopper!! ": "grace-hopper",
		"already-kebab":     "already-kebab",
		"Contributor123":    "contributor123",
	}
	for in, want := range cases {
		if got := Slugify(in); got != want {
			t.Errorf("Slugify(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSlugifyFallsBackWhenNameHasNoAlnum(t *testing.T) {
	for _, in := range []string{"", "   ", "!!!", "---", "\U0001F389\U0001F389"} {
		if got := Slugify(in); got != fallbackSlug {
			t.Errorf("Slugify(%q) = %q, want fallback %q", in, got, fallbackSlug)
		}
	}
}

func TestSaveAndLoadSessionRoundTripsTurns(t *testing.T) {
	st, _ := openTestStore(t, "contributor")
	turns := []transcript.Turn{
		{N: 1, Role: "user", TS: "2026-08-04T00:00:00Z", Text: "hello there"},
		{N: 2, Role: "assistant", TS: "2026-08-04T00:00:05Z", Text: "hi", Tools: []string{"Bash", "Read"}},
	}
	if err := st.SaveSession(idUUID, turns); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}
	got, err := st.LoadSession(idUUID)
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if !reflect.DeepEqual(got, turns) {
		t.Errorf("round trip mismatch:\ngot  %+v\nwant %+v", got, turns)
	}

	// The other real id shape (control's sessions_test.go carries the same
	// note): 92%+ of files on a real machine are agent-<hex> subagent
	// transcripts, and anywhere an id is validated or path-joined, both
	// shapes must work.
	if err := st.SaveSession(idAgent, turns); err != nil {
		t.Fatalf("SaveSession(agent id): %v", err)
	}
	got2, err := st.LoadSession(idAgent)
	if err != nil {
		t.Fatalf("LoadSession(agent id): %v", err)
	}
	if !reflect.DeepEqual(got2, turns) {
		t.Errorf("agent-id round trip mismatch:\ngot  %+v\nwant %+v", got2, turns)
	}

	ids, err := st.SessionIDs()
	if err != nil {
		t.Fatalf("SessionIDs: %v", err)
	}
	want := []string{idUUID, idAgent} // sorted lexically: 'a' < 'g' at the second byte
	if !reflect.DeepEqual(ids, want) {
		t.Errorf("SessionIDs() = %v, want %v", ids, want)
	}
}

// TestSessionIDPathTraversalIsRejected is not one of the 14 named tests, but
// the brief requires it explicitly: a crafted id must never let a path
// escape the sessions directory.
func TestSessionIDPathTraversalIsRejected(t *testing.T) {
	st, dir := openTestStore(t, "contributor")
	bad := []string{
		"../escape",
		"../../etc/passwd",
		"a/b",
		"./x",
		"",
		"AAAAAAAA-0000-0000-0000-000000000001", // uppercase — the shape is lowercase only
		"agent-",                               // no hex at all
	}
	for _, id := range bad {
		if _, err := st.LoadSession(id); err == nil {
			t.Errorf("LoadSession(%q): want error, got nil", id)
		}
		if err := st.SaveSession(id, nil); err == nil {
			t.Errorf("SaveSession(%q): want error, got nil", id)
		}
	}
	// Nothing must have escaped the store root, however these were joined.
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "escape.jsonl")); !os.IsNotExist(err) {
		t.Errorf("a path-traversal id created a file outside the store")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "passwd")); !os.IsNotExist(err) {
		t.Errorf("a path-traversal id created a file outside the store")
	}
}

func TestRetainedSessionSurvivesSourceDeletion(t *testing.T) {
	rawDir := t.TempDir()
	raw := filepath.Join(rawDir, "raw-transcript.jsonl")
	if err := os.WriteFile(raw, []byte(`{"type":"user"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	st, _ := openTestStore(t, "contributor")
	turns := []transcript.Turn{{N: 1, Role: "user", TS: "2026-08-04T00:00:00Z", Text: "kept forever"}}
	if err := st.SaveSession(idUUID, turns); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}

	if err := os.Remove(raw); err != nil {
		t.Fatalf("removing the simulated raw transcript: %v", err)
	}

	got, err := st.LoadSession(idUUID)
	if err != nil {
		t.Fatalf("LoadSession after source deletion: %v", err)
	}
	if !reflect.DeepEqual(got, turns) {
		t.Errorf("retained session did not survive source deletion: got %+v", got)
	}
}

func TestExistsIsFalseOnAFreshMachine(t *testing.T) {
	dir := t.TempDir()
	st := &Store{Root: dir, Slug: "whoever"}
	if st.Exists() {
		t.Error("Exists() = true on a directory that was never opened")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("Exists() must not create anything; found %v", entries)
	}
}

func TestPromoteIsAtomicAndReplacesTheLiveBuild(t *testing.T) {
	st, _ := openTestStore(t, "contributor")

	dir, err := st.Staging()
	if err != nil {
		t.Fatalf("Staging: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.Promote(); err != nil {
		t.Fatalf("Promote: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(st.buildLink(), "a.txt"))
	if err != nil {
		t.Fatalf("reading promoted build: %v", err)
	}
	if string(got) != "first" {
		t.Errorf("got %q, want %q", got, "first")
	}

	// A second stage+promote atomically replaces it.
	dir2, err := st.Staging()
	if err != nil {
		t.Fatalf("Staging (2nd): %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir2, "b.txt"), []byte("second"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.Promote(); err != nil {
		t.Fatalf("Promote (2nd): %v", err)
	}

	if _, err := os.Stat(filepath.Join(st.buildLink(), "a.txt")); !os.IsNotExist(err) {
		t.Errorf("old build content still present after replacement: %v", err)
	}
	got2, err := os.ReadFile(filepath.Join(st.buildLink(), "b.txt"))
	if err != nil {
		t.Fatalf("reading second promoted build: %v", err)
	}
	if string(got2) != "second" {
		t.Errorf("got %q, want %q", got2, "second")
	}
}

func TestPromoteLeavesLiveBuildIntactOnFailure(t *testing.T) {
	st, _ := openTestStore(t, "contributor")

	dir, err := st.Staging()
	if err != nil {
		t.Fatalf("Staging: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.Promote(); err != nil {
		t.Fatalf("Promote: %v", err)
	}

	// No Staging() call this time: there is nothing staged, so Promote must
	// fail without touching the live build at all.
	if err := st.Promote(); err == nil {
		t.Fatal("want error promoting with nothing staged, got nil")
	}

	got, err := os.ReadFile(filepath.Join(st.buildLink(), "a.txt"))
	if err != nil {
		t.Fatalf("live build should be untouched: %v", err)
	}
	if string(got) != "kept" {
		t.Errorf("got %q, want %q", got, "kept")
	}
}
