package domains

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

func TestSubdomainRuleRefusal(t *testing.T) {
	cases := map[string]SubdomainRefusal{
		"harbour": "",
		"market":  SubdomainSqidShaped, // six frozen-alphabet letters: could be minted
		"marketx": "",                  // seven: past any sqid we will mint
		"dev":     SubdomainReserved,
		"edge":    SubdomainReserved,
		"www":     SubdomainReserved,
		"ab--x":   SubdomainShape,
		"xn--a":   SubdomainShape,
		"-a":      SubdomainShape,
		"a-":      SubdomainShape,
		"":        SubdomainShape,
		"Harbour": SubdomainShape, // not normalised
		"shop2":   "",
	}
	for name, want := range cases {
		if got := SubdomainRuleRefusal(name); got != want {
			t.Errorf("SubdomainRuleRefusal(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestNormalizeSubdomain(t *testing.T) {
	cases := []struct {
		raw  string
		want string
		ok   bool
	}{
		{" Harbour ", "harbour", true},
		{"harbour.apps.test", "", false},
		{"ab--x", "", false},
		{"", "", false},
		{"*", "", false},
		{"SHOP2", "shop2", true},
	}
	for _, c := range cases {
		got, ok := NormalizeSubdomain(c.raw)
		if got != c.want || ok != c.ok {
			t.Errorf("NormalizeSubdomain(%q) = (%q, %v), want (%q, %v)", c.raw, got, ok, c.want, c.ok)
		}
	}
}

func TestAttachAccountNamespaceIsCreateOnly(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	_, created, err := AttachAccountNamespace(ctx, s, "harbour", "apps.test", "bdq", "2026-11-11T00:00:00Z", "ops@example.com")
	if err != nil || !created {
		t.Fatalf("first attach = (%v, %v), want (true, nil)", created, err)
	}
	_, created, err = AttachAccountNamespace(ctx, s, "harbour", "apps.test", "bcd", "2026-11-11T00:00:01Z", "ops@example.com")
	if err != nil || created {
		t.Fatalf("second attach by another account = (%v, %v), want (false, nil)", created, err)
	}
	_, created, err = AttachAccountNamespace(ctx, s, "harbour", "apps.test", "bdq", "2026-11-11T00:00:02Z", "ops@example.com")
	if err != nil || created {
		t.Fatalf("repeat attach by holder = (%v, %v), want (false, nil)", created, err)
	}
	c, err := GetClaim(ctx, s, "*.harbour.apps.test")
	if err != nil {
		t.Fatal(err)
	}
	if c.Account != "bdq" {
		t.Fatalf("claim account = %q, want bdq", c.Account)
	}
	if c.Host != "*.harbour.apps.test" || !c.AccountNamespace || c.App != "" || c.Route != "" {
		t.Fatalf("claim = %+v, want Host *.harbour.apps.test, AccountNamespace, no App or Route", c)
	}
	if c.Instances || c.Wildcard || c.Catchall || c.Paths != nil || c.Placements != nil || c.Pending {
		t.Fatalf("claim carries more than a namespace: %+v", c)
	}
	if c.CreatedAt != "2026-11-11T00:00:00Z" || c.CreatedBy != "ops@example.com" || c.Schema != 1 {
		t.Fatalf("claim stamps = %+v", c)
	}
	// The wire carries the field under its declared name.
	raw, _, err := s.Get(ctx, ClaimKey("*.harbour.apps.test"))
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	if wire["account_namespace"] != true {
		t.Fatalf("wire = %s, want account_namespace true", raw)
	}
}

func TestAttachAccountNamespaceRefusesBadShape(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	for _, name := range []string{"Harbour", "harbour.x", "ab--x", ""} {
		if _, created, err := AttachAccountNamespace(ctx, s, name, "apps.test", "bdq", "t", ""); err == nil || created {
			t.Errorf("attach %q = (%v, %v), want an error", name, created, err)
		}
	}
	if _, created, err := AttachAccountNamespace(ctx, s, "harbour", "", "bdq", "t", ""); err == nil || created {
		t.Errorf("attach with no apps domain = (%v, %v), want an error", created, err)
	}
	keys, err := s.List(ctx, ClaimsPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 0 {
		t.Fatalf("refused attaches wrote %v", keys)
	}
}

func TestAttachAccountNamespaceLeavesCatchallAlone(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	if _, _, err := AttachClaim(ctx, s, Claim{Schema: 1, Host: "harbour.apps.test", Account: "bcd", App: "shop", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if _, err := AttachInstanceCatchall(ctx, s, "harbour.apps.test", "bcd", "shop", "t", ""); err != nil {
		t.Fatal(err)
	}
	_, created, err := AttachAccountNamespace(ctx, s, "harbour", "apps.test", "bdq", "t", "")
	if err != nil || created {
		t.Fatalf("attach over a catch-all = (%v, %v), want (false, nil)", created, err)
	}
	c, err := GetClaim(ctx, s, "*.harbour.apps.test")
	if err != nil {
		t.Fatal(err)
	}
	if !c.Instances || c.AccountNamespace || c.Account != "bcd" {
		t.Fatalf("catch-all changed: %+v", c)
	}
}

func TestDetachAccountNamespaceNeedsEtagAndAccount(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	if _, _, err := AttachAccountNamespace(ctx, s, "harbour", "apps.test", "bdq", "t", ""); err != nil {
		t.Fatal(err)
	}
	_, etag, err := GetClaimETag(ctx, s, NamespaceHost("harbour", "apps.test"))
	if err != nil {
		t.Fatal(err)
	}
	if removed, err := DetachAccountNamespaceAt(ctx, s, "harbour", "apps.test", "bcd", etag); err != nil || removed {
		t.Fatalf("wrong account detach = (%v, %v), want (false, nil)", removed, err)
	}
	if removed, err := DetachAccountNamespaceAt(ctx, s, "harbour", "apps.test", "bdq", etag+"-stale"); err != nil || removed {
		t.Fatalf("stale etag detach = (%v, %v), want (false, nil)", removed, err)
	}
	if _, err := GetClaim(ctx, s, "*.harbour.apps.test"); err != nil {
		t.Fatalf("claim gone after refused detaches: %v", err)
	}
	if removed, err := DetachAccountNamespaceAt(ctx, s, "harbour", "apps.test", "bdq", etag); err != nil || !removed {
		t.Fatalf("detach = (%v, %v), want (true, nil)", removed, err)
	}
	if _, err := GetClaim(ctx, s, "*.harbour.apps.test"); err == nil {
		t.Fatal("claim still there after detach")
	}
	if removed, err := DetachAccountNamespaceAt(ctx, s, "harbour", "apps.test", "bdq", etag); err != nil || removed {
		t.Fatalf("detach of an absent claim = (%v, %v), want (false, nil)", removed, err)
	}
}

func TestDetachAccountNamespaceLeavesCatchallAlone(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	if _, _, err := AttachClaim(ctx, s, Claim{Schema: 1, Host: "harbour.apps.test", Account: "bdq", App: "shop", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if _, err := AttachInstanceCatchall(ctx, s, "harbour.apps.test", "bdq", "shop", "t", ""); err != nil {
		t.Fatal(err)
	}
	_, etag, err := GetClaimETag(ctx, s, "*.harbour.apps.test")
	if err != nil {
		t.Fatal(err)
	}
	if removed, err := DetachAccountNamespaceAt(ctx, s, "harbour", "apps.test", "bdq", etag); err != nil || removed {
		t.Fatalf("namespace detach of a catch-all = (%v, %v), want (false, nil)", removed, err)
	}
}

func TestAccountNamespacesSkipsPendingAndOtherKinds(t *testing.T) {
	claims := []Claim{
		{Schema: 1, Host: "*.harbour.apps.test", Account: "bdq", AccountNamespace: true},
		{Schema: 1, Host: "*.marketx.apps.test", Account: "bcd", AccountNamespace: true, Pending: true, PendingUntil: "2099-01-01T00:00:00Z"},
		{Schema: 1, Host: "*.team.apps.test", Account: "bcd", App: "shop", Instances: true},
		{Schema: 1, Host: "team.apps.test", Account: "bcd", App: "shop", Route: "shop.bcd.apps.test"},
		// Shapes no door writes: another apps domain, two labels deep, a bad
		// label, a namespace claim that also names an app.
		{Schema: 1, Host: "*.quay.other.test", Account: "bcd", AccountNamespace: true},
		{Schema: 1, Host: "*.team.bdq.apps.test", Account: "bcd", AccountNamespace: true},
		{Schema: 1, Host: "*.xn--a.apps.test", Account: "bcd", AccountNamespace: true},
		{Schema: 1, Host: "*.dock.apps.test", Account: "bcd", App: "shop", AccountNamespace: true},
	}
	byName, byAccount := AccountNamespaces(claims, "apps.test")
	if len(byName) != 1 || byName["harbour"] != "bdq" {
		t.Fatalf("byName = %v, want only harbour→bdq", byName)
	}
	if len(byAccount) != 1 || byAccount["bdq"] != "harbour" {
		t.Fatalf("byAccount = %v, want only bdq→harbour", byAccount)
	}
}

func TestAccountNamespacesTwoNamesOneAccountIsStable(t *testing.T) {
	// The door never leaves an account two names, but a store-mode write
	// can. byName keeps both; byAccount picks the same one whatever the order.
	// pier, not quay: quay is sqid-shaped and shorter than the floor, so it
	// can never be a name and AccountNamespaces skips it (Task 5 round 1).
	a := Claim{Schema: 1, Host: "*.pier.apps.test", Account: "bdq", AccountNamespace: true}
	b := Claim{Schema: 1, Host: "*.harbour.apps.test", Account: "bdq", AccountNamespace: true}
	for _, claims := range [][]Claim{{a, b}, {b, a}} {
		byName, byAccount := AccountNamespaces(claims, "apps.test")
		if len(byName) != 2 || byAccount["bdq"] != "harbour" {
			t.Fatalf("byName = %v, byAccount = %v", byName, byAccount)
		}
	}
}

func TestParseNamespaceHost(t *testing.T) {
	host := NamespaceHost("harbour", "apps.test")
	if host != "*.harbour.apps.test" {
		t.Fatalf("NamespaceHost = %q", host)
	}
	if name, ok := ParseNamespaceHost(host, "apps.test"); !ok || name != "harbour" {
		t.Fatalf("ParseNamespaceHost(%q) = (%q, %v), want (harbour, true)", host, name, ok)
	}
	for _, h := range []string{
		"*.team.bdq.apps.test", // instance catch-all two labels deep
		"shop.apps.test",
		"harbour.apps.test",
		"*.apps.test",
		"*.harbour.other.test",
		"*.harbour.xapps.test",
		"*.xn--a.apps.test",
		"*.Harbour.apps.test",
		"",
	} {
		if name, ok := ParseNamespaceHost(h, "apps.test"); ok {
			t.Errorf("ParseNamespaceHost(%q) = (%q, true), want not ok", h, name)
		}
	}
	if _, ok := ParseNamespaceHost("*.harbour.", ""); ok {
		t.Error("empty apps domain parsed")
	}
}

// TestAccountNamespacesSkipsNamesTheRulesRefuse (Task 5 round 1): a claim no
// door writes, at the key of a label §4.2 refuses as a name, holds nothing:
// another account's sqid (bdq), a reserved label (www), a short sqid-shaped
// word (team). A 7-letter frozen-alphabet name is allowed.
func TestAccountNamespacesSkipsNamesTheRulesRefuse(t *testing.T) {
	claims := []Claim{
		{Schema: 1, Host: "*.bdq.apps.test", Account: "bcd", AccountNamespace: true},
		{Schema: 1, Host: "*.www.apps.test", Account: "bcd", AccountNamespace: true},
		{Schema: 1, Host: "*.team.apps.test", Account: "bcd", AccountNamespace: true},
		{Schema: 1, Host: "*.marketx.apps.test", Account: "bdq", AccountNamespace: true},
	}
	byName, byAccount := AccountNamespaces(claims, "apps.test")
	if len(byName) != 1 || byName["marketx"] != "bdq" {
		t.Errorf("byName = %v, want only marketx→bdq", byName)
	}
	if len(byAccount) != 1 || byAccount["bdq"] != "marketx" {
		t.Errorf("byAccount = %v, want only bdq→marketx", byAccount)
	}
}
