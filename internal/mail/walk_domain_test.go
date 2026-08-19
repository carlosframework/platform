package mail

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/dnsrec"
	"github.com/carlosframework/platform/internal/release"
)

func testDeployment() Deployment {
	return Deployment{Region: "eu-west-1", PlatformSuffix: "oncarlos.com",
		SNSTopicARN: "arn:aws:sns:eu-west-1:1:carlos-mail"}
}

func TestDomainKindSplitsOnWhoOwnsTheZone(t *testing.T) {
	d := testDeployment()
	if got := DomainKindFor(d, "seapointish.bag.oncarlos.com"); got != KindPlatform {
		t.Fatalf("kind = %q, want platform", got)
	}
	if got := DomainKindFor(d, "seapointish.com"); got != KindCustom {
		t.Fatalf("kind = %q, want custom", got)
	}
	// A lookalike must NOT be treated as ours — suffix matching has to be
	// label-aware, or "evil-oncarlos.com" would have CARLOS try to write
	// DNS into a zone it does not own.
	if got := DomainKindFor(d, "evil-oncarlos.com"); got != KindCustom {
		t.Fatalf("kind for a lookalike = %q, want custom", got)
	}
}

// A platform domain is published for the member: CARLOS owns the zone, so
// the walk writes every record itself and the member does nothing.
func TestEnsureDomainPublishesPlatformDNS(t *testing.T) {
	ctx := context.Background()
	s, p, w := release.NewDirStore(t.TempDir()), NewMemProvisioner("1"), dnsrec.NewMemWriter()
	now := time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC)

	rec, pending, err := EnsureDomain(ctx, s, p, w, testDeployment(),
		"bag", "seapointish", "seapointish.bag.oncarlos.com", now)
	if err != nil {
		t.Fatalf("EnsureDomain: %v", err)
	}
	if rec.Kind != KindPlatform {
		t.Fatalf("kind = %q, want platform", rec.Kind)
	}
	if len(pending) != 0 {
		t.Fatalf("a platform domain must leave nothing for the member to publish, got %d", len(pending))
	}
	// 3 DKIM + MX + SPF + DMARC
	if len(w.Records) != 6 {
		t.Fatalf("published %d records, want 6: %+v", len(w.Records), w.Records)
	}
	st := rec.Regions["eu-west-1"]
	if st.Status != StatusPending {
		t.Fatalf("status = %q, want pending — DNS is written, SES has not converged", st.Status)
	}
	if st.MailFrom != "mail-eu-west-1.seapointish.bag.oncarlos.com" {
		t.Fatalf("MailFrom = %q", st.MailFrom)
	}
}

// A custom domain is EMITTED for the customer: CARLOS cannot write their
// zone, so the same record set comes back for them to publish and nothing
// is written.
func TestEnsureDomainEmitsCustomRecordsAndWritesNothing(t *testing.T) {
	ctx := context.Background()
	s, p, w := release.NewDirStore(t.TempDir()), NewMemProvisioner("1"), dnsrec.NewMemWriter()
	now := time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC)

	rec, pending, err := EnsureDomain(ctx, s, p, w, testDeployment(),
		"bag", "seapointish", "seapointish.com", now)
	if err != nil {
		t.Fatalf("EnsureDomain: %v", err)
	}
	if rec.Kind != KindCustom {
		t.Fatalf("kind = %q, want custom", rec.Kind)
	}
	if len(pending) != 6 {
		t.Fatalf("emitted %d records for the customer, want 6", len(pending))
	}
	if len(w.Records) != 0 {
		t.Fatal("wrote into a zone CARLOS does not own")
	}
}

// Re-running is a no-op that returns the SAME tokens. This is the crash
// repair path: a walk that half-failed is fixed by running it again, and
// fresh tokens would orphan the DNS the first run published.
func TestEnsureDomainIsIdempotent(t *testing.T) {
	ctx := context.Background()
	s, p, w := release.NewDirStore(t.TempDir()), NewMemProvisioner("1"), dnsrec.NewMemWriter()
	now := time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC)
	d := testDeployment()

	first, _, err := EnsureDomain(ctx, s, p, w, d, "bag", "seapointish", "seapointish.bag.oncarlos.com", now)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	second, _, err := EnsureDomain(ctx, s, p, w, d, "bag", "seapointish", "seapointish.bag.oncarlos.com", now)
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	f, sec := first.Regions["eu-west-1"], second.Regions["eu-west-1"]
	if f.DKIMTokens[0] != sec.DKIMTokens[0] || f.IdentityARN != sec.IdentityARN {
		t.Fatal("re-running changed the identity — published DNS would be orphaned")
	}
	if len(w.Records) != 6 {
		t.Fatalf("re-running duplicated records: %d", len(w.Records))
	}
}

// A second app on one domain joins the apps set rather than re-creating the
// identity. This is the whole reason the record is account-scoped.
func TestEnsureDomainAddsASecondAppWithoutRecreating(t *testing.T) {
	ctx := context.Background()
	s, p, w := release.NewDirStore(t.TempDir()), NewMemProvisioner("1"), dnsrec.NewMemWriter()
	now := time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC)
	d := testDeployment()

	EnsureDomain(ctx, s, p, w, d, "bag", "seapointish", "shared.com", now)
	rec, _, err := EnsureDomain(ctx, s, p, w, d, "bag", "marketing", "shared.com", now)
	if err != nil {
		t.Fatalf("second app: %v", err)
	}
	if len(rec.Apps) != 2 {
		t.Fatalf("apps = %v, want both", rec.Apps)
	}
}

// A half-failure after the identity exists but before DNS is published must
// be repaired by a re-run, not left stuck.
func TestEnsureDomainRepairsAHalfFailedPublish(t *testing.T) {
	ctx := context.Background()
	s, p, w := release.NewDirStore(t.TempDir()), NewMemProvisioner("1"), dnsrec.NewMemWriter()
	now := time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC)
	d := testDeployment()

	w.FailNext["EnsureRecord"] = errors.New("route53 down")
	if _, _, err := EnsureDomain(ctx, s, p, w, d, "bag", "seapointish", "seapointish.bag.oncarlos.com", now); err == nil {
		t.Fatal("EnsureDomain succeeded despite a DNS write failure")
	}
	if _, _, err := EnsureDomain(ctx, s, p, w, d, "bag", "seapointish", "seapointish.bag.oncarlos.com", now); err != nil {
		t.Fatalf("re-run did not repair: %v", err)
	}
	if len(w.Records) != 6 {
		t.Fatalf("after repair, published %d records, want 6", len(w.Records))
	}
}
