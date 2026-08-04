package milestones

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
	"unicode/utf8"
)

// GH shells out to `gh` on the OPERATOR's machine — never on a box (Global
// Constraints, Tech Stack). Run is injectable so every collector test runs
// against a fixture, never the network.
type GH struct {
	Run        func(ctx context.Context, args ...string) ([]byte, error)
	MaxPerRepo int // 0 means DefaultMax
}

// NewGH builds a GH that shells out to the real `gh` binary.
func NewGH() *GH {
	return &GH{Run: execGH, MaxPerRepo: DefaultMax}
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
	return DefaultMax
}

// tsvLines splits gh's --jq @tsv output into non-empty lines.
func tsvLines(b []byte) []string {
	var lines []string
	for _, ln := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		if strings.TrimSpace(ln) == "" {
			continue
		}
		lines = append(lines, ln)
	}
	return lines
}

// Tags lists repo's tags, capped at MaxPerRepo, then fetches the tagged
// commit's date ONLY for an id not already in seen — an id the chain
// already carries is going to be dropped by Pending regardless, so there is
// no reason to spend a gh call finding out when it happened (Idempotency:
// "tag dates fetched only for new ids").
func (g *GH) Tags(ctx context.Context, repo string, seen map[string]bool) ([]Milestone, error) {
	out, err := g.Run(ctx, "api", "repos/"+repo+"/tags", "--paginate", "--jq", ".[]|[.name,.commit.sha]|@tsv")
	if err != nil {
		return nil, fmt.Errorf("milestones: gh tags %s: %w", repo, err)
	}
	lines := tsvLines(out)
	if len(lines) > g.maxPerRepo() {
		lines = lines[:g.maxPerRepo()]
	}

	result := make([]Milestone, 0, len(lines))
	for _, ln := range lines {
		cols := strings.SplitN(ln, "\t", 2)
		if len(cols) != 2 {
			return nil, fmt.Errorf("milestones: gh tags %s: malformed line %q", repo, ln)
		}
		name, sha := cols[0], cols[1]
		id := "tag:" + repo + ":" + name
		if seen[id] {
			continue
		}
		dateOut, err := g.Run(ctx, "api", "repos/"+repo+"/commits/"+sha, "--jq", ".commit.committer.date")
		if err != nil {
			return nil, fmt.Errorf("milestones: gh tag date %s %s: %w", repo, sha, err)
		}
		date := normalizeDate(strings.TrimSpace(string(dateOut)))
		result = append(result, Milestone{
			ID:    id,
			Date:  date,
			Repo:  repo,
			Title: name,
			Ref:   "https://github.com/" + repo + "/releases/tag/" + name,
			Kind:  "tag",
		})
	}
	return result, nil
}

// MergedPRs lists repo's merged PRs on or after since, capped at
// MaxPerRepo. The merged_at!=null filter happens in the gh --jq command
// itself; the since cutoff is dynamic per call, so it is applied here.
func (g *GH) MergedPRs(ctx context.Context, repo string, since time.Time) ([]Milestone, error) {
	out, err := g.Run(ctx, "api", "repos/"+repo+"/pulls?state=closed&per_page=100&sort=updated&direction=desc",
		"--paginate", "--jq", `.[]|select(.merged_at!=null)|[.merged_at,.number,.title,.html_url]|@tsv`)
	if err != nil {
		return nil, fmt.Errorf("milestones: gh merged prs %s: %w", repo, err)
	}

	result := make([]Milestone, 0)
	for _, ln := range tsvLines(out) {
		if len(result) >= g.maxPerRepo() {
			break
		}
		cols := strings.SplitN(ln, "\t", 4)
		if len(cols) != 4 {
			return nil, fmt.Errorf("milestones: gh merged prs %s: malformed line %q", repo, ln)
		}
		mergedAt, number, title, htmlURL := cols[0], cols[1], cols[2], cols[3]
		t, err := time.Parse(time.RFC3339, mergedAt)
		if err != nil {
			return nil, fmt.Errorf("milestones: gh merged prs %s: bad merged_at %q: %w", repo, mergedAt, err)
		}
		if t.Before(since) {
			continue
		}
		result = append(result, Milestone{
			ID:    "pr:" + repo + ":" + number,
			Date:  t.UTC().Format("2006-01-02"),
			Repo:  repo,
			Title: truncateTitle(title),
			Ref:   htmlURL,
			Kind:  "pr",
		})
	}
	return result, nil
}

// truncateTitle keeps a PR title within MaxTitle bytes so an overlong title
// never makes Valid() refuse the milestone and take the whole accrual run
// down with it — the full title is still one click away at Ref on GitHub.
// The cut lands on a rune boundary at MaxTitle-3, backing up over any UTF-8
// continuation bytes, then appends "…" (3 bytes), so the result is always
// <= MaxTitle bytes and never splits a multi-byte rune.
func truncateTitle(title string) string {
	if len(title) <= MaxTitle {
		return title
	}
	limit := MaxTitle - 3
	for limit > 0 && !utf8.RuneStart(title[limit]) {
		limit--
	}
	return title[:limit] + "…"
}

// normalizeDate takes an RFC3339 timestamp (what gh's committer.date field
// gives us) and keeps only its YYYY-MM-DD prefix — Milestone.Date is a date,
// never a timestamp.
func normalizeDate(ts string) string {
	if len(ts) >= 10 {
		return ts[:10]
	}
	return ts
}
