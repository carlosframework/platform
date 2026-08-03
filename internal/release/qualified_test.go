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
// error — the "bucket on fire" case a read must never swallow.
type erroringStore struct{ err error }

func (e *erroringStore) Get(context.Context, string) ([]byte, string, error) {
	return nil, "", e.err
}
func (e *erroringStore) Put(context.Context, string, []byte, string) (string, error) {
	return "", e.err
}
func (e *erroringStore) List(context.Context, string) ([]string, error) { return nil, e.err }

// legacyTripwire fails the test if anything asks the store for a key or
// prefix under one app's LEGACY unqualified prefix. It is how "the runtime
// does not read legacy keys" is pinned as a property rather than asserted one
// call site at a time: a fallback that crept back into any read path would
// trip it, whatever shape it took.
type legacyTripwire struct {
	Store
	t   *testing.T
	app string
}

func (l *legacyTripwire) tripped(what, key string) {
	l.t.Helper()
	if strings.HasPrefix(key, LegacyAppPrefix(l.app)) {
		l.t.Errorf("the runtime %s a legacy key: %s — the read-fallback is retired", what, key)
	}
}

func (l *legacyTripwire) Get(ctx context.Context, key string) ([]byte, string, error) {
	l.tripped("read", key)
	return l.Store.Get(ctx, key)
}

func (l *legacyTripwire) List(ctx context.Context, prefix string) ([]string, error) {
	l.tripped("listed", prefix)
	return l.Store.List(ctx, prefix)
}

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
	// The legacy shapes stay reachable BY NAME — no read path resolves
	// through them any more, but `accounts migrate -from legacy` still has to
	// be able to spell them, forever.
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

// The retirement, at its smallest: a legacy object at the matching
// unqualified key does not answer a qualified read. It used to.
func TestGetQualifiedDoesNotFallBack(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	if _, err := s.Put(ctx, "apps/kass/channels/stable.json", []byte("legacy"), ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := GetQualified(ctx, s, "apps/kqmv/kass/channels/stable.json"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a legacy object answered a qualified read: err = %v", err)
	}
	if _, err := s.Put(ctx, "apps/kqmv/kass/channels/stable.json", []byte("qualified"), ""); err != nil {
		t.Fatal(err)
	}
	body, _, err := GetQualified(ctx, s, "apps/kqmv/kass/channels/stable.json")
	if err != nil || string(body) != "qualified" {
		t.Fatalf("qualified read: body=%q err=%v", body, err)
	}
}

// A miss is actionable: a deployment that upgraded from a pre-accounts binary
// without migrating gets the exact command, not a mystery 404. It is still
// os.ErrNotExist-wrapped, so every caller's "has this app ever shipped here"
// check keeps working.
func TestQualifiedMissNamesTheMigrationCommand(t *testing.T) {
	s := NewDirStore(t.TempDir())
	_, _, err := GetQualified(context.Background(), s, ChannelKey("kqmv", "kass", "stable"))
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("miss = %v, want os.ErrNotExist-wrapped", err)
	}
	if !strings.Contains(err.Error(), "carlos accounts migrate -app kass -from legacy -to kqmv") {
		t.Errorf("miss does not name the fix:\n%s", err)
	}
}

// The hint is only for app keys. A miss on anything else (status snapshots,
// account manifests) must not advertise a command that cannot apply to it.
func TestNonAppKeyMissCarriesNoMigrationHint(t *testing.T) {
	s := NewDirStore(t.TempDir())
	_, _, err := GetQualified(context.Background(), s, "status/fleet.json")
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("miss = %v, want os.ErrNotExist-wrapped", err)
	}
	if strings.Contains(err.Error(), "accounts migrate") {
		t.Errorf("status/fleet.json miss suggested a migration:\n%s", err)
	}
}

// A store error that is NOT not-found must surface untouched, and must never
// acquire a migration hint: telling an operator to migrate because the bucket
// is unreachable sends them at the wrong problem.
func TestGetQualifiedPropagatesRealErrors(t *testing.T) {
	s := &erroringStore{err: errors.New("bucket on fire")}
	_, _, err := GetQualified(context.Background(), s, ChannelKey("kqmv", "kass", "stable"))
	if err == nil || !strings.Contains(err.Error(), "on fire") {
		t.Fatalf("want the real error, got %v", err)
	}
	if strings.Contains(err.Error(), "accounts migrate") {
		t.Errorf("a broken bucket was reported as an unmigrated app:\n%s", err)
	}
}

// THE test the retirement exists for: an app whose objects are ONLY at the
// legacy keys is invisible to every runtime read path. Nothing resolves it,
// nothing lists it, and — the tripwire — nothing so much as touches its
// legacy prefix on the way to finding that out.
//
// Adopt SKIPS such an app rather than failing the pass: one app's missing
// pointer must not stop every other app on the box from installing, which is
// already how a channel with nothing promoted behaves. The loudness lives in
// the error text (asserted here), which adopt prints per channel.
func TestLegacyOnlyAppIsInvisibleToTheRuntime(t *testing.T) {
	dir := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	s := &legacyTripwire{Store: dir, t: t, app: "old"}

	// A wholly legacy app: manifest, artifact and pointer all unqualified.
	m := Manifest{Schema: 1, App: "old", Version: "v1", Kind: "binary",
		Artifacts: map[string]Artifact{"linux-amd64": {File: "old", SHA256: etagOf([]byte("bin")), Size: 3}}}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dir.Put(ctx, LegacyArtifactKey("old", "v1", "old"), []byte("bin"), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := dir.Put(ctx, LegacyManifestKey("old", "v1"), raw, ""); err != nil {
		t.Fatal(err)
	}
	ptr, err := signPointer(priv, &ChannelPointer{App: "old", Channel: "stable", Version: "v1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dir.Put(ctx, LegacyChannelKey("old", "stable"), ptr, ""); err != nil {
		t.Fatal(err)
	}

	if _, err := GetManifest(ctx, s, OpsAccount, "old", "v1"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("GetManifest resolved a legacy-only app: %v", err)
	} else if !strings.Contains(err.Error(), "-from legacy") {
		t.Errorf("GetManifest miss is not actionable:\n%s", err)
	}
	if _, err := Channel(ctx, s, pub, OpsAccount, "old", "stable"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Channel resolved a legacy-only app: %v", err)
	} else if !strings.Contains(err.Error(), "carlos accounts migrate -app old -from legacy -to bab") {
		t.Errorf("Channel miss is not actionable:\n%s", err)
	}
	// Listing paths see nothing either, so the console and `carlos channels`
	// show an empty app rather than a row they cannot resolve.
	keys, err := s.List(ctx, ChannelsPrefix(OpsAccount, "old"))
	if err != nil || len(keys) != 0 {
		t.Errorf("channels listing = %v (err %v), want empty", keys, err)
	}
	rung, err := VersionRung(ctx, s, pub, OpsAccount, "old", "v1")
	if err != nil || rung != "" {
		t.Errorf("VersionRung = %q (err %v), want no rung", rung, err)
	}
}

// The other half of the bargain: the migration verb's access to legacy keys
// is EXPLICIT, and outlives the fallback. It is the upgrade path for any
// deployment arriving from a pre-accounts binary, so it works forever.
func TestGetMigrationSourceStillReadsLegacy(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	if _, err := s.Put(ctx, LegacyChannelKey("old", "stable"), []byte("legacy"), ""); err != nil {
		t.Fatal(err)
	}
	body, _, usedLegacy, err := GetMigrationSource(ctx, s,
		ChannelKey(OpsAccount, "old", "stable"), LegacyChannelKey("old", "stable"))
	if err != nil || string(body) != "legacy" || !usedLegacy {
		t.Fatalf("migration source: body=%q usedLegacy=%v err=%v", body, usedLegacy, err)
	}
	// Qualified still wins where both exist — that precedence is what stops
	// the verb copying a stale legacy pointer over a live qualified one.
	if _, err := s.Put(ctx, ChannelKey(OpsAccount, "old", "stable"), []byte("qualified"), ""); err != nil {
		t.Fatal(err)
	}
	body, _, usedLegacy, err = GetMigrationSource(ctx, s,
		ChannelKey(OpsAccount, "old", "stable"), LegacyChannelKey("old", "stable"))
	if err != nil || string(body) != "qualified" || usedLegacy {
		t.Fatalf("qualified must win: body=%q usedLegacy=%v err=%v", body, usedLegacy, err)
	}
}

// A store error that is not "not found" is never retried against legacy:
// masking a broken bucket as a fallback miss would make it look like an
// unmigrated app, and the migration would then "verify" an app it never read.
func TestGetMigrationSourcePropagatesRealErrors(t *testing.T) {
	s := &erroringStore{err: errors.New("bucket on fire")}
	_, _, _, err := GetMigrationSource(context.Background(), s, "a", "b")
	if err == nil || !strings.Contains(err.Error(), "on fire") {
		t.Fatalf("want the real error, got %v", err)
	}
}

// Promote against an app whose pointer only exists at the legacy key does not
// see it: the new pointer is a FIRST promote at the qualified key, and the
// legacy history does not come forward. That is the retirement's real cost,
// stated — carrying history across is what `accounts migrate` is for, and it
// is why a miss names that verb. The legacy object is still never deleted.
func TestPromoteDoesNotInheritALegacyPointer(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)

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
		t.Fatalf("Promote: %v", err)
	}
	ptr, err := Channel(ctx, s, pub, "kqmv", "myapp", "stable")
	if err != nil {
		t.Fatal(err)
	}
	if ptr.Version != "v2" {
		t.Fatalf("pointer = %s, want v2", ptr.Version)
	}
	if len(ptr.History) != 0 {
		t.Errorf("history = %v, want empty — a legacy pointer must not be inherited", ptr.History)
	}
	if _, _, err := s.Get(ctx, LegacyChannelKey("myapp", "stable")); err != nil {
		t.Errorf("promote deleted the legacy pointer: %v", err)
	}
}
