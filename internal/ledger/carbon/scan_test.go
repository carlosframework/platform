package carbon

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The fixture tree's planted strings. Every one of them is content, path,
// branch or identity data that a transcript really carries and that no
// carbon number may ever be derived from or published alongside.
const (
	fixtureSecret = "sk-ant-fixture-secret"
	fixtureCwd    = "/home/paulca/secret-workspace"
	fixtureBranch = "secret-branch-name"

	fixtureSessionA = "aaaaaaaa-0000-0000-0000-000000000001"
	fixtureSessionB = "bbbbbbbb-0000-0000-0000-000000000002"
	fixtureSessionC = "cccccccc-0000-0000-0000-000000000003"
	fixtureSessionD = "dddddddd-0000-0000-0000-000000000004"
)

// fixtureMtime is what copyFixture stamps on every file. git does not
// preserve mtimes, so a checked-in tree has whatever time the checkout gave
// it — and this package's scanner skips files by mtime. Stamping a known
// time in the copy is what makes the mtime tests assertions rather than
// accidents of when the repo was cloned.
var fixtureMtime = time.Date(2026, 8, 4, 6, 0, 0, 0, time.UTC)

// The window every base-case test scans: the whole three days the fixture
// covers, inclusive to the last nanosecond of 2026-08-03.
var (
	fixtureFrom = time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	fixtureTo   = time.Date(2026, 8, 3, 23, 59, 59, 999999999, time.UTC)
)

// copyFixture copies testdata/projects into a temp dir and stamps every file
// with fixtureMtime, returning the copy's root.
func copyFixture(t *testing.T) string {
	t.Helper()
	src := filepath.Join("testdata", "projects")
	dst := filepath.Join(t.TempDir(), "projects")
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		body, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if err := os.WriteFile(target, body, 0o644); err != nil {
			return err
		}
		return os.Chtimes(target, fixtureMtime, fixtureMtime)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

// touch sets one fixture file's mtime, for the "skipped by mtime" cases.
func touch(t *testing.T, root, rel string, when time.Time) {
	t.Helper()
	if err := os.Chtimes(filepath.Join(root, rel), when, when); err != nil {
		t.Fatal(err)
	}
}

const (
	fileA = "-home-user-proj/aaaaaaaa-0000-0000-0000-000000000001.jsonl"
	fileB = "-home-user-proj/aaaaaaaa-0000-0000-0000-000000000001/subagents/bbbbbbbb-0000-0000-0000-000000000002.jsonl"
	fileC = "-home-user-proj/cccccccc-0000-0000-0000-000000000003.jsonl"
	fileD = "-home-user-old/dddddddd-0000-0000-0000-000000000004.jsonl"
)

func scanFixture(t *testing.T) (*Scan, string) {
	t.Helper()
	root := copyFixture(t)
	s, err := ScanTranscripts(context.Background(), root, fixtureFrom, fixtureTo)
	if err != nil {
		t.Fatal(err)
	}
	return s, root
}

func day(t *testing.T, s *Scan, date string) *Day {
	t.Helper()
	d, ok := s.Days[date]
	if !ok {
		t.Fatalf("no bucket for %s; days: %v", date, s.DaysWithUsage())
	}
	return d
}

// TestScanSumsUsagePerUTCDay pins the whole fixture's arithmetic, day by day.
// Every other scan test below moves ONE thing away from these numbers, so
// this is the table the rest are read against.
func TestScanSumsUsagePerUTCDay(t *testing.T) {
	s, _ := scanFixture(t)

	want := map[string]struct {
		out, fresh, cacheRead int64
		msgs, sessions        int
	}{
		// msg_d1 only: in 5 + cache-creation 5 = 10 fresh.
		"2026-08-01": {out: 11, fresh: 10, cacheRead: 5, msgs: 1, sessions: 1},
		// msg_a1 counted ONCE despite three streaming writes and a fork copy.
		"2026-08-02": {out: 1000, fresh: 300, cacheRead: 5000, msgs: 1, sessions: 1},
		// msg_a2 (2000) + the long msg_a4 (100) + msg_a3 (3) + subagent
		// msg_b1 (500) + the fork's own msg_c1 (7); three distinct sessions
		// touched the day.
		"2026-08-03": {out: 2610, fresh: 1053, cacheRead: 183, msgs: 5, sessions: 3},
	}
	if got := len(s.Days); got != len(want) {
		t.Fatalf("scanned %d days %v, want %d", got, s.DaysWithUsage(), len(want))
	}
	for date, w := range want {
		d := day(t, s, date)
		if d.OutputTokens != w.out {
			t.Errorf("%s output tokens = %d, want %d", date, d.OutputTokens, w.out)
		}
		if d.FreshInputTokens != w.fresh {
			t.Errorf("%s fresh input tokens = %d, want %d", date, d.FreshInputTokens, w.fresh)
		}
		if d.CacheReadTokens != w.cacheRead {
			t.Errorf("%s cache read tokens = %d, want %d", date, d.CacheReadTokens, w.cacheRead)
		}
		if d.Messages != w.msgs {
			t.Errorf("%s messages = %d, want %d", date, d.Messages, w.msgs)
		}
	}

	// And the same numbers summed over the whole inclusive period.
	u := s.Sum(Period{Start: "2026-08-01", End: "2026-08-03"})
	if u.OutputTokens != 3621 || u.FreshInputTokens != 1363 || u.CacheReadTokens != 5188 {
		t.Fatalf("period sum = %+v, want out 3621 / fresh 1363 / cache-read 5188", u)
	}
	if u.Messages != 7 {
		t.Fatalf("period messages = %d, want 7", u.Messages)
	}
	// Four distinct sessions across the range: A, B (subagent), C (fork), D.
	if u.Sessions != 4 {
		t.Fatalf("period sessions = %d, want 4", u.Sessions)
	}
}

// TestScanDedupsRepeatedMessageIDs is the 2.5x over-count this parser exists
// to prevent: streaming writes the same message.id repeatedly, with the same
// usage, and summing lines counts it every time.
func TestScanDedupsRepeatedMessageIDs(t *testing.T) {
	s, _ := scanFixture(t)

	d := day(t, s, "2026-08-02")
	if d.OutputTokens != 1000 {
		t.Fatalf("2026-08-02 output tokens = %d, want 1000 — msg_a1 is written three times and must count once", d.OutputTokens)
	}
	if d.Messages != 1 {
		t.Fatalf("2026-08-02 messages = %d, want 1", d.Messages)
	}
	// Two repeats in file A, plus two lines the fork copied: four duplicates.
	if s.DuplicateMsgs != 4 {
		t.Fatalf("DuplicateMsgs = %d, want 4 (2 streaming repeats + 2 fork copies)", s.DuplicateMsgs)
	}
}

// TestScanDedupsAcrossForkedSessionFiles: resuming a session copies its
// history into a NEW file under a NEW sessionId. The dedup set is global to
// the scan for exactly this reason — a per-file set would count every
// resumed message twice.
func TestScanDedupsAcrossForkedSessionFiles(t *testing.T) {
	s, _ := scanFixture(t)

	// The fork copied msg_a1 (1000 out) and msg_a2 (2000 out) and added
	// msg_c1 (7 out). Only msg_c1 is new work.
	d := day(t, s, "2026-08-03")
	if d.OutputTokens != 2610 {
		t.Fatalf("2026-08-03 output tokens = %d, want 2610 — the fork's copies of msg_a2 must not count again", d.OutputTokens)
	}

	// Deleting the fork removes msg_c1's 7 output tokens and its session,
	// and nothing else: proof the other two lines contributed nothing.
	root := copyFixture(t)
	if err := os.Remove(filepath.Join(root, fileC)); err != nil {
		t.Fatal(err)
	}
	s2, err := ScanTranscripts(context.Background(), root, fixtureFrom, fixtureTo)
	if err != nil {
		t.Fatal(err)
	}
	if got := day(t, s2, "2026-08-03").OutputTokens; got != 2603 {
		t.Fatalf("without the fork, 2026-08-03 output tokens = %d, want 2603 (2610 - msg_c1's 7)", got)
	}
	if got := day(t, s2, "2026-08-02").OutputTokens; got != 1000 {
		t.Fatalf("without the fork, 2026-08-02 output tokens = %d, want 1000 unchanged", got)
	}
}

// TestScanCountsSubagentTranscripts: subagent files live at
// <project>/<session>/subagents/*.jsonl, two levels below the project dir,
// and are most of a busy day's spend. A shallow walk under-counts silently.
func TestScanCountsSubagentTranscripts(t *testing.T) {
	s, _ := scanFixture(t)

	if s.FilesScanned != 4 {
		t.Fatalf("FilesScanned = %d, want 4 — the subagent transcript two levels down must be walked", s.FilesScanned)
	}
	root := copyFixture(t)
	if err := os.Remove(filepath.Join(root, fileB)); err != nil {
		t.Fatal(err)
	}
	s2, err := ScanTranscripts(context.Background(), root, fixtureFrom, fixtureTo)
	if err != nil {
		t.Fatal(err)
	}
	before := day(t, s, "2026-08-03").OutputTokens
	after := day(t, s2, "2026-08-03").OutputTokens
	if before-after != 500 {
		t.Fatalf("removing the subagent transcript changed 2026-08-03 output tokens by %d, want 500", before-after)
	}
}

// TestScanCountsDistinctSessionsNotMessages: ruling 10 — a session is a
// distinct sessionId with at least one COUNTED message in the period, and
// session ids are counted, never published.
func TestScanCountsDistinctSessionsNotMessages(t *testing.T) {
	s, _ := scanFixture(t)

	// 2026-08-03 has five counted messages across three sessions.
	u := s.Sum(Period{Start: "2026-08-03", End: "2026-08-03"})
	if u.Messages != 5 {
		t.Fatalf("messages = %d, want 5", u.Messages)
	}
	if u.Sessions != 3 {
		t.Fatalf("sessions = %d, want 3 (A, the subagent B, the fork C)", u.Sessions)
	}

	// The union across days is not the sum of per-day counts: session A
	// appears on both 08-02 and 08-03 and must be one session over the range.
	two := s.Sum(Period{Start: "2026-08-02", End: "2026-08-03"})
	if two.Sessions != 3 {
		t.Fatalf("sessions over 08-02..08-03 = %d, want 3 — session A spans both days and counts once", two.Sessions)
	}
}

// TestScanSkipsFilesModifiedBeforeWindow: an append-only transcript last
// written before the window cannot hold a message inside it, so it is not
// opened at all. Cheap, and the skip is counted rather than hidden.
func TestScanSkipsFilesModifiedBeforeWindow(t *testing.T) {
	root := copyFixture(t)
	touch(t, root, fileD, time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC))

	s, err := ScanTranscripts(context.Background(), root, fixtureFrom, fixtureTo)
	if err != nil {
		t.Fatal(err)
	}
	if s.FilesSkipped != 1 {
		t.Fatalf("FilesSkipped = %d, want 1", s.FilesSkipped)
	}
	if s.FilesScanned != 3 {
		t.Fatalf("FilesScanned = %d, want 3", s.FilesScanned)
	}
	if _, ok := s.Days["2026-08-01"]; ok {
		t.Fatal("2026-08-01 has a bucket — the skipped file's contents were read after all")
	}
}

// TestScanIgnoresNonAssistantLines: the fixture's user line carries a full
// usage block of 999999s. Counting any non-assistant line would be visible
// immediately in every sum.
func TestScanIgnoresNonAssistantLines(t *testing.T) {
	s, _ := scanFixture(t)

	for date, d := range s.Days {
		if d.OutputTokens > 100000 {
			t.Fatalf("%s output tokens = %d — a non-assistant line's usage was counted", date, d.OutputTokens)
		}
	}
	if got := day(t, s, "2026-08-02").OutputTokens; got != 1000 {
		t.Fatalf("2026-08-02 output tokens = %d, want 1000", got)
	}
}

// TestScanSurvivesMalformedLines: a transcript being appended to while it is
// read can end in a half-written line, and one unparseable line must never
// cost the file's other messages.
func TestScanSurvivesMalformedLines(t *testing.T) {
	s, _ := scanFixture(t)

	// msg_a3 sits AFTER the malformed line and after the blank line in file A.
	d := day(t, s, "2026-08-03")
	if d.OutputTokens != 2610 {
		t.Fatalf("2026-08-03 output tokens = %d, want 2610 — lines after the malformed one were dropped", d.OutputTokens)
	}
	if s.FilesScanned != 4 {
		t.Fatalf("FilesScanned = %d, want 4 — a malformed line must not abandon the file", s.FilesScanned)
	}
}

// TestScanCountsOverlongLinesLoudly: a line past the cap is skipped, COUNTED,
// and the rest of the file still read. The fixture's long line is an
// ASSISTANT line carrying real usage (msg_a4: 100 output tokens), so the
// skip shows up as a measurable hole in the day rather than as nothing at
// all — silently truncating would make the day's number wrong with nothing
// to show for it.
func TestScanCountsOverlongLinesLoudly(t *testing.T) {
	// With the real 16 MiB cap, nothing in the fixture is overlong and
	// msg_a4's tokens are counted like any other message.
	full, _ := scanFixture(t)
	if full.SkippedLines != 0 {
		t.Fatalf("SkippedLines = %d under the real cap, want 0", full.SkippedLines)
	}
	if got := day(t, full, "2026-08-03").OutputTokens; got != 2610 {
		t.Fatalf("2026-08-03 output tokens = %d, want 2610", got)
	}

	// The real cap is 16 MiB; a fixture that large has no business in a repo,
	// so the cap is lowered here and the fixture carries a 2 KB line.
	swapMaxLineBytes(t, 1024)

	root := copyFixture(t)
	s, err := ScanTranscripts(context.Background(), root, fixtureFrom, fixtureTo)
	if err != nil {
		t.Fatal(err)
	}
	if s.SkippedLines != 1 {
		t.Fatalf("SkippedLines = %d, want 1", s.SkippedLines)
	}
	// Exactly msg_a4's 100 output tokens are missing — and msg_a3, which
	// comes AFTER the overlong line, is still counted, so the scan did not
	// abandon the rest of the file.
	got := day(t, s, "2026-08-03")
	if got.OutputTokens != 2510 {
		t.Fatalf("2026-08-03 output tokens = %d, want 2510 (2610 less msg_a4's 100)", got.OutputTokens)
	}
	if got.FreshInputTokens != 1043 {
		t.Fatalf("2026-08-03 fresh input = %d, want 1043 (1053 less msg_a4's 10)", got.FreshInputTokens)
	}
	if got.Messages != 4 {
		t.Fatalf("2026-08-03 messages = %d, want 4 — msg_a3 comes after the overlong line and must still be counted", got.Messages)
	}
}

// TestScanReadsLinesLongerThanTheReadBuffer covers the accumulation path the
// checked-in fixture cannot reach: a line longer than the 64 KiB bufio read
// buffer, which arrives in fragments through bufio.ErrBufferFull. Both
// sub-cases matter — under the cap the fragments must be reassembled into
// one decodable line, over it they must be discarded to the next newline
// rather than mistaken for several lines.
//
// bufio.Scanner is the thing NOT being used here: it abandons the rest of
// the file on ErrTooLong, which would cost every message after a long line.
func TestScanReadsLinesLongerThanTheReadBuffer(t *testing.T) {
	// ~128 KiB, twice the read buffer. The padding sits in a field the record
	// struct has no place for, so it is parsed past and never retained.
	pad := strings.Repeat("x", 128<<10)
	huge := `{"type":"assistant","timestamp":"2026-08-03T15:00:00Z","sessionId":"` + fixtureSessionA +
		`","pad":"` + pad + `","message":{"id":"msg_huge","usage":{"input_tokens":1,"output_tokens":9000,` +
		`"cache_creation_input_tokens":2,"cache_read_input_tokens":3}}}`
	after := `{"type":"assistant","timestamp":"2026-08-03T16:00:00Z","sessionId":"` + fixtureSessionA +
		`","message":{"id":"msg_after","usage":{"input_tokens":1,"output_tokens":5,` +
		`"cache_creation_input_tokens":0,"cache_read_input_tokens":0}}}`

	root := filepath.Join(t.TempDir(), "projects", "-home-user-huge")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "eeeeeeee-0000-0000-0000-000000000005.jsonl")
	if err := os.WriteFile(path, []byte(huge+"\n"+after+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, fixtureMtime, fixtureMtime); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(path); err != nil {
		t.Fatal(err)
	} else if fi.Size() < 64<<10 {
		t.Fatalf("the fixture line is %d bytes — it must exceed the 64 KiB read buffer or this test proves nothing", fi.Size())
	}

	t.Run("under the cap, the fragments are reassembled", func(t *testing.T) {
		s, err := ScanTranscripts(context.Background(), root, fixtureFrom, fixtureTo)
		if err != nil {
			t.Fatal(err)
		}
		if s.SkippedLines != 0 {
			t.Fatalf("SkippedLines = %d, want 0 — a 128 KiB line is well under the 16 MiB cap", s.SkippedLines)
		}
		d := day(t, s, "2026-08-03")
		if d.OutputTokens != 9005 {
			t.Fatalf("output tokens = %d, want 9005 (the 128 KiB line's 9000 plus the next line's 5)", d.OutputTokens)
		}
		if d.Messages != 2 {
			t.Fatalf("messages = %d, want 2 — the fragments must reassemble into ONE line, not several", d.Messages)
		}
	})

	t.Run("over the cap, it is skipped and reading continues", func(t *testing.T) {
		// Above the 64 KiB read buffer so the ErrBufferFull path still runs,
		// below the 128 KiB line so the cap actually fires.
		swapMaxLineBytes(t, 100<<10)

		s, err := ScanTranscripts(context.Background(), root, fixtureFrom, fixtureTo)
		if err != nil {
			t.Fatal(err)
		}
		if s.SkippedLines != 1 {
			t.Fatalf("SkippedLines = %d, want 1 — the oversize line must be counted, not silently dropped", s.SkippedLines)
		}
		d := day(t, s, "2026-08-03")
		if d.OutputTokens != 5 {
			t.Fatalf("output tokens = %d, want 5 — only the line AFTER the oversize one", d.OutputTokens)
		}
		if d.Messages != 1 {
			t.Fatalf("messages = %d, want 1 — the discarded fragments must not be read as lines of their own", d.Messages)
		}
	})
}

// TestScanRefusesTooManyFiles: "every published number is an aggregate over a
// whole window, or it is not published" — a scan that would have to stop
// early refuses, it never returns a smaller number.
func TestScanRefusesTooManyFiles(t *testing.T) {
	defer swapMaxTranscriptFiles(t, 2)()

	root := copyFixture(t)
	s, err := ScanTranscripts(context.Background(), root, fixtureFrom, fixtureTo)
	if err == nil {
		t.Fatalf("scan of 4 files under a cap of 2 succeeded with %+v — a truncated scan must be an error", s)
	}
	if s != nil {
		t.Fatalf("a refused scan returned a partial result: %+v", s)
	}
	if !strings.Contains(err.Error(), "2") {
		t.Fatalf("error %q does not name the cap it hit", err)
	}
}

// TestScanRecordsOldestFileDayFromMtimesOnly: OldestFileDay is what the
// prune horizon is eating, and it comes from mtimes — including files the
// window skipped, which are precisely the ones about to disappear.
func TestScanRecordsOldestFileDayFromMtimesOnly(t *testing.T) {
	root := copyFixture(t)
	old := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	touch(t, root, fileD, old)

	s, err := ScanTranscripts(context.Background(), root, fixtureFrom, fixtureTo)
	if err != nil {
		t.Fatal(err)
	}
	if s.OldestFileDay != "2026-07-01" {
		t.Fatalf("OldestFileDay = %q, want 2026-07-01", s.OldestFileDay)
	}
	// From mtimes ONLY: the file was never opened, so its messages are absent.
	if _, ok := s.Days["2026-08-01"]; ok {
		t.Fatal("the oldest file was read as well as stat'ed")
	}

	// With every file fresh, the oldest day is the stamped fixture mtime.
	s2, _ := scanFixture(t)
	if s2.OldestFileDay != "2026-08-04" {
		t.Fatalf("OldestFileDay = %q, want 2026-08-04", s2.OldestFileDay)
	}
}

// TestFreshInputIsInputPlusCacheCreation: cache CREATION is fresh input the
// model actually read; cache READS are not. Ruling 8.
func TestFreshInputIsInputPlusCacheCreation(t *testing.T) {
	s, _ := scanFixture(t)

	// msg_a1: input 100, cache-creation 200, cache-read 5000.
	d := day(t, s, "2026-08-02")
	if d.FreshInputTokens != 300 {
		t.Fatalf("fresh input = %d, want 300 (input 100 + cache creation 200)", d.FreshInputTokens)
	}
	if d.CacheReadTokens != 5000 {
		t.Fatalf("cache read = %d, want 5000 (cache_read_input_tokens alone)", d.CacheReadTokens)
	}
}

// TestScanDaysWithUsageIsSorted keeps the ordering contract the check verb
// and the genesis "earliest transcript day" both depend on.
func TestScanDaysWithUsageIsSorted(t *testing.T) {
	s, _ := scanFixture(t)
	got := s.DaysWithUsage()
	want := []string{"2026-08-01", "2026-08-02", "2026-08-03"}
	if len(got) != len(want) {
		t.Fatalf("DaysWithUsage() = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("DaysWithUsage() = %v, want %v", got, want)
		}
	}
}

// swapMaxLineBytes and swapMaxTranscriptFiles lower the scanner's two
// refusal thresholds so the cases they guard can be exercised against a
// fixture small enough to check into a repo. They return a restore func;
// these tests are deliberately not parallel.
// The restore is registered with t.Cleanup as well as returned, so a Fatalf
// between the swap and an inline restore cannot leak a lowered cap into
// every test that runs after it. Restoring is idempotent, so calling the
// returned func early is safe.
func swapMaxLineBytes(t *testing.T, n int) func() {
	t.Helper()
	prev := maxLineBytes
	maxLineBytes = n
	restore := func() { maxLineBytes = prev }
	t.Cleanup(restore)
	return restore
}

func swapMaxTranscriptFiles(t *testing.T, n int) func() {
	t.Helper()
	prev := maxTranscriptFiles
	maxTranscriptFiles = n
	restore := func() { maxTranscriptFiles = prev }
	t.Cleanup(restore)
	return restore
}

// TestDefaultRootPrefersEnv keeps the fixture door open for the CLI without
// letting it fall back to a real home directory silently.
func TestDefaultRootPrefersEnv(t *testing.T) {
	t.Setenv("CLAUDE_PROJECTS_DIR", "/tmp/somewhere/projects")
	got, err := DefaultRoot()
	if err != nil {
		t.Fatal(err)
	}
	if got != "/tmp/somewhere/projects" {
		t.Fatalf("DefaultRoot() = %q, want the env override", got)
	}
}

// TestSumRefusesAnInvalidPeriod is the Plan 3 carry: Sum's day comparison is
// LEXICOGRAPHIC, which is exact for zero-padded ISO dates and meaningless for
// anything else. Handed a period that Valid() would reject — a backwards
// range, an empty bound, a string that is not a day at all — the old code
// happily returned a total: an empty range summed to zero and a garbage bound
// summed whatever sorted inside it, both indistinguishable from an honest
// answer at the call site.
//
// The guard makes the refusal legible: a period this package cannot read
// yields a ZERO Usage, never a partial one. Production already calls Valid()
// before Sum (cli.go's accrue path), so this is defence in depth for the next
// caller — including the ones Plan 4 adds.
func TestSumRefusesAnInvalidPeriod(t *testing.T) {
	s, _ := scanFixture(t)
	// The fixture really does have numbers to lose, or this test proves
	// nothing about the guard.
	if got := s.Sum(Period{Start: "2026-08-01", End: "2026-08-03"}); got.OutputTokens == 0 {
		t.Fatal("the fixture scan summed to nothing over a valid period")
	}

	for _, p := range []Period{
		{Start: "2026-08-03", End: "2026-08-01"}, // ends before it starts
		{Start: "", End: ""},                     // no bounds at all
		{Start: "2026-08-01", End: ""},           // half a range
		{Start: "not-a-day", End: "2026-08-03"},  // not a date
		{Start: "2026-08-01", End: "2026-13-99"}, // shaped like one, isn't one
	} {
		got := s.Sum(p)
		if got != (Usage{}) {
			t.Fatalf("Sum(%+v) = %+v, want a zero Usage — a period this package cannot read must produce no number at all, not a lexicographic accident", p, got)
		}
	}
}
