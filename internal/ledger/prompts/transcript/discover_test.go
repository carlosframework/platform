package transcript

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

const fixtureRoot = "testdata/projects"

func TestDiscoverFindsSubagentTranscripts(t *testing.T) {
	got, err := Discover(fixtureRoot, 100)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{fileA, fileB, fileC, fileD}
	sort.Strings(want)
	if len(got) != len(want) {
		t.Fatalf("Discover found %d files %q, want %d %q", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Discover()[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	// 92% of transcript files live under <session>/subagents/, so a walk
	// that stopped at the project directory would miss almost everything.
	var found bool
	for _, p := range got {
		if strings.Contains(p, string(filepath.Separator)+"subagents"+string(filepath.Separator)) {
			found = true
		}
		if strings.HasSuffix(p, ".txt") {
			t.Fatalf("Discover returned a non-transcript file %q", p)
		}
	}
	if !found {
		t.Fatalf("Discover found no subagent transcript in %q", got)
	}
}

func TestDiscoverRefusesTooManyFiles(t *testing.T) {
	_, err := Discover(fixtureRoot, 2)
	if err == nil {
		t.Fatal("Discover accepted a tree larger than its cap — a partial file list is a corpus that silently loses sessions")
	}
	if !strings.Contains(err.Error(), "2") {
		t.Fatalf("refusal %q does not name the cap it hit", err)
	}
}

func TestDiscoverIsSorted(t *testing.T) {
	got, err := Discover(fixtureRoot, 100)
	if err != nil {
		t.Fatal(err)
	}
	if !sort.StringsAreSorted(got) {
		t.Fatalf("Discover returned %q — the order must not depend on directory iteration order", got)
	}
}

// TestDiscoverHasNoMtimeWindow: carbon skips files older than its window
// because an append-only transcript cannot hold a message inside it. A
// cumulative corpus build has the opposite need — a file untouched since the
// last build still has to be diffed against the retained set — so a stale
// mtime must change nothing.
func TestDiscoverHasNoMtimeWindow(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "-home-user-ancient")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(proj, "eeeeeeee-0000-0000-0000-000000000005.jsonl")
	if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().AddDate(-10, 0, 0)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	got, err := Discover(root, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != p {
		t.Fatalf("Discover = %q, want the decade-old file %q — there is NO mtime window here", got, p)
	}
}

func TestDiscoverMissingRootIsAnError(t *testing.T) {
	if _, err := Discover(filepath.Join(t.TempDir(), "nope"), 100); err == nil {
		t.Fatal("Discover on a missing root returned no error")
	}
}

func TestDefaultRootPrefersTheEnvOverride(t *testing.T) {
	t.Setenv("CLAUDE_PROJECTS_DIR", "/tmp/fixture-projects")
	got, err := DefaultRoot()
	if err != nil {
		t.Fatal(err)
	}
	if got != "/tmp/fixture-projects" {
		t.Fatalf("DefaultRoot = %q, want the CLAUDE_PROJECTS_DIR override", got)
	}

	t.Setenv("CLAUDE_PROJECTS_DIR", "")
	got, err = DefaultRoot()
	if err != nil {
		t.Fatal(err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory in this environment")
	}
	if want := filepath.Join(home, ".claude", "projects"); got != want {
		t.Fatalf("DefaultRoot = %q, want %q", got, want)
	}
}
