package release

import (
	"context"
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
