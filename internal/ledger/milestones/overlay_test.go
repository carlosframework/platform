package milestones

import (
	"strings"
	"testing"
)

const overlayFixtureJSON = `{
  "schema": 1,
  "milestones": [
    { "slug": "first-real-deploy", "date": "2026-08-02",
      "title": "First real deploy on flagship infrastructure",
      "ref": "docs/superpowers/plans/2026-08-01-plan-b-flagship-kass.md" },
    { "slug": "tito-self-hosted", "date": "2026-08-01",
      "title": "Tito self-hosted deployment",
      "ref": "docs/superpowers/specs/2026-08-01-fleet-status-page-design.md" }
  ]
}`

func TestParseOverlayAssignsCuratedIDs(t *testing.T) {
	ms, err := ParseOverlay([]byte(overlayFixtureJSON))
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 2 {
		t.Fatalf("got %d milestones, want 2: %+v", len(ms), ms)
	}
	if ms[0].ID != "curated:first-real-deploy" {
		t.Fatalf("id = %q, want curated:first-real-deploy", ms[0].ID)
	}
	if ms[0].Kind != "curated" {
		t.Fatalf("kind = %q, want curated", ms[0].Kind)
	}
	if ms[0].Repo != "" {
		t.Fatalf("repo = %q, want empty for a curated non-repo milestone", ms[0].Repo)
	}
	if ms[0].Date != "2026-08-02" || ms[0].Title != "First real deploy on flagship infrastructure" {
		t.Fatalf("milestone = %+v, fields not carried through from the file", ms[0])
	}
	for _, m := range ms {
		if err := m.Valid(); err != nil {
			t.Fatalf("overlay milestone %+v failed Valid(): %v", m, err)
		}
	}
}

func TestParseOverlayRejectsDuplicateSlug(t *testing.T) {
	raw := `{"schema":1,"milestones":[
		{"slug":"x","date":"2026-08-01","title":"A","ref":"docs/a.md"},
		{"slug":"x","date":"2026-08-02","title":"B","ref":"docs/b.md"}
	]}`
	if _, err := ParseOverlay([]byte(raw)); err == nil {
		t.Fatal("want error for a duplicate slug, got nil")
	} else if !strings.Contains(err.Error(), "x") {
		t.Fatalf("error = %v, want it to name the duplicate slug", err)
	}
}

func TestParseOverlayRejectsUnknownField(t *testing.T) {
	raw := `{"schema":1,"milestones":[
		{"slug":"x","date":"2026-08-01","title":"A","ref":"docs/a.md","unexpected":"field"}
	]}`
	if _, err := ParseOverlay([]byte(raw)); err == nil {
		t.Fatal("want error for an unknown field (DisallowUnknownFields), got nil")
	}
}

func TestParseOverlayRejectsEmptySlug(t *testing.T) {
	raw := `{"schema":1,"milestones":[{"slug":"","date":"2026-08-01","title":"A","ref":"docs/a.md"}]}`
	if _, err := ParseOverlay([]byte(raw)); err == nil {
		t.Fatal("want error for an empty slug, got nil")
	}
}

func TestParseOverlayRejectsWrongSchema(t *testing.T) {
	raw := `{"schema":2,"milestones":[]}`
	if _, err := ParseOverlay([]byte(raw)); err == nil {
		t.Fatal("want error for the wrong schema version, got nil")
	}
}
