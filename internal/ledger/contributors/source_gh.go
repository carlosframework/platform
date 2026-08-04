package contributors

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// Commit is the ONLY shape a collector returns. There is no author-email
// field on it at all: the jq projection below never asks GitHub for one,
// and a trailer's address is split at the "@" inside ParseTrailer so that
// only the domain survives the function that reads it.
type Commit struct {
	SHA       string
	Login     string // "" when GitHub cannot attribute the commit
	IsBot     bool
	CoAuthors []Trailer
}

// Trailer is one Co-Authored-By line, reduced to what identity work needs:
// the display name as written, and the domain half of the email address —
// never the local part, which never leaves ParseTrailer.
type Trailer struct {
	Name        string // the display name as the trailer wrote it
	EmailDomain string // "anthropic.com" — the local part never leaves ParseTrailer
}

// Profile is a public GitHub identity's self-written facts — §6.1's "public
// GitHub identity + self-written bio only". No email field: GitHub's users
// API returns one, and the jq projection in GH.User never asks for it.
type Profile struct{ Login, Name, Bio, URL, Avatar string }

// Source is where commits and profiles come from — implemented by GH for
// real accrual and by a fixture in tests, so every collector test runs
// against canned data rather than the network.
type Source interface {
	Commits(ctx context.Context, repo string, since time.Time) ([]Commit, error)
	User(ctx context.Context, login string) (Profile, error)
}

// GH shells out to `gh` on the OPERATOR's machine — never on a box (Global
// Constraints, Tech Stack). Run is injectable so every collector test is a
// fixture, matching internal/ledger/milestones/source_gh.go's pattern.
type GH struct {
	Run        func(ctx context.Context, args ...string) ([]byte, error)
	MaxPerRepo int // 0 means MaxCommitsPerRepo
}

// NewGH builds a GH that shells out to the real `gh` binary.
func NewGH() *GH {
	return &GH{Run: execGH, MaxPerRepo: MaxCommitsPerRepo}
}

func execGH(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "gh", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, fmt.Errorf("gh %s: %w: %s", strings.Join(args, " "), err, msg)
		}
		return nil, fmt.Errorf("gh %s: %w", strings.Join(args, " "), err)
	}
	return out, nil
}

func (g *GH) maxPerRepo() int {
	if g.MaxPerRepo > 0 {
		return g.MaxPerRepo
	}
	return MaxCommitsPerRepo
}

// commitsJQ is the redaction. It asks GitHub for exactly three facts per
// commit — the sha, the attributed login (or "" when GitHub cannot
// attribute one), whether the author account is a bot, and the raw
// Co-Authored-By trailer lines out of the commit message. The commit
// title, the rest of the message body, and every email address on the
// commit (author or committer) are never asked for, so they never enter
// this process at all.
const commitsJQ = `.[]|{sha:.sha, login:(.author.login//""), bot:((.author.type//"")=="Bot"), trailers:(.commit.message|split("\n")|map(select(test("(?i)^co-authored-by:"))))}`

// userJQ is the redaction for a profile: GitHub's users API returns an
// email field, and this projection never asks for it.
const userJQ = `{login,name,bio,html_url,avatar_url}`

type rawCommit struct {
	SHA      string   `json:"sha"`
	Login    string   `json:"login"`
	Bot      bool     `json:"bot"`
	Trailers []string `json:"trailers"`
}

// Commits lists repo's commits since `since` (all history when since is
// zero), NDJSON-decoded one object per line, and refuses — rather than
// truncates — when the scan exceeds MaxPerRepo: a source that can't be
// honestly resolved is omitted, never zeroed or guessed (Global
// Constraints), and a capped commit count silently published as the real
// count would be exactly that.
func (g *GH) Commits(ctx context.Context, repo string, since time.Time) ([]Commit, error) {
	url := "repos/" + repo + "/commits?per_page=100"
	if !since.IsZero() {
		url += "&since=" + since.UTC().Format(time.RFC3339)
	}
	out, err := g.Run(ctx, "api", url, "--paginate", "--jq", commitsJQ)
	if err != nil {
		return nil, fmt.Errorf("contributors: gh commits %s: %w", repo, err)
	}

	var result []Commit
	for i, ln := range ndjsonLines(out) {
		var rc rawCommit
		if err := json.Unmarshal([]byte(ln), &rc); err != nil {
			// Never the line's own content: a malformed line's trailers
			// field can carry a full "Co-Authored-By: Name <local@domain>"
			// string, including a real personal email address that must
			// never reach an error message (let alone a log or a report).
			// The index plus the repo is enough for an operator to find the
			// bad response by re-running with -v or against the real gh CLI.
			return nil, fmt.Errorf("contributors: gh commits %s: malformed line %d: %w", repo, i, err)
		}
		c := Commit{SHA: rc.SHA, Login: rc.Login, IsBot: rc.Bot}
		for _, t := range rc.Trailers {
			if tr, ok := ParseTrailer(t); ok {
				c.CoAuthors = append(c.CoAuthors, tr)
			}
		}
		result = append(result, c)
	}
	if len(result) > g.maxPerRepo() {
		return nil, fmt.Errorf("contributors: gh commits %s: %d commits exceeds cap %d — refusing to publish counts from a truncated commit scan", repo, len(result), g.maxPerRepo())
	}
	return result, nil
}

// User fetches one login's public profile. GitHub's email field is not in
// the projection (userJQ).
func (g *GH) User(ctx context.Context, login string) (Profile, error) {
	out, err := g.Run(ctx, "api", "users/"+login, "--jq", userJQ)
	if err != nil {
		return Profile{}, fmt.Errorf("contributors: gh user %s: %w", login, err)
	}
	var p struct {
		Login     string `json:"login"`
		Name      string `json:"name"`
		Bio       string `json:"bio"`
		HTMLURL   string `json:"html_url"`
		AvatarURL string `json:"avatar_url"`
	}
	if err := json.Unmarshal(out, &p); err != nil {
		return Profile{}, fmt.Errorf("contributors: gh user %s: malformed response: %w", login, err)
	}
	return Profile{Login: p.Login, Name: p.Name, Bio: p.Bio, URL: p.HTMLURL, Avatar: p.AvatarURL}, nil
}

// ndjsonLines splits gh's --jq output (one compact JSON object per line)
// into its non-empty lines.
func ndjsonLines(b []byte) []string {
	var lines []string
	for _, ln := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		if strings.TrimSpace(ln) == "" {
			continue
		}
		lines = append(lines, ln)
	}
	return lines
}

// trailerRe matches a Co-Authored-By trailer line case-insensitively, so
// both spellings GitHub's own tooling and Claude Code write —
// "Co-Authored-By:" and "Co-authored-by:" — are recognised the same way.
var trailerRe = regexp.MustCompile(`(?i)^co-authored-by:\s*(.+)$`)

// ParseTrailer parses one Co-Authored-By line into a Trailer, or reports ok
// = false when the line doesn't have the "Name <email>" shape a trailer
// needs. The email's local part is read here, discarded here, and never
// returned: only the domain half survives into the Trailer this function
// hands back, which is what makes ParseTrailer the whole redaction for
// AI-attribution email addresses.
func ParseTrailer(line string) (Trailer, bool) {
	m := trailerRe.FindStringSubmatch(strings.TrimSpace(line))
	if m == nil {
		return Trailer{}, false
	}
	rest := strings.TrimSpace(m[1])
	lt := strings.LastIndex(rest, "<")
	gt := strings.LastIndex(rest, ">")
	if lt < 0 || gt < 0 || gt < lt {
		return Trailer{}, false
	}
	name := strings.TrimSpace(rest[:lt])
	email := strings.TrimSpace(rest[lt+1 : gt])
	if name == "" || email == "" {
		return Trailer{}, false
	}
	// A display name that is itself an address (a pasted email used as a
	// name, deliberately or not) must never be accepted: Name is published
	// verbatim, and an "@" in it would leak an address into the payload
	// through a field this package doesn't otherwise redact at all.
	if strings.Contains(name, "@") {
		return Trailer{}, false
	}
	at := strings.LastIndex(email, "@")
	if at < 0 || at == len(email)-1 {
		return Trailer{}, false
	}
	domain := email[at+1:]
	return Trailer{Name: name, EmailDomain: domain}, true
}
