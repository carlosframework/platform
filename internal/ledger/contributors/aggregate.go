package contributors

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// DefaultAIURL is what an AI contributor's url defaults to when the overlay
// doesn't override it — there is no GitHub profile to read one from.
const DefaultAIURL = "https://claude.com/claude-code"

var slugNonAlnum = regexp.MustCompile(`[^a-z0-9]+`)

// slug turns a trailer display name into the stable part of an "ai:" id:
// lowercase, non-alphanumeric runs collapsed to a single hyphen, no leading
// or trailing hyphen. "Claude Fable 5" -> "claude-fable-5".
func slug(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	s = slugNonAlnum.ReplaceAllString(s, "-")
	return strings.Trim(s, "-")
}

// Aggregate turns collected commits into contributor rows. commits is keyed
// by repo (as collected across every repo this run aggregates); profiles is
// keyed by GitHub login, one entry per surviving human login.
//
// Identity rules (spec §6.1, plan rulings #15/#18):
//   - Humans: id = "gh:" + login, kind human, every field from the fetched
//     profile.
//   - AI: one row per TRAILER DISPLAY NAME whose email domain matches
//     aiDomain, case-insensitively on both the trailer keyword (handled by
//     ParseTrailer) and the domain; id = "ai:" + slug(name). Which model did
//     the work is the interesting fact, so distinct display names never
//     merge into one row.
//   - A commit counts once per identity: a commit naming the same identity
//     twice (two trailers for the same AI name, or a human login that is
//     also its own committer) still adds exactly one to that identity's
//     count.
//   - Bot accounts and commits GitHub could not attribute count toward
//     nobody and appear nowhere — there is no repo total for that omission
//     to silently shrink.
//
// Sort is (commits desc, id asc), matching the published order.
func Aggregate(commits map[string][]Commit, profiles map[string]Profile, aiDomain string) ([]Contributor, error) {
	counts := make(map[string]int)
	kind := make(map[string]string)
	aiName := make(map[string]string) // id -> display name, first occurrence wins

	for _, repoCommits := range commits {
		for _, c := range repoCommits {
			if c.IsBot {
				continue
			}
			countedThisCommit := make(map[string]bool)

			if c.Login != "" {
				id := idHumanPrefix + c.Login
				if !countedThisCommit[id] {
					counts[id]++
					kind[id] = KindHuman
					countedThisCommit[id] = true
				}
			}
			for _, tr := range c.CoAuthors {
				if !strings.EqualFold(tr.EmailDomain, aiDomain) {
					continue
				}
				s := slug(tr.Name)
				if s == "" {
					continue
				}
				id := idAIPrefix + s
				if !countedThisCommit[id] {
					counts[id]++
					kind[id] = KindAI
					countedThisCommit[id] = true
				}
				if _, ok := aiName[id]; !ok {
					aiName[id] = tr.Name
				}
			}
		}
	}

	if len(counts) > MaxContributors {
		return nil, fmt.Errorf("contributors: %d distinct contributors exceeds cap %d", len(counts), MaxContributors)
	}

	out := make([]Contributor, 0, len(counts))
	for id, n := range counts {
		c := Contributor{ID: id, Kind: kind[id], Commits: n}
		if kind[id] == KindHuman {
			login := strings.TrimPrefix(id, idHumanPrefix)
			p, ok := profiles[login]
			if !ok {
				return nil, fmt.Errorf("contributors: no profile fetched for human login %q", login)
			}
			c.Name = p.Name
			if c.Name == "" {
				c.Name = p.Login
			}
			c.Bio = p.Bio
			c.URL = p.URL
			c.Avatar = p.Avatar
		} else {
			c.Name = aiName[id]
			c.URL = DefaultAIURL
		}
		out = append(out, c)
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Commits != out[j].Commits {
			return out[i].Commits > out[j].Commits
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}
