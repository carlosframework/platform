package appconfig

// Conditional apply and receipts (spec 2026-11-02-config-receipts-design.md
// §4.5-4.6). DirStore is enough here: these tests run in one process, so its
// mutex makes the etag check and the replace one step, which is the property
// the console only relies on from a store that reports
// release.HasAtomicConditionalPut.

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// competingPutStore lands other at key immediately before forwarding the
// caller's first Put there, at whatever position the caller asked for: the
// interleaving where another writer moves the layer between a conditional
// write's read and its write.
type competingPutStore struct {
	release.Store
	key   string
	other []byte
	done  bool
}

func (c *competingPutStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if key == c.key && !c.done {
		c.done = true
		if _, err := c.Store.Put(ctx, key, c.other, ifMatch); err != nil {
			return "", err
		}
	}
	return c.Store.Put(ctx, key, body, ifMatch)
}

func rawAt(t *testing.T, s release.Store, key string) []byte {
	t.Helper()
	raw, _, err := s.Get(context.Background(), key)
	if err != nil {
		t.Fatalf("Get %s: %v", key, err)
	}
	return raw
}

func layerVersion(t *testing.T, s release.Store, key string) string {
	t.Helper()
	l, err := LoadLayer(context.Background(), s, key, "keymail")
	if err != nil {
		t.Fatalf("LoadLayer %s: %v", key, err)
	}
	return l.Version
}

func envVars(kv map[string]string) map[string]Var {
	out := make(map[string]Var, len(kv))
	for k, v := range kv {
		out[k] = Var{Kind: "env", Value: v}
	}
	return out
}

func TestApplyIfReceiptExactNames(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	key := BundleKey("bab", "keymail", "")
	if _, err := Apply(ctx, s, "bab", "keymail", envVars(map[string]string{"A": "1", "B": "2"}), nil); err != nil {
		t.Fatal(err)
	}
	before := layerVersion(t, s, key)
	sets := map[string]Var{"C": {Kind: "env", Value: "3"}, "D": {Kind: "secret", Envelope: "sealed-elsewhere"}}
	r, err := ApplyIf(ctx, s, "bab", "keymail", "", before, sets, []string{"B", "Z"})
	if err != nil {
		t.Fatalf("ApplyIf: %v", err)
	}
	if !reflect.DeepEqual(r.Set, []string{"C", "D"}) {
		t.Errorf("Set = %v, want [C D]", r.Set)
	}
	if !reflect.DeepEqual(r.Unset, []string{"B"}) {
		t.Errorf("Unset = %v, want [B]", r.Unset)
	}
	if !reflect.DeepEqual(r.UnsetAbsent, []string{"Z"}) {
		t.Errorf("UnsetAbsent = %v, want [Z]", r.UnsetAbsent)
	}
	want := map[string]string{"C": Digest(sets["C"]), "D": Digest(sets["D"])}
	if !reflect.DeepEqual(r.Digests, want) {
		t.Errorf("Digests = %v, want exactly C and D's", r.Digests)
	}
	if r.VersionBefore != before {
		t.Errorf("VersionBefore = %q, want the layer's version before the write", r.VersionBefore)
	}
	if after := layerVersion(t, s, key); r.VersionAfter != after {
		t.Errorf("VersionAfter = %q, want the layer's version after the write %q", r.VersionAfter, after)
	}
	if !r.Changed || r.VersionAfter == r.VersionBefore {
		t.Errorf("Changed = %v (%q -> %q), want a change", r.Changed, r.VersionBefore, r.VersionAfter)
	}
}

// A receipt's lists are never nil, so the door encodes [] rather than null
// for an empty half.
func TestApplyIfReceiptEmptyListsNotNil(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	r, err := ApplyIf(context.Background(), s, "bab", "keymail", "", "", envVars(map[string]string{"A": "1"}), nil)
	if err != nil {
		t.Fatal(err)
	}
	if r.Unset == nil || r.UnsetAbsent == nil || r.Set == nil || r.Digests == nil {
		t.Fatalf("receipt has a nil list or map: %+v", r)
	}
	if r.VersionBefore != VersionNone {
		t.Errorf("VersionBefore = %q, want none for a create", r.VersionBefore)
	}
}

func TestApplyIfStaleRefusedNothingWritten(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	key := BundleKey("bab", "keymail", "")
	if _, err := Apply(ctx, s, "bab", "keymail", envVars(map[string]string{"A": "1"}), nil); err != nil {
		t.Fatal(err)
	}
	old := layerVersion(t, s, key)
	if _, err := Apply(ctx, s, "bab", "keymail", envVars(map[string]string{"A": "2"}), nil); err != nil {
		t.Fatal(err)
	}
	stored := rawAt(t, s, key)
	_, err := ApplyIf(ctx, s, "bab", "keymail", "", old, envVars(map[string]string{"B": "3"}), []string{"A"})
	if !errors.Is(err, ErrVersionMismatch) {
		t.Fatalf("ApplyIf with a stale version = %v, want ErrVersionMismatch", err)
	}
	if got := rawAt(t, s, key); !bytes.Equal(got, stored) {
		t.Fatalf("a refused conditional write changed the stored bytes:\n%s\nwas\n%s", got, stored)
	}
}

// The same refusal for a named environment, through the same ApplyIf.
func TestApplyIfStaleEnvironmentRefused(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	key := BundleKey("bab", "keymail", "staging")
	if _, err := ApplyEnvironment(ctx, s, "bab", "keymail", "staging", envVars(map[string]string{"A": "1"}), nil); err != nil {
		t.Fatal(err)
	}
	cur := layerVersion(t, s, key)
	stored := rawAt(t, s, key)
	if _, err := ApplyIf(ctx, s, "bab", "keymail", "staging", VersionNone, envVars(map[string]string{"B": "2"}), nil); !errors.Is(err, ErrVersionMismatch) {
		t.Fatalf("ApplyIf(none) on an existing environment = %v, want ErrVersionMismatch", err)
	}
	if got := rawAt(t, s, key); !bytes.Equal(got, stored) {
		t.Fatal("a refused conditional write changed the environment")
	}
	r, err := ApplyIf(ctx, s, "bab", "keymail", "staging", cur, envVars(map[string]string{"B": "2"}), nil)
	if err != nil {
		t.Fatalf("ApplyIf at the current version: %v", err)
	}
	if after := layerVersion(t, s, key); r.VersionAfter != after {
		t.Errorf("VersionAfter = %q, want %q", r.VersionAfter, after)
	}
}

func TestApplyIfRaceBetweenReadAndPut(t *testing.T) {
	base := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	key := BundleKey("bab", "keymail", "")
	if _, err := Apply(ctx, base, "bab", "keymail", envVars(map[string]string{"A": "1"}), nil); err != nil {
		t.Fatal(err)
	}
	cur := layerVersion(t, base, key)
	other := []byte(`{"schema":1,"app":"keymail","vars":{"OTHER":{"kind":"env","value":"won"}}}`)
	cs := &competingPutStore{Store: base, key: key, other: other}
	_, err := ApplyIf(ctx, cs, "bab", "keymail", "", cur, envVars(map[string]string{"B": "2"}), nil)
	if !errors.Is(err, ErrVersionMismatch) {
		t.Fatalf("ApplyIf losing the race = %v, want ErrVersionMismatch", err)
	}
	if !cs.done {
		t.Fatal("the competing writer never ran: this test proved nothing")
	}
	if got := rawAt(t, base, key); !bytes.Equal(got, other) {
		t.Fatalf("stored = %s, want the competing writer's bytes", got)
	}
}

func TestApplyIfNoneCreates(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	key := BundleKey("bab", "keymail", "")
	r, err := ApplyIf(ctx, s, "bab", "keymail", "", VersionNone, envVars(map[string]string{"A": "1"}), nil)
	if err != nil {
		t.Fatalf("ApplyIf(none) on an absent layer: %v", err)
	}
	if r.VersionBefore != VersionNone || !r.Changed {
		t.Errorf("receipt = %+v, want a change from none", r)
	}
	if after := layerVersion(t, s, key); after != r.VersionAfter {
		t.Errorf("VersionAfter = %q, want %q", r.VersionAfter, after)
	}
}

func TestApplyIfNoneOnExisting(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	key := BundleKey("bab", "keymail", "")
	if _, err := Apply(ctx, s, "bab", "keymail", envVars(map[string]string{"A": "1"}), nil); err != nil {
		t.Fatal(err)
	}
	stored := rawAt(t, s, key)
	_, err := ApplyIf(ctx, s, "bab", "keymail", "", VersionNone, envVars(map[string]string{"A": "2"}), nil)
	if !errors.Is(err, ErrVersionMismatch) {
		t.Fatalf("ApplyIf(none) on an existing layer = %v, want ErrVersionMismatch", err)
	}
	if got := rawAt(t, s, key); !bytes.Equal(got, stored) {
		t.Fatal("a refused conditional write changed the stored bytes")
	}
}

func TestApplyIfUnchangedWrite(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	if _, err := Apply(ctx, s, "bab", "keymail", envVars(map[string]string{"A": "1", "B": "2"}), nil); err != nil {
		t.Fatal(err)
	}
	r, err := ApplyIf(ctx, s, "bab", "keymail", "", "", envVars(map[string]string{"A": "1"}), nil)
	if err != nil {
		t.Fatalf("ApplyIf: %v", err)
	}
	if r.Changed || r.VersionBefore != r.VersionAfter {
		t.Fatalf("rewriting a var to its current value: Changed = %v, %q -> %q; want unchanged", r.Changed, r.VersionBefore, r.VersionAfter)
	}
	if !reflect.DeepEqual(r.Set, []string{"A"}) {
		t.Errorf("Set = %v, want [A]: the write was still made", r.Set)
	}
}

// A stored object with no "vars" key parses to a nil map; a conditional
// write onto it must not panic and must still name its version.
func TestApplyIfOntoManifestWithoutVars(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	key := BundleKey("bab", "keymail", "")
	if _, err := s.Put(ctx, key, []byte(`{"schema":1,"app":"keymail"}`), ""); err != nil {
		t.Fatal(err)
	}
	cur := layerVersion(t, s, key)
	r, err := ApplyIf(ctx, s, "bab", "keymail", "", cur, envVars(map[string]string{"A": "1"}), []string{"GONE"})
	if err != nil {
		t.Fatalf("ApplyIf: %v", err)
	}
	if !reflect.DeepEqual(r.UnsetAbsent, []string{"GONE"}) || len(r.Unset) != 0 {
		t.Errorf("Unset = %v, UnsetAbsent = %v; want [] and [GONE]", r.Unset, r.UnsetAbsent)
	}
}

func TestApplyEnvironmentOwnedIfStale(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	key := BundleKey("bab", "keymail", "team")
	if _, err := ApplyEnvironmentOwned(ctx, s, "bab", "keymail", "team", "alta", envVars(map[string]string{"A": "1"}), nil); err != nil {
		t.Fatal(err)
	}
	old := layerVersion(t, s, key)
	if _, err := ApplyEnvironmentOwned(ctx, s, "bab", "keymail", "team", "alta", envVars(map[string]string{"A": "2"}), nil); err != nil {
		t.Fatal(err)
	}
	cur := layerVersion(t, s, key)
	stored := rawAt(t, s, key)

	_, err := ApplyEnvironmentOwnedIf(ctx, s, "bab", "keymail", "team", "alta", old, envVars(map[string]string{"B": "3"}), nil)
	if !errors.Is(err, ErrVersionMismatch) {
		t.Fatalf("stale owned write = %v, want ErrVersionMismatch", err)
	}
	// The wrong scope is refused as not-owned before any version is
	// compared, even at the right version: a mismatch would tell another
	// scope the layer exists and has moved.
	for _, v := range []string{old, cur} {
		_, err = ApplyEnvironmentOwnedIf(ctx, s, "bab", "keymail", "team", "beta", v, envVars(map[string]string{"B": "3"}), nil)
		if !errors.Is(err, ErrNotOwnedBy) || errors.Is(err, ErrVersionMismatch) {
			t.Fatalf("wrong scope = %v, want ErrNotOwnedBy alone", err)
		}
	}
	if got := rawAt(t, s, key); !bytes.Equal(got, stored) {
		t.Fatal("a refused owned write changed the stored bytes")
	}

	r, err := ApplyEnvironmentOwnedIf(ctx, s, "bab", "keymail", "team", "alta", cur, envVars(map[string]string{"B": "3"}), []string{"A"})
	if err != nil {
		t.Fatalf("owned write at the current version: %v", err)
	}
	if !reflect.DeepEqual(r.Set, []string{"B"}) || !reflect.DeepEqual(r.Unset, []string{"A"}) {
		t.Errorf("receipt Set = %v, Unset = %v; want [B] and [A]", r.Set, r.Unset)
	}
	if after := layerVersion(t, s, key); r.VersionBefore != cur || r.VersionAfter != after || !r.Changed {
		t.Errorf("receipt versions %q -> %q (changed %v), want %q -> %q", r.VersionBefore, r.VersionAfter, r.Changed, cur, after)
	}
}

// The owned path loses a race the same way the default path does.
func TestApplyEnvironmentOwnedIfRace(t *testing.T) {
	base := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	key := BundleKey("bab", "keymail", "team")
	if _, err := ApplyEnvironmentOwned(ctx, base, "bab", "keymail", "team", "alta", envVars(map[string]string{"A": "1"}), nil); err != nil {
		t.Fatal(err)
	}
	cur := layerVersion(t, base, key)
	other := []byte(`{"schema":2,"app":"keymail","owner_scope":"alta","vars":{}}`)
	cs := &competingPutStore{Store: base, key: key, other: other}
	if _, err := ApplyEnvironmentOwnedIf(ctx, cs, "bab", "keymail", "team", "alta", cur, envVars(map[string]string{"B": "2"}), nil); !errors.Is(err, ErrVersionMismatch) {
		t.Fatalf("owned write losing the race = %v, want ErrVersionMismatch", err)
	}
	if got := rawAt(t, base, key); !bytes.Equal(got, other) {
		t.Fatalf("stored = %s, want the competing writer's bytes", got)
	}
}

func TestApplyEnvironmentOwnedIfNoneRefused(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	_, err := ApplyEnvironmentOwnedIf(ctx, s, "bab", "keymail", "fresh", "alta", VersionNone, envVars(map[string]string{"A": "1"}), nil)
	if !errors.Is(err, ErrConditionalCreateOwned) {
		t.Fatalf("owned create with if-version none = %v, want ErrConditionalCreateOwned", err)
	}
	if _, _, err := s.Get(ctx, BundleKey("bab", "keymail", "fresh")); err == nil {
		t.Fatal("a refused owned create wrote the environment")
	}
	// Any other expected version against an absent environment is a
	// mismatch, never the mint path.
	if _, err := ApplyEnvironmentOwnedIf(ctx, s, "bab", "keymail", "fresh", "alta", "cv1:00", envVars(map[string]string{"A": "1"}), nil); !errors.Is(err, ErrVersionMismatch) {
		t.Fatalf("owned write expecting a version of an absent environment = %v, want ErrVersionMismatch", err)
	}
	if _, _, err := s.Get(ctx, BundleKey("bab", "keymail", "fresh")); err == nil {
		t.Fatal("a refused owned write created the environment")
	}
}

// Owned says whether the layer as written is an owned environment, on every
// write path: the door decides from it whether the default bundle's version
// belongs in the receipt.
func TestReceiptOwned(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	set := envVars(map[string]string{"A": "1"})
	r, err := ApplyEnvironmentOwnedIf(ctx, s, "bab", "keymail", "team", "alta", "", set, nil)
	if err != nil || !r.Owned {
		t.Fatalf("owned write: Owned = %v, err %v; want true", r.Owned, err)
	}
	// The account's own write into that owned bundle, through ApplyIf.
	if r, err = ApplyIf(ctx, s, "bab", "keymail", "team", "", set, nil); err != nil || !r.Owned {
		t.Fatalf("ApplyIf into an owned bundle: Owned = %v, err %v; want true", r.Owned, err)
	}
	for _, env := range []string{"", "plain"} {
		if r, err = ApplyIf(ctx, s, "bab", "keymail", env, "", set, nil); err != nil || r.Owned {
			t.Fatalf("ApplyIf %q: Owned = %v, err %v; want false", env, r.Owned, err)
		}
	}
}

// The unconditional callers keep today's contract: a lost race is
// release.ErrCASConflict (the door's 409), never the conditional 412.
func TestApplyUnchangedSignatures(t *testing.T) {
	base := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	key := BundleKey("bab", "keymail", "")
	if _, err := Apply(ctx, base, "bab", "keymail", envVars(map[string]string{"A": "1"}), nil); err != nil {
		t.Fatal(err)
	}
	cs := &competingPutStore{Store: base, key: key, other: []byte(`{"schema":1,"app":"keymail","vars":{}}`)}
	_, err := Apply(ctx, cs, "bab", "keymail", envVars(map[string]string{"B": "2"}), nil)
	if !errors.Is(err, release.ErrCASConflict) || errors.Is(err, ErrVersionMismatch) {
		t.Fatalf("Apply losing the race = %v, want ErrCASConflict alone", err)
	}

	// ApplyIf with no expected version is the same unconditional write.
	cs = &competingPutStore{Store: base, key: key, other: []byte(`{"schema":1,"app":"keymail","vars":{"X":{"kind":"env","value":"y"}}}`)}
	if _, err := ApplyIf(ctx, cs, "bab", "keymail", "", "", envVars(map[string]string{"B": "2"}), nil); !errors.Is(err, release.ErrCASConflict) || errors.Is(err, ErrVersionMismatch) {
		t.Fatalf("unconditional ApplyIf losing the race = %v, want ErrCASConflict alone", err)
	}

	envKey := BundleKey("bab", "keymail", "team")
	if _, err := ApplyEnvironmentOwned(ctx, base, "bab", "keymail", "team", "alta", envVars(map[string]string{"A": "1"}), nil); err != nil {
		t.Fatal(err)
	}
	cs = &competingPutStore{Store: base, key: envKey, other: []byte(`{"schema":2,"app":"keymail","owner_scope":"alta","vars":{}}`)}
	if _, err := ApplyEnvironmentOwned(ctx, cs, "bab", "keymail", "team", "alta", envVars(map[string]string{"B": "2"}), nil); !errors.Is(err, release.ErrCASConflict) || errors.Is(err, ErrVersionMismatch) {
		t.Fatalf("ApplyEnvironmentOwned losing the race = %v, want ErrCASConflict alone", err)
	}

	// removed still counts what was there, once per name.
	if _, err := Apply(ctx, base, "bab", "keymail", envVars(map[string]string{"A": "1"}), nil); err != nil {
		t.Fatal(err)
	}
	n, err := Apply(ctx, base, "bab", "keymail", nil, []string{"A", "NOPE", "A"})
	if err != nil || n != 1 {
		t.Fatalf("Apply unset = %d, %v; want 1 removed", n, err)
	}
}
