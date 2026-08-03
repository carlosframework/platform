// Package milestones collects a public history of the project's own
// progress — git tags and merged PRs across a set of repos, plus a curated
// overlay of non-repo milestones — and appends only what a ledger chain
// doesn't already have (§3.6).
//
// Spec: docs/superpowers/specs/2026-08-03-open-ledgers-design.md §3.6.
package milestones

import (
	"context"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"
)

const Schema = 1

const (
	MaxTitle     = 200
	MaxRef       = 300
	DefaultMax   = 200
	MaxChainWalk = 10000
)

// Milestone is the entry PAYLOAD, one entry per milestone. The spec's shape
// {date, repo, title, ref} plus two fields it needs to be operable:
//
//	id   — the dedup key, stable across runs and machines; without it,
//	       "append only what's new" is guesswork.
//	kind — what sort of milestone this is, so the page can group and label
//	       without re-parsing refs.
type Milestone struct {
	ID    string `json:"id"`   // "tag:<owner>/<repo>:<name>" | "pr:<owner>/<repo>:<number>" | "curated:<slug>"
	Date  string `json:"date"` // YYYY-MM-DD, UTC
	Repo  string `json:"repo"` // "carlosframework/platform"; "" for curated non-repo milestones
	Title string `json:"title"`
	Ref   string `json:"ref"`  // https URL, or a repo-relative doc path for curated entries
	Kind  string `json:"kind"` // "tag" | "pr" | "curated"
}

var dateShapeRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

var validKinds = map[string]bool{"tag": true, "pr": true, "curated": true}

// Valid checks everything the privacy boundary and the wire caps require
// before a Milestone is ever marshalled into a chain entry: a real
// YYYY-MM-DD date, a known kind, sizes within cap, a non-empty title, and a
// ref that is either an https:// URL or a clean repo-relative path — never
// an email address and never an absolute filesystem path (Global
// Constraints §6.1: milestones publish public GitHub facts only).
func (m Milestone) Valid() error {
	if m.ID == "" {
		return fmt.Errorf("milestones: empty id")
	}
	if !dateShapeRe.MatchString(m.Date) {
		return fmt.Errorf("milestones: %q: date %q is not YYYY-MM-DD", m.ID, m.Date)
	}
	if _, err := time.Parse("2006-01-02", m.Date); err != nil {
		return fmt.Errorf("milestones: %q: date %q is not a real date: %w", m.ID, m.Date, err)
	}
	if !validKinds[m.Kind] {
		return fmt.Errorf("milestones: %q: kind %q, want one of tag, pr, curated", m.ID, m.Kind)
	}
	if strings.TrimSpace(m.Title) == "" {
		return fmt.Errorf("milestones: %q: empty title", m.ID)
	}
	if len(m.Title) > MaxTitle {
		return fmt.Errorf("milestones: %q: title exceeds %d bytes", m.ID, MaxTitle)
	}
	if len(m.Ref) > MaxRef {
		return fmt.Errorf("milestones: %q: ref exceeds %d bytes", m.ID, MaxRef)
	}
	// tag and pr milestones are always sourced from GitHub, so their ref is
	// always a real https URL — a relative-path ref on one of those is a
	// collector bug, not a legitimate curated doc reference. Only curated
	// milestones (the ones this package doesn't fetch from anywhere) may
	// point at a repo-relative doc path instead.
	allowRelative := m.Kind == "curated"
	if err := validRef(m.Ref, allowRelative); err != nil {
		return fmt.Errorf("milestones: %q: %w", m.ID, err)
	}
	return nil
}

// validRef enforces "ref is https:// or a clean relative path, and NEVER an
// email or an absolute filesystem path" — literally. Only the https scheme
// is accepted for a URL (not http, not any other scheme): every milestone
// ref this package produces itself is either a GitHub https URL or (for
// curated entries) a repo-relative doc path, so anything else here is
// either a mistake or an attempt to smuggle something worse into a public
// payload. allowRelative gates whether a non-URL ref may be accepted as a
// relative path at all — a tag/pr milestone that isn't a URL is refused
// outright, not treated as if it might be a path.
func validRef(ref string, allowRelative bool) error {
	if ref == "" {
		return fmt.Errorf("empty ref")
	}
	if strings.Contains(ref, "://") {
		if !strings.HasPrefix(ref, "https://") {
			return fmt.Errorf("ref %q must be an https:// URL, not %s", ref, ref[:strings.Index(ref, "://")+3])
		}
		if _, err := url.Parse(ref); err != nil {
			return fmt.Errorf("ref %q is not a valid URL: %w", ref, err)
		}
		return nil
	}
	if !allowRelative {
		return fmt.Errorf("ref %q must be an https:// URL", ref)
	}
	// Not a URL: must be a clean, repo-relative path — never an email
	// address and never an absolute filesystem path.
	if strings.Contains(ref, "@") {
		return fmt.Errorf("ref %q looks like an email address, not a path or an https:// URL", ref)
	}
	if path.IsAbs(ref) {
		return fmt.Errorf("ref %q must be https:// or a repo-relative path, not an absolute filesystem path", ref)
	}
	clean := path.Clean(ref)
	if clean != ref || clean == ".." || strings.HasPrefix(clean, "../") {
		return fmt.Errorf("ref %q escapes its repo root", ref)
	}
	return nil
}

// Source is where candidate milestones come from — implemented by GH for
// real accrual and by a fixture in tests, so every collector test runs
// against canned data rather than the network.
type Source interface {
	// Tags returns this repo's tags as Milestones, newest data first is not
	// required (Collect/Pending sort the combined set). seen names ids the
	// chain already carries: an implementation MAY use it to skip fetching
	// per-tag detail (e.g. a commit date) for an id already known, since
	// Pending will drop it regardless — that is what makes "dates fetched
	// only for new ids" possible without Source itself becoming stateful.
	Tags(ctx context.Context, repo string, seen map[string]bool) ([]Milestone, error)
	// MergedPRs returns repo's PRs merged on or after since.
	MergedPRs(ctx context.Context, repo string, since time.Time) ([]Milestone, error)
}

// Collect gathers every candidate milestone: the curated overlay, plus each
// repo's tags and merged PRs. seen is threaded through to Source.Tags so an
// implementation can skip already-known ids' per-tag detail fetches; it is
// NOT itself a filter here — Pending is what makes dedup authoritative,
// including for ids Collect had no reason to skip fetching (PRs, overlay,
// or a Source that ignores seen entirely).
func Collect(ctx context.Context, src Source, repos []string, overlay []Milestone, since time.Time, seen map[string]bool) ([]Milestone, error) {
	all := make([]Milestone, 0, len(overlay))
	all = append(all, overlay...)
	for _, repo := range repos {
		tags, err := src.Tags(ctx, repo, seen)
		if err != nil {
			return nil, fmt.Errorf("milestones: collect %s tags: %w", repo, err)
		}
		all = append(all, tags...)
		prs, err := src.MergedPRs(ctx, repo, since)
		if err != nil {
			return nil, fmt.Errorf("milestones: collect %s merged prs: %w", repo, err)
		}
		all = append(all, prs...)
	}
	return all, nil
}

// Pending is the authoritative dedup filter (Idempotency #3-4): it drops
// every id already in seen, then drops duplicate ids WITHIN this run (first
// occurrence wins), then sorts what's left ascending by (date, id) so chain
// order matches history order and a re-run is a pure suffix append.
func Pending(all []Milestone, seen map[string]bool) []Milestone {
	out := make([]Milestone, 0, len(all))
	within := make(map[string]bool, len(all))
	for _, m := range all {
		if seen[m.ID] || within[m.ID] {
			continue
		}
		within[m.ID] = true
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Date != out[j].Date {
			return out[i].Date < out[j].Date
		}
		return out[i].ID < out[j].ID
	})
	return out
}
