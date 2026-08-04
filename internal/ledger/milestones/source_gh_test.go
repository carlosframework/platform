package milestones

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func mustReadTestdata(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// fakeGHRun simulates `gh api ... --jq ...` against the local fixtures — it
// understands exactly the three command shapes GH issues (tags list, one
// tag's commit date, merged PRs list) and applies the SAME transform real
// gh's --jq flag would, so GH.Tags/MergedPRs are exercised against
// realistic GitHub API JSON without ever touching the network. Anything
// else asked of it is a test bug, not a network call to make.
type fakeGHRun struct {
	t          *testing.T
	tagsCalls  int
	prCalls    int
	dateCalls  []string // shas fetched, in call order
	commitData map[string][]byte

	// lastTagsArgs/lastPRArgs/lastDateArgs record the exact args of the most
	// recent call of each kind — so a test can assert the collector still
	// issues the EXACT gh command (endpoint and --jq expression) the plan
	// specifies, not merely that some plausible-looking TSV came back
	// (which the fixture helpers below would produce regardless of what GH
	// actually asked for).
	lastTagsArgs []string
	lastPRArgs   []string
	lastDateArgs []string
}

func newFakeGHRun(t *testing.T) *fakeGHRun {
	return &fakeGHRun{t: t, commitData: map[string][]byte{
		"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa": mustReadTestdata(t, "commit.json"),
	}}
}

func (f *fakeGHRun) Run(ctx context.Context, args ...string) ([]byte, error) {
	joined := strings.Join(args, " ")
	switch {
	case strings.Contains(joined, "/commits/"):
		f.lastDateArgs = append([]string(nil), args...)
		var sha string
		for _, a := range args {
			if strings.Contains(a, "/commits/") {
				parts := strings.Split(a, "/commits/")
				sha = parts[len(parts)-1]
			}
		}
		f.dateCalls = append(f.dateCalls, sha)
		data, ok := f.commitData[sha]
		if !ok {
			return nil, fmt.Errorf("fakeGHRun: no fixture commit data for sha %q — this date should not have been fetched", sha)
		}
		return commitDateTSVFromFixture(f.t, data), nil
	case strings.Contains(joined, "/tags"):
		f.lastTagsArgs = append([]string(nil), args...)
		f.tagsCalls++
		return tagsTSVFromFixture(f.t), nil
	case strings.Contains(joined, "/pulls"):
		f.lastPRArgs = append([]string(nil), args...)
		f.prCalls++
		return pullsTSVFromFixture(f.t), nil
	}
	return nil, fmt.Errorf("fakeGHRun: unexpected args %v", args)
}

type tagFixture struct {
	Name   string `json:"name"`
	Commit struct {
		SHA string `json:"sha"`
	} `json:"commit"`
}

// tagsTSVFromFixture mimics `--jq '.[]|[.name,.commit.sha]|@tsv'` over
// testdata/tags.json.
func tagsTSVFromFixture(t *testing.T) []byte {
	t.Helper()
	var tags []tagFixture
	if err := json.Unmarshal(mustReadTestdata(t, "tags.json"), &tags); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, tg := range tags {
		fmt.Fprintf(&b, "%s\t%s\n", tg.Name, tg.Commit.SHA)
	}
	return []byte(b.String())
}

type commitFixture struct {
	Commit struct {
		Committer struct {
			Date string `json:"date"`
		} `json:"committer"`
	} `json:"commit"`
}

// commitDateTSVFromFixture mimics `--jq .commit.committer.date` over one
// commit fixture.
func commitDateTSVFromFixture(t *testing.T, raw []byte) []byte {
	t.Helper()
	var c commitFixture
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	return []byte(c.Commit.Committer.Date + "\n")
}

type pullFixture struct {
	Number   int     `json:"number"`
	Title    string  `json:"title"`
	HTMLURL  string  `json:"html_url"`
	MergedAt *string `json:"merged_at"`
}

// pullsTSVFromFixture mimics
// `--jq '.[]|select(.merged_at!=null)|[.merged_at,.number,.title,.html_url]|@tsv'`
// over testdata/pulls.json — the merged_at!=null filter happens here,
// exactly as it happens server-side for the real gh invocation; GH.MergedPRs
// itself only ever sees already-merged rows.
func pullsTSVFromFixture(t *testing.T) []byte {
	t.Helper()
	var pulls []pullFixture
	if err := json.Unmarshal(mustReadTestdata(t, "pulls.json"), &pulls); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, p := range pulls {
		if p.MergedAt == nil {
			continue
		}
		fmt.Fprintf(&b, "%s\t%d\t%s\t%s\n", *p.MergedAt, p.Number, p.Title, p.HTMLURL)
	}
	return []byte(b.String())
}

const testRepo = "carlosframework/platform"

func TestGHTagsParsesFixture(t *testing.T) {
	fake := newFakeGHRun(t)
	g := &GH{Run: fake.Run, MaxPerRepo: DefaultMax}

	// v0.4.0 and v0.3.0 are already known (chain dedup); only v0.5.0 is new,
	// so it is the only one this call needs a fixture date for.
	seen := map[string]bool{
		"tag:" + testRepo + ":v0.4.0": true,
		"tag:" + testRepo + ":v0.3.0": true,
	}
	got, err := g.Tags(context.Background(), testRepo, seen)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d tags, want exactly the one new tag: %+v", len(got), got)
	}
	m := got[0]
	if m.ID != "tag:"+testRepo+":v0.5.0" {
		t.Fatalf("id = %q, want tag:%s:v0.5.0", m.ID, testRepo)
	}
	if m.Kind != "tag" {
		t.Fatalf("kind = %q, want tag", m.Kind)
	}
	if m.Repo != testRepo {
		t.Fatalf("repo = %q, want %s", m.Repo, testRepo)
	}
	if m.Date != "2026-08-02" {
		t.Fatalf("date = %q, want 2026-08-02 (from the commit fixture's committer date)", m.Date)
	}
	if m.Ref != "https://github.com/"+testRepo+"/releases/tag/v0.5.0" {
		t.Fatalf("ref = %q", m.Ref)
	}
	if err := m.Valid(); err != nil {
		t.Fatalf("collected tag milestone failed Valid(): %v", err)
	}

	// Pin the EXACT gh commands, not just their plausible-looking TSV
	// output: a silently changed --jq expression or endpoint must fail this
	// suite, not slip through because the fixture helper still produces
	// TSV that happens to parse.
	wantTagsArgs := []string{"api", "repos/" + testRepo + "/tags", "--paginate", "--jq", ".[]|[.name,.commit.sha]|@tsv"}
	if !reflect.DeepEqual(fake.lastTagsArgs, wantTagsArgs) {
		t.Fatalf("tags gh args = %v, want %v", fake.lastTagsArgs, wantTagsArgs)
	}
	wantDateArgs := []string{"api", "repos/" + testRepo + "/commits/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "--jq", ".commit.committer.date"}
	if !reflect.DeepEqual(fake.lastDateArgs, wantDateArgs) {
		t.Fatalf("commit date gh args = %v, want %v", fake.lastDateArgs, wantDateArgs)
	}
}

// TestGHTagDatesFetchedOnlyForNewIDs pins the Idempotency section's own
// claim literally: a tag date is fetched only for an id not already in
// `seen`, and a re-run where everything is already known costs zero
// additional date calls.
func TestGHTagDatesFetchedOnlyForNewIDs(t *testing.T) {
	idV5 := "tag:" + testRepo + ":v0.5.0"
	idV4 := "tag:" + testRepo + ":v0.4.0"
	idV3 := "tag:" + testRepo + ":v0.3.0"

	fake := newFakeGHRun(t)
	g := &GH{Run: fake.Run, MaxPerRepo: DefaultMax}

	seen := map[string]bool{idV4: true, idV3: true}
	got, err := g.Tags(context.Background(), testRepo, seen)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != idV5 {
		t.Fatalf("got = %+v, want exactly the one new tag v0.5.0", got)
	}
	if len(fake.dateCalls) != 1 || fake.dateCalls[0] != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
		t.Fatalf("dateCalls = %v, want exactly one call, for v0.5.0's sha", fake.dateCalls)
	}

	// A re-run where every tag is now known: zero date calls, and zero
	// results — matching "a re-run costs two calls per repo" (tags list +
	// merged PRs list only).
	fake.dateCalls = nil
	seenAll := map[string]bool{idV5: true, idV4: true, idV3: true}
	got2, err := g.Tags(context.Background(), testRepo, seenAll)
	if err != nil {
		t.Fatal(err)
	}
	if len(got2) != 0 {
		t.Fatalf("got2 = %+v, want no new tags on a re-run", got2)
	}
	if len(fake.dateCalls) != 0 {
		t.Fatalf("dateCalls = %v, want zero calls on a re-run with nothing new", fake.dateCalls)
	}
}

// TestGHMergedPRsSkipsUnmerged proves BOTH halves: the exact gh command GH
// issues (endpoint and --jq expression, including the select(.merged_at!=
// null) clause that does the actual unmerged-skipping server-side) and the
// resulting behaviour. Asserting only the fixture's TSV output would prove
// pullsTSVFromFixture's own select(.merged_at!=null) filter works, not that
// GH.MergedPRs still asks gh for it — a silently changed --jq expression
// must fail this suite.
func TestGHMergedPRsSkipsUnmerged(t *testing.T) {
	fake := newFakeGHRun(t)
	g := &GH{Run: fake.Run, MaxPerRepo: DefaultMax}
	got, err := g.MergedPRs(context.Background(), testRepo, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range got {
		if strings.Contains(m.Title, "Unmerged") {
			t.Fatalf("got %+v, an unmerged PR must never appear in merged PRs", got)
		}
	}

	wantArgs := []string{
		"api", "repos/" + testRepo + "/pulls?state=closed&per_page=100&sort=updated&direction=desc",
		"--paginate", "--jq", `.[]|select(.merged_at!=null)|[.merged_at,.number,.title,.html_url]|@tsv`,
	}
	if !reflect.DeepEqual(fake.lastPRArgs, wantArgs) {
		t.Fatalf("merged PRs gh args = %v, want %v", fake.lastPRArgs, wantArgs)
	}
}

func TestGHMergedPRsRespectsSince(t *testing.T) {
	fake := newFakeGHRun(t)
	g := &GH{Run: fake.Run, MaxPerRepo: DefaultMax}
	since := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	got, err := g.MergedPRs(context.Background(), testRepo, since)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "pr:"+testRepo+":42" {
		t.Fatalf("got = %+v, want exactly PR 42 (merged after -since, the other merged PR is before it)", got)
	}
	if got[0].Date != "2026-07-15" {
		t.Fatalf("date = %q, want 2026-07-15", got[0].Date)
	}
	if err := got[0].Valid(); err != nil {
		t.Fatalf("collected PR milestone failed Valid(): %v", err)
	}
}

// overlongTitleRun is a fakeGHRun that answers the merged-PRs shape with a
// single row whose title is deliberately over MaxTitle bytes and ends in a
// multi-byte rune, so a naive byte-slice truncation would split it.
type overlongTitleRun struct {
	title string
}

func (o overlongTitleRun) Run(ctx context.Context, args ...string) ([]byte, error) {
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "/pulls") {
		return nil, fmt.Errorf("overlongTitleRun: unexpected args %v", args)
	}
	line := fmt.Sprintf("2026-07-15T00:00:00Z\t42\t%s\thttps://github.com/%s/pull/42\n", o.title, testRepo)
	return []byte(line), nil
}

func TestGHMergedPRsTruncatesOverlongTitleOnRuneBoundary(t *testing.T) {
	// Build a title well over MaxTitle bytes with a two-byte rune (é)
	// straddling byte offset MaxTitle-3=197 (196 ASCII bytes, then é's two
	// bytes at 196-197) — a blind byte cut at MaxTitle-3 would keep é's
	// leading byte but drop its continuation byte, producing invalid UTF-8.
	title := strings.Repeat("a", 196) + "é" + strings.Repeat("b", 10)
	g := &GH{Run: overlongTitleRun{title: title}.Run, MaxPerRepo: DefaultMax}

	got, err := g.MergedPRs(context.Background(), testRepo, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d milestones, want 1", len(got))
	}
	gotTitle := got[0].Title
	if len(gotTitle) > MaxTitle {
		t.Fatalf("truncated title is %d bytes, want <= MaxTitle=%d", len(gotTitle), MaxTitle)
	}
	if !strings.HasSuffix(gotTitle, "…") {
		t.Fatalf("truncated title = %q, want it to end in the ellipsis", gotTitle)
	}
	if !utf8.ValidString(gotTitle) {
		t.Fatalf("truncated title %q is not valid UTF-8 — the cut split a rune", gotTitle)
	}
	// The original title must not itself have been valid UTF-8-safe to
	// slice blindly at MaxTitle-3 — assert the truncation actually
	// shortened it, so this test would fail if truncation were a no-op.
	if len(gotTitle) >= len(title) {
		t.Fatalf("title was not truncated: got %d bytes, original was %d", len(gotTitle), len(title))
	}
	if got[0].Ref != "https://github.com/"+testRepo+"/pull/42" {
		t.Fatalf("ref = %q, want the full PR URL regardless of title truncation", got[0].Ref)
	}
}

func TestGHMergedPRsTruncationStillValidates(t *testing.T) {
	title := strings.Repeat("x", MaxTitle+50)
	g := &GH{Run: overlongTitleRun{title: title}.Run, MaxPerRepo: DefaultMax}

	got, err := g.MergedPRs(context.Background(), testRepo, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d milestones, want 1", len(got))
	}
	if err := got[0].Valid(); err != nil {
		t.Fatalf("truncated milestone failed Valid(): %v — an overlong title must not refuse the whole accrual", err)
	}
}

func TestGHCapsPerRepo(t *testing.T) {
	fake := newFakeGHRun(t)
	g := &GH{Run: fake.Run, MaxPerRepo: 1}

	got, err := g.Tags(context.Background(), testRepo, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) > 1 {
		t.Fatalf("got %d tags, want at most MaxPerRepo=1: %+v", len(got), got)
	}

	got2, err := g.MergedPRs(context.Background(), testRepo, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got2) > 1 {
		t.Fatalf("got %d merged PRs, want at most MaxPerRepo=1: %+v", len(got2), got2)
	}
}

func TestGHSurfacesCommandError(t *testing.T) {
	wantErr := errors.New("boom: gh not authenticated")
	g := &GH{
		Run:        func(ctx context.Context, args ...string) ([]byte, error) { return nil, wantErr },
		MaxPerRepo: DefaultMax,
	}
	if _, err := g.Tags(context.Background(), testRepo, nil); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("Tags error = %v, want the underlying gh error surfaced", err)
	}
	if _, err := g.MergedPRs(context.Background(), testRepo, time.Time{}); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("MergedPRs error = %v, want the underlying gh error surfaced", err)
	}
}
