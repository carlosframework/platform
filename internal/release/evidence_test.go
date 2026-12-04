package release

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// evidencePager counts the ListPage requests a DirStore answers.
type evidencePager struct {
	*DirStore
	pages int
}

func (p *evidencePager) ListPage(ctx context.Context, prefix, startAfter string, limit int) ([]string, error) {
	p.pages++
	return p.DirStore.ListPage(ctx, prefix, startAfter, limit)
}

// evidenceListOnly is a Store with no bounded listing: ListEvidence must
// fall back to List.
type evidenceListOnly struct {
	Store
	lists int
}

func (s *evidenceListOnly) List(ctx context.Context, prefix string) ([]string, error) {
	s.lists++
	return s.Store.List(ctx, prefix)
}

// evidenceBroken fails every listing, bounded or not.
type evidenceBroken struct{ *DirStore }

func (evidenceBroken) List(context.Context, string) ([]string, error) {
	return nil, errors.New("evidenceBroken: list refused")
}

func (evidenceBroken) ListPage(context.Context, string, string, int) ([]string, error) {
	return nil, errors.New("evidenceBroken: list refused")
}

func evidencePut(t *testing.T, s Store, keys ...string) {
	t.Helper()
	for _, k := range keys {
		if _, err := s.Put(context.Background(), k, []byte(`{}`), ""); err != nil {
			t.Fatal(err)
		}
	}
}

// evidenceSeed writes markers for apps app0000.. under account bbb straight
// into a DirStore's root: thousands of counted Puts would take a minute.
func evidenceSeed(t *testing.T, root string, n int) {
	t.Helper()
	for i := range n {
		p := filepath.Join(root, "apps", "bbb", fmt.Sprintf("app%04d", i), "deleted.json")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(`{}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// Spec 2026-11-28-s3-polling-5-tier1 §3.1: the first page holds a key that
// is not a marker, so evidence costs one request however big the bucket.
func TestListEvidenceStopsAtFirstNonMarker(t *testing.T) {
	root := t.TempDir()
	p := &evidencePager{DirStore: NewDirStore(root)}
	evidencePut(t, p, "apps/aaa/app/channels/edge.json")
	evidenceSeed(t, root, 2499)
	listed, evidence, err := ListEvidence(context.Background(), p, "apps/")
	if !listed || !evidence || err != nil {
		t.Fatalf("ListEvidence = %v, %v, %v; want listed with evidence", listed, evidence, err)
	}
	if p.pages != 1 {
		t.Fatalf("ListEvidence sent %d page requests, want 1", p.pages)
	}
}

// A bucket of nothing but markers pays the whole walk and still reads "no
// evidence" (A4, part 2 codex 6).
func TestListEvidenceOnlyMarkers(t *testing.T) {
	root := t.TempDir()
	p := &evidencePager{DirStore: NewDirStore(root)}
	evidenceSeed(t, root, 1200)
	listed, evidence, err := ListEvidence(context.Background(), p, "apps/")
	if !listed || evidence || err != nil {
		t.Fatalf("ListEvidence = %v, %v, %v; want listed with no evidence", listed, evidence, err)
	}
	if p.pages != 3 {
		t.Fatalf("ListEvidence sent %d page requests, want 3 (every page, then the empty one)", p.pages)
	}
}

// evidenceShortPager answers every ListPage with at most two keys, as one
// ListObjectsV2 may return fewer than MaxKeys while more remain.
type evidenceShortPager struct {
	*DirStore
	pages int
}

func (p *evidenceShortPager) ListPage(ctx context.Context, prefix, startAfter string, limit int) ([]string, error) {
	p.pages++
	return p.DirStore.ListPage(ctx, prefix, startAfter, min(limit, 2))
}

// Task 2 review (Astra): a short page of markers is not the end of the
// listing. Only an empty page is; the non-marker key after it is evidence.
func TestListEvidenceShortPageIsNotExhaustion(t *testing.T) {
	p := &evidenceShortPager{DirStore: NewDirStore(t.TempDir())}
	evidencePut(t, p, AppTombstoneKey("aaa", "a"), AppTombstoneKey("aaa", "b"), "apps/zzz/app/channels/edge.json")
	listed, evidence, err := ListEvidence(context.Background(), p, "apps/")
	if !listed || !evidence || err != nil {
		t.Fatalf("ListEvidence = %v, %v, %v; want the live key behind the short page found", listed, evidence, err)
	}
	if p.pages != 2 {
		t.Fatalf("ListEvidence sent %d page requests, want 2", p.pages)
	}
}

func TestListEvidenceEmptyAndError(t *testing.T) {
	ctx := context.Background()
	if listed, evidence, err := ListEvidence(ctx, &evidencePager{DirStore: NewDirStore(t.TempDir())}, "apps/"); !listed || evidence || err != nil {
		t.Fatalf("empty store: ListEvidence = %v, %v, %v; want listed, no evidence", listed, evidence, err)
	}
	broken := evidenceBroken{NewDirStore(t.TempDir())}
	evidencePut(t, broken, "apps/aaa/app/channels/edge.json")
	if listed, evidence, err := ListEvidence(ctx, broken, "apps/"); listed || evidence || err == nil || !strings.Contains(err.Error(), "list refused") {
		t.Fatalf("failing store: ListEvidence = %v, %v, %v; want false, false and the store's error", listed, evidence, err)
	}
}

func TestListEvidenceWithoutPageLister(t *testing.T) {
	ctx := context.Background()
	s := &evidenceListOnly{Store: NewDirStore(t.TempDir())}
	if _, ok := Store(s).(PageLister); ok {
		t.Fatal("fixture: evidenceListOnly answers ListPage")
	}
	evidencePut(t, s, AppTombstoneKey("aaa", "app"))
	if listed, evidence, err := ListEvidence(ctx, s, "apps/"); !listed || evidence || err != nil || s.lists != 1 {
		t.Fatalf("markers only: ListEvidence = %v, %v, %v after %d lists; want listed, no evidence, 1 list", listed, evidence, err, s.lists)
	}
	evidencePut(t, s, "apps/aaa/app/channels/edge.json")
	if listed, evidence, err := ListEvidence(ctx, s, "apps/"); !listed || !evidence || err != nil || s.lists != 2 {
		t.Fatalf("with a channel: ListEvidence = %v, %v, %v after %d lists; want listed with evidence, 2 lists", listed, evidence, err, s.lists)
	}
}

// Existence only: a marker a listing would show counts, whatever its body.
func TestAppTombstoneExistsMalformed(t *testing.T) {
	ctx := context.Background()
	d := NewDirStore(t.TempDir())
	if ok, err := AppTombstoneExists(ctx, d, "aaa", "app"); ok || err != nil {
		t.Fatalf("absent marker: AppTombstoneExists = %v, %v; want false, nil", ok, err)
	}
	if _, err := d.Put(ctx, AppTombstoneKey("aaa", "app"), []byte(`{`), ""); err != nil {
		t.Fatal(err)
	}
	if ok, err := AppTombstoneExists(ctx, d, "aaa", "app"); !ok || err != nil {
		t.Fatalf("malformed marker: AppTombstoneExists = %v, %v; want true, nil", ok, err)
	}
	broken := &failingStore{Store: d, failKey: AppTombstoneKey("aaa", "app")}
	if ok, err := AppTombstoneExists(ctx, broken, "aaa", "app"); ok || err == nil {
		t.Fatalf("failing read: AppTombstoneExists = %v, %v; want false and an error", ok, err)
	}
}

func TestIsTrashMarkerKey(t *testing.T) {
	for key, want := range map[string]bool{
		"apps/bab/tmp-a/deleted.json":     true,
		"apps/bab/tmp-a/sub/deleted.json": false,
		"apps/bab/deleted.json":           false,
		"apps/bab/tmp-a/channels/x.json":  false,
		"other/bab/tmp-a/deleted.json":    false,
	} {
		if got := IsTrashMarkerKey(key); got != want {
			t.Errorf("IsTrashMarkerKey(%q) = %v, want %v", key, got, want)
		}
	}
}
