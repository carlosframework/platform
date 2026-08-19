// Task 17a: the cross-account domain claim. Closes the hole review found in
// Task 17 — SES identities are per-AWS-ACCOUNT, not per-tenant, so any
// domain one CARLOS account verifies is verified globally. Before this,
// EnsureDomain computed §4's IAM policy from a domain set that was never
// checked for OWNERSHIP: a second account could call EnsureDomain on
// "victim.com", get the same identity ARN with no proof of control, and
// Enable would hand it a policy granting ses:SendRawEmail with
// ses:FromAddress *@victim.com. These tests pin the fix: a create-only,
// globally-keyed claim decided BEFORE EnsureIdentity ever runs.
package mail

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/dnsrec"
	"github.com/carlosframework/platform/internal/release"
)

// A second account claiming a domain the first already holds must be
// refused outright: no identity, no domain record. This is the vulnerable
// path from Task 17's review, closed.
func TestEnsureDomainRefusesASecondAccountsClaim(t *testing.T) {
	ctx := context.Background()
	s, w := release.NewDirStore(t.TempDir()), dnsrec.NewMemWriter()
	pA, pB := NewMemProvisioner("A"), NewMemProvisioner("B")
	now := time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC)
	d := testDeployment()

	if _, _, err := EnsureDomain(ctx, s, pA, w, d, "aaa", "victimapp", "victim.com", now); err != nil {
		t.Fatalf("account A's first claim: %v", err)
	}

	_, _, err := EnsureDomain(ctx, s, pB, w, d, "bbb", "evilapp", "victim.com", now)
	if err == nil {
		t.Fatal("account B was allowed to claim a domain account A already holds")
	}
	if len(pB.Identities) != 0 {
		t.Fatalf("account B obtained an SES identity for a domain it does not own: %d identities", len(pB.Identities))
	}
	if rec, _, err := GetDomain(ctx, s, "bbb", "victim.com"); err != nil {
		t.Fatalf("GetDomain: %v", err)
	} else if rec != nil {
		t.Fatalf("account B got a domain record for a domain it does not own: %+v", rec)
	}
}

// The refusal must be a cross-account information leak of exactly nothing:
// a losing caller must not learn WHO holds the domain by reading the error.
func TestEnsureDomainRefusalDoesNotNameTheHolder(t *testing.T) {
	ctx := context.Background()
	s, w := release.NewDirStore(t.TempDir()), dnsrec.NewMemWriter()
	pA, pB := NewMemProvisioner("A"), NewMemProvisioner("B")
	now := time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC)
	d := testDeployment()

	if _, _, err := EnsureDomain(ctx, s, pA, w, d, "secretacct", "victimapp", "victim.com", now); err != nil {
		t.Fatalf("account A's first claim: %v", err)
	}
	_, _, err := EnsureDomain(ctx, s, pB, w, d, "bbb", "evilapp", "victim.com", now)
	if err == nil {
		t.Fatal("expected a refusal")
	}
	if strings.Contains(err.Error(), "secretacct") {
		t.Fatalf("refusal named the holding account: %v", err)
	}
	if !errors.Is(err, ErrDomainClaimed) {
		t.Fatalf("refusal was not ErrDomainClaimed: %v", err)
	}
}

// The owning account re-running EnsureDomain on its own claimed domain is
// ordinary idempotent success — a claim must never block its own holder.
func TestEnsureDomainOwnAccountReRunIsIdempotent(t *testing.T) {
	ctx := context.Background()
	s, p, w := release.NewDirStore(t.TempDir()), NewMemProvisioner("A"), dnsrec.NewMemWriter()
	now := time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC)
	d := testDeployment()

	first, _, err := EnsureDomain(ctx, s, p, w, d, "aaa", "myapp", "mine.com", now)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	second, _, err := EnsureDomain(ctx, s, p, w, d, "aaa", "myapp", "mine.com", now)
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	f, sec := first.Regions["eu-west-1"], second.Regions["eu-west-1"]
	if f.IdentityARN != sec.IdentityARN || f.DKIMTokens[0] != sec.DKIMTokens[0] {
		t.Fatal("re-running under the SAME account changed identity/tokens")
	}
	if len(p.Identities) != 1 {
		t.Fatalf("identities = %d, want 1", len(p.Identities))
	}
}

// Teardown of the last app referencing a domain must release the global
// claim, and only then — a sibling app still using the domain must keep it
// held. Once released, another account can claim it.
func TestTeardownReleasesClaimOnlyWhenLastAppGoes(t *testing.T) {
	ctx := context.Background()
	s, p, w := release.NewDirStore(t.TempDir()), NewMemProvisioner("A"), dnsrec.NewMemWriter()
	now := time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC)
	d := testDeployment()

	if _, _, err := EnsureDomain(ctx, s, p, w, d, "aaa", "app1", "shared.com", now); err != nil {
		t.Fatalf("app1 ensure: %v", err)
	}
	if _, _, err := EnsureDomain(ctx, s, p, w, d, "aaa", "app2", "shared.com", now); err != nil {
		t.Fatalf("app2 ensure: %v", err)
	}

	// Tear down app1: app2 still references the domain, so the claim must
	// stay held — a stranger must NOT be able to claim a live domain out
	// from under a sibling app.
	if err := Teardown(ctx, s, p, w, d, "aaa", "app1"); err != nil {
		t.Fatalf("teardown app1: %v", err)
	}
	pStranger := NewMemProvisioner("B")
	if _, _, err := EnsureDomain(ctx, s, pStranger, w, d, "bbb", "strangerapp", "shared.com", now); err == nil {
		t.Fatal("a stranger claimed a domain still referenced by a sibling app")
	}

	// Tear down app2, the last referrer: NOW the claim must release.
	if err := Teardown(ctx, s, p, w, d, "aaa", "app2"); err != nil {
		t.Fatalf("teardown app2: %v", err)
	}
	rec, _, err := EnsureDomain(ctx, s, pStranger, w, d, "bbb", "strangerapp", "shared.com", now)
	if err != nil {
		t.Fatalf("stranger should be able to claim the released domain: %v", err)
	}
	if rec == nil || len(pStranger.Identities) != 1 {
		t.Fatal("stranger did not actually get a fresh identity after the claim released")
	}
}

// A platform-suffixed domain is not exempt from the claim gate — one code
// path, no special case, even though these names are account-scoped by
// construction.
func TestEnsureDomainClaimsAPlatformDomainToo(t *testing.T) {
	ctx := context.Background()
	s, p, w := release.NewDirStore(t.TempDir()), NewMemProvisioner("A"), dnsrec.NewMemWriter()
	now := time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC)
	d := testDeployment()

	if _, _, err := EnsureDomain(ctx, s, p, w, d, "aaa", "seapointish", "seapointish.aaa.oncarlos.com", now); err != nil {
		t.Fatalf("EnsureDomain: %v", err)
	}
	claim, err := getDomainClaim(ctx, s, "seapointish.aaa.oncarlos.com")
	if err != nil {
		t.Fatalf("getDomainClaim: %v", err)
	}
	if claim == nil || claim.Account != "aaa" {
		t.Fatalf("platform domain did not get a claim: %+v", claim)
	}
}

// The claim must be the FIRST durable side effect — written before
// EnsureIdentity ever runs. Inject a one-shot failure at EnsureIdentity:
// the claim must already be there, but no identity was created. A re-run by
// the SAME account must then succeed — the claim must not block its own
// owner, even though it was written before the walk that owns it finished.
func TestEnsureDomainWritesClaimBeforeIdentity(t *testing.T) {
	ctx := context.Background()
	s, p, w := release.NewDirStore(t.TempDir()), NewMemProvisioner("A"), dnsrec.NewMemWriter()
	now := time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC)
	d := testDeployment()

	p.FailNext["EnsureIdentity"] = errors.New("SES down")
	if _, _, err := EnsureDomain(ctx, s, p, w, d, "aaa", "myapp", "mine.com", now); err == nil {
		t.Fatal("EnsureDomain succeeded despite an injected EnsureIdentity failure")
	}
	claim, err := getDomainClaim(ctx, s, "mine.com")
	if err != nil {
		t.Fatalf("getDomainClaim: %v", err)
	}
	if claim == nil || claim.Account != "aaa" {
		t.Fatalf("claim missing after the injected failure: %+v", claim)
	}
	if len(p.Identities) != 0 {
		t.Fatalf("identity was created despite the injected failure: %d", len(p.Identities))
	}

	rec, _, err := EnsureDomain(ctx, s, p, w, d, "aaa", "myapp", "mine.com", now)
	if err != nil {
		t.Fatalf("re-run by the claim's own owner must succeed: %v", err)
	}
	if rec == nil || len(p.Identities) != 1 {
		t.Fatal("re-run did not complete provisioning")
	}
}
