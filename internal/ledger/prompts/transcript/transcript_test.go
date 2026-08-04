package transcript

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The fixture tree's planted strings. Each one is material a real transcript
// really carries and that this reader must never put into a Turn — the whole
// point of a second parser is that the things it CAN see are exactly the
// things §6.2 publishes, and nothing else.
const (
	plantedThinking   = "THINKING-PLANTED-a1b2c3"
	plantedToolInput  = "TOOLINPUT-PLANTED-d4e5f6"
	plantedToolResult = "sk-ant-TOOLRESULT-PLANTED-secret"
	plantedAttachment = "ATTACHMENT-PLANTED-g7h8i9"
	plantedIsMeta     = "ISMETA-PLANTED"
	plantedNoSource   = "NOSOURCE-PLANTED"
	plantedArray      = "ARRAYCONTENT-PLANTED"
	plantedTornTail   = "TORNTAIL-PLANTED"
	plantedOverlong   = "OVERLONG-PLANTED"
	plantedObject     = "OBJECTCONTENT-PLANTED"
)

const (
	sessionA = "aaaaaaaa-0000-0000-0000-000000000001"
	sessionB = "bbbbbbbb-0000-0000-0000-000000000002"
	sessionC = "cccccccc-0000-0000-0000-000000000003"
	sessionD = "dddddddd-0000-0000-0000-000000000004"
)

var (
	fileA = filepath.Join("testdata", "projects", "-home-user-proj", sessionA+".jsonl")
	fileB = filepath.Join("testdata", "projects", "-home-user-proj", sessionA, "subagents", sessionB+".jsonl")
	fileC = filepath.Join("testdata", "projects", "-home-user-proj", sessionC+".jsonl")
	fileD = filepath.Join("testdata", "projects", "-home-user-other", sessionD+".jsonl")
)

func read(t *testing.T, path string) *Session {
	t.Helper()
	s, err := ReadSession(path)
	if err != nil {
		t.Fatalf("ReadSession(%s): %v", path, err)
	}
	if s == nil {
		t.Fatalf("ReadSession(%s) returned a nil session", path)
	}
	return s
}

// body is everything a Turn carries, as one string — what a leak test has to
// search. Text and tool NAMES are the entire published surface.
func body(s *Session) string {
	var b strings.Builder
	for _, tn := range s.Turns {
		b.WriteString(tn.Text)
		b.WriteString("\n")
		b.WriteString(strings.Join(tn.Tools, " "))
		b.WriteString("\n")
	}
	return b.String()
}

func userTexts(s *Session) []string {
	var out []string
	for _, tn := range s.Turns {
		if tn.Role == "user" {
			out = append(out, tn.Text)
		}
	}
	return out
}

func TestReadSessionKeepsOnlyAllowlistedPromptSources(t *testing.T) {
	s := read(t, fileA)
	want := []string{
		"Please add the transcript content reader.", // typed
		"Also update the docs.",                     // queued
		"Yes, use the allowlist.",                   // suggestion_accepted
	}
	if got := userTexts(s); !reflect.DeepEqual(got, want) {
		t.Fatalf("published user turns = %q, want exactly the three allowlisted promptSources %q", got, want)
	}
	if s.Prompts != 3 {
		t.Fatalf("Prompts = %d, want 3", s.Prompts)
	}
	// The allowlist itself is the contract, not an implementation detail.
	if !reflect.DeepEqual(PromptSources, []string{"typed", "queued", "suggestion_accepted"}) {
		t.Fatalf("PromptSources = %q — the allowlist is the published provenance rule", PromptSources)
	}
}

// TestReadSessionSkipCountsAreExactForFixtureA pins the WHOLE SkipCounts
// struct, not one field at a time. The per-counter tests above each prove
// their own line was refused; only a total pins the counters against drift in
// the other direction — a line counted TWICE, or a line counted that was never
// refused at all.
//
// Unparseable == 0 is the load-bearing zero. Fixture A ends with a trailing
// newline, so the final read yields an empty line; drop consume's blank-line
// case and every well-formed transcript in the fleet would report one
// unparseable line it never had. That is the same class of dishonesty as the
// overlong refusal going missing, pointed the opposite way, and nothing else
// in this file would notice it.
func TestReadSessionSkipCountsAreExactForFixtureA(t *testing.T) {
	want := SkipCounts{
		ToolResults:    1, // the planted-secret tool result
		HarnessLines:   7, // six wrappers + one isMeta line
		NoPromptSource: 1,
		ArrayContent:   1,
		Overlong:       0, // no line here is near the 16 MiB cap
		Unparseable:    0, // see above: the trailing newline is not a refusal
	}
	if got := read(t, fileA).Skipped; got != want {
		t.Fatalf("SkipCounts = %+v, want %+v", got, want)
	}
}

func TestReadSessionExcludesAbsentPromptSourceAndCountsIt(t *testing.T) {
	s := read(t, fileA)
	if strings.Contains(body(s), plantedNoSource) {
		t.Fatalf("a line with no promptSource reached a Turn: %s", body(s))
	}
	if s.Skipped.NoPromptSource != 1 {
		t.Fatalf("Skipped.NoPromptSource = %d, want 1 — an absent promptSource is excluded AND counted, never guessed at", s.Skipped.NoPromptSource)
	}
}

func TestReadSessionExcludesToolResults(t *testing.T) {
	s := read(t, fileA)
	if strings.Contains(body(s), plantedToolResult) {
		t.Fatalf("tool result content reached a Turn: %s", body(s))
	}
	if s.Skipped.ToolResults != 1 {
		t.Fatalf("Skipped.ToolResults = %d, want 1", s.Skipped.ToolResults)
	}
}

func TestReadSessionExcludesIsMetaLines(t *testing.T) {
	s := read(t, fileA)
	if strings.Contains(body(s), plantedIsMeta) {
		t.Fatalf("an isMeta line reached a Turn: %s", body(s))
	}
	// The fixture's isMeta line also carries promptSource:"typed" — isMeta
	// must beat the allowlist, or a harness line with a plausible source
	// publishes.
	if s.Skipped.HarnessLines < 1 {
		t.Fatal("Skipped.HarnessLines did not count the isMeta line")
	}
}

func TestReadSessionExcludesHarnessWrappers(t *testing.T) {
	s := read(t, fileA)
	for _, sub := range []struct{ name, marker string }{
		{"<system-reminder>", "<system-reminder>"},
		{"<task-notification>", "<task-notification>"},
		{"<command-name>", "<command-name>"},
		{"<local-command-stdout>", "<local-command-stdout>"},
		{"[Request interrupted", "[Request interrupted"},
		{"compact continuation", "This session is being continued from"},
	} {
		t.Run(sub.name, func(t *testing.T) {
			if strings.Contains(body(s), sub.marker) {
				t.Fatalf("a %s harness line reached a Turn: %s", sub.name, body(s))
			}
		})
	}
	// Six wrappers plus the isMeta line, all counted as harness lines.
	if s.Skipped.HarnessLines != 7 {
		t.Fatalf("Skipped.HarnessLines = %d, want 7 (six wrappers + one isMeta line)", s.Skipped.HarnessLines)
	}
}

func TestReadSessionExcludesArrayContentUserLines(t *testing.T) {
	s := read(t, fileA)
	if strings.Contains(body(s), plantedArray) {
		t.Fatalf("an array-content user line reached a Turn: %s", body(s))
	}
	if s.Skipped.ArrayContent != 1 {
		t.Fatalf("Skipped.ArrayContent = %d, want 1 — a user line whose content is not a plain string is an unrecognised shape and fails closed", s.Skipped.ArrayContent)
	}
}

// TestReadSessionCountsObjectShapedContentAsUnparseable pins the fifth
// classification gate's else-branch. A user line whose message.content is
// neither a string nor an array of blocks — an object, a number, a null, an
// absent field — is an UNRECOGNISED shape, not a known-and-declined one, so it
// counts as Unparseable rather than ArrayContent. Both exclude; the difference
// is what the operator reads in the numbers, and an unrecognised shape filed
// under a shape we do recognise would hide the arrival of a new line format.
func TestReadSessionCountsObjectShapedContentAsUnparseable(t *testing.T) {
	s := read(t, fileB)
	if strings.Contains(body(s), plantedObject) {
		t.Fatalf("an object-shaped user line reached a Turn: %s", body(s))
	}
	if s.Skipped.Unparseable != 1 {
		t.Fatalf("Skipped.Unparseable = %d, want 1", s.Skipped.Unparseable)
	}
	if s.Skipped.ArrayContent != 0 {
		t.Fatalf("Skipped.ArrayContent = %d, want 0 — an object is not an array, and filing it as one would hide a new line shape arriving", s.Skipped.ArrayContent)
	}
}

func TestReadSessionJoinsAssistantTextBlocksOnly(t *testing.T) {
	s := read(t, fileA)
	var last *Turn
	for i := range s.Turns {
		if s.Turns[i].Role == "assistant" {
			last = &s.Turns[i]
		}
	}
	if last == nil {
		t.Fatal("no assistant turn was published")
	}
	if want := "First paragraph.\n\nSecond paragraph."; last.Text != want {
		t.Fatalf("assistant Text = %q, want the text blocks joined and nothing else (%q)", last.Text, want)
	}
	if strings.Contains(body(s), plantedToolInput) {
		t.Fatalf("a tool_use input reached a Turn: %s", body(s))
	}
	if strings.Contains(body(s), plantedAttachment) {
		t.Fatalf("an attachment line reached a Turn: %s", body(s))
	}
}

func TestReadSessionNeverReadsThinking(t *testing.T) {
	s := read(t, fileA)
	if strings.Contains(body(s), plantedThinking) {
		t.Fatalf("planted thinking text reached a Turn: %s", body(s))
	}
	// Stronger than "it was filtered": the block struct must have nowhere to
	// put a thinking body, the same proof carbon's record makes for content.
	var blk contentBlock
	names := make([]string, 0, 4)
	rt := reflect.TypeOf(blk)
	for i := 0; i < rt.NumField(); i++ {
		names = append(names, rt.Field(i).Name)
	}
	if got := strings.Join(names, ","); got != "Type,Text,Name" {
		t.Fatalf("contentBlock has fields %s — it must decode nothing but type, text and name, so a thinking body has nowhere to land", got)
	}
}

func TestReadSessionCollectsToolNamesNotInputs(t *testing.T) {
	s := read(t, fileA)
	var got [][]string
	for _, tn := range s.Turns {
		if tn.Role == "assistant" {
			got = append(got, tn.Tools)
		}
	}
	want := [][]string{{"Read"}, nil, {"Bash", "Grep"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("assistant Tools = %v, want %v (sorted, distinct, names only)", got, want)
	}
	if strings.Contains(body(s), plantedToolInput) {
		t.Fatalf("a tool_use input reached a Turn: %s", body(s))
	}
}

func TestReadSessionTurnOrdinalsAreContiguous(t *testing.T) {
	for _, path := range []string{fileA, fileB, fileC, fileD} {
		s := read(t, path)
		for i, tn := range s.Turns {
			if tn.N != i+1 {
				t.Fatalf("%s: Turns[%d].N = %d, want %d — N is the gist anchor key and must be a contiguous 1-based ordinal", path, i, tn.N, i+1)
			}
			if tn.Role != "user" && tn.Role != "assistant" {
				t.Fatalf("%s: Turns[%d].Role = %q", path, i, tn.Role)
			}
			if tn.TS == "" {
				t.Fatalf("%s: Turns[%d] has no timestamp", path, i)
			}
		}
	}
	// The fixture's six published turns, in file order.
	s := read(t, fileA)
	if len(s.Turns) != 6 {
		t.Fatalf("session A published %d turns, want 6", len(s.Turns))
	}
	if s.Turns[0].Role != "user" || s.Turns[1].Role != "assistant" {
		t.Fatalf("turn order is not file order: %+v", s.Turns)
	}
}

func TestReadSessionSurvivesTornTailLine(t *testing.T) {
	s := read(t, fileC)
	if strings.Contains(body(s), plantedTornTail) {
		t.Fatalf("the half-written tail line reached a Turn: %s", body(s))
	}
	if len(s.Turns) != 2 {
		t.Fatalf("torn session published %d turns, want the 2 complete ones before the tear", len(s.Turns))
	}
	if s.Skipped.Unparseable != 1 {
		t.Fatalf("Skipped.Unparseable = %d, want 1 — a transcript appended to while it is read ends mid-line, and that line is counted, not silently dropped", s.Skipped.Unparseable)
	}
	if s.Prompts != 1 {
		t.Fatalf("Prompts = %d, want 1", s.Prompts)
	}
}

func TestReadSessionCountsOverlongLines(t *testing.T) {
	// The cap is lowered so the refusal can be exercised against a fixture
	// small enough to check in. Not parallel: this is a package var.
	restore := maxLineBytes
	maxLineBytes = 200
	defer func() { maxLineBytes = restore }()

	s := read(t, fileD)
	if strings.Contains(body(s), plantedOverlong) {
		t.Fatalf("an overlong line reached a Turn: %s", body(s))
	}
	if s.Skipped.Overlong != 1 {
		t.Fatalf("Skipped.Overlong = %d, want 1", s.Skipped.Overlong)
	}
	// The lines either side of it are still read: one long line must never
	// cost the rest of the file.
	if got := userTexts(s); !reflect.DeepEqual(got, []string{"Before the overlong line.", "After the overlong line."}) {
		t.Fatalf("published turns = %q, want the two short lines either side of the overlong one", got)
	}
}

// TestReadSessionCountsOverlongLinesAcrossReadFragments is the same refusal
// down the OTHER path, and it is built to be discriminating rather than
// merely green.
//
// A line too long for the read buffer is discarded a fragment at a time, so
// what finally reaches the classifier is only the line's TAIL — and when the
// line's length is an exact multiple of the buffer size, that tail is the
// newline alone and trims to nothing. Classify the empty case before the
// overlong one and the refusal disappears: a line the reader could not read
// gets reported as a line that was never there, which is precisely the
// dishonesty SkipCounts exists to prevent. The generated fixture below hits
// that multiple deliberately; the checked-in one cannot, because its length
// is whatever it happens to be.
//
// The short lines either side must still publish, each reassembled from four
// fragments.
func TestReadSessionCountsOverlongLinesAcrossReadFragments(t *testing.T) {
	const (
		buffer  = 32  // bufio's floor is 16, so this is a legal size
		lineCap = 200 // above the short lines (118 bytes), below the long one
		long    = 10 * buffer
	)
	restoreMax, restoreBuf := maxLineBytes, readerSize
	maxLineBytes, readerSize = lineCap, buffer
	defer func() { maxLineBytes, readerSize = restoreMax, restoreBuf }()

	line := func(text string) string {
		return `{"type":"user","timestamp":"2026-08-04T12:00:00Z","promptSource":"typed","message":{"role":"user","content":"` + text + `"}}`
	}
	overlong := line(plantedOverlong)
	if len(overlong) > long {
		t.Fatalf("the fixture prefix is already %d bytes, over the %d target", len(overlong), long)
	}
	overlong = line(plantedOverlong + strings.Repeat("X", long-len(overlong)))
	if len(overlong) != long {
		t.Fatalf("generated line is %d bytes, want exactly %d — the empty-tail case needs an exact multiple of the buffer size", len(overlong), long)
	}

	doc := line("Before the overlong line.") + "\n" + overlong + "\n" + line("After the overlong line.") + "\n"
	path := filepath.Join(t.TempDir(), "ffffffff-0000-0000-0000-000000000006.jsonl")
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}

	s := read(t, path)
	if s.Skipped.Overlong != 1 {
		t.Fatalf("Skipped.Overlong = %d, want 1 — the refusal must survive being spread across read fragments and arriving as an empty tail", s.Skipped.Overlong)
	}
	if got := userTexts(s); !reflect.DeepEqual(got, []string{"Before the overlong line.", "After the overlong line."}) {
		t.Fatalf("published turns = %q, want the two short lines reassembled from their fragments", got)
	}
}

func TestReadSessionRecordsModels(t *testing.T) {
	s := read(t, fileA)
	want := []string{"claude-haiku-4-5", "claude-opus-5"}
	if !reflect.DeepEqual(s.Models, want) {
		t.Fatalf("Models = %q, want %q — sorted, distinct, and \"<synthetic>\" excluded", s.Models, want)
	}
	if s.ID != sessionA {
		t.Fatalf("ID = %q, want the file's basename %q", s.ID, sessionA)
	}
	if s.Path != fileA {
		t.Fatalf("Path = %q, want %q", s.Path, fileA)
	}
	if s.StartedAt != "2026-08-04T09:00:00Z" || s.EndedAt != "2026-08-04T09:13:00Z" {
		t.Fatalf("span = %s..%s, want 2026-08-04T09:00:00Z..2026-08-04T09:13:00Z (the session's whole run, skipped lines included)", s.StartedAt, s.EndedAt)
	}
}

// TestReadSessionNeverSurfacesToolResultContent is the crown constraint as a
// single assertion over every fixture: the planted secret lives in a tool
// result, and no Turn of any session may carry it — nor may any other planted
// string, each of which stands for one class of material §6.2 excludes.
//
// The cap is lowered for the whole sweep so the overlong fixture is read the
// way its own test reads it; every other fixture line is well under 200 bytes
// except session A's assistant lines, which the sub-assertions below leave to
// TestReadSessionJoinsAssistantTextBlocksOnly.
func TestReadSessionNeverSurfacesToolResultContent(t *testing.T) {
	planted := []string{
		plantedToolResult, plantedToolInput, plantedThinking, plantedAttachment,
		plantedIsMeta, plantedNoSource, plantedArray, plantedTornTail, plantedObject,
	}
	for _, path := range []string{fileA, fileB, fileC, fileD} {
		s := read(t, path)
		for _, p := range planted {
			if strings.Contains(body(s), p) {
				t.Fatalf("%s: a Turn carries %q", path, p)
			}
		}
	}

	// The overlong line only IS overlong against a lowered cap; at the
	// checked-in 16 MiB default it is an ordinary prompt, so its refusal is
	// asserted where the cap is set.
	restore := maxLineBytes
	maxLineBytes = 200
	defer func() { maxLineBytes = restore }()
	if s := read(t, fileD); strings.Contains(body(s), plantedOverlong) {
		t.Fatalf("%s: a Turn carries %q", fileD, plantedOverlong)
	}
}

func TestReadSessionMissingFileIsAnError(t *testing.T) {
	if _, err := ReadSession(filepath.Join(t.TempDir(), "nope.jsonl")); err == nil {
		t.Fatal("ReadSession on a missing file returned no error")
	}
}
