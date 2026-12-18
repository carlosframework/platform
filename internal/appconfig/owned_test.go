package appconfig

// Owned environments (implementation/team-scoped-credentials.md §3, §5;
// tests §8.4, §8.11, §8.14). The render-layer canary is the point of the
// whole design: a value in the default bundle must never reach a process
// bound to an owned environment, whatever the API says.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// ownedWorld is a default bundle carrying a canary env var and a canary
// secret, and an environment `team` owned by scope `alta` with one var of
// its own. priv opens the canary secret.
func ownedWorld(t *testing.T) (context.Context, release.Store, string) {
	t.Helper()
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pubB64, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ParsePublicKey(pubB64, "test")
	if err != nil {
		t.Fatal(err)
	}
	env, err := Seal(pub, Binding{Account: "bab", App: "docs"}, []byte("owner-secret-canary"))
	if err != nil {
		t.Fatal(err)
	}
	if err := SetEnv(ctx, s, "bab", "docs", map[string]string{"OWNER_CANARY": "owner-env-canary", "SHARED": "default"}); err != nil {
		t.Fatal(err)
	}
	if err := SetSecret(ctx, s, "bab", "docs", map[string]Var{"OWNER_SECRET": {Kind: "secret", Envelope: env}}); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyEnvironmentOwned(ctx, s, "bab", "docs", "team", "alta",
		map[string]Var{"TEAM_ONLY": {Kind: "env", Value: "yes"}}, nil); err != nil {
		t.Fatal(err)
	}
	return ctx, s, priv
}

// §8.4, the render-layer canary: RenderEnv(LoadMerged(...)) of an owned
// environment contains neither the default bundle's env var nor its
// secret. This test fails if the standalone branch in loadMergedETags is
// removed (the mutation of §8.4): the merge would then fold the canaries
// in exactly as it does for an unowned environment, which the second half
// of the test pins as the contrast.
func TestLoadMergedOwnedEnvironmentIsStandalone(t *testing.T) {
	ctx, s, privB64 := ownedWorld(t)
	priv, err := ParsePrivateKey(privB64, "test")
	if err != nil {
		t.Fatal(err)
	}
	m, versions, err := LoadMergedHostVersions(ctx, s, "bab", "docs", "team", "one.docs.example")
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := RenderEnv(m, testKeys(t, priv, nil), Binding{Account: "bab", App: "docs"})
	if err != nil {
		t.Fatal(err)
	}
	got := string(rendered)
	for _, canary := range []string{"OWNER_CANARY", "owner-env-canary", "OWNER_SECRET", "owner-secret-canary", "SHARED"} {
		if strings.Contains(got, canary) {
			t.Errorf("the owned environment's render carries %q from the default bundle:\n%s", canary, got)
		}
	}
	if got != "TEAM_ONLY=yes\n" {
		t.Errorf("render = %q, want the owned bundle alone", got)
	}
	if !m.Owned() || m.OwnerScope != "alta" || m.Schema != 2 {
		t.Errorf("merged manifest = %+v, want owned by alta at schema 2", m)
	}
	if versions.Default != "" || versions.Environment == "" {
		t.Errorf("versions = %+v: the default layer was no part of the merge, the environment was", versions)
	}
	// The contrast: an UNOWNED environment still inherits, so the branch
	// above is what makes the difference.
	if err := SaveEnvironment(ctx, s, "bab", "docs", "plain", map[string]Var{"PLAIN": {Kind: "env", Value: "1"}}, nil); err != nil {
		t.Fatal(err)
	}
	m, err = LoadMerged(ctx, s, "bab", "docs", "plain")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Vars["OWNER_CANARY"]; !ok || m.Owned() {
		t.Errorf("an unowned environment stopped inheriting: %+v", m)
	}
}

// §8.4: AwaitingRestart ignores a default-bundle write for a route bound
// to an owned environment, and the owned bundle does not inherit the app's
// exec_delivery.
func TestAwaitingRestartOwnedEnvironmentInheritsNothing(t *testing.T) {
	ctx, s, _ := ownedWorld(t)
	if err := SetExecDelivery(ctx, s, "bab", "docs", ExecDeliveryFile); err != nil {
		t.Fatal(err)
	}
	routes := []registry.Route{
		{Host: "one.docs.example", Kind: "instance", App: "docs", Account: "bab", Status: "ready", Addr: "127.0.0.1:8080", Environment: "team"},
	}
	// The app opted in, the owned bundle did not: no file is written for
	// its route, so no host is pending a restart on any write. The write
	// still reached a route no pass delivers to, which is what Undelivered
	// says (named-unit config delivery design §3.4).
	if got := AwaitingRestart(ctx, s, routes, "bab", "docs", "team", []string{"TEAM_ONLY"}); len(got.Hosts) != 0 || len(got.Unresolved) != 0 || len(got.Blocked) != 0 ||
		len(got.Undelivered) != 1 || got.Undelivered[0] != "one.docs.example" {
		t.Fatalf("an owned bundle inherited the app's exec_delivery: %+v", got)
	}
	// The owned bundle's OWN opt-in counts, and then only its own writes
	// reach the route: a default-bundle write names nothing.
	if err := SetExecDeliveryAt(ctx, s, "bab", "docs", "team", ExecDeliveryFile); err != nil {
		t.Fatal(err)
	}
	if got := AwaitingRestart(ctx, s, routes, "bab", "docs", "team", []string{"TEAM_ONLY"}); len(got.Hosts) != 1 {
		t.Fatalf("an owned bundle's own write named %+v, want its route", got)
	}
	if got := AwaitingRestart(ctx, s, routes, "bab", "docs", "", []string{"OWNER_CANARY"}); !got.Empty() {
		t.Fatalf("a default-bundle write reached a route on an owned environment: %+v", got)
	}
	// The owned bundle keeps its own owner mark across the exec_delivery
	// write above.
	m, _, found, err := GetEnvironment(ctx, s, "bab", "docs", "team")
	if err != nil || !found || m.OwnerScope != "alta" || m.Schema != 2 || m.ExecDelivery != ExecDeliveryFile {
		t.Fatalf("after SetExecDeliveryAt: %+v, %v, %v", m, found, err)
	}
}

// §8.4, the box side: SyncExec renders a socket route bound to an owned
// environment from that bundle alone, and does so even when the app has no
// default bundle at all and a stale file holds keys the render drops — the
// key-loss guard is for a bound route standing in for a missing default,
// and an owned bundle is authoritative by design.
func TestSyncExecRendersOwnedEnvironmentAlone(t *testing.T) {
	ctx, s, reg, dd, priv, _ := execKit(t)
	pk, err := ParsePrivateKey(priv, "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := SetEnv(ctx, s, "bab", "docs", map[string]string{"OWNER_CANARY": "1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyEnvironmentOwned(ctx, s, "bab", "docs", "team", "alta",
		map[string]Var{"TEAM_ONLY": {Kind: "env", Value: "yes"}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Route{Host: "one.docs.example", Kind: "instance", App: "docs", Account: "bab",
		Status: "ready", Socket: "/run/carlos/one.sock", Environment: "team"}); err != nil {
		t.Fatal(err)
	}
	// A file from before the rebind, rendered with the owner's canary in
	// it: the render must replace it.
	path := filepath.Join(dd, "one.docs.example.config.env")
	if err := os.WriteFile(path, []byte("OWNER_CANARY=1\nTEAM_ONLY=old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SyncExec(ctx, reg, s, testKeys(t, pk, nil), dd, func(string) error { return nil }, "", nil); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "TEAM_ONLY=yes\n" {
		t.Fatalf("owned route's file = %q, want the owned bundle alone", got)
	}
	// With no default bundle at all, the same: the guard does not freeze
	// an owned route.
	if err := s.Delete(ctx, Key("bab", "docs")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("OWNER_CANARY=1\nTEAM_ONLY=old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SyncExec(ctx, reg, s, testKeys(t, pk, nil), dd, func(string) error { return nil }, "", nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != "TEAM_ONLY=yes\n" {
		t.Fatalf("with no default bundle, owned route's file = %q, want the owned bundle alone", got)
	}
}

// §8.14: an owned bundle is schema 2; a manifest above MaxSchema is refused
// on read and on read-for-write, which is the line an old binary (MaxSchema
// 1) draws at an owned bundle; and sync writes no env file for a bundle it
// refuses to read.
func TestOwnedBundleIsSchema2AndNewerSchemasAreRefused(t *testing.T) {
	ctx, s, _ := ownedWorld(t)
	raw, _, err := s.Get(ctx, EnvironmentKey("bab", "docs", "team"))
	if err != nil {
		t.Fatal(err)
	}
	var on struct {
		Schema int    `json:"schema"`
		Owner  string `json:"owner_scope"`
	}
	if err := json.Unmarshal(raw, &on); err != nil {
		t.Fatal(err)
	}
	if on.Schema != 2 || on.Owner != "alta" {
		t.Fatalf("owned bundle on disk = %+v, want schema 2 owned by alta", on)
	}
	if MaxSchema != 2 {
		t.Fatalf("MaxSchema = %d, want 2 (owned environments)", MaxSchema)
	}
	// The refusals, exercised at MaxSchema+1 here because this binary
	// reads 2: on main before this change the same two lines refused 2
	// (store.go's "schema %d is newer than this binary understands").
	newer := []byte(`{"schema": 3, "app": "docs", "vars": {"X": {"kind": "env", "value": "1"}}, "owner_scope": "alta"}`)
	if _, err := s.Put(ctx, EnvironmentKey("bab", "docs", "future"), newer, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadEnvironment(ctx, s, "bab", "docs", "future"); err == nil || !strings.Contains(err.Error(), "newer than this binary") {
		t.Errorf("LoadEnvironment of schema 3 = %v, want the newer-schema refusal", err)
	}
	if err := SaveEnvironment(ctx, s, "bab", "docs", "future", map[string]Var{"A": {Kind: "env", Value: "1"}}, nil); err == nil {
		t.Error("SaveEnvironment wrote over a schema-3 bundle, want a refusal")
	}
	if _, err := LoadMerged(ctx, s, "bab", "docs", "future"); err == nil {
		t.Error("LoadMerged read a schema-3 bundle, want a refusal")
	}
	// Sync leaves the route's file exactly as it was for a bundle it
	// cannot read: the old box's behaviour at an owned bundle.
	reg := testRegistry(t)
	dd := t.TempDir()
	if err := reg.Upsert(registry.Route{Host: "f.docs.example", Kind: "instance", App: "docs", Account: "bab",
		Status: "ready", Socket: "/run/carlos/f.sock", Environment: "future"}); err != nil {
		t.Fatal(err)
	}
	privB64, _, _ := GenerateKey()
	pk, _ := ParsePrivateKey(privB64, "test")
	if err := SyncExec(ctx, reg, s, testKeys(t, pk, nil), dd, func(string) error { return nil }, "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dd, "f.docs.example.config.env")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("sync wrote an env file for a bundle it refused to read: %v", err)
	}
}

func TestApplyEnvironmentOwnedCreateIsConditionalAndChecksOwnership(t *testing.T) {
	ctx, s, _ := ownedWorld(t)
	// A second scope cannot write the bundle alta owns, and its answer is
	// the not-owned sentinel, not a silent create elsewhere.
	if _, err := ApplyEnvironmentOwned(ctx, s, "bab", "docs", "team", "beta",
		map[string]Var{"X": {Kind: "env", Value: "1"}}, nil); !errors.Is(err, ErrNotOwnedBy) {
		t.Errorf("another scope's write = %v, want ErrNotOwnedBy", err)
	}
	// An unowned bundle is not a scope's to write either.
	if err := SaveEnvironment(ctx, s, "bab", "docs", "plain", map[string]Var{"P": {Kind: "env", Value: "1"}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyEnvironmentOwned(ctx, s, "bab", "docs", "plain", "alta",
		map[string]Var{"X": {Kind: "env", Value: "1"}}, nil); !errors.Is(err, ErrNotOwnedBy) {
		t.Errorf("a write into an unowned bundle = %v, want ErrNotOwnedBy", err)
	}
	// The owner's update keeps the mark and the schema, and unsets count.
	removed, err := ApplyEnvironmentOwned(ctx, s, "bab", "docs", "team", "alta",
		map[string]Var{"MORE": {Kind: "env", Value: "2"}}, []string{"TEAM_ONLY", "ABSENT"})
	if err != nil || removed != 1 {
		t.Fatalf("owner's update = %d, %v", removed, err)
	}
	m, _, _, err := GetEnvironment(ctx, s, "bab", "docs", "team")
	if err != nil || m.OwnerScope != "alta" || m.Schema != 2 || len(m.Vars) != 1 {
		t.Fatalf("after update: %+v, %v", m, err)
	}
	// An unset-only write cannot create a bundle (applyAt's rule).
	if _, err := ApplyEnvironmentOwned(ctx, s, "bab", "docs", "fresh", "alta", nil, []string{"X"}); err == nil {
		t.Error("an unset-only owned write minted a bundle")
	}
	// The create is conditional: a bundle that appears between a caller's
	// check and the write is the other writer's. Simulated by creating
	// through one scope and then asking another scope to create the same
	// name: exactly one owner.
	if _, err := ApplyEnvironmentOwned(ctx, s, "bab", "docs", "raced", "alta", map[string]Var{"A": {Kind: "env", Value: "1"}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyEnvironmentOwned(ctx, s, "bab", "docs", "raced", "beta", map[string]Var{"B": {Kind: "env", Value: "1"}}, nil); !errors.Is(err, ErrNotOwnedBy) {
		t.Errorf("second scope's create of a taken name = %v, want ErrNotOwnedBy", err)
	}
	owners, err := EnvironmentOwners(ctx, s, "bab", "docs")
	if err != nil || owners["raced"] != "alta" || owners["team"] != "alta" || owners["plain"] != "" {
		t.Fatalf("EnvironmentOwners = %v, %v", owners, err)
	}
}

func TestSetEnvironmentOwnerAdoptAndRelease(t *testing.T) {
	ctx, s, _ := ownedWorld(t)
	if err := SaveEnvironment(ctx, s, "bab", "docs", "lagged", map[string]Var{
		"OWN":            {Kind: "env", Value: "1"},
		"DOCS_SMTP_PASS": {Kind: "secret", Envelope: "x"},
	}, nil); err != nil {
		t.Fatal(err)
	}
	if err := SetEnvironmentOwner(ctx, s, "bab", "docs", "missing", "alta", nil); !errors.Is(err, ErrEnvironmentMissing) {
		t.Errorf("adopt of a missing bundle = %v, want ErrEnvironmentMissing", err)
	}
	// Adopt strips the platform-managed keys it is told to and marks the
	// bundle owned at schema 2.
	if err := SetEnvironmentOwner(ctx, s, "bab", "docs", "lagged", "alta", []string{"DOCS_SMTP_PASS"}); err != nil {
		t.Fatal(err)
	}
	m, _, _, err := GetEnvironment(ctx, s, "bab", "docs", "lagged")
	if err != nil || m.OwnerScope != "alta" || m.Schema != 2 || len(m.Vars) != 1 {
		t.Fatalf("after adopt: %+v, %v", m, err)
	}
	// Idempotent for the same scope; refused for another.
	if err := SetEnvironmentOwner(ctx, s, "bab", "docs", "lagged", "alta", nil); err != nil {
		t.Errorf("re-adopt by the owner = %v", err)
	}
	if err := SetEnvironmentOwner(ctx, s, "bab", "docs", "lagged", "beta", nil); !errors.Is(err, ErrOwnedElsewhere) {
		t.Errorf("adopt by another scope = %v, want ErrOwnedElsewhere", err)
	}
	// Release writes schema 1 back; the bundle inherits again.
	if err := SetEnvironmentOwner(ctx, s, "bab", "docs", "lagged", "", nil); err != nil {
		t.Fatal(err)
	}
	m, _, _, err = GetEnvironment(ctx, s, "bab", "docs", "lagged")
	if err != nil || m.OwnerScope != "" || m.Schema != 1 {
		t.Fatalf("after release: %+v, %v", m, err)
	}
	merged, err := LoadMerged(ctx, s, "bab", "docs", "lagged")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := merged.Vars["OWNER_CANARY"]; !ok {
		t.Error("a released bundle does not inherit the default bundle again")
	}
}

// §8.11: fork copies only the source's own keys, never the default
// bundle's and never a platform-managed one; envelopes are copied verbatim
// and render without re-sealing, v1 and v2 alike.
func TestForkEnvironmentCopiesOwnKeysVerbatim(t *testing.T) {
	ctx, s, privB64 := ownedWorld(t)
	priv, err := ParsePrivateKey(privB64, "test")
	if err != nil {
		t.Fatal(err)
	}
	pub := priv.PublicKey()
	v1, err := SealUnbound(pub, []byte("v1-plain"))
	if err != nil {
		t.Fatal(err)
	}
	v2, err := SealBound(pub, Binding{Account: "bab", App: "docs"}, []byte("v2-plain"))
	if err != nil {
		t.Fatal(err)
	}
	smtp, _ := SealUnbound(pub, []byte("smtp-pass"))
	if err := SaveEnvironment(ctx, s, "bab", "docs", "lagged", map[string]Var{
		"OWN": {Kind: "env", Value: "1"},
		"S2":  {Kind: "secret", Envelope: v2},
	}, nil); err != nil {
		t.Fatal(err)
	}
	// The v1 envelopes as a bundle holds them from before the store refused
	// a new one (hunt H3-M3).
	lagged, etag, _, err := getIfExistsAtETag(ctx, s, EnvironmentKey("bab", "docs", "lagged"))
	if err != nil {
		t.Fatal(err)
	}
	lagged.Vars["S1"] = Var{Kind: "secret", Envelope: v1}
	lagged.Vars["DOCS_SMTP_PASS"] = Var{Kind: "secret", Envelope: smtp}
	if _, _, err := putManifestAt(ctx, s, EnvironmentKey("bab", "docs", "lagged"), "docs", lagged, etag); err != nil {
		t.Fatal(err)
	}
	if err := ForkEnvironment(ctx, s, "bab", "docs", "lagged", "lagged-team", "alta", []string{"DOCS_SMTP_PASS"}); err != nil {
		t.Fatal(err)
	}
	m, _, found, err := GetEnvironment(ctx, s, "bab", "docs", "lagged-team")
	if err != nil || !found || m.OwnerScope != "alta" || m.Schema != 2 {
		t.Fatalf("forked bundle = %+v, %v, %v", m, found, err)
	}
	if _, ok := m.Vars["DOCS_SMTP_PASS"]; ok {
		t.Error("fork carried a platform-managed key")
	}
	if _, ok := m.Vars["OWNER_CANARY"]; ok {
		t.Error("fork carried a default-bundle key")
	}
	if m.Vars["S1"].Envelope != v1 || m.Vars["S2"].Envelope != v2 {
		t.Error("fork re-sealed or altered an envelope")
	}
	merged, err := LoadMerged(ctx, s, "bab", "docs", "lagged-team")
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := RenderEnv(merged, testKeys(t, priv, nil), Binding{Account: "bab", App: "docs"})
	if err != nil {
		t.Fatalf("a forked secret did not render on the box: %v", err)
	}
	if string(rendered) != "OWN=1\nS1=v1-plain\nS2=v2-plain\n" {
		t.Errorf("render = %q", rendered)
	}
	// Refusals: a missing source, a source owned by another scope, a
	// target that exists.
	if err := ForkEnvironment(ctx, s, "bab", "docs", "nope", "x", "alta", nil); !errors.Is(err, ErrEnvironmentMissing) {
		t.Errorf("fork of a missing source = %v", err)
	}
	if err := ForkEnvironment(ctx, s, "bab", "docs", "team", "x", "beta", nil); !errors.Is(err, ErrOwnedElsewhere) {
		t.Errorf("fork of another scope's source = %v", err)
	}
	if err := ForkEnvironment(ctx, s, "bab", "docs", "lagged", "lagged-team", "alta", nil); !errors.Is(err, ErrEnvironmentExists) {
		t.Errorf("fork onto an existing target = %v", err)
	}
	// The source the same scope owns may be forked again.
	if err := ForkEnvironment(ctx, s, "bab", "docs", "team", "team-2", "alta", nil); err != nil {
		t.Errorf("fork of the scope's own source = %v", err)
	}
}

// TestForkStaysInItsOwnAccountAndApp pins the fork's exception to the
// store's v1 rule (H3-M3 round 2, Astra P2): a fork copies envelopes,
// v1 included, but only into a new bundle of the same account and app,
// under the same names. Every object the fork writes sits under the app's
// own prefix, the new bundle names the same app, its vars are the source's
// own names with the same envelopes, and the bound secret it carries still
// opens for this (account, app) alone.
func TestForkStaysInItsOwnAccountAndApp(t *testing.T) {
	ctx, s, privB64 := ownedWorld(t)
	priv, err := ParsePrivateKey(privB64, "test")
	if err != nil {
		t.Fatal(err)
	}
	pub := priv.PublicKey()
	v1, err := SealUnbound(pub, []byte("v1-plain"))
	if err != nil {
		t.Fatal(err)
	}
	v2, err := SealBound(pub, Binding{Account: "bab", App: "docs"}, []byte("v2-plain"))
	if err != nil {
		t.Fatal(err)
	}
	if err := SaveEnvironment(ctx, s, "bab", "docs", "src", map[string]Var{"S2": {Kind: "secret", Envelope: v2}}, nil); err != nil {
		t.Fatal(err)
	}
	src, etag, _, err := getIfExistsAtETag(ctx, s, EnvironmentKey("bab", "docs", "src"))
	if err != nil {
		t.Fatal(err)
	}
	src.Vars["S1"] = Var{Kind: "secret", Envelope: v1}
	if _, _, err := putManifestAt(ctx, s, EnvironmentKey("bab", "docs", "src"), "docs", src, etag); err != nil {
		t.Fatal(err)
	}
	// Neighbours the fork must not touch: another app of the account, and
	// the same app name in another account.
	for _, n := range []struct{ acct, app string }{{"bab", "other"}, {"cac", "docs"}} {
		if err := SetEnv(ctx, s, n.acct, n.app, map[string]string{"X": "1"}); err != nil {
			t.Fatal(err)
		}
	}
	snapshot := func() map[string]string {
		t.Helper()
		keys, err := s.List(ctx, "apps/")
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, k := range keys {
			b, _, err := s.Get(ctx, k)
			if err != nil {
				t.Fatal(err)
			}
			out[k] = string(b)
		}
		return out
	}
	before := snapshot()
	if err := ForkEnvironment(ctx, s, "bab", "docs", "src", "forked", "alta", nil); err != nil {
		t.Fatal(err)
	}
	own := release.AppPrefix("bab", "docs")
	wrote := false
	for k, b := range snapshot() {
		if before[k] == b {
			continue
		}
		if !strings.HasPrefix(k, own) {
			t.Errorf("the fork wrote %s, outside %s", k, own)
		}
		if k == EnvironmentKey("bab", "docs", "forked") {
			wrote = true
		}
	}
	if !wrote {
		t.Fatal("the fork did not write its bundle")
	}
	m, _, found, err := GetEnvironment(ctx, s, "bab", "docs", "forked")
	if err != nil || !found {
		t.Fatalf("forked bundle: %v %v", found, err)
	}
	if m.App != "docs" {
		t.Errorf("forked bundle names app %q, want docs", m.App)
	}
	if got, want := strings.Join(m.SortedKeys(), ","), strings.Join(src.SortedKeys(), ","); got != want {
		t.Errorf("forked names = %s, want the source's %s", got, want)
	}
	for k, v := range src.Vars {
		if !m.Vars[k].Equal(v) {
			t.Errorf("%s: forked %+v, source %+v", k, m.Vars[k], v)
		}
	}
	if plain, err := openP256ForTest(t, priv, Binding{Account: "bab", App: "docs"}, m.Vars["S2"].Envelope); err != nil || string(plain) != "v2-plain" {
		t.Errorf("the forked bound secret does not open for its own app: %q %v", plain, err)
	}
	for _, b := range []Binding{{Account: "cac", App: "docs"}, {Account: "bab", App: "other"}} {
		if _, err := openP256ForTest(t, priv, b, m.Vars["S2"].Envelope); err == nil {
			t.Errorf("the forked bound secret opened as %+v", b)
		}
	}
}

// TestSyncKeepsRootsRefusalForAnOwnedBundle is the census review's witness
// (#280, P2): on the privileged unit-backed Sync path, an environment's
// owner mark is no authority for root to discard a hand-staged file. With
// no default bundle, a file holding keys the owned bundle lacks, or one
// Sync cannot parse, is left exactly as it was and nothing is restarted,
// for an owned bundle as for any other — a mark a service can write (a
// compromised agent can bind any route to any bundle through the
// registry) must not waive the refusal. The permitted case: once the app
// has a default bundle, or the file loses no key, the owned bundle renders
// standalone, with no default-bundle key in the file.
func TestSyncKeepsRootsRefusalForAnOwnedBundle(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	reg := testRegistry(t)
	envDir := t.TempDir()
	priv, _, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	privKey, err := ParsePrivateKey(priv, "test")
	if err != nil {
		t.Fatal(err)
	}
	// An OWNED bundle only: the app has never had a config.json.
	if _, err := ApplyEnvironmentOwned(ctx, s, "bab", "docs", "team", "alta",
		map[string]Var{"TEAM_ONLY": {Kind: "env", Value: "yes"}}, nil); err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"staged.docs.example", "garbled.docs.example", "fresh.docs.example"} {
		if err := reg.Upsert(registry.Route{
			Host: host, Kind: "instance", App: "docs", Account: "bab", Status: "ready",
			Backing: registry.BackingUnit, Environment: "team",
		}); err != nil {
			t.Fatal(err)
		}
	}
	staged := filepath.Join(envDir, "staged.docs.example.env")
	garbled := filepath.Join(envDir, "garbled.docs.example.env")
	fresh := filepath.Join(envDir, "fresh.docs.example.env")
	// A hand-staged file with a key the owned bundle does not state: the
	// hostile shape, the binding chosen through the registry.
	if err := os.WriteFile(staged, []byte("OWNER_SECRET=keep\nTEAM_ONLY=old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(garbled, []byte("not a key=value file\n\"unterminated\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	restarted := map[string]int{}
	restart := func(host string) error { restarted[host]++; return nil }
	if err := Sync(ctx, reg, s, testKeys(t, privKey, nil), envDir, restart, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(staged); string(got) != "OWNER_SECRET=keep\nTEAM_ONLY=old\n" {
		t.Fatalf("a staged file with a lost key was replaced for an owned bundle: %q", got)
	}
	if got, _ := os.ReadFile(garbled); string(got) != "not a key=value file\n\"unterminated\n" {
		t.Fatalf("an unparseable staged file was replaced for an owned bundle: %q", got)
	}
	if restarted["staged.docs.example"] != 0 || restarted["garbled.docs.example"] != 0 {
		t.Fatalf("a refused route was restarted: %v", restarted)
	}
	// The permitted case under the same rule: a route with no file, or a
	// file that loses no key, converges to the standalone render.
	// (CARLOS_PURGE is the unit tenant's own delivery, spec §7.3, not a
	// bundle key.)
	const standalone = "TEAM_ONLY=yes\nCARLOS_PURGE=header\n"
	if got, err := os.ReadFile(fresh); err != nil || string(got) != standalone {
		t.Fatalf("fresh route's file = %q, %v; want the owned bundle alone", got, err)
	}
	if restarted["fresh.docs.example"] != 1 {
		t.Fatalf("fresh route restarts = %v, want 1", restarted)
	}
	// Once the app has a default bundle the guard does not apply, and the
	// owned bundle still renders standalone: the owner's key never reaches
	// the file, and the stale key is dropped.
	if err := SetEnv(ctx, s, "bab", "docs", map[string]string{"OWNER_CANARY": "1"}); err != nil {
		t.Fatal(err)
	}
	if err := Sync(ctx, reg, s, testKeys(t, privKey, nil), envDir, restart, nil); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{staged, garbled, fresh} {
		if got, _ := os.ReadFile(path); string(got) != standalone {
			t.Fatalf("%s = %q after the default bundle appeared; want the owned bundle alone", filepath.Base(path), got)
		}
	}
}
