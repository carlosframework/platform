package release

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
)

// erroringStore is a Store whose every operation fails with a NON-not-found
// error — the "bucket on fire" case the fallback must never swallow.
type erroringStore struct{ err error }

func (e *erroringStore) Get(context.Context, string) ([]byte, string, error) {
	return nil, "", e.err
}
func (e *erroringStore) Put(context.Context, string, []byte, string) (string, error) {
	return "", e.err
}
func (e *erroringStore) List(context.Context, string) ([]string, error) { return nil, e.err }
func (e *erroringStore) Delete(context.Context, string) error           { return e.err }

func TestKeysAreAccountScoped(t *testing.T) {
	if got := ChannelKey("kqmv", "kass", "stable"); got != "apps/kqmv/kass/channels/stable.json" {
		t.Errorf("ChannelKey = %q", got)
	}
	if got := ManifestKey("bab", "console", "abc1234"); got != "apps/bab/console/releases/abc1234/manifest.json" {
		t.Errorf("ManifestKey = %q", got)
	}
	if got := ArtifactKey("kqmv", "kass", "v1", "kass"); got != "apps/kqmv/kass/releases/v1/kass" {
		t.Errorf("ArtifactKey = %q", got)
	}
	// The legacy shapes stay reachable by name, for the fallback and the
	// migration verb only.
	if got := LegacyChannelKey("kass", "stable"); got != "apps/kass/channels/stable.json" {
		t.Errorf("LegacyChannelKey = %q", got)
	}
	if got := LegacyManifestKey("console", "abc1234"); got != "apps/console/releases/abc1234/manifest.json" {
		t.Errorf("LegacyManifestKey = %q", got)
	}
	if got := LegacyArtifactKey("kass", "v1", "kass"); got != "apps/kass/releases/v1/kass" {
		t.Errorf("LegacyArtifactKey = %q", got)
	}
}

// An empty account must never silently rebuild a legacy key: that would make
// an unqualified write look like a successful qualified one, and the
// migration would then never notice the app had not moved.
func TestEmptyAccountDoesNotRebuildALegacyKey(t *testing.T) {
	if got := ChannelKey("", "kass", "stable"); got == LegacyChannelKey("kass", "stable") {
		t.Errorf("ChannelKey(\"\", ...) = %q — an empty account rebuilt the legacy key", got)
	}
}

func TestGetWithFallbackPrefersQualifiedThenFallsBack(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	if _, err := s.Put(ctx, "apps/kass/channels/stable.json", []byte("legacy"), ""); err != nil {
		t.Fatal(err)
	}
	body, _, used, err := GetWithFallback(ctx, s, "apps/kqmv/kass/channels/stable.json", "apps/kass/channels/stable.json")
	if err != nil || string(body) != "legacy" || !used {
		t.Fatalf("fallback: body=%q used=%v err=%v", body, used, err)
	}
	if _, err := s.Put(ctx, "apps/kqmv/kass/channels/stable.json", []byte("qualified"), ""); err != nil {
		t.Fatal(err)
	}
	body, _, used, err = GetWithFallback(ctx, s, "apps/kqmv/kass/channels/stable.json", "apps/kass/channels/stable.json")
	if err != nil || string(body) != "qualified" || used {
		t.Fatalf("qualified must win: body=%q used=%v err=%v", body, used, err)
	}
}

// A store error that is NOT not-found must surface, never be masked as a
// fallback miss — masking would make a broken bucket look like an unmigrated
// app, and the migration's verification gate would then pass on a lie.
func TestGetWithFallbackPropagatesRealErrors(t *testing.T) {
	s := &erroringStore{err: errors.New("bucket on fire")}
	_, _, _, err := GetWithFallback(context.Background(), s, "a", "b")
	if err == nil || !strings.Contains(err.Error(), "on fire") {
		t.Fatalf("want the real error, got %v", err)
	}
}

// Neither key present is an honest not-found, so callers can keep using
// errors.Is(err, os.ErrNotExist) as "this app has never shipped here".
func TestGetWithFallbackMissesAsNotExist(t *testing.T) {
	s := NewDirStore(t.TempDir())
	_, _, _, err := GetWithFallback(context.Background(), s, "apps/kqmv/kass/x.json", "apps/kass/x.json")
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("both-absent err = %v, want os.ErrNotExist-wrapped", err)
	}
}

func TestListWithFallback(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	if _, err := s.Put(ctx, "apps/kass/channels/stable.json", []byte("x"), ""); err != nil {
		t.Fatal(err)
	}
	keys, prefix, used, err := ListWithFallback(ctx, s, "apps/kqmv/kass/channels/", "apps/kass/channels/")
	if err != nil || len(keys) != 1 || !used || prefix != "apps/kass/channels/" {
		t.Fatalf("fallback list = %v prefix=%q used=%v err=%v", keys, prefix, used, err)
	}
	if _, err := s.Put(ctx, "apps/kqmv/kass/channels/beta.json", []byte("y"), ""); err != nil {
		t.Fatal(err)
	}
	keys, prefix, used, err = ListWithFallback(ctx, s, "apps/kqmv/kass/channels/", "apps/kass/channels/")
	if err != nil || len(keys) != 1 || used || prefix != "apps/kqmv/kass/channels/" {
		t.Fatalf("qualified list must win: %v prefix=%q used=%v err=%v", keys, prefix, used, err)
	}
}

// Promote against an app whose pointer still lives at the legacy key must
// carry that pointer's history forward AND land the new pointer at the
// QUALIFIED key — the read falls back, the write never does.
func TestPromoteReadsLegacyPointerAndWritesQualified(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)

	// Ship two versions under the qualified prefix, then hand-place a legacy
	// pointer at v1 (the shape a pre-migration bucket is in).
	shipRelease(t, s, "kqmv", "myapp", "v1", "linux-amd64", []byte("v1"))
	shipRelease(t, s, "kqmv", "myapp", "v2", "linux-amd64", []byte("v2"))
	legacy, err := signPointer(priv, &ChannelPointer{App: "myapp", Channel: "stable", Version: "v1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, LegacyChannelKey("myapp", "stable"), legacy, ""); err != nil {
		t.Fatal(err)
	}

	if err := Promote(ctx, s, priv, "kqmv", "myapp", "stable", "v2"); err != nil {
		t.Fatalf("Promote over a legacy pointer: %v", err)
	}
	if _, _, err := s.Get(ctx, ChannelKey("kqmv", "myapp", "stable")); err != nil {
		t.Fatalf("promote did not write the qualified key: %v", err)
	}
	ptr, err := Channel(ctx, s, pub, "kqmv", "myapp", "stable")
	if err != nil {
		t.Fatal(err)
	}
	if ptr.Version != "v2" || len(ptr.History) == 0 || ptr.History[0] != "v1" {
		t.Fatalf("pointer = %s history %v, want v2 over v1 (legacy history carried forward)", ptr.Version, ptr.History)
	}
	// Nothing in this plan deletes a legacy object: the old pointer is still
	// there, now shadowed by the qualified one.
	if _, _, err := s.Get(ctx, LegacyChannelKey("myapp", "stable")); err != nil {
		t.Errorf("promote deleted the legacy pointer: %v", err)
	}
}

// The whole point of the fallback: an app that has never been migrated still
// resolves its channel and its manifest through the account-scoped API.
func TestChannelAndManifestFallBackToLegacyKeys(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)

	// A wholly legacy app: manifest, artifact and pointer all unqualified.
	m := Manifest{Schema: 1, App: "old", Version: "v1", Kind: "binary",
		Artifacts: map[string]Artifact{"linux-amd64": {File: "old", SHA256: etagOf([]byte("bin")), Size: 3}}}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, LegacyArtifactKey("old", "v1", "old"), []byte("bin"), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, LegacyManifestKey("old", "v1"), raw, ""); err != nil {
		t.Fatal(err)
	}
	ptr, err := signPointer(priv, &ChannelPointer{App: "old", Channel: "stable", Version: "v1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, LegacyChannelKey("old", "stable"), ptr, ""); err != nil {
		t.Fatal(err)
	}

	if _, err := GetManifest(ctx, s, "bab", "old", "v1"); err != nil {
		t.Fatalf("GetManifest did not fall back: %v", err)
	}
	got, err := Channel(ctx, s, pub, "bab", "old", "stable")
	if err != nil || got.Version != "v1" {
		t.Fatalf("Channel did not fall back: %+v %v", got, err)
	}
}
