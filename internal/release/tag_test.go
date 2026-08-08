package release

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func TestTagWriteGetList(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	if _, err := GetTag(ctx, s, "acct1", "km", "0.5.0"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing tag: got %v; want os.ErrNotExist", err)
	}
	tags := []Tag{
		{Schema: 1, Version: "0.5.0", Release: "0.5.0-3", TaggedAt: time.Now().UTC(), Actor: "paul@example.com", Changelog: "## 0.5.0-1 — fixing modals\n"},
		{Schema: 1, Version: "0.10.0", Release: "0.10.0-1", TaggedAt: time.Now().UTC()},
		{Schema: 1, Version: "0.6.0", Release: "0.6.0-2", TaggedAt: time.Now().UTC()},
	}
	for i := range tags {
		if err := writeTag(ctx, s, "acct1", "km", &tags[i]); err != nil {
			t.Fatal(err)
		}
	}
	got, err := GetTag(ctx, s, "acct1", "km", "0.5.0")
	if err != nil {
		t.Fatal(err)
	}
	if got.Release != "0.5.0-3" || got.Changelog == "" {
		t.Fatalf("round trip lost fields: %+v", got)
	}
	list, err := ListTags(ctx, s, "acct1", "km")
	if err != nil {
		t.Fatal(err)
	}
	// Semver-descending, which is NOT string order (0.10.0 > 0.6.0).
	if len(list) != 3 || list[0].Version != "0.10.0" || list[1].Version != "0.6.0" || list[2].Version != "0.5.0" {
		t.Fatalf("wrong order: %+v", list)
	}
}

func TestTagImmutable(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	a := Tag{Schema: 1, Version: "0.5.0", Release: "0.5.0-3", TaggedAt: time.Unix(100, 0).UTC()}
	if err := writeTag(ctx, s, "acct1", "km", &a); err != nil {
		t.Fatal(err)
	}
	// Same bytes: idempotent. Different bytes: refused.
	if err := writeTag(ctx, s, "acct1", "km", &a); err != nil {
		t.Fatalf("identical rewrite refused: %v", err)
	}
	b := a
	b.Release = "0.5.0-4"
	if err := writeTag(ctx, s, "acct1", "km", &b); err == nil {
		t.Fatal("conflicting rewrite accepted")
	}
}

func TestTagListErrors(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	// Write a valid tag and a garbage tag (malformed JSON).
	good := Tag{Schema: 1, Version: "0.5.0", Release: "0.5.0-1", TaggedAt: time.Now().UTC()}
	if err := writeTag(ctx, s, "acct1", "km", &good); err != nil {
		t.Fatal(err)
	}
	// Write garbage bytes directly to a valid tag key.
	if _, err := s.Put(ctx, TagKey("acct1", "km", "0.7.0"), []byte("not json"), ""); err != nil {
		t.Fatal(err)
	}
	// ListTags should return an error naming the key, not silently skip it.
	_, err := ListTags(ctx, s, "acct1", "km")
	if err == nil {
		t.Fatal("ListTags accepted malformed JSON")
	}
	if !strings.Contains(err.Error(), "0.7.0") {
		t.Fatalf("error does not name the key: %v", err)
	}
}

func shipIteration(t *testing.T, s Store, ver, label, notes string) {
	t.Helper()
	m := Manifest{Schema: 1, App: "km", Version: ver, Kind: "binary",
		Commit: "c-" + ver, Label: label, Notes: notes,
		Artifacts: map[string]Artifact{"linux-arm64": {File: "linux-arm64", SHA256: "0000000000000000000000000000000000000000000000000000000000000000", Size: 1}}}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := putImmutable(context.Background(), s, ManifestKey("acct1", "km", ver), raw); err != nil {
		t.Fatal(err)
	}
}

func TestEnsureTagCompilesChangelog(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	now := time.Unix(2000, 0).UTC()
	shipIteration(t, s, "0.5.0-1", "fixing modals", "- focus trap fixed")
	shipIteration(t, s, "0.5.0-2", "", "")
	shipIteration(t, s, "0.5.0-3", "polish", "- rounded corners")
	tag, created, err := EnsureTag(ctx, s, "acct1", "km", "0.5.0-3", "paul@example.com", now)
	if err != nil || !created || tag == nil {
		t.Fatalf("EnsureTag: %+v, %v, %v", tag, created, err)
	}
	if tag.Version != "0.5.0" || tag.Release != "0.5.0-3" || tag.Commit != "c-0.5.0-3" || tag.Actor != "paul@example.com" {
		t.Fatalf("tag fields: %+v", tag)
	}
	want := "## 0.5.0-1 — fixing modals\n\n- focus trap fixed\n\n## 0.5.0-2\n\n## 0.5.0-3 — polish\n\n- rounded corners\n"
	if tag.Changelog != want {
		t.Fatalf("changelog:\n%q\nwant:\n%q", tag.Changelog, want)
	}
	// Auto-advance: the target moved to the next patch.
	vt, _, err := GetTarget(ctx, s, "acct1", "km")
	if err != nil || vt == nil || vt.Target != "0.5.1" {
		t.Fatalf("target after cut: %+v, %v; want 0.5.1", vt, err)
	}
	// Idempotent: a second call finds the tag, creates nothing.
	tag2, created2, err := EnsureTag(ctx, s, "acct1", "km", "0.5.0-3", "someone@else.com", now.Add(time.Hour))
	if err != nil || created2 || tag2.Actor != "paul@example.com" {
		t.Fatalf("repeat: %+v, %v, %v", tag2, created2, err)
	}
}

func TestEnsureTagSkipsNonIterations(t *testing.T) {
	s := NewDirStore(t.TempDir())
	tag, created, err := EnsureTag(context.Background(), s, "acct1", "km", "de2766f8", "x", time.Unix(0, 0).UTC())
	if tag != nil || created || err != nil {
		t.Fatalf("sha version: %+v, %v, %v; want nil, false, nil", tag, created, err)
	}
}

func TestEnsureTagDoesNotLowerRaisedTarget(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	now := time.Unix(2000, 0).UTC()
	shipIteration(t, s, "0.5.0-1", "", "")
	// Operator already aimed at 0.6.0; cutting 0.5.0 must not drag it back.
	if err := SetTarget(ctx, s, "acct1", "km", "0.6.0", "paul@example.com", now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := EnsureTag(ctx, s, "acct1", "km", "0.5.0-1", "x", now); err != nil {
		t.Fatal(err)
	}
	vt, _, _ := GetTarget(ctx, s, "acct1", "km")
	if vt == nil || vt.Target != "0.6.0" {
		t.Fatalf("target was moved: %+v; want 0.6.0 kept", vt)
	}
}

func TestEnsureTagBlockedByHigherTag(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	now := time.Unix(2000, 0).UTC()
	shipIteration(t, s, "0.5.0-1", "first", "- first iteration")
	// Operator or a fleet already past has a 0.6.0 tag; next patch would collide.
	higherTag := &Tag{Schema: 1, Version: "0.6.0", Release: "0.6.0-1", TaggedAt: now, Actor: "admin"}
	if err := writeTag(ctx, s, "acct1", "km", higherTag); err != nil {
		t.Fatal(err)
	}
	// Cutting 0.5.0 from -1 must succeed, but advance is blocked by the collision.
	tag, created, err := EnsureTag(ctx, s, "acct1", "km", "0.5.0-1", "paul@example.com", now)
	if err != nil || !created || tag == nil {
		t.Fatalf("EnsureTag should succeed: %+v, %v, %v", tag, created, err)
	}
	if tag.Version != "0.5.0" {
		t.Fatalf("tag version: %s; want 0.5.0", tag.Version)
	}
	// Target must not have been set (advance blocked by 0.6.0).
	vt, _, _ := GetTarget(ctx, s, "acct1", "km")
	if vt != nil {
		t.Fatalf("target was set: %+v; want nil (blocked by higher tag 0.6.0)", vt)
	}
}

func TestEnsureTagMidRangeGap(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	now := time.Unix(2000, 0).UTC()
	shipIteration(t, s, "0.5.0-1", "first", "- first")
	// Skip 0.5.0-2 intentionally.
	shipIteration(t, s, "0.5.0-3", "third", "- third")
	tag, created, err := EnsureTag(ctx, s, "acct1", "km", "0.5.0-3", "paul@example.com", now)
	if err != nil || !created || tag == nil {
		t.Fatalf("EnsureTag: %+v, %v, %v", tag, created, err)
	}
	// Changelog should have sections for -1 and -3 only (gap at -2 skipped).
	want := "## 0.5.0-1 — first\n\n- first\n\n## 0.5.0-3 — third\n\n- third\n"
	if tag.Changelog != want {
		t.Fatalf("changelog with gap:\n%q\nwant:\n%q", tag.Changelog, want)
	}
	// Target should auto-advance to 0.5.1 (no collision).
	vt, _, _ := GetTarget(ctx, s, "acct1", "km")
	if vt == nil || vt.Target != "0.5.1" {
		t.Fatalf("target: %+v; want 0.5.1", vt)
	}
}
