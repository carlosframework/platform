// The walks: the provisioning sequences every verb trusts. Each is
// check-then-create, so each is re-runnable after a half-failure — the
// same discipline internal/objstore/walk.go follows, for the same reason.
package mail

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/dnsrec"
	"github.com/carlosframework/platform/internal/release"
)

var (
	// ErrNotDeclared is a provisioning verb for an app whose member never
	// asked for email. The operator's verb never invents the declaration:
	// the env prefix and the From address are the member's to choose.
	ErrNotDeclared = errors.New("mail: app has not declared email")
	// ErrNoDomains is a provisioning verb with no VERIFIED domain. A
	// credential with no identity would be a principal that can send
	// nothing, which is worse than no credential — it looks provisioned.
	ErrNoDomains = errors.New("mail: no verified sending domain")
	// ErrNotProvisioned is a rotation or pause aimed at an app that was
	// never provisioned. These verbs edit an existing credential estate;
	// they never create one.
	ErrNotProvisioned = errors.New("mail: app has no provisioned credential")
)

// Deployment is the per-deployment configuration the walks need.
//
// DMARCRua is the aggregate-report mailto target and may be empty, in which
// case no rua is published (spec §7). SNSTopicARN receives SES events; empty
// means no configuration set is created and no counts arrive, which is a
// degraded deployment rather than a broken one.
type Deployment struct {
	Region         string
	PlatformSuffix string // e.g. "oncarlos.com" — the zone CARLOS owns
	DMARCRua       string
	SNSTopicARN    string
}

// DomainKindFor decides who publishes DNS for a domain.
//
// The suffix match is LABEL-AWARE: "evil-oncarlos.com" ends with
// "oncarlos.com" as a string but is a different zone entirely, and treating
// it as ours would have the walk try to write records into somebody else's
// domain. Only an exact match or a true subdomain counts.
func DomainKindFor(d Deployment, domain string) string {
	if d.PlatformSuffix == "" {
		return KindCustom
	}
	if domain == d.PlatformSuffix || strings.HasSuffix(domain, "."+d.PlatformSuffix) {
		return KindPlatform
	}
	return KindCustom
}

// EnsureDomain brings a sending domain into existence for an app.
//
// It is one code path for both kinds because the record SET is identical;
// only the publisher differs. For a platform domain the walk writes every
// record and returns nothing pending. For a custom domain it writes nothing
// and returns the whole set for the member to publish.
//
// The order is: create the identity FIRST (it is what mints the DKIM tokens
// the records name), then publish, then record. A crash between any two is
// repaired by running again — the identity is idempotent and token-stable,
// and the DNS writes are upserts.
func EnsureDomain(ctx context.Context, s release.Store, p Provisioner, w dnsrec.Writer,
	d Deployment, acct, app, domain string, now time.Time) (*DomainRecord, []dnsrec.Record, error) {

	if !release.ValidAccount(acct) {
		return nil, nil, fmt.Errorf("mail: invalid account %q", acct)
	}
	if !release.ValidApp(app) {
		return nil, nil, fmt.Errorf("mail: invalid app %q", app)
	}
	if !ValidDomain(domain) {
		return nil, nil, fmt.Errorf("mail: invalid domain %q", domain)
	}
	if err := p.EnsureTenant(ctx, acct); err != nil {
		return nil, nil, fmt.Errorf("mail: ensure tenant %s: %w", acct, err)
	}

	rec, etag, err := GetDomain(ctx, s, acct, domain)
	if err != nil {
		return nil, nil, err
	}
	if rec == nil {
		rec = &DomainRecord{
			Domain: domain, Kind: DomainKindFor(d, domain),
			Regions: map[string]*RegionState{}, CreatedAt: now,
		}
	}
	if rec.Regions == nil {
		rec.Regions = map[string]*RegionState{}
	}
	rec.AddApp(app)

	mailFrom := MailFromDomain(domain, d.Region)
	ident, err := p.EnsureIdentity(ctx, d.Region, domain, mailFrom)
	if err != nil {
		return nil, nil, fmt.Errorf("mail: ensure identity %s in %s: %w", domain, d.Region, err)
	}

	// configSet stays empty when no SNS topic is configured — recording a
	// name for a set that was never created would leave later sends
	// failing with "Configuration set does not exist" instead of the
	// degraded-but-working deployment the Deployment doc comment promises.
	configSet := ""
	if d.SNSTopicARN != "" {
		configSet = ConfigSetName(acct)
		if err := p.EnsureConfigSet(ctx, d.Region, configSet, d.SNSTopicARN); err != nil {
			return nil, nil, fmt.Errorf("mail: ensure config set %s: %w", configSet, err)
		}
	}

	records := RecordSet(domain, d.Region, ident.DKIMTokens, d.DMARCRua)
	var pending []dnsrec.Record
	if rec.Kind == KindPlatform {
		for _, r := range records {
			if err := w.EnsureRecord(ctx, r); err != nil {
				// Deliberately BEFORE the record is written: a failed
				// publish must leave the walk repairable by a re-run, not
				// leave a record claiming DNS that is not there.
				return nil, nil, fmt.Errorf("mail: publish %s %s: %w", r.Type, r.Name, err)
			}
		}
	} else {
		pending = records
	}

	// Preserve a status already reached: a verified region must not be
	// knocked back to pending by a re-run. StatusFailed is NOT preserved —
	// a re-run is a fresh attempt, so a previously failed region goes back
	// to pending rather than staying stuck at failed.
	status := StatusPending
	if st, ok := rec.Regions[d.Region]; ok && st.Status == StatusVerified {
		status = StatusVerified
	}
	rec.Regions[d.Region] = &RegionState{
		IdentityARN: ident.ARN, DKIMTokens: ident.DKIMTokens,
		MailFrom: mailFrom, ConfigSet: configSet,
		Status: status, CheckedAt: now,
	}
	if _, err := PutDomain(ctx, s, acct, rec, etag); err != nil {
		return nil, nil, err
	}
	return rec, pending, nil
}

// ConfigSetName is the per-account SES configuration set that carries the
// event destination feeding bounce, complaint and send counts (spec §9).
func ConfigSetName(acct string) string { return "carlos-" + acct }

// VerifyDomain re-reads SES's verdict for one (domain, region) and records
// it.
//
// SES'S STATUS IS THE ONLY AUTHORITY. This function deliberately does NOT
// do a DNS lookup to decide whether the records are live: a wildcard record
// at a parent name can synthesise an answer for a name that is genuinely
// absent, and a poller trusting its own lookup would flip a domain to
// verified while SES still refuses to sign with it. Asking SES costs a round
// trip and cannot be fooled that way.
//
// The status is recomputed from scratch each call rather than latched, so a
// domain that SES later reports FAILED leaves verified, and one that
// recovers leaves failed.
func VerifyDomain(ctx context.Context, s release.Store, p Provisioner,
	acct, domain, region string, now time.Time) (*DomainRecord, error) {

	rec, etag, err := GetDomain(ctx, s, acct, domain)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, fmt.Errorf("mail: no domain record for %s", domain)
	}
	st, ok := rec.Regions[region]
	if !ok {
		return nil, fmt.Errorf("mail: domain %s has no identity in %s", domain, region)
	}

	got, err := p.IdentityStatus(ctx, region, domain)
	if err != nil {
		return nil, fmt.Errorf("mail: identity status for %s in %s: %w", domain, region, err)
	}

	switch {
	case got.Verified():
		st.Status = StatusVerified
	case got.DKIM == "FAILED" || got.MailFrom == "FAILED":
		// Terminal at SES until DNS changes. Recording it is what stops a
		// member waiting on a spinner that will never resolve.
		st.Status = StatusFailed
	default:
		st.Status = StatusPending
	}
	st.CheckedAt = now

	if _, err := PutDomain(ctx, s, acct, rec, etag); err != nil {
		return nil, err
	}
	return rec, nil
}
