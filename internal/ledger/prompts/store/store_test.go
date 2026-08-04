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

// TestSlugifyFallsBackWhenNameHasNoAlnum: after the review fix, Slugify
// itself does NOT fall back to anything — it returns "" and leaves the
// fallback to Open, which can reach for something anonymous but
// per-MACHINE (carbon.SourceLabel()) rather than a single global literal
// that would merge every unslugifiable contributor, on every machine, into
// one shared identity. This test keeps its original (plan-given) name and
// verifies the half of "falls back" that is still Slugify's job: producing
// the "" signal Open acts on. TestOpenFallsBackToMachineSourceLabel below
// covers the other half.
func TestSlugifyFallsBackWhenNameHasNoAlnum(t *testing.T) {
	for _, in := range []string{"", "   ", "!!!", "---", "\U0001F389\U0001F389", "李雷"} {
		if got := Slugify(in); got != "" {
			t.Errorf("Slugify(%q) = %q, want \"\" (Open resolves the fallback, not Slugify)", in, got)
		}
	}
}

// TestOpenFallsBackToMachineSourceLabel: an unslugifiable contributor name
// gets THIS MACHINE's anonymous source label, not a fixed global literal —
// review Important 1. CARLOS_LEDGER_SOURCE lets the test pin the label
// deterministically without touching $HOME or generating a real salt file
// (carbon.SourceLabel's own env override, checked first).
func TestOpenFallsBackToMachineSourceLabel(t *testing.T) {
	t.Setenv("CARLOS_LEDGER_SOURCE", "ada-stargazing")
	dir := filepath.Join(t.TempDir(), "prompts")
	st, err := Open(dir, "李雷")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if st.Slug != "ada-stargazing" {
		t.Errorf("Slug = %q, want the machine source label %q, not a fixed literal", st.Slug, "ada-stargazing")
	}
}

// TestOpenRejectsContributorDrift is review Important 4: a typo'd
// -contributor between runs must be a hard, named error, not a silently
// opened second (empty) corpus next to the real one.
func TestOpenRejectsContributorDrift(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "prompts")
	if _, err := Open(dir, "Ada Lovelace"); err != nil {
		t.Fatalf("first Open: %v", err)
	}
	_, err := Open(dir, "Ada L")
	if err == nil {
		t.Fatal("want error opening with a drifted contributor name, got nil")
	}
	for _, want := range []string{"ada-lovelace", "ada-l"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not name %q: %v", want, err)
		}
	}

	// The recorded state must be completely untouched by the rejected call.
	sf, exists, rerr := readState(filepath.Join(dir, "state.json"))
	if rerr != nil || !exists {
		t.Fatalf("state.json unreadable after rejected drift: exists=%v err=%v", exists, rerr)
	}
	if sf.Contributor != "Ada Lovelace" || sf.Slug != "ada-lovelace" {
		t.Errorf("state.json was mutated by a rejected Open: %+v", sf)
	}
}

// TestContributorReadsBackRecordedName is review Important 3.
func TestContributorReadsBackRecordedName(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "prompts")
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("test setup: %s should not exist yet", dir)
	}
	if _, err := Contributor(dir); !os.IsNotExist(err) {
		t.Errorf("Contributor on a never-opened dir: err = %v, want os.IsNotExist", err)
	}

	if _, err := Open(dir, "Grace Hopper"); err != nil {
		t.Fatalf("Open: %v", err)
	}
	got, err := Contributor(dir)
	if err != nil {
		t.Fatalf("Contributor: %v", err)
	}
	if got != "Grace Hopper" {
		t.Errorf("Contributor(dir) = %q, want %q", got, "Grace Hopper")
	}
}

// TestPeekReadsBackContributorAndSlug (review MINOR 4, carlos ledger check
// Task 10 follow-up): Peek is Contributor's sibling for a caller that also
// needs the recorded slug WITHOUT re-deriving it through Slugify — the
// re-derivation Open does on every call, whose own fallback (when Slugify
// returns "") generates a fresh salt file. A read-only caller must get both
// fields from state.json exactly as recorded, and a never-opened dir must
// report the same os.IsNotExist shape Contributor's own genesis case does.
func TestPeekReadsBackContributorAndSlug(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "prompts")
	if _, _, err := Peek(dir); !os.IsNotExist(err) {
		t.Errorf("Peek on a never-opened dir: err = %v, want os.IsNotExist", err)
	}

	if _, err := Open(dir, "Grace Hopper"); err != nil {
		t.Fatalf("Open: %v", err)
	}
	contributor, slug, err := Peek(dir)
	if err != nil {
		t.Fatalf("Peek: %v", err)
	}
	if contributor != "Grace Hopper" {
		t.Errorf("Peek contributor = %q, want %q", contributor, "Grace Hopper")
	}
	if slug != "grace-hopper" {
		t.Errorf("Peek slug = %q, want %q", slug, "grace-hopper")
	}
}

// TestDefaultDirResolvesEnvOrHome is a minor from the review: DefaultDir
// wasn't in the original 14 named tests, but the package doc has always
// promised the $CARLOS_PROMPTS_DIR / ~/.carlos/prompts resolution rule.
func TestDefaultDirResolvesEnvOrHome(t *testing.T) {
	t.Setenv("CARLOS_PROMPTS_DIR", "/tmp/example-prompts-dir")
	got, err := DefaultDir()
	if err != nil {
		t.Fatalf("DefaultDir: %v", err)
	}
	if got != "/tmp/example-prompts-dir" {
		t.Errorf("DefaultDir() = %q, want the env override", got)
	}

	t.Setenv("CARLOS_PROMPTS_DIR", "")
	home, herr := os.UserHomeDir()
	if herr != nil {
		t.Skipf("no home directory available in this environment: %v", herr)
	}
	got2, err := DefaultDir()
	if err != nil {
		t.Fatalf("DefaultDir (home fallback): %v", err)
	}
	want := filepath.Join(home, ".carlos", "prompts")
	if got2 != want {
		t.Errorf("DefaultDir() = %q, want %q", got2, want)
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
		"..",
		"/etc/passwd", // absolute
		"/tmp/escape", // absolute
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

	// Build resolves to a REAL directory (not the symlink itself) — the
	// shape leakscan.ScanDir's filepath.WalkDir needs, since WalkDir does
	// not follow a symlinked root.
	built, err := st.Build()
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if fi, err := os.Lstat(built); err != nil || fi.Mode()&os.ModeSymlink != 0 {
		t.Errorf("Build() = %q is not a resolved real directory (mode %v, err %v)", built, fi.Mode(), err)
	}
	if gotBuilt, err := os.ReadFile(filepath.Join(built, "a.txt")); err != nil || string(gotBuilt) != "first" {
		t.Errorf("Build()'s resolved path does not serve the promoted content: %q, err %v", gotBuilt, err)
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

// TestBuildReportsNotExistBeforeAnyPromote is review Important 2's other
// half: a machine that has never promoted a build must report through
// os.IsNotExist, the "nothing to publish yet" predicate Task 9 step 1 needs.
func TestBuildReportsNotExistBeforeAnyPromote(t *testing.T) {
	st, _ := openTestStore(t, "contributor")
	if _, err := st.Build(); !os.IsNotExist(err) {
		t.Errorf("Build() before any Promote: err = %v, want os.IsNotExist", err)
	}
}

// TestPromoteSymlinkTargetIsRelative is a review minor: the build symlink's
// target must be relative (just the content dir's basename), not an
// absolute path baked to this machine's directory layout — so a restored
// or relocated ~/.carlos/prompts still resolves.
func TestPromoteSymlinkTargetIsRelative(t *testing.T) {
	st, _ := openTestStore(t, "contributor")
	dir, err := st.Staging()
	if err != nil {
		t.Fatalf("Staging: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.Promote(); err != nil {
		t.Fatalf("Promote: %v", err)
	}
	target, err := os.Readlink(st.buildLink())
	if err != nil {
		t.Fatalf("Readlink: %v", err)
	}
	if filepath.IsAbs(target) {
		t.Errorf("build symlink target %q is absolute, want relative", target)
	}
}

// TestPromoteRefusesARealDirectoryAtTheBuildPath is a review minor: a real
// directory sitting at the build path (a partially restored backup that
// didn't restore the symlink) must be a named, actionable error — not a
// Promote that fails the same opaque way forever after.
func TestPromoteRefusesARealDirectoryAtTheBuildPath(t *testing.T) {
	st, _ := openTestStore(t, "contributor")
	if err := os.MkdirAll(st.buildLink(), 0o700); err != nil {
		t.Fatalf("simulating a restored-backup real directory: %v", err)
	}

	dir, err := st.Staging()
	if err != nil {
		t.Fatalf("Staging: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	err = st.Promote()
	if err == nil {
		t.Fatal("want error promoting over a real (non-symlink) directory, got nil")
	}
	if !strings.Contains(err.Error(), "real directory") {
		t.Errorf("error does not name the actual problem: %v", err)
	}

	// Staging must survive the refusal — the whole point is that a fixed
	// build path lets the operator retry, not lose the staged work.
	if _, err := os.Stat(filepath.Join(dir, "a.txt")); err != nil {
		t.Errorf("staged content was lost on the refused promote: %v", err)
	}
}

// TestStagingIsFreshEachCall is review Important 5: this is the test that
// fails if Staging's os.RemoveAll is ever dropped (the existing Promote
// tests don't catch that mutation, because Promote itself renames staging
// away before a second Staging() call would ever see leftover content).
func TestStagingIsFreshEachCall(t *testing.T) {
	st, _ := openTestStore(t, "contributor")

	dir, err := st.Staging()
	if err != nil {
		t.Fatalf("Staging: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "leftover.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	dir2, err := st.Staging()
	if err != nil {
		t.Fatalf("Staging (2nd, no Promote in between): %v", err)
	}
	entries, err := os.ReadDir(dir2)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("Staging() did not clear a leftover file from an aborted build: %v", entries)
	}
}
