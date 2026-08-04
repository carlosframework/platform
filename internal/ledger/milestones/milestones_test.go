package milestones

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/ledger"
)

// TestSeedFileParses parses the REAL docs/ledgers/milestones.json — the seed
// this task drafts must be valid input to its own ParseOverlay, not just to
// a human reading it (matching roadmap's own TestSeedFileParses).
func TestSeedFileParses(t *testing.T) {
	raw, err := os.ReadFile("../../../docs/ledgers/milestones.json")
	if err != nil {
		t.Fatalf("reading seed file: %v", err)
	}
	ms, err := ParseOverlay(raw)
	if err != nil {
		t.Fatalf("ParseOverlay(seed) = %v, want nil", err)
	}
	if len(ms) == 0 {
		t.Fatal("seed file has no milestones")
	}
	for _, m := range ms {
		if err := m.Valid(); err != nil {
			t.Fatalf("seed milestone %+v failed Valid(): %v", m, err)
		}
	}
}

func validMilestone() Milestone {
	return Milestone{
		ID:    "tag:carlosframework/platform:v0.5.0",
		Date:  "2026-08-02",
		Repo:  "carlosframework/platform",
		Title: "v0.5.0",
		Ref:   "https://github.com/carlosframework/platform/releases/tag/v0.5.0",
		Kind:  "tag",
	}
}

func TestMilestoneValidRejectsBadDate(t *testing.T) {
	for _, bad := range []string{"", "2026-8-2", "2026/08/02", "08-02-2026", "2026-08-02T00:00:00Z", "not-a-date"} {
		m := validMilestone()
		m.Date = bad
		if err := m.Valid(); err == nil {
			t.Fatalf("date %q: want error, got nil", bad)
		}
	}
	// A real, well-formed date must pass, so the rejection above is about
	// shape/validity and not merely "any error at all".
	if err := validMilestone().Valid(); err != nil {
		t.Fatalf("valid milestone rejected: %v", err)
	}
}

func TestMilestoneValidRejectsBadKind(t *testing.T) {
	for _, bad := range []string{"", "release", "commit", "TAG", "curated "} {
		m := validMilestone()
		m.Kind = bad
		if err := m.Valid(); err == nil {
			t.Fatalf("kind %q: want error, got nil", bad)
		}
	}
	for _, ok := range []string{"tag", "pr", "curated"} {
		m := validMilestone()
		m.Kind = ok
		if err := m.Valid(); err != nil {
			t.Fatalf("kind %q: want no error, got %v", ok, err)
		}
	}
}

func TestMilestoneValidRejectsNonHTTPSRef(t *testing.T) {
	for _, bad := range []string{
		"http://github.com/carlosframework/platform/releases/tag/v0.5.0",
		"ftp://example.com/x",
		"github.com/carlosframework/platform",
	} {
		m := validMilestone()
		m.Ref = bad
		if err := m.Valid(); err == nil {
			t.Fatalf("ref %q: want error (only https:// URLs are allowed), got nil", bad)
		}
	}
}

func TestMilestoneValidRejectsAbsolutePathRef(t *testing.T) {
	for _, bad := range []string{
		"/etc/passwd",
		"/home/op/docs/plan.md",
	} {
		m := validMilestone()
		m.Kind = "curated"
		m.Ref = bad
		if err := m.Valid(); err == nil {
			t.Fatalf("ref %q: want error (absolute filesystem path), got nil", bad)
		}
	}
	// An escaping relative path must also be refused — "clean relative path"
	// means it stays inside the repo it was read from.
	m := validMilestone()
	m.Kind = "curated"
	m.Ref = "../../etc/passwd"
	if err := m.Valid(); err == nil {
		t.Fatal("escaping relative ref: want error, got nil")
	}
	// An email address must never pass as a ref either (Global Constraints
	// §6.1 privacy boundary: never an email).
	m2 := validMilestone()
	m2.Kind = "curated"
	m2.Ref = "someone@example.com"
	if err := m2.Valid(); err == nil {
		t.Fatal("email-shaped ref: want error, got nil")
	}
	// A clean repo-relative doc path is exactly what a curated ref should be
	// able to use, so this must pass.
	m3 := validMilestone()
	m3.Kind = "curated"
	m3.Ref = "docs/superpowers/plans/2026-08-01-plan-b-flagship-kass.md"
	if err := m3.Valid(); err != nil {
		t.Fatalf("clean relative ref rejected: %v", err)
	}
}

// ---- Collect / Pending ----

type fakeSource struct {
	tags map[string][]Milestone
	prs  map[string][]Milestone
	err  error
}

func (f fakeSource) Tags(ctx context.Context, repo string, seen map[string]bool) ([]Milestone, error) {
	if f.err != nil {
		return nil, f.err
	}
	var out []Milestone
	for _, m := range f.tags[repo] {
		if seen[m.ID] {
			continue
		}
		out = append(out, m)
	}
	return out, nil
}

func (f fakeSource) MergedPRs(ctx context.Context, repo string, since time.Time) ([]Milestone, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.prs[repo], nil
}

func TestCollectSortsByDateThenID(t *testing.T) {
	src := fakeSource{
		tags: map[string][]Milestone{
			"a/b": {
				{ID: "tag:a/b:v2", Date: "2026-08-02", Repo: "a/b", Title: "v2", Ref: "https://x/2", Kind: "tag"},
				{ID: "tag:a/b:v1", Date: "2026-07-01", Repo: "a/b", Title: "v1", Ref: "https://x/1", Kind: "tag"},
			},
		},
		prs: map[string][]Milestone{
			"a/b": {
				{ID: "pr:a/b:9", Date: "2026-08-02", Repo: "a/b", Title: "same day as v2", Ref: "https://x/9", Kind: "pr"},
			},
		},
	}
	overlay := []Milestone{
		{ID: "curated:first", Date: "2026-06-01", Title: "first", Ref: "docs/x.md", Kind: "curated"},
	}
	all, err := Collect(context.Background(), src, []string{"a/b"}, overlay, time.Time{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	pending := Pending(all, nil)
	if len(pending) != 4 {
		t.Fatalf("pending = %d, want 4: %+v", len(pending), pending)
	}
	var dates []string
	for _, m := range pending {
		dates = append(dates, m.Date+":"+m.ID)
	}
	want := []string{
		"2026-06-01:curated:first",
		"2026-07-01:tag:a/b:v1",
		// same date 2026-08-02: id order breaks the tie ("pr:a/b:9" < "tag:a/b:v2")
		"2026-08-02:pr:a/b:9",
		"2026-08-02:tag:a/b:v2",
	}
	for i, w := range want {
		if dates[i] != w {
			t.Fatalf("pending[%d] = %s, want %s (full: %v)", i, dates[i], w, dates)
		}
	}
}

func TestCollectDedupsWithinRun(t *testing.T) {
	dup := Milestone{ID: "tag:a/b:v1", Date: "2026-08-01", Repo: "a/b", Title: "first copy", Ref: "https://x/1", Kind: "tag"}
	dupAgain := dup
	dupAgain.Title = "second copy — must be dropped, first wins"
	src := fakeSource{tags: map[string][]Milestone{"a/b": {dup, dupAgain}}}
	all, err := Collect(context.Background(), src, []string{"a/b"}, nil, time.Time{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	pending := Pending(all, nil)
	if len(pending) != 1 {
		t.Fatalf("pending = %d, want 1 (duplicate within run collapsed): %+v", len(pending), pending)
	}
	if pending[0].Title != "first copy" {
		t.Fatalf("title = %q, want the FIRST occurrence to win, got %+v", pending[0].Title, pending[0])
	}
}

func TestPendingSkipsSeenIDs(t *testing.T) {
	all := []Milestone{
		{ID: "tag:a/b:v1", Date: "2026-08-01", Kind: "tag", Ref: "https://x/1"},
		{ID: "tag:a/b:v2", Date: "2026-08-02", Kind: "tag", Ref: "https://x/2"},
	}
	seen := map[string]bool{"tag:a/b:v1": true}
	pending := Pending(all, seen)
	if len(pending) != 1 || pending[0].ID != "tag:a/b:v2" {
		t.Fatalf("pending = %+v, want only the unseen id", pending)
	}
}

// ---- CollectID (chain dedup) ----
//
// apimode.go no longer walks a chain through a standalone SeenIDs helper —
// ledgerScan seeds the walk from HEAD's own cursor and calls CollectID
// directly, so ledger.ScanAll itself is what carries the paging, the
// maxWalk bound, and the all-or-nothing guarantee. These tests exercise
// CollectID the same way: through ledger.ScanAll over a fixture EntriesFunc,
// starting from the zero cursor (the first-accrual case that seed matches).

// fakeEntries builds an EntriesFunc that pages through pages in order,
// mimicking apiSession.ledgerEntries's page-then-cursor shape.
func fakeEntries(pages [][]ledger.Step) EntriesFunc {
	return func(ctx context.Context, from ledger.Cursor, limit int) ([]ledger.Step, *ledger.Cursor, error) {
		idx := 0
		if from.Key != "" {
			n, _ := fmt.Sscanf(from.Key, "page-%d", &idx)
			if n != 1 {
				return nil, nil, fmt.Errorf("fakeEntries: bad cursor %q", from.Key)
			}
		}
		if idx >= len(pages) {
			return nil, nil, nil
		}
		var next *ledger.Cursor
		if idx+1 < len(pages) {
			next = &ledger.Cursor{Key: fmt.Sprintf("page-%d", idx+1), SHA256: "x"}
		}
		return pages[idx], next, nil
	}
}

func stepWithID(id string) ledger.Step {
	return ledger.Step{
		Key:    "ledgers/acct/app/milestones/entries/" + id + ".json",
		SHA256: "x",
		Entry: ledger.Entry{
			Schema: ledger.Schema, Ledger: "milestones",
			Payload: json.RawMessage(fmt.Sprintf(`{"id":%q,"date":"2026-08-02","repo":"a/b","title":"t","ref":"https://x","kind":"tag"}`, id)),
		},
	}
}

func TestCollectIDWalksWholeChainAcrossPages(t *testing.T) {
	pages := [][]ledger.Step{
		{stepWithID("tag:a/b:v3"), stepWithID("tag:a/b:v2")},
		{stepWithID("tag:a/b:v1")},
	}
	seen := map[string]bool{}
	walked, err := ledger.ScanAll(context.Background(), fakeEntries(pages), ledger.Cursor{}, 10000, CollectID(seen))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"tag:a/b:v3", "tag:a/b:v2", "tag:a/b:v1"} {
		if !seen[id] {
			t.Fatalf("seen = %v, want %q present — the whole chain must be walked across pages", seen, id)
		}
	}
	if len(seen) != 3 {
		t.Fatalf("seen has %d ids, want exactly 3: %v", len(seen), seen)
	}
	if walked != 3 {
		t.Fatalf("walked = %d, want 3 — the caller needs this to cross-check against HEAD.Count", walked)
	}
}

func TestCollectIDRefusesEntryWithoutID(t *testing.T) {
	bad := ledger.Step{
		Key: "ledgers/acct/app/milestones/entries/bad.json", SHA256: "x",
		Entry: ledger.Entry{Payload: json.RawMessage(`{"date":"2026-08-02"}`)},
	}
	pages := [][]ledger.Step{{bad}}
	seen := map[string]bool{}
	_, err := ledger.ScanAll(context.Background(), fakeEntries(pages), ledger.Cursor{}, 10000, CollectID(seen))
	if err == nil {
		t.Fatal("want error for an entry with no id, got nil")
	}
	if !containsAll(err.Error(), bad.Key) {
		t.Fatalf("error = %q, want it to name the offending key %q", err.Error(), bad.Key)
	}
}

func TestCollectIDRefusesOverlongChain(t *testing.T) {
	var page []ledger.Step
	for i := 0; i < 5; i++ {
		page = append(page, stepWithID(fmt.Sprintf("tag:a/b:v%d", i)))
	}
	pages := [][]ledger.Step{page}
	seen := map[string]bool{}
	_, err := ledger.ScanAll(context.Background(), fakeEntries(pages), ledger.Cursor{}, 3, CollectID(seen))
	if err == nil {
		t.Fatal("want error when the chain exceeds maxWalk, got nil")
	}
}

func containsAll(s string, substr string) bool {
	return len(s) >= len(substr) && (func() bool {
		for i := 0; i+len(substr) <= len(s); i++ {
			if s[i:i+len(substr)] == substr {
				return true
			}
		}
		return false
	})()
}

// TestAccrueIsIdempotentAcrossRuns pins the plan's "Done when" bar directly:
// with a fake source, a second accrue over the SAME fixtures — now that the
// first run's ids are in `seen` — yields zero pending milestones. This is
// the whole point of walking the chain before collecting (Idempotency #1-4).
func TestAccrueIsIdempotentAcrossRuns(t *testing.T) {
	src := fakeSource{
		tags: map[string][]Milestone{
			"a/b": {
				{ID: "tag:a/b:v1", Date: "2026-08-01", Repo: "a/b", Title: "v1", Ref: "https://x/1", Kind: "tag"},
			},
		},
		prs: map[string][]Milestone{
			"a/b": {
				{ID: "pr:a/b:9", Date: "2026-08-02", Repo: "a/b", Title: "PR", Ref: "https://x/9", Kind: "pr"},
			},
		},
	}
	overlay := []Milestone{{ID: "curated:first", Date: "2026-06-01", Title: "first", Ref: "docs/x.md", Kind: "curated"}}

	// First run: nothing appended yet, so seen is empty.
	all1, err := Collect(context.Background(), src, []string{"a/b"}, overlay, time.Time{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	pending1 := Pending(all1, nil)
	if len(pending1) != 3 {
		t.Fatalf("first run pending = %d, want 3: %+v", len(pending1), pending1)
	}

	// Simulate every pending milestone from run 1 having been appended: seen
	// now has their ids, exactly as CollectID would report after re-walking
	// the chain.
	seen := map[string]bool{}
	for _, m := range pending1 {
		seen[m.ID] = true
	}

	all2, err := Collect(context.Background(), src, []string{"a/b"}, overlay, time.Time{}, seen)
	if err != nil {
		t.Fatal(err)
	}
	pending2 := Pending(all2, seen)
	if len(pending2) != 0 {
		t.Fatalf("second run pending = %d, want 0 (idempotent re-run): %+v", len(pending2), pending2)
	}
}
