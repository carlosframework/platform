package contributors

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

func mustReadTestdata(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

const testRepo = "carlosframework/platform"

// fakeGHCommit mirrors the REAL GitHub commits-API shape (a subset of the
// fields), including emails on both the commit-author and commit-committer
// objects — the projection must provably never reach them.
type fakeGHCommit struct {
	SHA    string `json:"sha"`
	Commit struct {
		Message string `json:"message"`
	} `json:"commit"`
	Author *struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"author"`
}

var fakeTrailerRe = regexp.MustCompile(`(?i)^co-authored-by:`)

// commitsNDJSONFromFixture mimics the REAL gh --jq projection
// (commitsJQ, source_gh.go) over testdata/commits.json: one compact JSON
// object per commit, carrying only sha, login, bot and raw trailer lines —
// exactly what the real `--jq` expression would produce, so GH.Commits is
// exercised against realistic GitHub API JSON (author emails included)
// without ever touching the network or the emails.
func commitsNDJSONFromFixture(t *testing.T) []byte {
	t.Helper()
	var commits []fakeGHCommit
	if err := json.Unmarshal(mustReadTestdata(t, "commits.json"), &commits); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, c := range commits {
		login, bot := "", false
		if c.Author != nil {
			login = c.Author.Login
			bot = c.Author.Type == "Bot"
		}
		var trailers []string
		for _, ln := range strings.Split(c.Commit.Message, "\n") {
			if fakeTrailerRe.MatchString(ln) {
				trailers = append(trailers, ln)
			}
		}
		row := rawCommit{SHA: c.SHA, Login: login, Bot: bot, Trailers: trailers}
		rowB, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(rowB)
		b.WriteByte('\n')
	}
	return []byte(b.String())
}

// userJSONFromFixture mimics the REAL gh --jq projection (userJQ,
// source_gh.go) over testdata/user.json: login, name, bio, html_url,
// avatar_url only — the fixture's email field must never survive it.
func userJSONFromFixture(t *testing.T) []byte {
	t.Helper()
	var u struct {
		Login     string `json:"login"`
		Name      string `json:"name"`
		Bio       string `json:"bio"`
		HTMLURL   string `json:"html_url"`
		AvatarURL string `json:"avatar_url"`
	}
	if err := json.Unmarshal(mustReadTestdata(t, "user.json"), &u); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(u)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// fakeGHRun simulates `gh api ... --jq ...` against the local fixtures,
// recording the exact args of the most recent call of each kind so a test
// can assert GH still issues the EXACT gh command the plan specifies, not
// merely that some plausible-looking NDJSON came back.
type fakeGHRun struct {
	t              *testing.T
	commitsCalls   int
	userCalls      int
	lastCommitArgs []string
	lastUserArgs   []string
}

func newFakeGHRun(t *testing.T) *fakeGHRun { return &fakeGHRun{t: t} }

func (f *fakeGHRun) Run(ctx context.Context, args ...string) ([]byte, error) {
	joined := strings.Join(args, " ")
	switch {
	case strings.Contains(joined, "/commits?"):
		f.lastCommitArgs = append([]string(nil), args...)
		f.commitsCalls++
		return commitsNDJSONFromFixture(f.t), nil
	case strings.Contains(joined, "users/"):
		f.lastUserArgs = append([]string(nil), args...)
		f.userCalls++
		return userJSONFromFixture(f.t), nil
	}
	return nil, errors.New("fakeGHRun: unexpected args " + joined)
}

// TestGHCommitsProjectsOnlyLoginAndTrailers pins the exact gh command
// (endpoint and --jq expression) AND proves the fixture's planted commit
// emails cannot be reached by it: the fixture's author/committer email
// fields exist in testdata/commits.json but GH.Commits' own --jq expression
// never asks for them, so they never enter this process.
func TestGHCommitsProjectsOnlyLoginAndTrailers(t *testing.T) {
	fake := newFakeGHRun(t)
	g := &GH{Run: fake.Run, MaxPerRepo: MaxCommitsPerRepo}

	commits, err := g.Commits(context.Background(), testRepo, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(commits) != 6 {
		t.Fatalf("got %d commits, want 6 (matching testdata/commits.json): %+v", len(commits), commits)
	}

	wantArgs := []string{
		"api", "repos/" + testRepo + "/commits?per_page=100", "--paginate", "--jq",
		`.[]|{sha:.sha, login:(.author.login//""), bot:((.author.type//"")=="Bot"), trailers:(.commit.message|split("\n")|map(select(test("(?i)^co-authored-by:"))))}`,
	}
	if !reflect.DeepEqual(fake.lastCommitArgs, wantArgs) {
		t.Fatalf("commits gh args = %v, want %v", fake.lastCommitArgs, wantArgs)
	}

	for _, c := range commits {
		raw, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "@") {
			t.Fatalf("commit %s carries an @ — Commit/Trailer never store an email, only a domain: %s", c.SHA, raw)
		}
	}
}

func TestGHCommitsRespectsSince(t *testing.T) {
	fake := newFakeGHRun(t)
	g := &GH{Run: fake.Run, MaxPerRepo: MaxCommitsPerRepo}
	since := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := g.Commits(context.Background(), testRepo, since); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fake.lastCommitArgs[1], "&since=2026-01-01T00:00:00Z") {
		t.Fatalf("commits gh endpoint = %q, want it to carry &since=2026-01-01T00:00:00Z", fake.lastCommitArgs[1])
	}
}

func TestGHCommitsRefusesOverCap(t *testing.T) {
	fake := newFakeGHRun(t)
	g := &GH{Run: fake.Run, MaxPerRepo: 3} // fixture has 6 commits

	_, err := g.Commits(context.Background(), testRepo, time.Time{})
	if err == nil {
		t.Fatal("want an error for a commit count over MaxPerRepo, got nil")
	}
	if !strings.Contains(err.Error(), "refusing to publish counts from a truncated commit scan") {
		t.Fatalf("error = %v, want it to refuse rather than truncate", err)
	}
}

func TestGHCommitsSurfacesCommandError(t *testing.T) {
	wantErr := errors.New("boom: gh not authenticated")
	g := &GH{
		Run:        func(ctx context.Context, args ...string) ([]byte, error) { return nil, wantErr },
		MaxPerRepo: MaxCommitsPerRepo,
	}
	if _, err := g.Commits(context.Background(), testRepo, time.Time{}); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("Commits error = %v, want the underlying gh error surfaced", err)
	}
	if _, err := g.User(context.Background(), "paulca"); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("User error = %v, want the underlying gh error surfaced", err)
	}
}

// TestGHUserProjectionOmitsEmail pins the exact gh command for a profile
// fetch and proves the fixture's planted email (testdata/user.json) is not
// reachable through it.
func TestGHUserProjectionOmitsEmail(t *testing.T) {
	fake := newFakeGHRun(t)
	g := &GH{Run: fake.Run, MaxPerRepo: MaxCommitsPerRepo}

	p, err := g.User(context.Background(), "paulca")
	if err != nil {
		t.Fatal(err)
	}
	if p.Login != "paulca" || p.Name != "Paul Campbell" {
		t.Fatalf("profile = %+v, not populated from the fixture", p)
	}

	wantArgs := []string{"api", "users/paulca", "--jq", `{login,name,bio,html_url,avatar_url}`}
	if !reflect.DeepEqual(fake.lastUserArgs, wantArgs) {
		t.Fatalf("user gh args = %v, want %v", fake.lastUserArgs, wantArgs)
	}

	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "octocat@example.com") {
		t.Fatalf("profile payload %s contains the fixture's email — privacy boundary violated", raw)
	}
	if strings.Contains(string(raw), "@") {
		t.Fatalf("profile payload %s contains an @ — Profile has no email field", raw)
	}
}

func TestParseTrailerKeepsDomainNotEmail(t *testing.T) {
	tr, ok := ParseTrailer("Co-Authored-By: Claude Fable 5 <noreply@anthropic.com>")
	if !ok {
		t.Fatal("ParseTrailer returned ok=false for a well-formed trailer")
	}
	if tr.Name != "Claude Fable 5" {
		t.Fatalf("Name = %q, want %q", tr.Name, "Claude Fable 5")
	}
	if tr.EmailDomain != "anthropic.com" {
		t.Fatalf("EmailDomain = %q, want %q", tr.EmailDomain, "anthropic.com")
	}
	raw, err := json.Marshal(tr)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "noreply") {
		t.Fatalf("Trailer JSON %s carries the email's local part — must never survive ParseTrailer", raw)
	}
}

func TestParseTrailerAcceptsBothSpellings(t *testing.T) {
	a, okA := ParseTrailer("Co-Authored-By: Claude Opus 5 <noreply@anthropic.com>")
	b, okB := ParseTrailer("Co-authored-by: Claude Opus 5 <noreply@anthropic.com>")
	if !okA || !okB {
		t.Fatalf("ok = %v, %v, want both spellings accepted", okA, okB)
	}
	if a != b {
		t.Fatalf("a = %+v, b = %+v, want both spellings to parse identically", a, b)
	}
}

func TestParseTrailerRejectsMalformedLines(t *testing.T) {
	for _, line := range []string{
		"",
		"just some text",
		"Co-Authored-By: no angle brackets at all",
		"Co-Authored-By: Name <no-at-sign>",
		"Signed-off-by: Someone <someone@example.com>",
		"Co-Authored-By: someone@evil.example <noreply@anthropic.com>",
	} {
		if _, ok := ParseTrailer(line); ok {
			t.Fatalf("ParseTrailer(%q) = ok, want a rejection", line)
		}
	}
}

// TestParseTrailerRejectsNameContainingAt is IMPORTANT review finding #6: a
// display name that is itself an address (e.g. copy-pasted email-as-name)
// must not publish an @ into the payload via the name field — ParseTrailer
// is the one place that can catch it, so it refuses the whole trailer
// rather than accept a name carrying one.
func TestParseTrailerRejectsNameContainingAt(t *testing.T) {
	if _, ok := ParseTrailer("Co-Authored-By: someone@evil.example <noreply@anthropic.com>"); ok {
		t.Fatal("ParseTrailer accepted a display name containing @ — want ok=false")
	}
}

// TestGHCommitsMalformedLineErrorNamesIndexNotContent is CRITICAL review
// finding #1: the raw NDJSON line for a malformed commit can carry a full
// "Co-Authored-By: Name <local@domain>" trailer string — including a real
// personal email address that was never meant to leave this process. The
// error must name the line's index and the repo, never the line's content.
func TestGHCommitsMalformedLineErrorNamesIndexNotContent(t *testing.T) {
	const plantedEmail = "leaked-personal-address@example.com"
	g := &GH{
		Run: func(ctx context.Context, args ...string) ([]byte, error) {
			// First line is well-formed; the second is malformed JSON that
			// still carries a planted email in its raw bytes — the shape a
			// truncated or corrupted gh response could plausibly take.
			return []byte(
				`{"sha":"a","login":"x","bot":false,"trailers":[]}` + "\n" +
					`{"sha":"b","login":"y","bot":false,"trailers":["Co-Authored-By: Someone <` + plantedEmail + `>"]` + "\n", // missing closing brace
			), nil
		},
		MaxPerRepo: MaxCommitsPerRepo,
	}
	_, err := g.Commits(context.Background(), testRepo, time.Time{})
	if err == nil {
		t.Fatal("want an error for a malformed NDJSON line, got nil")
	}
	if strings.Contains(err.Error(), "@") {
		t.Fatalf("error = %v, must never contain an @ — the raw line content (which can carry a real email) must not be echoed into an error message", err)
	}
	if strings.Contains(err.Error(), plantedEmail) {
		t.Fatalf("error = %v, must never contain the planted email", err)
	}
	if !strings.Contains(err.Error(), "1") {
		t.Fatalf("error = %v, want it to name the malformed line's index (1, the second line)", err)
	}
	if !strings.Contains(err.Error(), testRepo) {
		t.Fatalf("error = %v, want it to name the repo", err)
	}
}
