package release

import (
	"context"
	"testing"
	"time"
)

func TestTargetSetGet(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	if vt, _, err := GetTarget(ctx, s, "acct1", "km"); err != nil || vt != nil {
		t.Fatalf("unset target: got %v, %v; want nil, nil", vt, err)
	}
	now := time.Unix(1000, 0).UTC()
	if err := SetTarget(ctx, s, "acct1", "km", "0.5.0", "paul@example.com", now); err != nil {
		t.Fatal(err)
	}
	vt, _, err := GetTarget(ctx, s, "acct1", "km")
	if err != nil || vt == nil || vt.Target != "0.5.0" || vt.SetBy != "paul@example.com" || !vt.SetAt.Equal(now) {
		t.Fatalf("round trip: %+v, %v", vt, err)
	}
	// Raising is fine; garbage and iterations are not.
	if err := SetTarget(ctx, s, "acct1", "km", "0.6.0", "paul@example.com", now); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "0.5", "v1.0.0", "0.5.0-3", "de2766f8"} {
		if err := SetTarget(ctx, s, "acct1", "km", bad, "x", now); err == nil {
			t.Errorf("SetTarget(%q) accepted", bad)
		}
	}
}

func TestTargetMustExceedTags(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	now := time.Unix(1000, 0).UTC()
	tag := Tag{Schema: 1, Version: "0.5.0", Release: "0.5.0-3", TaggedAt: now}
	if err := writeTag(ctx, s, "acct1", "km", &tag); err != nil {
		t.Fatal(err)
	}
	if err := SetTarget(ctx, s, "acct1", "km", "0.5.0", "x", now); err == nil {
		t.Fatal("target equal to an existing tag accepted")
	}
	if err := SetTarget(ctx, s, "acct1", "km", "0.4.9", "x", now); err == nil {
		t.Fatal("target below an existing tag accepted")
	}
	if err := SetTarget(ctx, s, "acct1", "km", "0.5.1", "x", now); err != nil {
		t.Fatalf("next patch refused: %v", err)
	}
}

func TestNextIteration(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	tgt := SemVer{0, 5, 0}
	v, err := NextIteration(ctx, s, "acct1", "km", tgt)
	if err != nil || v != "0.5.0-1" {
		t.Fatalf("first iteration: %q, %v", v, err)
	}
	// Existing releases under this target and noise from other schemes both
	// sit in the same prefix; only this target's iterations count.
	for _, ver := range []string{"0.5.0-1", "0.5.0-3", "0.4.0-9", "de2766f8"} {
		if _, err := s.Put(ctx, ReleasesPrefix("acct1", "km")+ver+"/manifest.json", []byte("{}"), ""); err != nil {
			t.Fatal(err)
		}
	}
	v, err = NextIteration(ctx, s, "acct1", "km", tgt)
	if err != nil || v != "0.5.0-4" {
		t.Fatalf("after -1 and -3 exist: %q, %v; want 0.5.0-4", v, err)
	}
}
