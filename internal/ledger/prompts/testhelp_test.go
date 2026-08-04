package prompts

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/ledger/prompts/store"
)

// The fixtures are BUILT rather than checked in. A corpus test needs to plant
// a distinctive marker string, a secret, a harness wrapper and a thinking
// block into exact positions and then assert on the bytes that came out; a
// checked-in tree makes every one of those a two-file edit and hides the
// planted material from the test that depends on it.

const (
	// replyMarker is 400 characters of a string that occurs nowhere else, so
	// "no assistant reply text reached the corpus" is a substring search
	// rather than an argument.
	replyMarker  = "ZZASSISTANTREPLYZZ"
	toolMarker   = "ZZTOOLRESULTZZ"
	thinkMarker  = "ZZTHINKINGZZ"
	harnessTag   = "ZZHARNESSZZ"
	sessionOne   = "aaaaaaaa-0000-0000-0000-000000000001"
	sessionTwo   = "aaaaaaaa-0000-0000-0000-000000000002"
	sessionThree = "aaaaaaaa-0000-0000-0000-000000000003"
	testSource   = "ada-stargazing"
	testAuthor   = "Ada Lovelace"
)

func longReply() string {
	out := ""
	for len(out) < 400 {
		out += replyMarker + " "
	}
	return out
}

func fixedClock() func() time.Time {
	t := time.Date(2026, 8, 4, 12, 0, 0, 0, time.UTC)
	return func() time.Time { return t }
}

// userLine is a line the provenance allowlist admits.
func userLine(ts, text string) string {
	return line(map[string]any{
		"type":         "user",
		"timestamp":    ts,
		"promptSource": "typed",
		"message":      map[string]any{"role": "user", "content": text},
	})
}

// metaUserLine is a harness wrapper written in the user's voice.
func metaUserLine(ts, text string) string {
	return line(map[string]any{
		"type":         "user",
		"timestamp":    ts,
		"promptSource": "typed",
		"message":      map[string]any{"role": "user", "content": "<system-reminder>" + text + "</system-reminder>"},
	})
}

// toolResultLine carries its payload where nothing published ever looks.
func toolResultLine(ts, text string) string {
	return line(map[string]any{
		"type":          "user",
		"timestamp":     ts,
		"toolUseResult": map[string]any{"stdout": text},
		"message":       map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "content": text}}},
	})
}

// assistantLine carries a text block, a thinking block and a tool_use block —
// the three shapes the corpus must treat differently.
func assistantLine(ts, text string, tools ...string) string {
	blocks := []any{
		map[string]any{"type": "thinking", "thinking": thinkMarker, "signature": thinkMarker},
		map[string]any{"type": "text", "text": text},
	}
	for _, tl := range tools {
		blocks = append(blocks, map[string]any{"type": "tool_use", "name": tl, "input": map[string]any{"command": toolMarker}})
	}
	return line(map[string]any{
		"type":      "assistant",
		"timestamp": ts,
		"message":   map[string]any{"role": "assistant", "model": "claude-opus-4-5", "content": blocks},
	})
}

func line(v map[string]any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// writeSession writes one transcript file under root/<project>/<id>.jsonl.
func writeSession(t *testing.T, root, id string, lines ...string) string {
	t.Helper()
	dir := filepath.Join(root, "-home-ada-project")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, id+".jsonl")
	body := ""
	for _, l := range lines {
		body += l + "\n"
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// defaultSession is the ordinary shape every test that isn't about a specific
// refusal starts from: two prompts, two replies, and one of each thing the
// corpus must never carry.
func defaultSession(t *testing.T, root, id string) string {
	t.Helper()
	return writeSession(t, root, id,
		userLine("2026-08-03T09:14:02Z", "add a ledger for prompts"),
		assistantLine("2026-08-03T09:14:31Z", longReply(), "Bash", "Read"),
		toolResultLine("2026-08-03T09:14:40Z", toolMarker),
		metaUserLine("2026-08-03T09:14:45Z", harnessTag),
		userLine("2026-08-03T09:15:02Z", "now write the tests"),
		assistantLine("2026-08-03T09:15:31Z", longReply(), "Write"),
	)
}

func newStore(t *testing.T) *store.Store {
	t.Helper()
	// store refuses a root that is not exactly 0700, and t.TempDir's is
	// umask-derived — the check is the point, so the fixture meets it rather
	// than the package relaxing it.
	dir := filepath.Join(t.TempDir(), "prompts")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(dir, testAuthor)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// testTerms is the crown-jewel list every build needs, because §6.3's sweep is
// mandatory in code and an empty list is a refusal. These three strings occur
// in no fixture, so an ordinary test build neither flags nor trips the
// scanner; the tests that want either supply their own list.
var testTerms = []string{"ZZCROWNAZZ", "ZZCROWNBZZ", "ZZCROWNCZZ"}

func testOpts(root string) BuildOpts {
	return BuildOpts{
		Root:        root,
		Contributor: testAuthor,
		Source:      testSource,
		CrownJewels: testTerms,
		Now:         fixedClock(),
	}
}

// stagedFiles reads every file of a promoted (or staged) corpus directory.
func stagedFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = string(b)
	}
	return out
}

func mustBuild(t *testing.T, st *store.Store, o BuildOpts) *BuildResult {
	t.Helper()
	res, err := BuildCorpus(t.Context(), st, o)
	if err != nil {
		t.Fatalf("BuildCorpus: %v", err)
	}
	return res
}

// rowFor finds one session's index row.
func rowFor(t *testing.T, idx Index, id string) SessionRow {
	t.Helper()
	for _, r := range idx.Sessions {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("no index row for %s (rows: %d)", id, len(idx.Sessions))
	return SessionRow{}
}

func hasRow(idx Index, id string) bool {
	for _, r := range idx.Sessions {
		if r.ID == id {
			return true
		}
	}
	return false
}

// fakeSummariser is the Summariser seam with no network behind it. It records
// how often it was asked, which is how the cache tests prove a second build
// pays for nothing.
type fakeSummariser struct {
	sessionCalls int
	gistCalls    int
	fail         bool
}

func (f *fakeSummariser) Session(_ context.Context, prompts []string) (string, error) {
	f.sessionCalls++
	if f.fail {
		return "", fmt.Errorf("fake: no")
	}
	return fmt.Sprintf("summary of %d prompts", len(prompts)), nil
}

func (f *fakeSummariser) Gists(_ context.Context, replies []string) ([]string, error) {
	f.gistCalls++
	if f.fail {
		return nil, fmt.Errorf("fake: no")
	}
	out := make([]string, len(replies))
	for i := range replies {
		out[i] = fmt.Sprintf("gist %d", i)
	}
	return out, nil
}

func mustJSON(t *testing.T, raw string, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(raw), v); err != nil {
		t.Fatalf("decoding: %v\n%s", err, raw)
	}
}

// leakySummariser returns what an unlucky model returns: the very thing the
// prompt asked it not to echo.
type leakySummariser struct{}

func (leakySummariser) Session(context.Context, []string) (string, error) {
	return "worked with ada@example.com on the ledger", nil
}

func (leakySummariser) Gists(_ context.Context, replies []string) ([]string, error) {
	out := make([]string, len(replies))
	for i := range replies {
		out[i] = "replied to ada@example.com"
	}
	return out, nil
}
