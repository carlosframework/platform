package domains

// Account subdomains rev 4 (spec 2026-11-11-account-subdomains-design.md
// §4.3): remove retires the namespace claim instead of deleting it. The same
// account may unretire at once; another account replaces it only from
// NamespaceCooldown after RetiredAt. Every writer is conditional on the
// revision its caller judged, and answers the ETag of its own write.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

var retireT0 = time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC)

// heldETag attaches harbour for account and answers the attach's ETag,
// checking it is the ETag the key now reads at.
func heldETag(t *testing.T, s release.Store, account string) string {
	t.Helper()
	etag, created, err := AttachAccountNamespace(context.Background(), s, "harbour", nsApps, account, "2026-11-11T00:00:00Z", "ops@example.com")
	if err != nil || !created || etag == "" {
		t.Fatalf("attach = (%q, %v, %v)", etag, created, err)
	}
	if _, got, err := GetClaimETag(context.Background(), s, NamespaceHost("harbour", nsApps)); err != nil || got != etag {
		t.Fatalf("attach answered ETag %q, the key reads %q (%v)", etag, got, err)
	}
	return etag
}

func TestRetireAccountNamespaceStampsAndKeepsTheClaim(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	etag := heldETag(t, s, "bdq")
	host := NamespaceHost("harbour", nsApps)
	for _, c := range []struct {
		account, etag string
	}{{"bcd", etag}, {"bdq", etag + "-stale"}} {
		if _, ok, err := RetireAccountNamespace(ctx, s, "harbour", nsApps, c.account, c.etag, retireT0); err != nil || ok {
			t.Fatalf("retire as %s at %q = (%v, %v), want refused", c.account, c.etag, ok, err)
		}
	}
	retired, ok, err := RetireAccountNamespace(ctx, s, "harbour", nsApps, "bdq", etag, retireT0)
	if err != nil || !ok {
		t.Fatalf("retire = (%v, %v)", ok, err)
	}
	c, got, err := GetClaimETag(ctx, s, host)
	if err != nil || got != retired || c.RetiredAt != "2026-11-12T09:00:00Z" || c.Account != "bdq" || !c.AccountNamespace {
		t.Fatalf("after retire: %+v at %q (want %q), %v", c, got, retired, err)
	}
	if byName, _ := AccountNamespaces([]Claim{*c}, nsApps); len(byName) != 0 {
		t.Errorf("a retired claim is in force: %v", byName)
	}
	r := RetiredAccountNamespaces([]Claim{*c}, nsApps)["harbour"]
	if r.Account != "bdq" || !r.RetiredAt.Equal(retireT0) || !r.AvailableAt().Equal(retireT0.Add(time.Hour)) {
		t.Errorf("retired view = %+v", r)
	}
	// Retiring a retired claim is refused: it is not an active one.
	if _, ok, err := RetireAccountNamespace(ctx, s, "harbour", nsApps, "bdq", retired, retireT0.Add(time.Minute)); err != nil || ok {
		t.Errorf("second retire = (%v, %v), want refused", ok, err)
	}
}

func TestUnretireAccountNamespaceSameAccountOnly(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	etag := heldETag(t, s, "bdq")
	retired, _, err := RetireAccountNamespace(ctx, s, "harbour", nsApps, "bdq", etag, retireT0)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := UnretireAccountNamespace(ctx, s, "harbour", nsApps, "bcd", retired, retireT0, ""); err != nil || ok {
		t.Fatalf("unretire by another account = (%v, %v), want refused", ok, err)
	}
	if _, ok, err := UnretireAccountNamespace(ctx, s, "harbour", nsApps, "bdq", retired+"-stale", retireT0, ""); err != nil || ok {
		t.Fatalf("unretire at a stale ETag = (%v, %v), want refused", ok, err)
	}
	back, ok, err := UnretireAccountNamespace(ctx, s, "harbour", nsApps, "bdq", retired, retireT0.Add(time.Minute), "ops@example.com")
	if err != nil || !ok {
		t.Fatalf("unretire = (%v, %v)", ok, err)
	}
	c, got, _ := GetClaimETag(ctx, s, NamespaceHost("harbour", nsApps))
	if got != back || c.RetiredAt != "" || c.CreatedAt != "2026-11-12T09:01:00Z" || c.CreatedBy != "ops@example.com" {
		t.Fatalf("after unretire: %+v at %q (want %q)", c, got, back)
	}
	if byName, _ := AccountNamespaces([]Claim{*c}, nsApps); byName["harbour"] != "bdq" {
		t.Errorf("unretired claim not in force: %v", byName)
	}
	// An active claim is not unretired again.
	if _, ok, err := UnretireAccountNamespace(ctx, s, "harbour", nsApps, "bdq", back, retireT0, ""); err != nil || ok {
		t.Errorf("unretire of an active claim = (%v, %v), want refused", ok, err)
	}
}

func TestReplaceRetiredAccountNamespaceWaitsTheHour(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	etag := heldETag(t, s, "bdq")
	retired, _, err := RetireAccountNamespace(ctx, s, "harbour", nsApps, "bdq", etag, retireT0)
	if err != nil {
		t.Fatal(err)
	}
	early := retireT0.Add(NamespaceCooldown - time.Second)
	if _, ok, err := ReplaceRetiredAccountNamespace(ctx, s, "harbour", nsApps, "bcd", retired, early, "ops@example.com"); !errors.Is(err, ErrNamespaceCooling) || ok {
		t.Fatalf("replace before the hour = (%v, %v), want ErrNamespaceCooling", ok, err)
	}
	at := retireT0.Add(NamespaceCooldown)
	if _, ok, err := ReplaceRetiredAccountNamespace(ctx, s, "harbour", nsApps, "bdq", retired, at, "ops@example.com"); err != nil || ok {
		t.Fatalf("replace by the same account = (%v, %v), want refused (unretire is its door)", ok, err)
	}
	if _, ok, err := ReplaceRetiredAccountNamespace(ctx, s, "harbour", nsApps, "bcd", retired+"-stale", at, "ops@example.com"); err != nil || ok {
		t.Fatalf("replace at a stale ETag = (%v, %v), want refused", ok, err)
	}
	newETag, ok, err := ReplaceRetiredAccountNamespace(ctx, s, "harbour", nsApps, "bcd", retired, at, "ops@example.com")
	if err != nil || !ok {
		t.Fatalf("replace at the hour = (%v, %v)", ok, err)
	}
	c, got, _ := GetClaimETag(ctx, s, NamespaceHost("harbour", nsApps))
	if got != newETag || c.Account != "bcd" || c.RetiredAt != "" || c.CreatedAt != "2026-11-12T10:00:00Z" {
		t.Fatalf("after replace: %+v at %q", c, got)
	}
	// An active claim is never replaced.
	if _, ok, err := ReplaceRetiredAccountNamespace(ctx, s, "harbour", nsApps, "bab", newETag, at.Add(time.Hour), ""); err != nil || ok {
		t.Errorf("replace of an active claim = (%v, %v), want refused", ok, err)
	}
}

// TestNamespaceWritesNeverRepeatAnETag (Astra final re-review, Important
// 2): create, retire and unretire within one second by one operator would
// write the create's bytes again but for Revision. Each write carries a
// fresh one, so the ETag is new, and an undo of the create conditioned on
// its ETag leaves the successor untouched.
func TestNamespaceWritesNeverRepeatAnETag(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	host := NamespaceHost("harbour", nsApps)
	at := retireT0.Format(time.RFC3339)
	created, ok, err := AttachAccountNamespace(ctx, s, "harbour", nsApps, "bdq", at, "ops@example.com")
	if err != nil || !ok {
		t.Fatalf("attach = %v, %v", ok, err)
	}
	first, _ := GetClaim(ctx, s, host)
	retired, _, err := RetireAccountNamespace(ctx, s, "harbour", nsApps, "bdq", created, retireT0)
	if err != nil {
		t.Fatal(err)
	}
	successor, ok, err := UnretireAccountNamespace(ctx, s, "harbour", nsApps, "bdq", retired, retireT0, "ops@example.com")
	if err != nil || !ok {
		t.Fatalf("unretire = %v, %v", ok, err)
	}
	c, _ := GetClaim(ctx, s, host)
	if c.Revision == "" || len(c.Revision) != 32 || c.Revision == first.Revision {
		t.Errorf("revisions: create %q, successor %q; want two different 128-bit hex values", first.Revision, c.Revision)
	}
	same := *c
	same.Revision = first.Revision
	if same.CreatedAt != first.CreatedAt || same.CreatedBy != first.CreatedBy || same.RetiredAt != "" {
		t.Fatalf("the sequence did not reproduce the create's fields: %+v vs %+v", same, first)
	}
	if successor == created {
		t.Fatalf("the successor's ETag %q repeats the create's", successor)
	}
	if removed, err := DetachAccountNamespaceAt(ctx, s, "harbour", nsApps, "bdq", created); err != nil || removed {
		t.Fatalf("the create's undo over the successor = %v, %v; want refused", removed, err)
	}
	if _, got, err := GetClaimETag(ctx, s, host); err != nil || got != successor {
		t.Errorf("after the undo: ETag %q (%v), want the successor's %q", got, err, successor)
	}
}

// TestRetiredAccountNamespacesNeedsATime: a retired_at that does not parse
// is neither in force nor retired (the console counts it unread); a
// retired claim must pass every check a claim in force passes.
func TestRetiredAccountNamespacesNeedsATime(t *testing.T) {
	claims := []Claim{
		{Schema: 1, Host: "*.harbour.apps.test", Account: "bdq", AccountNamespace: true, RetiredAt: "yesterday"},
		{Schema: 1, Host: "*.marinax.apps.test", Account: "bdq", AccountNamespace: true, RetiredAt: "2026-11-12T09:00:00Z", App: "shop"},
		{Schema: 1, Host: "*.quayside.apps.test", Account: "bcd", AccountNamespace: true, RetiredAt: "2026-11-12T09:00:00Z"},
	}
	byName, _ := AccountNamespaces(claims, nsApps)
	if len(byName) != 0 {
		t.Errorf("in force = %v, want none", byName)
	}
	got := RetiredAccountNamespaces(claims, nsApps)
	if len(got) != 1 || got["quayside"].Account != "bcd" {
		t.Errorf("retired = %+v, want only quayside", got)
	}
}

// TestNamespaceRetiredDerivesNothing: a box derives nothing from a retired
// claim and drops the name from account_namespaces (so the edge drops the
// wildcard parent); a pass over it is complete. Unretired, it derives again.
func TestNamespaceRetiredDerivesNothing(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	reg := aliasRegWith(t)
	etag := heldETag(t, s, "bdq")
	addPlatformRoute(t, reg, "shop.bdq.apps.test", "bdq", "shop")
	reconcileNS(t, s, reg, nsApps)
	wantAliases(t, reg, "bdq", map[string]string{"shop.harbour.apps.test": "shop.bdq.apps.test"})
	retired, ok, err := RetireAccountNamespace(ctx, s, "harbour", nsApps, "bdq", etag, retireT0)
	if err != nil || !ok {
		t.Fatalf("retire = (%v, %v)", ok, err)
	}
	if rep := reconcileNS(t, s, reg, nsApps); !rep.Complete {
		t.Fatal("pass over a retired claim incomplete")
	}
	wantAliases(t, reg, "bdq", map[string]string{})
	if got := namespaces(t, reg); len(got) != 0 {
		t.Errorf("account_namespaces = %v; want empty while retired", got)
	}
	if _, ok, err := UnretireAccountNamespace(ctx, s, "harbour", nsApps, "bdq", retired, retireT0, ""); err != nil || !ok {
		t.Fatalf("unretire = (%v, %v)", ok, err)
	}
	reconcileNS(t, s, reg, nsApps)
	wantAliases(t, reg, "bdq", map[string]string{"shop.harbour.apps.test": "shop.bdq.apps.test"})
}
