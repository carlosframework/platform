# Tenant Email, Plan 3 of 5: External identities and address senders

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Let an app send as one exact address under an SES identity CARLOS does not own and must never modify — `jelly@tito.io` under Tito Classic's `tito.io` — by registering that identity once per deployment, refusing every verb that would rewrite or delete it, claiming single addresses under it non-exclusively so `jam` and `stripe` can both send as `jelly@tito.io`, and giving the sender its own IAM principal whose policy names the borrowed identity, CARLOS's configuration set, the exact From address (case-insensitively) and the account's SES tenant, with `<P>_CONFIG_SET` and `<P>_TENANT` delivered beside the five variables the app already reads.

**Architecture:** `internal/mail` gains `external.go` (the `ExternalIdentity` record, its global key, the parent-walk lookup), `addressclaim.go` (the per-account, non-exclusive claim on one address) and `guard.go` (a `Provisioner` wrapper that refuses `EnsureIdentity`, `SetIdentityConfigSet` and `DeleteIdentity` for a registered domain or any subdomain of one, wired once in `cmd/console/main.go`); `policy.go` gains a second renderer, `SendAddressPolicyJSON`, and the `Provisioner` gains one verb, `EnsureAddressUser`, so the address sender's document never passes through the domain form and the domain form is left byte-identical. `Enable` and `Teardown` branch on the app sender's `Source`: the address branch ensures the tenant and the account's configuration set, associates both with the tenant, refuses an identity whose own default set is not CARLOS's, and delivers the two extra variables; teardown disassociates and drops the claim and never touches the identity. The console gains `apiexternal.go` with four operator doors and one member door, and `svcrole` gains `Mail`, which every email door moves to.

**Tech Stack:** Go 1.26, `internal/mail`, `internal/console` (the email API doors, the operator gate), `internal/svcrole`, `internal/release` (Store, `NewDirStore`, `ErrCASConflict`, `AppPrefix`, `ValidAccount`, `ValidApp`), `internal/appconfig` (`Apply`, `Seal`, `ValidVarValue`), `aws-sdk-go-v2/service/sesv2 v1.66.6`, root-package `mail_cli.go`, `cmd/console/main.go`.

**Spec:** `docs/superpowers/specs/2026-09-15-tenant-email-senders-design.md` — §11 step 3 is the whole of this plan's mandate. §7 (external identities, address claims, the provisioner refusal, the address branch through enable and the policy renderer, `<P>_CONFIG_SET`), §4.1 (the spike's four answers, which this plan builds to with no conditional branches), §6.1's one paragraph on `svcrole.Mail`, and §3's ruling that there is no tenant-level default configuration set are in scope. §6.2–§6.5, §8's pause verbs and counting, and everything about instance senders are **not**: no per-instance config layer, no `ConfigAck` change, no instance doors, no `TenantStatus`, no `SetTenantSending`, no `mail_sender_counts` work beyond what plan 2 already landed.

## Assumed from plan 2

Plan 2 (`docs/superpowers/plans/2026-09-15-tenant-email-2-senders.md`) is merged before this one starts. Every name below is **its** to define; this plan consumes them and redefines none of them.

```go
// internal/mail/sender.go
const (ScopeApp, ScopeInstance, SourceDomain, SourceAddress, SenderAppID, PauseKindPerInstance string)
type Sender struct {
    Schema int; ID, Slug, Scope, Host, Source string
    Declared *Declared; Grant *GrantBlock; Provisioned *Provisioned; Standalone []*Standalone
    Identity, Address, TenantARN string
    PerInstance bool
    Salt string
}
func SendersPrefix(acct, app string) string
func SenderKey(acct, app, id string) string
func ValidSenderID(id string) bool
type SenderNameSet struct{ Slug, IAMUser, Tenant, ConfigSet string }
func SenderNames(acct, app, senderID, salt string) (SenderNameSet, error)
func (n SenderNameSet) StandaloneUser(acct, app, credential string) (string, error)
var ErrNameTooLong error
type CallerIndex struct{ Schema int; IAMUser, Account, App, Sender string; CreatedAt time.Time }
func CallerKey(iamUser string) string
func GetCallerIndex(ctx context.Context, s release.Store, iamUser string) (*CallerIndex, error)
func PutCallerIndex(ctx context.Context, s release.Store, iamUser, acct, app, sender string, now time.Time) error
func DeleteCallerIndex(ctx context.Context, s release.Store, iamUser, acct, app, sender string) error
func ResolveSenderNames(ctx context.Context, s release.Store, acct, app string, sn *Sender, now time.Time) (SenderNameSet, bool, error)
func SenderOfCaller(ctx context.Context, s release.Store, caller string) (acct, app, sender string, ok bool)
var ErrCallerClaimed error

// internal/mail/mail.go
func Key(acct, app string) string        // apps/<acct>/<app>/email/senders/app.json
func LegacyKey(acct, app string) string  // apps/<acct>/<app>/email.json
func Get(ctx context.Context, s release.Store, acct, app string) (*Record, string, error)
func Put(ctx context.Context, s release.Store, acct, app string, rec *Record, etag string) (string, error)
func GetSender(ctx context.Context, s release.Store, acct, app, id string) (*Sender, string, error)
func PutSender(ctx context.Context, s release.Store, acct, app string, sn *Sender, etag string) (string, error)
func ListSenders(ctx context.Context, s release.Store, acct, app string) ([]*Sender, error)
func (r *Record) sender() *Sender        // unexported; carries Identity/Address/PerInstance/Salt forward
func (s *Sender) record(app string) *Record

// internal/mail/provisioner.go, aws.go, memprovisioner.go
AssociateTenantResource(ctx context.Context, tenant, resourceARN string) error
DisassociateTenantResource(ctx context.Context, tenant, resourceARN string) error
// MemProvisioner.TenantResources map[string]map[string]bool, and DeleteIdentity refuses an associated identity.

// internal/mail/domain.go
func ConfigSetARN(identityARN, configSet string) (string, bool)

// internal/mail/walk.go
func SetSenderPaused(ctx context.Context, s release.Store, p Provisioner, acct, app, sender string, paused bool, kind string, now time.Time) (*Sender, error)
var ErrPerInstance error

// internal/console
func (s *Store) RecordMailEvent(ctx context.Context, acct, app, sender, day, evType string) error
func (s *Store) MailCounts(ctx context.Context, acct, app, sender, day string) (MailCounts, error)
func (s *Server) enforceMailLimits(ctx context.Context, acct, app, sender string, now time.Time) (bool, string, error)
func (s *Server) resumeStaleCapPause(ctx context.Context, acct, app, sender string, sn *mail.Sender, now time.Time) (*mail.Sender, bool, error)
func mailCapFor(g *mail.GrantBlock) int
// emailReply's map carries "senders": []map[string]any{...} beside its unchanged top-level fields.

// mail_cli.go
type apiEmailSender struct{ ID, Scope, Source, Host, Address string; Active bool; PauseKind string; DailyCap int; KeyID string; Counts apiEmailCounts }
// apiEmailReply.Senders []apiEmailSender `json:"senders"`
```

## Global Constraints

- **The gate before every commit:** `go build ./... && go vet ./... && go test ./... -count=1` all clean, and `gofmt -l .` empty over the whole tree. Env: `GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off`. Socket-binding tests need `TMPDIR=/tmp/g`. Go commands may need the sandbox disabled; "read-only file system" from the toolchain is the tell.
- **This repo lands through `amadan branch merge`, never a GitHub PR.** Branch `worktree-tenant-email-senders`. CI is `.amadan/ci.d/`, triggered by a push to the `amadan` remote; a branch pushed only to `origin` has been gated by nothing.
- **The spike is finished and its answers are in §4.1. Build to them, with no conditional branches and no feature flags.** The `ses:TenantName` condition stays in the address policy; the bundle carries both `<P>_CONFIG_SET` and `<P>_TENANT`; enable refuses an external identity whose own default configuration set is not CARLOS's; teardown disassociates before anything else, because SES refuses to delete or release an identity that still has an association.
- **CARLOS NEVER WRITES A BORROWED IDENTITY.** `CreateEmailIdentity`, `PutEmailIdentityMailFromAttributes` (both inside `EnsureIdentity`), `SetIdentityConfigSet` and `DeleteIdentity` are refused for a registered domain and for every subdomain of one. The wrapper is the enforcement, the `EnsureDomain` refusal is the door, and both are tested.
- **No behaviour change for a domain sender.** `SendPolicyJSON` renders the same bytes it renders today, with no tenant condition added: nothing delivers `<P>_TENANT` to a domain sender, so a tenant condition on that document would be 554 on every send for the whole fleet. The address form is a second renderer, and a test pins the domain form byte-identical.
- **Wire-shape changes are additive.** `emailReply`'s existing fields keep their meanings; the address sender appears through plan 2's `senders` array plus the fields this plan adds to each entry. An older CLI keeps working.
- **Every door refuses the same way it refuses today.** An unknown account, an unknown app and someone else's account are one byte-identical 404 (`apiAccountApp`); the operator doors are `cliUser` -> `IsOperator` -> `mailOperator` -> a bare `http.NotFound`, exactly as `handleAPIEmailPause` (`apimail.go:1290-1304`) and `storeEntitlementOperator` (`apistore_entitlement.go:92`) do.
- **Every line number here is PRE-PLAN-2.** They were read off the tree as it stands before plan 2 lands, and they are exact against that tree — but plan 2 inserts code above most of them in `walk.go`, `mail.go`, `provisioner.go` and `memprovisioner.go`, so by the time this plan is executed they will all have drifted down. Navigate by FUNCTION NAME and use the number as a hint about where to look. A citation that lands in the wrong place is a citation to re-read, not a reason to edit what is there.
- Copy: no em dashes. Full stop and a new sentence, lower case. Comments are full sentences saying why, never process history; log lines use `->` between values.
- Tasks 14 and 15 add member-facing CLI copy. Run the `copy-review` gate on the new strings before they land, as every user-facing string in this repo does.
- Commit after every task with the trailer `Co-Authored-By: Claude Opus 5 <noreply@anthropic.com>`.

---

## File Structure

| File | Responsibility |
|---|---|
| `internal/mail/external.go` (create) | `ExternalIdentity`, `ExternalIdentityKey`, `Get`/`Put`/`Delete`/`ListExternalIdentities`, `ExternalIdentityFor` (the parent walk) |
| `internal/mail/external_test.go` (create) | the record, the global key, the subdomain cover, the ARN refusal |
| `internal/mail/guard.go` (create) | `GuardExternalIdentities`: the `Provisioner` wrapper refusing the four write verbs, `ErrExternalIdentity` |
| `internal/mail/guard_test.go` (create) | the pinned refusal, including a subdomain, and the pass-through for everything else |
| `internal/mail/addressclaim.go` (create) | `AddressClaim`, `ValidAddress`, `ClaimAddress`, `ReleaseAddressClaim`, `GetAddressClaim`, `ListAddressClaims`, `ErrAddressClaimed`, `ErrAddressNotOpen` |
| `internal/mail/policy.go` (modify) | `SendAddressPolicyJSON`: the address form, `StringEqualsIgnoreCase ses:FromAddress` plus `StringEquals ses:TenantName` |
| `internal/mail/provisioner.go`, `aws.go`, `memprovisioner.go` (modify) | `EnsureAddressUser`; `Status.VerifiedExternal()` |
| `internal/mail/walk.go` (modify) | `EnsureDomain` refuses before `claimDomain`; `ClaimAddressSender`; `Enable`'s address branch; `writeSMTPEnv`'s extra vars; `EnvDeliveredSender`; `Teardown`'s address branch and the orphan sweep |
| `internal/svcrole/svcrole.go` (modify) | `Mail` joins the catalogue |
| `internal/console/svcroutes_test.go` (modify) | `closedDoors` gains the operator doors, the count moves, and the new role's door list is pinned |
| `internal/console/apimail.go` (modify) | every email door moves to `Allow(svcrole.Mail)`; `mailWriteGates` takes the service budget; the address door; the reply's address fields |
| `internal/console/apiexternal.go` (create) | the four operator doors and the operator grant |
| `cmd/console/main.go` (modify) | wrap the SES provisioner in `GuardExternalIdentities` |
| `mail_cli.go` (modify) | `carlos email external-identity register/deregister/list/claims/grant`, and `enable --from` taking the address path |

---

### Task 1: The external-identity record

**Files:**
- Create: `internal/mail/external.go`, `internal/mail/external_test.go`

**Interfaces:**
- Consumes: `ValidDomain` (`domain.go:78`), `Schema` (`mail.go:28`), `release.Store`.
- Produces:
  ```go
  type ExternalIdentity struct {
      Schema      int       `json:"schema"`
      Domain      string    `json:"domain"`
      Region      string    `json:"region"`
      IdentityARN string    `json:"identity_arn"`
      Open        bool      `json:"open"`
      Note        string    `json:"note,omitempty"`
      By          string    `json:"by"`
      At          time.Time `json:"at"`
  }
  func ExternalIdentityKey(domain string) string
  func GetExternalIdentity(ctx context.Context, s release.Store, domain string) (*ExternalIdentity, string, error)
  func PutExternalIdentity(ctx context.Context, s release.Store, rec *ExternalIdentity, etag string) (string, error)
  func DeleteExternalIdentity(ctx context.Context, s release.Store, domain string) error
  func ListExternalIdentities(ctx context.Context, s release.Store) ([]*ExternalIdentity, error)
  func ExternalIdentityFor(ctx context.Context, s release.Store, domain string) (*ExternalIdentity, error)
  ```

- [ ] **Step 1: Write the failing test**

`internal/mail/external_test.go` (create):

```go
package mail

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// The external identity is registered ONCE PER DEPLOYMENT, not per account:
// tito.io is one identity at SES whoever asks about it, so its record lives
// at a global key exactly as the domain claim does (domainclaim.go:42).
func TestExternalIdentityIsRegisteredGloballyAndReadBack(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	now := time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)

	if got := ExternalIdentityKey("tito.io"); got != "email/external-identities/tito.io.json" {
		t.Fatalf("ExternalIdentityKey = %q", got)
	}
	rec := &ExternalIdentity{
		Domain: "tito.io", Region: "eu-west-1",
		IdentityARN: "arn:aws:ses:eu-west-1:665106592142:identity/tito.io",
		Open:        true, Note: "tito classic owns this identity", By: "paul@tito.io", At: now,
	}
	etag, err := PutExternalIdentity(ctx, s, rec, "")
	if err != nil || etag == "" {
		t.Fatalf("PutExternalIdentity = %q %v", etag, err)
	}
	got, gotEtag, err := GetExternalIdentity(ctx, s, "tito.io")
	if err != nil || got == nil {
		t.Fatalf("GetExternalIdentity = %+v %v", got, err)
	}
	if got.IdentityARN != rec.IdentityARN || !got.Open || got.By != "paul@tito.io" || got.Schema != Schema {
		t.Fatalf("round trip lost something: %+v", got)
	}
	// A CAS position, so a second operator editing the record concurrently
	// loses rather than clobbers.
	if _, err := PutExternalIdentity(ctx, s, rec, ""); !errors.Is(err, release.ErrCASConflict) {
		t.Fatalf("a create over an existing record = %v, want ErrCASConflict", err)
	}
	if _, err := PutExternalIdentity(ctx, s, rec, gotEtag); err != nil {
		t.Fatalf("a write at the right etag = %v", err)
	}

	all, err := ListExternalIdentities(ctx, s)
	if err != nil || len(all) != 1 || all[0].Domain != "tito.io" {
		t.Fatalf("ListExternalIdentities = %+v %v", all, err)
	}
	if err := DeleteExternalIdentity(ctx, s, "tito.io"); err != nil {
		t.Fatal(err)
	}
	if got, _, err := GetExternalIdentity(ctx, s, "tito.io"); got != nil || err != nil {
		t.Fatalf("after delete = %+v %v, want (nil, nil)", got, err)
	}
	// Absent is a state, not an error, matching every other read here.
	if _, _, err := GetExternalIdentity(ctx, s, "nobody.example.com"); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an absent record errored: %v", err)
	}
	// Deleting twice is a quiet no-op, so a retried deregistration is fine.
	if err := DeleteExternalIdentity(ctx, s, "tito.io"); err != nil {
		t.Fatal(err)
	}
}

// The refusal scope is the identity AND every subdomain of it (design §7): a
// claim on mail.tito.io would otherwise let CARLOS create, and later delete,
// an identity underneath one it does not own.
func TestExternalIdentityCoversEverySubdomain(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	now := time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)
	if _, err := PutExternalIdentity(ctx, s, &ExternalIdentity{
		Domain: "tito.io", Region: "eu-west-1",
		IdentityARN: "arn:aws:ses:eu-west-1:665106592142:identity/tito.io", By: "op", At: now,
	}, ""); err != nil {
		t.Fatal(err)
	}
	for _, under := range []string{"tito.io", "mail.tito.io", "a.b.tito.io"} {
		got, err := ExternalIdentityFor(ctx, s, under)
		if err != nil || got == nil || got.Domain != "tito.io" {
			t.Errorf("ExternalIdentityFor(%q) = %+v %v, want tito.io", under, got, err)
		}
	}
	// A label-aware match, the same correction DomainKindFor carries
	// (walk.go:61): a name that merely ENDS with the string is a different
	// zone entirely, and the bare public suffix is nobody's.
	for _, outside := range []string{"eviltito.io", "example.com", "io.example.com"} {
		got, err := ExternalIdentityFor(ctx, s, outside)
		if err != nil || got != nil {
			t.Errorf("ExternalIdentityFor(%q) = %+v %v, want nothing", outside, got, err)
		}
	}
}

// The ARN is the string a policy Resource is built from, so it is validated
// at the one gate every registration passes through: its region and its
// identity name must be the record's own, or the policy would authorise a
// different identity from the one the operator thinks they registered.
func TestPutExternalIdentityRefusesAnARNThatDisagreesWithTheRecord(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	now := time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)
	for _, bad := range []*ExternalIdentity{
		{Domain: "tito.io", Region: "eu-west-1", IdentityARN: "arn:aws:ses:us-east-1:1:identity/tito.io", By: "op", At: now},
		{Domain: "tito.io", Region: "eu-west-1", IdentityARN: "arn:aws:ses:eu-west-1:1:identity/other.io", By: "op", At: now},
		{Domain: "tito.io", Region: "eu-west-1", IdentityARN: "arn:aws:ses:eu-west-1:1:identity/*", By: "op", At: now},
		{Domain: "tito.io", Region: "eu-west-1", IdentityARN: "not-an-arn", By: "op", At: now},
		{Domain: "tito.io", Region: "", IdentityARN: "arn:aws:ses:eu-west-1:1:identity/tito.io", By: "op", At: now},
		{Domain: "not a domain", Region: "eu-west-1", IdentityARN: "arn:aws:ses:eu-west-1:1:identity/tito.io", By: "op", At: now},
	} {
		if _, err := PutExternalIdentity(ctx, s, bad, ""); err == nil {
			t.Errorf("PutExternalIdentity accepted %+v", bad)
		}
	}
}
```

- [ ] **Step 2: Run it to verify it fails**

```bash
go test -run 'TestExternalIdentity|TestPutExternalIdentity' ./internal/mail/
```

Expected: build failure, `undefined: ExternalIdentity`.

- [ ] **Step 3: Write the code**

`internal/mail/external.go` (create):

```go
// The external identity (senders design §7): an SES identity CARLOS does
// NOT own, registered once per deployment by an operator so that accounts
// may send as single addresses under it.
//
// tito.io is the case this exists for. Tito Classic has owned that identity
// in the same AWS account for years, and the ordinary walk would adopt it and
// then rewrite it: EnsureIdentity moves MAIL FROM (aws.go:292),
// SetIdentityConfigSet binds CARLOS's configuration set as the identity's
// default (walk.go:301), the domain claim is first-come (domainclaim.go:119),
// and Teardown deletes the identity (walk.go:1205). Every one of those is a
// change to somebody else's mail. So a registered identity is read-only to
// CARLOS for ever: guard.go refuses the four write verbs, EnsureDomain
// refuses the domain before it claims anything, and the only durable thing
// CARLOS ever does to it is a tenant association, which the spike confirmed
// is inert for the owner in every respect except deletion (§4.1).
package mail

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// externalIdentitiesPrefix is GLOBAL, not under accounts/<sqid>/, for the
// reason domainClaimsPrefix is: tito.io is ONE identity at SES whoever is
// asking, and a per-account copy of that fact would let two accounts hold two
// different answers about the same identity.
const externalIdentitiesPrefix = "email/external-identities/"

func ExternalIdentityKey(domain string) string {
	return externalIdentitiesPrefix + domain + ".json"
}

// ExternalIdentity is the wire shape at ExternalIdentityKey(Domain).
//
// Region must be the deployment's own, because tenants and identities are
// both per region and an association across regions is not a thing SES has.
// Open says whether any account in the deployment may claim an address under
// this identity for itself; when it is false, an operator writes the claim as
// a grant instead (addressclaim.go). The trade-off Open carries is recorded
// in the design: with it, any account here can claim billing@tito.io, and the
// mitigation if that ever bites is a Local allowlist that is deliberately not
// built now.
type ExternalIdentity struct {
	Schema      int       `json:"schema"` // 1
	Domain      string    `json:"domain"`
	Region      string    `json:"region"`
	IdentityARN string    `json:"identity_arn"`
	Open        bool      `json:"open"`
	Note        string    `json:"note,omitempty"`
	By          string    `json:"by"`
	At          time.Time `json:"at"`
}

// GetExternalIdentity reads one registration and its CAS position. Absent is
// (nil, "", nil): "not registered" is a state, not an error, the same idiom
// GetDomain uses (domain.go:82).
func GetExternalIdentity(ctx context.Context, s release.Store, domain string) (*ExternalIdentity, string, error) {
	if !ValidDomain(domain) {
		return nil, "", fmt.Errorf("mail: invalid domain %q", domain)
	}
	raw, etag, err := s.Get(ctx, ExternalIdentityKey(domain))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, "", nil
		}
		return nil, "", err
	}
	var rec ExternalIdentity
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, "", fmt.Errorf("mail: external identity %s: %w", domain, err)
	}
	if rec.Schema > Schema {
		return nil, "", fmt.Errorf("mail: external identity %s: schema %d is newer than this binary understands, upgrade carlos", domain, rec.Schema)
	}
	return &rec, etag, nil
}

// PutExternalIdentity records a registration at the caller's CAS position;
// etag "" is create-only.
//
// The ARN is validated against the record's own domain and region, and not
// merely for shape. This string becomes the Resource of an IAM policy
// (SendAddressPolicyJSON), so an ARN naming a different identity would
// authorise sending as something nobody registered, and a wildcard would
// authorise the whole estate. SendPolicyJSON already refuses those at render
// time; refusing them at registration means the operator hears about it while
// they are still typing rather than at the first enable.
func PutExternalIdentity(ctx context.Context, s release.Store, rec *ExternalIdentity, etag string) (string, error) {
	if !ValidDomain(rec.Domain) {
		return "", fmt.Errorf("mail: invalid domain %q", rec.Domain)
	}
	if rec.Region == "" {
		return "", fmt.Errorf("mail: external identity %s: a region is required, because tenants and identities are both per region", rec.Domain)
	}
	if !validIdentityARNFor(rec.IdentityARN, rec.Region, rec.Domain) {
		return "", fmt.Errorf("mail: external identity %s: %q is not an SES identity ARN for %s in %s",
			rec.Domain, rec.IdentityARN, rec.Domain, rec.Region)
	}
	rec.Schema = Schema
	body, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return "", err
	}
	return s.Put(ctx, ExternalIdentityKey(rec.Domain), append(body, '\n'), etag)
}

// validIdentityARNFor reports whether arn is exactly
// arn:aws:ses:<region>:<account-id>:identity/<domain>, with no wildcard
// anywhere: IAM expands * and ? as match patterns in every segment, not only
// in the identity name (SendPolicyJSON's own reasoning, policy.go:143).
func validIdentityARNFor(arn, region, domain string) bool {
	if strings.ContainsAny(arn, "*?") {
		return false
	}
	parts := strings.Split(arn, ":")
	if len(parts) != 6 || parts[0] != "arn" || parts[1] != "aws" || parts[2] != "ses" {
		return false
	}
	if parts[3] != region || parts[4] == "" {
		return false
	}
	return parts[5] == "identity/"+domain
}

// DeleteExternalIdentity deregisters. Already absent is a quiet no-op, so a
// retried deregistration is not an error.
func DeleteExternalIdentity(ctx context.Context, s release.Store, domain string) error {
	if !ValidDomain(domain) {
		return fmt.Errorf("mail: invalid domain %q", domain)
	}
	return s.Delete(ctx, ExternalIdentityKey(domain))
}

// ListExternalIdentities is the operator's roster of registrations. An
// unparseable object is logged and skipped, the discipline ListDomainClaims
// applies (domainclaim.go:185): one bad record must never take the listing
// down.
func ListExternalIdentities(ctx context.Context, s release.Store) ([]*ExternalIdentity, error) {
	keys, err := s.List(ctx, externalIdentitiesPrefix)
	if err != nil {
		return nil, fmt.Errorf("mail: list external identities: %w", err)
	}
	out := make([]*ExternalIdentity, 0, len(keys))
	for _, key := range keys {
		raw, _, err := s.Get(ctx, key)
		if err != nil {
			log.Printf("mail: external identity %s -> %v", key, err)
			continue
		}
		var rec ExternalIdentity
		if err := json.Unmarshal(raw, &rec); err != nil {
			log.Printf("mail: external identity %s: unparseable -> %v", key, err)
			continue
		}
		if rec.Schema > Schema || !ValidDomain(rec.Domain) || ExternalIdentityKey(rec.Domain) != key {
			continue
		}
		out = append(out, &rec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Domain < out[j].Domain })
	return out, nil
}

// ExternalIdentityFor answers "is this name, or anything above it, an
// identity CARLOS must not touch". It walks the labels upwards, so
// mail.tito.io resolves to tito.io's registration.
//
// The walk is LABEL-AWARE by construction, which is the correction
// DomainKindFor's doc comment records for the platform suffix (walk.go:61):
// eviltito.io ends with the string "tito.io" and is a different zone
// entirely. It stops before a single label, because a public suffix is
// nobody's identity and a registration at one would refuse half the internet.
func ExternalIdentityFor(ctx context.Context, s release.Store, domain string) (*ExternalIdentity, error) {
	if !ValidDomain(domain) {
		return nil, fmt.Errorf("mail: invalid domain %q", domain)
	}
	for name := domain; ; {
		rec, _, err := GetExternalIdentity(ctx, s, name)
		if err != nil {
			return nil, err
		}
		if rec != nil {
			return rec, nil
		}
		i := strings.Index(name, ".")
		if i < 0 {
			return nil, nil
		}
		name = name[i+1:]
		if !strings.Contains(name, ".") {
			return nil, nil
		}
	}
}
```

Add `"sort"` to the file's imports.

- [ ] **Step 4: Run it to verify it passes**

```bash
go test -run 'TestExternalIdentity|TestPutExternalIdentity' ./internal/mail/
```

Expected: PASS.

- [ ] **Step 5: Gate and commit**

```bash
go build ./... && go vet ./... && go test ./... -count=1 && gofmt -l .
git add internal/mail/external.go internal/mail/external_test.go
git commit -m "mail: the external-identity record, registered once per deployment (plan 3, task 1)"
```

---

### Task 2: The provisioner wrapper that refuses to touch a borrowed identity

**Files:**
- Create: `internal/mail/guard.go`, `internal/mail/guard_test.go`
- Modify: `cmd/console/main.go` (the `mailBackends` call at `:264`, the `Releases` field at `:269`)

**Interfaces:**
- Consumes: `Provisioner` (`provisioner.go:49`), `ExternalIdentityFor`.
- Produces:
  ```go
  var ErrExternalIdentity = errors.New("mail: identity is registered as external and CARLOS may not change it")
  func GuardExternalIdentities(p Provisioner, s release.Store) Provisioner
  ```
  Refuses `EnsureIdentity`, `SetIdentityConfigSet` and `DeleteIdentity`; every other verb passes through the embedded `Provisioner` unchanged.

- [ ] **Step 1: Write the failing test**

`internal/mail/guard_test.go` (create):

```go
package mail

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// registerTitoIO is the fixture every test in this file starts from: an
// identity somebody else owns, registered here so CARLOS will not touch it.
func registerTitoIO(t *testing.T, ctx context.Context, s release.Store, open bool) *ExternalIdentity {
	t.Helper()
	rec := &ExternalIdentity{
		Domain: "tito.io", Region: "eu-west-1",
		IdentityARN: "arn:aws:ses:eu-west-1:1:identity/tito.io",
		Open:        open, By: "paul@tito.io", At: time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC),
	}
	if _, err := PutExternalIdentity(ctx, s, rec, ""); err != nil {
		t.Fatal(err)
	}
	return rec
}

// THE PINNED REFUSAL (design §7). CreateEmailIdentity and
// PutEmailIdentityMailFromAttributes both live inside EnsureIdentity, which
// would move tito.io's MAIL FROM to mail-eu-west-1.tito.io;
// SetIdentityConfigSet would take over the identity's default configuration
// set, which is Classic's; DeleteIdentity would destroy it outright. All
// three are refused for the registered domain AND for anything under it.
func TestGuardRefusesEveryVerbThatWouldChangeABorrowedIdentity(t *testing.T) {
	ctx := context.Background()
	s, inner := release.NewDirStore(t.TempDir()), NewMemProvisioner("1")
	registerTitoIO(t, ctx, s, true)
	p := GuardExternalIdentities(inner, s)

	for _, domain := range []string{"tito.io", "mail.tito.io", "a.b.tito.io"} {
		if _, err := p.EnsureIdentity(ctx, "eu-west-1", domain, "mail-eu-west-1."+domain); !errors.Is(err, ErrExternalIdentity) {
			t.Errorf("EnsureIdentity(%q) = %v, want ErrExternalIdentity", domain, err)
		}
		if err := p.SetIdentityConfigSet(ctx, "eu-west-1", domain, "carlos-bag"); !errors.Is(err, ErrExternalIdentity) {
			t.Errorf("SetIdentityConfigSet(%q) = %v, want ErrExternalIdentity", domain, err)
		}
		if err := p.DeleteIdentity(ctx, "eu-west-1", domain); !errors.Is(err, ErrExternalIdentity) {
			t.Errorf("DeleteIdentity(%q) = %v, want ErrExternalIdentity", domain, err)
		}
	}
	// Nothing reached the backend: a refusal that had already called through
	// would be no refusal at all.
	if len(inner.Identities) != 0 {
		t.Fatalf("the guard let an identity be created: %+v", inner.Identities)
	}

	// An identity SES already holds for the owner is not disturbed by a
	// refused delete, which is the whole property: Classic's identity
	// survives whatever CARLOS's walks try to do to it.
	if _, err := inner.EnsureIdentity(ctx, "eu-west-1", "tito.io", ""); err != nil {
		t.Fatal(err)
	}
	if err := p.DeleteIdentity(ctx, "eu-west-1", "tito.io"); !errors.Is(err, ErrExternalIdentity) {
		t.Fatalf("DeleteIdentity on the live identity = %v, want ErrExternalIdentity", err)
	}
	if _, ok := inner.Identities[identityKey("eu-west-1", "tito.io")]; !ok {
		t.Fatal("the guard deleted the identity it exists to protect")
	}
}

// Everything else passes straight through, including the verbs this design
// DOES perform on a borrowed identity: reading its status, and associating
// it with a tenant, which the spike confirmed is inert for its owner (§4.1).
func TestGuardPassesThroughEveryOtherVerb(t *testing.T) {
	ctx := context.Background()
	s, inner := release.NewDirStore(t.TempDir()), NewMemProvisioner("1")
	registerTitoIO(t, ctx, s, true)
	p := GuardExternalIdentities(inner, s)

	if _, err := inner.EnsureIdentity(ctx, "eu-west-1", "tito.io", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := p.IdentityStatus(ctx, "eu-west-1", "tito.io"); err != nil {
		t.Errorf("IdentityStatus through the guard = %v", err)
	}
	if err := p.EnsureTenant(ctx, "carlos-bag"); err != nil {
		t.Errorf("EnsureTenant through the guard = %v", err)
	}
	if err := p.AssociateTenantResource(ctx, "carlos-bag", "arn:aws:ses:eu-west-1:1:identity/tito.io"); err != nil {
		t.Errorf("AssociateTenantResource through the guard = %v", err)
	}
	if err := p.DisassociateTenantResource(ctx, "carlos-bag", "arn:aws:ses:eu-west-1:1:identity/tito.io"); err != nil {
		t.Errorf("DisassociateTenantResource through the guard = %v", err)
	}
	// A domain nobody registered is ordinary in every respect.
	if _, err := p.EnsureIdentity(ctx, "eu-west-1", "harbourmail.bag.oncarlos.com", "mail-eu-west-1.harbourmail.bag.oncarlos.com"); err != nil {
		t.Errorf("EnsureIdentity on an ordinary domain = %v", err)
	}
	if err := p.DeleteIdentity(ctx, "eu-west-1", "harbourmail.bag.oncarlos.com"); err != nil {
		t.Errorf("DeleteIdentity on an ordinary domain = %v", err)
	}
}
```

- [ ] **Step 2: Run it to verify it fails**

```bash
go test -run TestGuard ./internal/mail/
```

Expected: build failure, `undefined: GuardExternalIdentities`.

- [ ] **Step 3: Write the code**

`internal/mail/guard.go` (create):

```go
// The guard (senders design §7): a Provisioner that refuses every verb which
// would change an identity CARLOS does not own.
//
// It is a WRAPPER rather than a check inside each walk, and that is the whole
// point. EnsureDomain's own refusal (walk.go) is the door a member meets, and
// it is where the good error message lives; this is the floor underneath it,
// so that a walk added later, or a repair path nobody thought about, cannot
// reach CreateEmailIdentity for tito.io by a route the door does not cover.
// One of the two would be a policy; both is an invariant.
package mail

import (
	"context"
	"errors"
	"fmt"

	"github.com/carlosframework/platform/internal/release"
)

// ErrExternalIdentity is the refusal. Callers match on it rather than on the
// message, and the console door turns it into a sentence that says what to do
// instead (claim an address under the identity).
var ErrExternalIdentity = errors.New("mail: identity is registered as external and CARLOS may not change it")

// guardedProvisioner embeds the real one, so every verb this file does not
// name passes through unchanged and a verb ADDED to the interface later is
// forwarded by construction rather than silently dropped.
type guardedProvisioner struct {
	Provisioner
	store release.Store
}

// GuardExternalIdentities wraps p so the four write verbs are refused for a
// registered identity and for every subdomain of one. A nil provisioner or a
// nil store is returned unwrapped: a deployment with no SES estate has no
// identities to protect, and one with no bucket has nowhere to have recorded
// a registration.
func GuardExternalIdentities(p Provisioner, s release.Store) Provisioner {
	if p == nil || s == nil {
		return p
	}
	return &guardedProvisioner{Provisioner: p, store: s}
}

// refuse answers nil when domain is CARLOS's to change. A read error is
// propagated rather than swallowed: "the bucket is unreachable" must not
// read as "this identity is ours", which would be the one failure mode worth
// having a guard about.
func (g *guardedProvisioner) refuse(ctx context.Context, verb, domain string) error {
	rec, err := ExternalIdentityFor(ctx, g.store, domain)
	if err != nil {
		return fmt.Errorf("mail: checking external identities before %s on %s: %w", verb, domain, err)
	}
	if rec == nil {
		return nil
	}
	return fmt.Errorf("mail: %s on %s would change %s, which is registered here as an identity this deployment does not own: %w",
		verb, domain, rec.Domain, ErrExternalIdentity)
}

// EnsureIdentity covers BOTH forbidden SES calls: CreateEmailIdentity and
// PutEmailIdentityMailFromAttributes are the two halves of it (aws.go:261,
// :292), and the second is the one that would silently move tito.io's
// envelope domain to mail-eu-west-1.tito.io and break Classic's DMARC
// alignment.
func (g *guardedProvisioner) EnsureIdentity(ctx context.Context, region, domain, mailFrom string) (Identity, error) {
	if err := g.refuse(ctx, "ensure identity", domain); err != nil {
		return Identity{}, err
	}
	return g.Provisioner.EnsureIdentity(ctx, region, domain, mailFrom)
}

// SetIdentityConfigSet would make CARLOS's configuration set the identity's
// DEFAULT, which is the owner's setting: every message Classic sends without
// naming a set would start publishing events to CARLOS's destination.
func (g *guardedProvisioner) SetIdentityConfigSet(ctx context.Context, region, domain, configSet string) error {
	if err := g.refuse(ctx, "set configuration set", domain); err != nil {
		return err
	}
	return g.Provisioner.SetIdentityConfigSet(ctx, region, domain, configSet)
}

// DeleteIdentity is the one that cannot be undone. SES would also refuse it
// while CARLOS's own tenant association stands (§4.1), but that refusal is a
// side effect of an association this deployment might not have yet, and it is
// not a rule anybody should rely on for this.
func (g *guardedProvisioner) DeleteIdentity(ctx context.Context, region, domain string) error {
	if err := g.refuse(ctx, "delete identity", domain); err != nil {
		return err
	}
	return g.Provisioner.DeleteIdentity(ctx, region, domain)
}
```

`cmd/console/main.go`: the guard needs the deployment bucket, which is opened inline in the `Config` literal today (`Releases: openStore()`, `:269`). Lift it to a variable beside the other backends (plan 2's task 4 already lifts it for the legacy sweep; use that variable if it is there) and wrap:

```go
	rel := openStore()
	mailDep := mailDeployment()
	mailProvisioner, dnsWriter := mailBackends(mailDep, mail.NewAWSProvisioner, dnsrec.NewRoute53Writer)
	// The floor under every walk (senders design §7): an identity registered
	// as external is read-only to CARLOS, whatever asks. Wrapped HERE, at the
	// one place the real provisioner is constructed, so no console can be
	// configured with an unguarded one.
	mailProvisioner = mail.GuardExternalIdentities(mailProvisioner, rel)
```

and `Releases: rel,` in the literal. The name is `rel` because that is what plan 2's task 4 hoists it as, for its own sweep; if plan 2 is in, this task adds only the wrap.

- [ ] **Step 4: Run it to verify it passes**

```bash
go test -run TestGuard ./internal/mail/ && go build ./...
```

Expected: PASS and a clean build.

- [ ] **Step 5: Gate and commit**

```bash
go build ./... && go vet ./... && go test ./... -count=1 && gofmt -l .
git add internal/mail cmd/console
git commit -m "mail: a provisioner wrapper that refuses to change a borrowed identity (plan 3, task 2)"
```

---

### Task 3: `EnsureDomain` refuses before it claims, and the orphan sweep never deletes a borrowed identity

**Files:**
- Modify: `internal/mail/walk.go` (`EnsureDomain` at `:149`, before `claimDomain` at `:171`; `Teardown`'s orphan sweep at `:1262-1294`), `internal/mail/walk_domainclaim_test.go`

**Interfaces:**
- Consumes: `ExternalIdentityFor`, `ErrExternalIdentity`, `claimDomain` (`domainclaim.go:119`), `releaseDomainClaim` (`:158`), `ListDomainClaims` (`:185`).
- Produces: no new exported name. `EnsureDomain` refuses a registered domain or any subdomain of one **before** any durable side effect; `Teardown`'s orphan sweep releases such a claim without calling `DeleteIdentity`.

- [ ] **Step 1: Write the failing test**

`internal/mail/walk_domainclaim_test.go` (append):

```go
// The refusal is BEFORE the claim (design §6.4). Order matters twice over:
// a claim taken and then refused would leave the domain held by an account
// that can never use it, and the only thing that could clear it is
// Teardown's orphan sweep, which would then have to delete an identity
// belonging to somebody else.
func TestEnsureDomainRefusesARegisteredExternalIdentityBeforeClaiming(t *testing.T) {
	ctx := context.Background()
	s, p := release.NewDirStore(t.TempDir()), NewMemProvisioner("1")
	now := time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)
	registerTitoIO(t, ctx, s, true)
	if _, err := Declare(ctx, s, "bag", "harbourmail", "HARBOURMAIL_SMTP",
		"jelly@tito.io", "owner@example.test", now); err != nil {
		t.Fatal(err)
	}

	for _, domain := range []string{"tito.io", "mail.tito.io"} {
		_, _, err := EnsureDomain(ctx, s, p, dnsrec.NewMemWriter(), testDeployment(), "bag", "harbourmail", domain, now)
		if !errors.Is(err, ErrExternalIdentity) {
			t.Errorf("EnsureDomain(%q) = %v, want ErrExternalIdentity", domain, err)
		}
		if got, err := getDomainClaim(ctx, s, domain); err != nil || got != nil {
			t.Errorf("EnsureDomain(%q) took a claim it then refused: %+v %v", domain, got, err)
		}
		if rec, _, err := GetDomain(ctx, s, "bag", domain); err != nil || rec != nil {
			t.Errorf("EnsureDomain(%q) wrote a domain record: %+v %v", domain, rec, err)
		}
	}
	if len(p.Identities) != 0 || len(p.Tenants) != 0 {
		t.Fatalf("a refused EnsureDomain still spent a backend call: %+v %+v", p.Identities, p.Tenants)
	}
}

// A claim taken BEFORE the identity was registered is the one shape that can
// still exist. Teardown's orphan sweep must release it and must NOT call
// DeleteIdentity on the way: CARLOS created nothing there, so there is
// nothing of CARLOS's to destroy, and the identity belongs to another
// product. Releasing the claim all the same is deliberate, because a claim
// nothing can ever clear would wedge the domain for every other account.
func TestTeardownNeverDeletesABorrowedIdentityToClearAnOrphanClaim(t *testing.T) {
	ctx := context.Background()
	s, p := release.NewDirStore(t.TempDir()), NewMemProvisioner("1")
	now := time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)
	if _, err := Declare(ctx, s, "bag", "harbourmail", "HARBOURMAIL_SMTP",
		"jelly@tito.io", "owner@example.test", now); err != nil {
		t.Fatal(err)
	}
	// The claim predates the registration, which is exactly how a legacy
	// orphan comes to exist.
	if err := claimDomain(ctx, s, "tito.io", "bag", "harbourmail", now); err != nil {
		t.Fatal(err)
	}
	registerTitoIO(t, ctx, s, true)
	// Classic's identity, live at SES before CARLOS ever heard of it.
	if _, err := p.EnsureIdentity(ctx, "eu-west-1", "tito.io", "mail.tito.io"); err != nil {
		t.Fatal(err)
	}

	if err := Teardown(ctx, s, p, dnsrec.NewMemWriter(), testDeployment(), "bag", "harbourmail"); err != nil {
		t.Fatalf("Teardown: %v", err)
	}
	if _, ok := p.Identities[identityKey("eu-west-1", "tito.io")]; !ok {
		t.Fatal("Teardown deleted an identity this deployment does not own")
	}
	if got, err := getDomainClaim(ctx, s, "tito.io"); err != nil || got != nil {
		t.Fatalf("the orphan claim survived Teardown: %+v %v", got, err)
	}
}
```

Add `"errors"` to the test file's imports if it is not already there.

- [ ] **Step 2: Run it to verify it fails**

```bash
go test -run 'TestEnsureDomainRefusesARegisteredExternalIdentity|TestTeardownNeverDeletesABorrowedIdentity' ./internal/mail/
```

Expected: the first fails with `EnsureDomain("tito.io") = <nil>, want ErrExternalIdentity`; the second fails because the identity is gone.

- [ ] **Step 3: Write the code**

`internal/mail/walk.go`, `EnsureDomain`, between the platform-name check (`:168-170`) and `claimDomain` (`:171`):

```go
	// A REGISTERED EXTERNAL IDENTITY IS NOT A SENDING DOMAIN (design §7).
	// Refused here, before the claim and before any backend call, for the
	// reason the claim itself is the walk's first durable side effect:
	// nothing the caller named is trustworthy until the gate says so, and a
	// claim taken and then refused by the provisioner guard would be a claim
	// only Teardown's orphan sweep could clear, which would in turn have to
	// delete an identity belonging to another product. The refusal names the
	// registered identity because the caller supplied a name under it and is
	// being told what to do instead, not because it discloses anything.
	if ext, err := ExternalIdentityFor(ctx, s, domain); err != nil {
		return nil, nil, err
	} else if ext != nil {
		return nil, nil, fmt.Errorf(
			"mail: %s sits under %s, an identity this deployment does not own: claim an address under it instead: %w",
			domain, ext.Domain, ErrExternalIdentity)
	}
```

`internal/mail/walk.go`, `Teardown`'s orphan-claim sweep, inside the loop over `claims` and before the `DeleteIdentity` at `:1288`:

```go
		// A claim under a registered external identity can only predate the
		// registration, because EnsureDomain refuses one now. CARLOS never
		// created an identity there, so the DeleteIdentity below has nothing
		// of its own to destroy and would instead destroy another product's.
		// The claim IS released: it protects CARLOS's identity creation, and
		// there is none to protect here, while a claim nothing can ever clear
		// would wedge the domain for every account in the deployment.
		if ext, err := ExternalIdentityFor(ctx, s, c.Domain); err != nil {
			return err
		} else if ext != nil {
			if err := releaseDomainClaim(ctx, s, c.Domain, acct); err != nil {
				return err
			}
			continue
		}
```

- [ ] **Step 4: Run it to verify it passes**

```bash
go test ./internal/mail/ -count=1
```

Expected: PASS, including every existing claim test unchanged.

- [ ] **Step 5: Gate and commit**

```bash
go build ./... && go vet ./... && go test ./... -count=1 && gofmt -l .
git add internal/mail
git commit -m "mail: EnsureDomain refuses a borrowed identity before it claims, and teardown never deletes one (plan 3, task 3)"
```

---

### Task 4: The address claim, non-exclusive by design

**Files:**
- Create: `internal/mail/addressclaim.go`, `internal/mail/addressclaim_test.go`

**Interfaces:**
- Consumes: `ValidDomain` (`domain.go:78`), `ExternalIdentity.Open`, `claimDomain`'s idempotence rule (`domainclaim.go:119-142`) as the pattern, `release.ErrCASConflict`.
- Produces:
  ```go
  type AddressClaim struct {
      Schema  int       `json:"schema"`
      Address string    `json:"address"`
      Account string    `json:"account"`
      App     string    `json:"app"`
      Sender  string    `json:"sender"`
      Grant   bool      `json:"grant,omitempty"`
      By      string    `json:"by"`
      At      time.Time `json:"at"`
  }
  func AddressClaimKey(address, acct string) string
  func ValidAddress(addr string) bool
  func GetAddressClaim(ctx context.Context, s release.Store, address, acct string) (*AddressClaim, error)
  func ClaimAddress(ctx context.Context, s release.Store, address, acct, app, sender, by string, open bool, now time.Time) error
  func GrantAddress(ctx context.Context, s release.Store, address, acct, app, sender, by string, now time.Time) error
  func ReleaseAddressClaim(ctx context.Context, s release.Store, address, acct, app, sender string) error
  func ListAddressClaims(ctx context.Context, s release.Store, address string) ([]*AddressClaim, error)
  var ErrAddressClaimed = errors.New("mail: address is claimed by another app in this account")
  var ErrAddressNotOpen = errors.New("mail: this identity is not open for self-serve address claims")
  ```

- [ ] **Step 1: Write the failing test**

`internal/mail/addressclaim_test.go` (create):

```go
package mail

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/release"
)

// THE CLAIM IS NOT EXCLUSIVE, and that is the requirement, not a compromise
// (design §7): Jelly runs as an app in two accounts and both must send as
// jelly@tito.io. The key is per (address, ACCOUNT), so two accounts holding
// the same address is two objects and no conflict at all.
func TestAddressClaimIsNotExclusiveAcrossAccounts(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	now := time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)

	if got := AddressClaimKey("jelly@tito.io", "jam"); got != "email/address-claims/jelly@tito.io/jam.json" {
		t.Fatalf("AddressClaimKey = %q", got)
	}
	for _, acct := range []string{"jam", "stripe"} {
		if err := ClaimAddress(ctx, s, "jelly@tito.io", acct, "jelly", SenderAppID, "owner@example.test", true, now); err != nil {
			t.Fatalf("ClaimAddress(%s): %v", acct, err)
		}
	}
	roster, err := ListAddressClaims(ctx, s, "jelly@tito.io")
	if err != nil || len(roster) != 2 {
		t.Fatalf("ListAddressClaims = %+v %v, want two", roster, err)
	}
	if roster[0].Account != "jam" || roster[1].Account != "stripe" {
		t.Fatalf("roster is not sorted by account: %+v", roster)
	}
	if roster[0].App != "jelly" || roster[0].Sender != SenderAppID || roster[0].By != "owner@example.test" {
		t.Fatalf("the claim lost its attribution: %+v", roster[0])
	}
}

// Within ONE account it is exclusive, with claimDomain's rule: the same
// (app, sender) is idempotent success, anything else is refused. Without
// that, a second app in the same account could adopt the first one's From
// address and then be torn down, releasing a claim the first app is still
// sending under.
func TestAddressClaimIsIdempotentForItsOwnSenderAndRefusesAnother(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	now := time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)

	if err := ClaimAddress(ctx, s, "jelly@tito.io", "jam", "jelly", SenderAppID, "o@example.test", true, now); err != nil {
		t.Fatal(err)
	}
	if err := ClaimAddress(ctx, s, "jelly@tito.io", "jam", "jelly", SenderAppID, "o@example.test", true, now); err != nil {
		t.Fatalf("a re-claim by the holder was refused by its own claim: %v", err)
	}
	if err := ClaimAddress(ctx, s, "jelly@tito.io", "jam", "other", SenderAppID, "o@example.test", true, now); !errors.Is(err, ErrAddressClaimed) {
		t.Fatalf("a sibling app claiming it = %v, want ErrAddressClaimed", err)
	}

	// Owner-gated release, the same shape releaseDomainClaim has: a stranger
	// cannot drop a claim it does not hold, and dropping an absent one is a
	// quiet no-op so a retried teardown is not an error.
	if err := ReleaseAddressClaim(ctx, s, "jelly@tito.io", "jam", "other", SenderAppID); err != nil {
		t.Fatalf("a mismatched release should be a no-op: %v", err)
	}
	if got, _ := GetAddressClaim(ctx, s, "jelly@tito.io", "jam"); got == nil {
		t.Fatal("a mismatched release removed the claim")
	}
	if err := ReleaseAddressClaim(ctx, s, "jelly@tito.io", "jam", "jelly", SenderAppID); err != nil {
		t.Fatal(err)
	}
	if got, _ := GetAddressClaim(ctx, s, "jelly@tito.io", "jam"); got != nil {
		t.Fatalf("the claim survived its own release: %+v", got)
	}
	if err := ReleaseAddressClaim(ctx, s, "jelly@tito.io", "jam", "jelly", SenderAppID); err != nil {
		t.Fatal(err)
	}
}

// Open decides whether an account may help itself. When it is false an
// operator writes the same record as a GRANT, and the member's own claim then
// succeeds against it, which is what makes the two paths one record rather
// than two code paths that could disagree.
func TestClaimAddressNeedsOpenUnlessAnOperatorGrantedIt(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	now := time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)

	if err := ClaimAddress(ctx, s, "billing@tito.io", "jam", "jelly", SenderAppID, "o@example.test", false, now); !errors.Is(err, ErrAddressNotOpen) {
		t.Fatalf("a self-serve claim on a closed identity = %v, want ErrAddressNotOpen", err)
	}
	if err := GrantAddress(ctx, s, "billing@tito.io", "jam", "jelly", SenderAppID, "operator@example.test", now); err != nil {
		t.Fatal(err)
	}
	got, err := GetAddressClaim(ctx, s, "billing@tito.io", "jam")
	if err != nil || got == nil || !got.Grant || got.By != "operator@example.test" {
		t.Fatalf("the grant = %+v %v", got, err)
	}
	if err := ClaimAddress(ctx, s, "billing@tito.io", "jam", "jelly", SenderAppID, "o@example.test", false, now); err != nil {
		t.Fatalf("a claim against an operator grant was refused: %v", err)
	}
	// The grant is for ONE app. A sibling is still refused, and refused as a
	// conflict rather than as "not open", because the identity is not the
	// thing standing in its way.
	if err := ClaimAddress(ctx, s, "billing@tito.io", "jam", "other", SenderAppID, "o@example.test", false, now); !errors.Is(err, ErrAddressClaimed) {
		t.Fatalf("a sibling app against someone else's grant = %v, want ErrAddressClaimed", err)
	}
}

// The address becomes a bucket key segment AND an IAM policy condition value
// AND the delivered _FROM, so it is validated at the one gate every caller
// passes through, and the last of those three is asserted rather than
// assumed.
func TestValidAddress(t *testing.T) {
	for _, good := range []string{"jelly@tito.io", "no-reply+jam@mail.tito.io", "a.b_c%d@x.co"} {
		if !ValidAddress(good) {
			t.Errorf("ValidAddress(%q) = false", good)
		}
		if err := appconfig.ValidVarValue(good); err != nil {
			t.Errorf("%q is not EnvironmentFile-safe, so it could never be delivered as _FROM: %v", good, err)
		}
	}
	for _, bad := range []string{
		"", "tito.io", "jelly@", "@tito.io", "jelly@@tito.io", "JELLY@tito.io",
		"jelly@tito", "a/b@tito.io", "..@tito.io", "jelly@tito.io/../x", "jelly tito@tito.io",
	} {
		if ValidAddress(bad) {
			t.Errorf("ValidAddress(%q) = true", bad)
		}
	}
}
```

- [ ] **Step 2: Run it to verify it fails**

```bash
go test -run 'TestAddressClaim|TestClaimAddress|TestValidAddress' ./internal/mail/
```

Expected: build failure, `undefined: AddressClaimKey`.

- [ ] **Step 3: Write the code**

`internal/mail/addressclaim.go` (create):

```go
// The address claim (senders design §7): who may send as one exact address
// under a registered external identity.
//
// IT IS NOT EXCLUSIVE, and that is the requirement rather than a weakening of
// one. Jelly runs as an app in two accounts, jam and stripe, and both must
// send as jelly@tito.io. So the key carries the ACCOUNT, and two accounts
// holding the same address is two objects with nothing to race over. Within
// one account it IS exclusive, with claimDomain's rule (domainclaim.go:119):
// the holder re-claiming is idempotent success and any other (app, sender) is
// refused, because otherwise a sibling app could adopt the address and then be
// torn down, releasing a claim the first app is still sending under.
//
// The claim is a RECORD OF AUTHORITY, not the enforcement. The enforcement is
// the IAM policy's StringEqualsIgnoreCase on ses:FromAddress
// (SendAddressPolicyJSON): a credential cannot send as an address its policy
// does not name, whatever any object in the bucket says.
package mail

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

const addressClaimsPrefix = "email/address-claims/"

// AddressClaimKey is one account's claim on one address. Global, like the
// domain claim and the external identity itself: the address belongs to an
// identity the whole deployment shares, so the roster an operator reads has
// to be one listing rather than one per account.
func AddressClaimKey(address, acct string) string {
	return addressClaimsPrefix + address + "/" + acct + ".json"
}

// AddressClaim is the wire shape at AddressClaimKey(Address, Account).
//
// Grant records that an OPERATOR wrote this claim on an identity that is not
// open for self-serve. It is kept because the two paths write the same record
// and an operator reading the roster needs to see which claims they made
// themselves.
type AddressClaim struct {
	Schema  int       `json:"schema"` // 1
	Address string    `json:"address"`
	Account string    `json:"account"`
	App     string    `json:"app"`
	Sender  string    `json:"sender"`
	Grant   bool      `json:"grant,omitempty"`
	By      string    `json:"by"`
	At      time.Time `json:"at"`
}

var (
	// ErrAddressClaimed is a claim from a different app or sender in the SAME
	// account. It never names the holder for a different account, because
	// there is no such refusal: a different account is a different key.
	ErrAddressClaimed = errors.New("mail: address is claimed by another app in this account")
	// ErrAddressNotOpen is a self-serve claim on an identity whose
	// registration is closed. The recourse is an operator grant, and the
	// console door says so.
	ErrAddressNotOpen = errors.New("mail: this identity is not open for self-serve address claims")
)

// addressLocalRe is the local part, deliberately stricter than RFC 5321
// allows: this string becomes a bucket key segment, an IAM policy condition
// value and the delivered _FROM variable, so the one safe place to refuse a
// separator, a traversal or a space is the gate every caller passes through.
// Lowercase only, because the claim key has to be a function of the address
// and SES's own StringEquals is case-sensitive (which is why the policy uses
// StringEqualsIgnoreCase instead).
var addressLocalRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9._%+-]{0,62}[a-z0-9])?$`)

// ValidAddress reports whether addr is usable as a sender address.
func ValidAddress(addr string) bool {
	if len(addr) > 254 {
		return false
	}
	local, domain, found := strings.Cut(addr, "@")
	if !found || strings.Contains(domain, "@") {
		return false
	}
	return addressLocalRe.MatchString(local) && ValidDomain(domain)
}

// AddressDomain is the domain half of a valid address. It is a function
// rather than an inline Cut because the policy renderer, the enable branch
// and the claim door all have to agree about where the address ends.
func AddressDomain(addr string) string {
	_, domain, _ := strings.Cut(addr, "@")
	return domain
}

// GetAddressClaim reads one account's claim. Absent is (nil, nil).
func GetAddressClaim(ctx context.Context, s release.Store, address, acct string) (*AddressClaim, error) {
	if !ValidAddress(address) {
		return nil, fmt.Errorf("mail: invalid address %q", address)
	}
	if !release.ValidAccount(acct) {
		return nil, fmt.Errorf("mail: invalid account %q", acct)
	}
	raw, _, err := s.Get(ctx, AddressClaimKey(address, acct))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var c AddressClaim
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("mail: address claim %s/%s: %w", address, acct, err)
	}
	if c.Schema > Schema {
		return nil, fmt.Errorf("mail: address claim %s/%s: schema %d is newer than this binary understands, upgrade carlos", address, acct, c.Schema)
	}
	return &c, nil
}

// ClaimAddress is the MEMBER's claim. open is the registration's own Open
// flag; when it is false the only way through is an operator grant already
// recorded for this account, which is what "otherwise an operator writes the
// same record as a grant" means in one sentence of code.
func ClaimAddress(ctx context.Context, s release.Store, address, acct, app, sender, by string, open bool, now time.Time) error {
	cur, err := getOwnAddressClaim(ctx, s, address, acct, app, sender)
	if err != nil {
		return err
	}
	if cur != nil {
		return nil // already ours: idempotent, and a grant is honoured here
	}
	if !open {
		return fmt.Errorf("mail: %s: %w", address, ErrAddressNotOpen)
	}
	return putAddressClaim(ctx, s, &AddressClaim{
		Address: address, Account: acct, App: app, Sender: sender, By: by, At: now,
	})
}

// GrantAddress is the OPERATOR's, and it writes the same record whatever the
// registration says. It is how a closed identity is opened to exactly one
// app rather than to the whole deployment.
func GrantAddress(ctx context.Context, s release.Store, address, acct, app, sender, by string, now time.Time) error {
	cur, err := getOwnAddressClaim(ctx, s, address, acct, app, sender)
	if err != nil {
		return err
	}
	if cur != nil {
		return nil
	}
	return putAddressClaim(ctx, s, &AddressClaim{
		Address: address, Account: acct, App: app, Sender: sender, Grant: true, By: by, At: now,
	})
}

// getOwnAddressClaim answers the shared question both writers ask: is there
// already a claim here, and is it ours. A claim held by another app or sender
// in this account is ErrAddressClaimed; ours is returned for the caller to
// treat as idempotent success.
func getOwnAddressClaim(ctx context.Context, s release.Store, address, acct, app, sender string) (*AddressClaim, error) {
	if !ValidAddress(address) {
		return nil, fmt.Errorf("mail: invalid address %q", address)
	}
	if !release.ValidApp(app) || !ValidSenderID(sender) {
		return nil, fmt.Errorf("mail: invalid app %q or sender %q", app, sender)
	}
	cur, err := GetAddressClaim(ctx, s, address, acct)
	if err != nil || cur == nil {
		return nil, err
	}
	if cur.App != app || cur.Sender != sender {
		return nil, ErrAddressClaimed
	}
	return cur, nil
}

// putAddressClaim writes create-only and re-reads on a lost race, so two
// requests arriving together end with one winner and one idempotent success
// or one refusal, never with a clobbered record.
func putAddressClaim(ctx context.Context, s release.Store, c *AddressClaim) error {
	c.Schema = Schema
	body, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	if _, err := s.Put(ctx, AddressClaimKey(c.Address, c.Account), append(body, '\n'), ""); err != nil {
		if !errors.Is(err, release.ErrCASConflict) {
			return err
		}
		if _, err := getOwnAddressClaim(ctx, s, c.Address, c.Account, c.App, c.Sender); err != nil {
			return err
		}
	}
	return nil
}

// ReleaseAddressClaim removes a claim, but only when this sender holds it,
// the owner gate releaseDomainClaim applies (domainclaim.go:158). Absent is a
// quiet no-op, so a retried teardown is not an error.
func ReleaseAddressClaim(ctx context.Context, s release.Store, address, acct, app, sender string) error {
	cur, err := GetAddressClaim(ctx, s, address, acct)
	if err != nil || cur == nil {
		return err
	}
	if cur.App != app || cur.Sender != sender {
		return nil
	}
	return s.Delete(ctx, AddressClaimKey(address, acct))
}

// ListAddressClaims is the operator's roster for one address: every account
// that may send as it, sorted by account. An unparseable object is logged and
// skipped, the discipline ListDomainClaims applies.
func ListAddressClaims(ctx context.Context, s release.Store, address string) ([]*AddressClaim, error) {
	if !ValidAddress(address) {
		return nil, fmt.Errorf("mail: invalid address %q", address)
	}
	keys, err := s.List(ctx, addressClaimsPrefix+address+"/")
	if err != nil {
		return nil, fmt.Errorf("mail: list address claims for %s: %w", address, err)
	}
	out := make([]*AddressClaim, 0, len(keys))
	for _, key := range keys {
		raw, _, err := s.Get(ctx, key)
		if err != nil {
			log.Printf("mail: address claim %s -> %v", key, err)
			continue
		}
		var c AddressClaim
		if err := json.Unmarshal(raw, &c); err != nil {
			log.Printf("mail: address claim %s: unparseable -> %v", key, err)
			continue
		}
		if c.Schema > Schema || AddressClaimKey(c.Address, c.Account) != key {
			continue
		}
		out = append(out, &c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Account < out[j].Account })
	return out, nil
}
```

- [ ] **Step 4: Run it to verify it passes**

```bash
go test -run 'TestAddressClaim|TestClaimAddress|TestValidAddress' ./internal/mail/
```

Expected: PASS.

- [ ] **Step 5: Gate and commit**

```bash
go build ./... && go vet ./... && go test ./... -count=1 && gofmt -l .
git add internal/mail
git commit -m "mail: the non-exclusive address claim, with Open and the operator grant (plan 3, task 4)"
```

---

### Task 5: The address form of the send policy

**Files:**
- Modify: `internal/mail/policy.go` (`SendPolicyJSON` at `:125`, its identity-ARN validation at `:142-179`), `internal/mail/policy_test.go`

**Interfaces:**
- Consumes: `ValidAddress`, `AddressDomain`, `TenantName` (`policy.go:84`).
- Produces:
  ```go
  func SendAddressPolicyJSON(identityARN, configSetARN, address, tenant string) (string, error)
  func identityNameFromARN(arn string) (string, bool) // unexported, shared with SendPolicyJSON
  ```

- [ ] **Step 1: Write the failing test**

`internal/mail/policy_test.go` (append):

```go
// The address form (design §7, §4.1). Three things about it are load-bearing
// and all three come from the spike:
//
//   - StringEqualsIgnoreCase on ses:FromAddress, because SES's StringEquals
//     is case-sensitive and a From address is not.
//   - StringEquals on ses:TenantName, because the spike proved the key IS
//     enforced over SMTP: a send that omits the tenant header is refused with
//     a 554 rather than silently sent uncounted. That refusal is what makes
//     the honour system around <P>_CONFIG_SET safe.
//   - The configuration set as a SECOND resource, for issue #271's reason.
func TestSendAddressPolicyNamesTheAddressTheSetAndTheTenant(t *testing.T) {
	doc, err := SendAddressPolicyJSON(
		"arn:aws:ses:eu-west-1:1:identity/tito.io",
		"arn:aws:ses:eu-west-1:1:configuration-set/carlos-jam",
		"jelly@tito.io", "carlos-jam")
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Statement []struct {
			Action    []string
			Resource  []string
			Condition map[string]map[string][]string
		}
	}
	if err := json.Unmarshal([]byte(doc), &got); err != nil {
		t.Fatalf("unparseable policy %s: %v", doc, err)
	}
	if len(got.Statement) != 1 || len(got.Statement[0].Action) != 1 || got.Statement[0].Action[0] != "ses:SendRawEmail" {
		t.Fatalf("statement = %+v, want one ses:SendRawEmail", got.Statement)
	}
	st := got.Statement[0]
	want := []string{
		"arn:aws:ses:eu-west-1:1:identity/tito.io",
		"arn:aws:ses:eu-west-1:1:configuration-set/carlos-jam",
	}
	if !reflect.DeepEqual(st.Resource, want) {
		t.Fatalf("Resource = %v, want %v", st.Resource, want)
	}
	if got := st.Condition["StringEqualsIgnoreCase"]["ses:FromAddress"]; !reflect.DeepEqual(got, []string{"jelly@tito.io"}) {
		t.Fatalf("FromAddress condition = %v", got)
	}
	if got := st.Condition["StringEquals"]["ses:TenantName"]; !reflect.DeepEqual(got, []string{"carlos-jam"}) {
		t.Fatalf("TenantName condition = %v", got)
	}
	// A wildcard From would be the whole identity, which is exactly what an
	// address sender must NOT have.
	if strings.Contains(doc, "*@") || strings.Contains(doc, "StringLike") {
		t.Fatalf("the address form widened to a domain pattern: %s", doc)
	}
}

func TestSendAddressPolicyRefusesWhatItCannotScope(t *testing.T) {
	const set = "arn:aws:ses:eu-west-1:1:configuration-set/carlos-jam"
	for _, c := range []struct {
		what                            string
		identity, configSet, addr, tenant string
	}{
		{"an identity that is not the address's domain or a parent", "arn:aws:ses:eu-west-1:1:identity/other.io", set, "jelly@tito.io", "carlos-jam"},
		{"a child of the address's domain", "arn:aws:ses:eu-west-1:1:identity/mail.tito.io", set, "jelly@tito.io", "carlos-jam"},
		{"a wildcard identity", "arn:aws:ses:eu-west-1:1:identity/*", set, "jelly@tito.io", "carlos-jam"},
		{"a malformed identity ARN", "tito.io", set, "jelly@tito.io", "carlos-jam"},
		{"a wildcard configuration set", "arn:aws:ses:eu-west-1:1:identity/tito.io", "arn:aws:ses:eu-west-1:1:configuration-set/*", "jelly@tito.io", "carlos-jam"},
		{"an invalid address", "arn:aws:ses:eu-west-1:1:identity/tito.io", set, "jelly@", "carlos-jam"},
		{"no tenant, which is the enforcement", "arn:aws:ses:eu-west-1:1:identity/tito.io", set, "jelly@tito.io", ""},
	} {
		if _, err := SendAddressPolicyJSON(c.identity, c.configSet, c.addr, c.tenant); err == nil {
			t.Errorf("SendAddressPolicyJSON accepted %s", c.what)
		}
	}
	// An EMPTY configuration set is the ordinary shape on a deployment with
	// no SNS topic, exactly as it is for the domain form, and must render.
	if _, err := SendAddressPolicyJSON("arn:aws:ses:eu-west-1:1:identity/tito.io", "", "jelly@tito.io", "carlos-jam"); err != nil {
		t.Errorf("an SNS-less deployment cannot render an address policy: %v", err)
	}
	// A subdomain address under the registered parent is the case
	// mail.tito.io exists for, and it renders.
	if _, err := SendAddressPolicyJSON("arn:aws:ses:eu-west-1:1:identity/tito.io", "", "jelly@mail.tito.io", "carlos-jam"); err != nil {
		t.Errorf("an address under a subdomain of the identity was refused: %v", err)
	}
}

// THE DOMAIN FORM DOES NOT MOVE. Nothing delivers <P>_TENANT to a domain
// sender, so a tenant condition on that document would be a 554 on every send
// for every app in the fleet. The two conditions are named here so a later
// edit that "unifies" the renderers has to fail this test first.
func TestSendPolicyKeepsItsDomainFormWithNoTenantCondition(t *testing.T) {
	doc, err := SendPolicyJSON(
		[]string{"arn:aws:ses:eu-west-1:1:identity/x.com"},
		[]string{"arn:aws:ses:eu-west-1:1:configuration-set/carlos-bag"},
		[]string{"x.com"})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Statement []struct {
			Condition map[string]map[string][]string
		}
	}
	if err := json.Unmarshal([]byte(doc), &got); err != nil {
		t.Fatal(err)
	}
	cond := got.Statement[0].Condition
	if !reflect.DeepEqual(cond["StringLike"]["ses:FromAddress"], []string{"*@x.com"}) {
		t.Fatalf("the domain form's From condition moved: %v", cond)
	}
	if _, ok := cond["StringEquals"]; ok {
		t.Fatalf("the domain form grew a tenant condition, which would 554 every send in the fleet: %v", cond)
	}
}
```

Add `"encoding/json"`, `"reflect"` and `"strings"` to the test file's imports as needed.

- [ ] **Step 2: Run it to verify it fails**

```bash
go test -run 'TestSendAddressPolicy|TestSendPolicyKeepsItsDomainForm' ./internal/mail/
```

Expected: build failure, `undefined: SendAddressPolicyJSON`.

- [ ] **Step 3: Write the code**

`internal/mail/policy.go`, extract the identity-ARN parse `SendPolicyJSON` does inline (`:142-165`) so both renderers ask the same question of the same string, then add the address form:

```go
// identityNameFromARN validates an SES identity ARN and returns the identity
// it names. Wildcards are refused BEFORE parsing, anywhere in the string: IAM
// expands * and ? as match patterns in every segment, not only in the
// identity name, so a wildcard in the region would widen the grant just as
// effectively.
func identityNameFromARN(arn string) (string, bool) {
	if strings.Contains(arn, "*") || strings.Contains(arn, "?") {
		return "", false
	}
	parts := strings.Split(arn, ":")
	if len(parts) != 6 || parts[0] != "arn" || parts[1] != "aws" || parts[2] != "ses" {
		return "", false
	}
	if parts[3] == "" || parts[4] == "" {
		return "", false
	}
	resource := strings.SplitN(parts[5], "/", 2)
	if len(resource) != 2 || resource[0] != "identity" {
		return "", false
	}
	// No `resource[1] == ""` clause, deliberately. The extraction has to
	// answer the same question SendPolicyJSON asks today (policy.go:161-164),
	// which accepts an empty identity name here and refuses it four lines
	// later with "does not match any granted domain" — and this task
	// promises the domain form's messages byte for byte. Nothing is let
	// through either way: an empty name matches no granted domain in the
	// domain form, and in the address form it is neither the address's
	// domain nor a parent of it, since HasSuffix(domain, ".") is false for
	// every valid domain.
	return resource[1], true
}

// SendAddressPolicyJSON renders the policy for ONE address under an identity
// CARLOS does not own (design §7).
//
// It is a second renderer rather than a mode of SendPolicyJSON, because the
// two documents differ in every part that matters and a shared one would have
// to be read twice to answer either question. The differences, each of which
// the spike (§4.1) settled:
//
//   - StringEqualsIgnoreCase, not StringLike. The grant is one exact address,
//     and SES's StringEquals is case-sensitive while a From address is not.
//   - A ses:TenantName condition, which the domain form does not carry. The
//     spike proved SES DOES populate that key for SMTP sends: tagged sends
//     were accepted and untagged ones refused with a 554. That makes one
//     customer's credential useless for another customer's mail, and it makes
//     a message that omits the tenant header fail loudly rather than send
//     silently uncounted.
//   - The identity may be the address's own domain or ANY parent of it, which
//     is how jelly@mail.tito.io sends under a registration on tito.io.
//
// The configuration set is the same second resource it is in the domain form
// (#271), and an empty one is the ordinary shape on a deployment with no SNS
// topic rather than an error.
func SendAddressPolicyJSON(identityARN, configSetARN, address, tenant string) (string, error) {
	if !ValidAddress(address) {
		return "", fmt.Errorf("mail: invalid address %q in send policy", address)
	}
	if tenant == "" {
		return "", fmt.Errorf("mail: refusing to render an address send policy with no tenant: the tenant condition is the isolation")
	}
	name, ok := identityNameFromARN(identityARN)
	if !ok {
		return "", fmt.Errorf("mail: invalid identity ARN %q in send policy", identityARN)
	}
	// The identity must COVER the address: equal to its domain, or a parent
	// of it. A child would be an identity that cannot sign for this address
	// at all, and an unrelated one would be a grant on somebody else's mail.
	domain := AddressDomain(address)
	if name != domain && !strings.HasSuffix(domain, "."+name) {
		return "", fmt.Errorf("mail: identity %q in ARN %q does not cover the address %q", name, identityARN, address)
	}
	resources := []string{identityARN}
	if configSetARN != "" {
		if _, ok := configSetNameFromARN(configSetARN); !ok {
			return "", fmt.Errorf("mail: invalid configuration-set ARN %q in send policy", configSetARN)
		}
		resources = append(resources, configSetARN)
	}
	doc := map[string]any{
		"Version": "2012-10-17",
		"Statement": []map[string]any{{
			"Effect":   "Allow",
			"Action":   []string{"ses:SendRawEmail"},
			"Resource": resources,
			"Condition": map[string]any{
				"StringEqualsIgnoreCase": map[string]any{"ses:FromAddress": []string{address}},
				"StringEquals":           map[string]any{"ses:TenantName": []string{tenant}},
			},
		}},
	}
	b, err := json.Marshal(doc)
	if err != nil {
		return "", err
	}
	return string(b), nil
}
```

Extract the configuration-set ARN check `SendPolicyJSON` performs inline (`:185-200`) the same way, as `configSetNameFromARN(arn string) (string, bool)`, and have both renderers call it. `SendPolicyJSON`'s own loops call the two helpers and keep their existing error messages verbatim, so the domain form renders the same bytes it renders today.

- [ ] **Step 4: Run it to verify it passes**

```bash
go test ./internal/mail/ -count=1
```

Expected: PASS, including every existing policy test unchanged.

- [ ] **Step 5: Gate and commit**

```bash
go build ./... && go vet ./... && go test ./... -count=1 && gofmt -l .
git add internal/mail
git commit -m "mail: the address send policy, scoped by address and tenant (plan 3, task 5)"
```

---

### Task 6: `EnsureAddressUser` on the provisioner seam

**Files:**
- Modify: `internal/mail/provisioner.go` (the interface at `:49`, after `EnsureUser` at `:77`), `internal/mail/aws.go` (`EnsureUser` at `:348`), `internal/mail/memprovisioner.go` (`EnsureUser` at `:201`), `internal/mail/memprovisioner_test.go`

**Interfaces:**
- Consumes: `SendAddressPolicyJSON`, `PolicyName` (`policy.go:20`), `UserPath` (`:24`).
- Produces:
  ```go
  // Provisioner
  EnsureAddressUser(ctx context.Context, name, path, identityARN, configSetARN, address, tenant string) (arn string, err error)
  ```
  The guard (task 2) forwards it by embedding, so no change there.

- [ ] **Step 1: Write the failing test**

`internal/mail/memprovisioner_test.go` (append):

```go
// An address sender's principal carries the ADDRESS form of the policy, and
// the fake writes it the same way the real backend does, so a walk test can
// assert what a credential may actually send as.
func TestMemEnsureAddressUserWritesTheAddressPolicy(t *testing.T) {
	ctx, p := context.Background(), NewMemProvisioner("1")
	arn, err := p.EnsureAddressUser(ctx, "carlos-mail-jam-jelly", UserPath,
		"arn:aws:ses:eu-west-1:1:identity/tito.io",
		"arn:aws:ses:eu-west-1:1:configuration-set/carlos-jam",
		"jelly@tito.io", "carlos-jam")
	if err != nil {
		t.Fatal(err)
	}
	if arn == "" {
		t.Fatal("EnsureAddressUser returned no ARN")
	}
	doc := p.Users["carlos-mail-jam-jelly"].Policy
	for _, want := range []string{"jelly@tito.io", "carlos-jam", "StringEqualsIgnoreCase", "ses:TenantName"} {
		if !strings.Contains(doc, want) {
			t.Errorf("policy is missing %q: %s", want, doc)
		}
	}
	if strings.Contains(doc, "*@") {
		t.Errorf("an address principal was granted a whole domain: %s", doc)
	}
	// The refusal is modelled because the real backend refuses too: a
	// principal with an unrenderable policy must not exist at all.
	if _, err := p.EnsureAddressUser(ctx, "carlos-mail-jam-broken", UserPath,
		"arn:aws:ses:eu-west-1:1:identity/other.io", "", "jelly@tito.io", "carlos-jam"); err == nil {
		t.Error("EnsureAddressUser created a principal for an identity that does not cover the address")
	}
	if _, ok := p.Users["carlos-mail-jam-broken"]; ok {
		t.Error("a refused EnsureAddressUser left a principal with no policy behind")
	}
}
```

Add `"strings"` to the test file's imports.

- [ ] **Step 2: Run it to verify it fails**

```bash
go test -run TestMemEnsureAddressUser ./internal/mail/
```

Expected: build failure, `p.EnsureAddressUser undefined`.

- [ ] **Step 3: Write the code**

`internal/mail/provisioner.go`, in the interface after `EnsureUser` (`:77`):

```go
	// EnsureAddressUser is EnsureUser for a sender that owns ONE address
	// under an identity CARLOS does not own (design §7). It exists as its own
	// verb rather than as a flag on EnsureUser because the document is a
	// different document: one exact address matched case-insensitively, plus
	// the tenant condition the spike proved SES enforces over SMTP (§4.1).
	// Folding the two into one signature would mean a caller could pass a
	// domain list and an address and get whichever the implementation
	// preferred. Idempotent, like every verb here: the policy is rewritten
	// wholesale on every call.
	EnsureAddressUser(ctx context.Context, name, path, identityARN, configSetARN, address, tenant string) (arn string, err error)
```

`internal/mail/aws.go`: `EnsureUser` (`:348`) keeps its body but hands the rendered document to a shared tail, and the new verb renders the other document into the same tail:

```go
func (p *awsProvisioner) EnsureUser(ctx context.Context, name, path string, identityARNs, configSetARNs, domains []string) (string, error) {
	// Render the policy FIRST. SendPolicyJSON refuses an empty grant, and
	// refusing before CreateUser is what stops a principal existing with no
	// policy at all — an unscoped sending user, briefly, is still one.
	doc, err := SendPolicyJSON(identityARNs, configSetARNs, domains)
	if err != nil {
		return "", err
	}
	return p.ensurePrincipal(ctx, name, path, doc)
}

// EnsureAddressUser is EnsureUser with the address document. The render-first
// discipline is the same and for the same reason.
func (p *awsProvisioner) EnsureAddressUser(ctx context.Context, name, path, identityARN, configSetARN, address, tenant string) (string, error) {
	doc, err := SendAddressPolicyJSON(identityARN, configSetARN, address, tenant)
	if err != nil {
		return "", err
	}
	return p.ensurePrincipal(ctx, name, path, doc)
}

// ensurePrincipal is the IAM half both share: create if absent, then write
// the inline policy wholesale.
func (p *awsProvisioner) ensurePrincipal(ctx context.Context, name, path, doc string) (string, error) {
	var arn string
	out, err := p.iam.CreateUser(ctx, &iam.CreateUserInput{
		UserName: aws.String(name), Path: aws.String(path),
	})
	if err != nil {
		if !isAlreadyExists(err) {
			return "", fmt.Errorf("mail: create user %q: %w", name, err)
		}
		got, gerr := p.iam.GetUser(ctx, &iam.GetUserInput{UserName: aws.String(name)})
		if gerr != nil {
			return "", fmt.Errorf("mail: get existing user %q: %w", name, gerr)
		}
		arn = aws.ToString(got.User.Arn)
	} else {
		arn = aws.ToString(out.User.Arn)
	}
	if _, err := p.iam.PutUserPolicy(ctx, &iam.PutUserPolicyInput{
		UserName:       aws.String(name),
		PolicyName:     aws.String(PolicyName),
		PolicyDocument: aws.String(doc),
	}); err != nil {
		return "", fmt.Errorf("mail: put policy for user %q: %w", name, err)
	}
	return arn, nil
}
```

`internal/mail/memprovisioner.go`, beside `EnsureUser` (`:201`):

```go
func (p *MemProvisioner) EnsureAddressUser(_ context.Context, name, path, identityARN, configSetARN, address, tenant string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.takeFailure("EnsureAddressUser"); err != nil {
		return "", err
	}
	doc, err := SendAddressPolicyJSON(identityARN, configSetARN, address, tenant)
	if err != nil {
		return "", err
	}
	u, ok := p.Users[name]
	if !ok {
		u = &MemUser{ARN: fmt.Sprintf("arn:aws:iam::%s:user%s%s", p.account, path, name), Keys: map[string]MemKey{}}
		p.Users[name] = u
	}
	u.Policy = doc
	return u.ARN, nil
}
```

- [ ] **Step 4: Run it to verify it passes**

```bash
go test -run TestMemEnsureAddressUser ./internal/mail/ && go build ./...
```

Expected: PASS and a clean build.

- [ ] **Step 5: Gate and commit**

```bash
go build ./... && go vet ./... && go test ./... -count=1 && gofmt -l .
git add internal/mail
git commit -m "mail: EnsureAddressUser, the principal that may send as one address (plan 3, task 6)"
```

---

### Task 7: The relaxed verification predicate, and the refusal for a foreign default configuration set

**Files:**
- Modify: `internal/mail/provisioner.go` (`Status.Verified` at `:45`), `internal/mail/external.go`, `internal/mail/external_test.go`

**Interfaces:**
- Consumes: `IdentityStatus` (`provisioner.go:71`), `Status.ConfigSet` (`:41`), `ConfigSetName` (`walk.go:375`).
- Produces:
  ```go
  func (s Status) VerifiedExternal() bool
  func CheckExternalIdentity(ctx context.Context, p Provisioner, ext *ExternalIdentity, configSet string) error
  var ErrExternalNotVerified = errors.New("mail: the external identity is not verified for sending")
  var ErrForeignConfigSet = errors.New("mail: the external identity's default configuration set belongs to its owner")
  ```

- [ ] **Step 1: Write the failing test**

`internal/mail/external_test.go` (append):

```go
// Status.Verified demands MailFrom == SUCCESS (provisioner.go:45), which an
// identity with no CUSTOM MAIL FROM never reaches — and CARLOS must never
// give a borrowed identity one. tito.io would therefore read as permanently
// unverified under the ordinary predicate, which is why an external identity
// gets its own: DKIM and sending, MAIL FROM ignored.
func TestVerifiedExternalIgnoresMailFrom(t *testing.T) {
	ok := Status{DKIM: "SUCCESS", MailFrom: "NOT_STARTED", Sending: "SUCCESS"}
	if ok.Verified() {
		t.Fatal("the ordinary predicate accepted an identity with no custom MAIL FROM")
	}
	if !ok.VerifiedExternal() {
		t.Fatal("the external predicate refused a DKIM-verified, sending-enabled identity")
	}
	for _, bad := range []Status{
		{DKIM: "PENDING", MailFrom: "NOT_STARTED", Sending: "SUCCESS"},
		{DKIM: "FAILED", MailFrom: "NOT_STARTED", Sending: "SUCCESS"},
		{DKIM: "SUCCESS", MailFrom: "SUCCESS", Sending: "PENDING"},
		{},
	} {
		if bad.VerifiedExternal() {
			t.Errorf("VerifiedExternal accepted %+v", bad)
		}
	}
}

// THE SPIKE'S SECOND ANSWER, made into a refusal (§4.1). There is no
// tenant-level default configuration set, so a tenant-tagged send falls back
// to the IDENTITY's default — and if that default is the owner's set rather
// than CARLOS's, the send is refused outright with a 554 naming a
// configuration set the sender has never heard of. Enable refuses first, with
// the explanation, rather than delivering a credential that cannot send.
func TestCheckExternalIdentityRefusesTheOwnersDefaultConfigurationSet(t *testing.T) {
	ctx := context.Background()
	s, p := release.NewDirStore(t.TempDir()), NewMemProvisioner("1")
	ext := registerTitoIO(t, ctx, s, true)
	if _, err := p.EnsureIdentity(ctx, "eu-west-1", "tito.io", ""); err != nil {
		t.Fatal(err)
	}
	p.SetIdentityStatus("eu-west-1", "tito.io", Status{DKIM: "SUCCESS", MailFrom: "NOT_STARTED", Sending: "SUCCESS"})

	// No default set at all: nothing to collide with, and the message's own
	// X-SES-CONFIGURATION-SET decides.
	if err := CheckExternalIdentity(ctx, p, ext, "carlos-jam"); err != nil {
		t.Fatalf("an identity with no default set was refused: %v", err)
	}
	// The owner's set, which is the shape the spike ran against.
	if err := p.SetIdentityConfigSet(ctx, "eu-west-1", "tito.io", "classic-events"); err != nil {
		t.Fatal(err)
	}
	if err := CheckExternalIdentity(ctx, p, ext, "carlos-jam"); !errors.Is(err, ErrForeignConfigSet) {
		t.Fatalf("CheckExternalIdentity = %v, want ErrForeignConfigSet", err)
	}
	// CARLOS's own set on the identity is the one case that is fine, because
	// that IS the set associated with this account's tenant.
	if err := p.SetIdentityConfigSet(ctx, "eu-west-1", "tito.io", "carlos-jam"); err != nil {
		t.Fatal(err)
	}
	if err := CheckExternalIdentity(ctx, p, ext, "carlos-jam"); err != nil {
		t.Fatalf("CARLOS's own set was treated as foreign: %v", err)
	}
	// An identity SES has not verified is refused before any of that.
	p.SetIdentityStatus("eu-west-1", "tito.io", Status{DKIM: "PENDING", MailFrom: "NOT_STARTED", Sending: "PENDING"})
	if err := CheckExternalIdentity(ctx, p, ext, "carlos-jam"); !errors.Is(err, ErrExternalNotVerified) {
		t.Fatalf("CheckExternalIdentity on an unverified identity = %v, want ErrExternalNotVerified", err)
	}
}
```

- [ ] **Step 2: Run it to verify it fails**

```bash
go test -run 'TestVerifiedExternal|TestCheckExternalIdentity' ./internal/mail/
```

Expected: build failure, `ok.VerifiedExternal undefined`.

- [ ] **Step 3: Write the code**

`internal/mail/provisioner.go`, beside `Verified` (`:44-47`):

```go
// VerifiedExternal is Verified for an identity CARLOS does not own.
//
// MAIL FROM is deliberately ignored. Verified demands MailFrom == "SUCCESS"
// because CARLOS sets a custom MAIL FROM on every identity it creates, and an
// unaligned envelope domain fails DMARC. A borrowed identity gets no custom
// MAIL FROM, because setting one is a change to somebody else's mail and the
// guard refuses it — so it never reaches SUCCESS and would read as
// permanently unverified under the ordinary predicate. DKIM and sending are
// still both required: they are what SES actually needs to accept a message.
func (s Status) VerifiedExternal() bool {
	return s.DKIM == "SUCCESS" && s.Sending == "SUCCESS"
}
```

`internal/mail/external.go` (append):

```go
var (
	// ErrExternalNotVerified is a registered identity SES has not finished
	// verifying, or has stopped accepting sends for. It is the owner's to
	// fix, so the message says which axis and stops there.
	ErrExternalNotVerified = errors.New("mail: the external identity is not verified for sending")
	// ErrForeignConfigSet is the spike's second answer made into a refusal
	// (§4.1). SES has no tenant-level default configuration set, so a
	// tenant-tagged send with no X-SES-CONFIGURATION-SET header falls back to
	// the IDENTITY's default — and when that default belongs to the
	// identity's owner, the send is refused with a 554 naming a set the
	// sender has no authority over.
	ErrForeignConfigSet = errors.New("mail: the external identity's default configuration set belongs to its owner")
)

// CheckExternalIdentity is what Enable asks before it mints anything:
// is this identity usable, and can a tenant-tagged send through it actually
// reach CARLOS's configuration set.
//
// configSet is the account's own set, ConfigSetName(acct). The comparison is
// against that NAME rather than against a listing of the tenant's resources,
// and the reason is exact: CARLOS associates exactly one configuration set
// with an account's tenant, its own, so "is the identity's default set
// associated with this tenant" and "is it CARLOS's set for this account" are
// the same question. A set CARLOS did not create was never associated with
// this tenant by anything.
func CheckExternalIdentity(ctx context.Context, p Provisioner, ext *ExternalIdentity, configSet string) error {
	st, err := p.IdentityStatus(ctx, ext.Region, ext.Domain)
	if err != nil {
		return fmt.Errorf("mail: identity status for %s in %s: %w", ext.Domain, ext.Region, err)
	}
	if !st.VerifiedExternal() {
		return fmt.Errorf("mail: %s at SES: DKIM %s, sending %s: %w",
			ext.Domain, st.DKIM, st.Sending, ErrExternalNotVerified)
	}
	if st.ConfigSet != "" && st.ConfigSet != configSet {
		return fmt.Errorf(
			"mail: %s has %s as its default configuration set, which belongs to its owner and is not associated with this account's tenant, so every tenant-tagged send that does not name %s itself would be refused: %w",
			ext.Domain, st.ConfigSet, configSet, ErrForeignConfigSet)
	}
	return nil
}
```

- [ ] **Step 4: Run it to verify it passes**

```bash
go test -run 'TestVerifiedExternal|TestCheckExternalIdentity' ./internal/mail/
```

Expected: PASS.

- [ ] **Step 5: Gate and commit**

```bash
go build ./... && go vet ./... && go test ./... -count=1 && gofmt -l .
git add internal/mail
git commit -m "mail: the external verification predicate and the foreign configuration-set refusal (plan 3, task 7)"
```

---

### Task 8: `ClaimAddressSender`, where claiming and declaring an address are one call

**Files:**
- Modify: `internal/mail/walk.go` (beside `Declare` at `:487`, and inside it at `:521`)
- Create: `internal/mail/walk_address_test.go`

**Interfaces:**
- Consumes: `ExternalIdentityFor`, `AddressDomain`, `ValidAddress`, `ClaimAddress`, `ErrAddressNotOpen`, `ErrAddressClaimed`, `ValidEnvPrefix` (`mail.go:118`), `DefaultEnvPrefix`, `appconfig.ValidVarValue`, and plan 2's `GetSender`, `PutSender`, `Sender`, `SourceAddress`, `SourceDomain`, `ScopeApp`, `SenderAppID`, `ValidSenderID`.
- Produces:
  ```go
  func ClaimAddressSender(ctx context.Context, s release.Store, acct, app, sender, address, envPrefix, actor string, now time.Time) (*Sender, error)
  var ErrNoExternalIdentity = errors.New("mail: no external identity is registered for that address's domain")
  ```

- [ ] **Step 1: Write the failing test**

`internal/mail/walk_address_test.go` (create):

```go
package mail

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// CLAIMING AND DECLARING ARE ONE CALL (design §7): "it is Declare for an
// address sender, so declaring a From address and claiming it are one call
// and cannot disagree." Two calls could: a claim with no declaration is an
// address nothing sends as, and a declaration with no claim is a From address
// no roster knows about.
func TestClaimAddressSenderDeclaresTheAddressAndTakesTheClaim(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	now := time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)
	ext := registerTitoIO(t, ctx, s, true)

	sn, err := ClaimAddressSender(ctx, s, "jam", "jelly", SenderAppID,
		"Jelly@Tito.io", "JELLY_SMTP", "owner@example.test", now)
	if err != nil {
		t.Fatalf("ClaimAddressSender: %v", err)
	}
	// Lowercased on the way in: the claim key is a function of the address,
	// and two cases of one address must not be two claims.
	if sn.Source != SourceAddress || sn.Address != "jelly@tito.io" || sn.Identity != ext.IdentityARN {
		t.Fatalf("the sender did not become an address sender: %+v", sn)
	}
	if sn.Declared == nil || sn.Declared.From != "jelly@tito.io" || sn.Declared.EnvPrefix != "JELLY_SMTP" {
		t.Fatalf("the declaration disagrees with the claim: %+v", sn.Declared)
	}
	claim, err := GetAddressClaim(ctx, s, "jelly@tito.io", "jam")
	if err != nil || claim == nil || claim.App != "jelly" || claim.Sender != SenderAppID {
		t.Fatalf("the claim = %+v %v", claim, err)
	}
	// Idempotent, so a re-run of the door repairs rather than refuses.
	if _, err := ClaimAddressSender(ctx, s, "jam", "jelly", SenderAppID,
		"jelly@tito.io", "JELLY_SMTP", "owner@example.test", now); err != nil {
		t.Fatalf("a second identical claim: %v", err)
	}
}

// An address under no registered identity is refused, and refused with its
// own error: "nobody registered tito.io here" and "tito.io is registered but
// closed to you" are different problems with different recourses, and a
// caller that could not tell them apart would send the member to the wrong
// person.
func TestClaimAddressSenderRefusesAnAddressUnderNoRegisteredIdentity(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	now := time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)
	registerTitoIO(t, ctx, s, true)

	if _, err := ClaimAddressSender(ctx, s, "jam", "jelly", SenderAppID,
		"jelly@example.com", "", "owner@example.test", now); !errors.Is(err, ErrNoExternalIdentity) {
		t.Fatalf("an unregistered domain = %v, want ErrNoExternalIdentity", err)
	}
	// Not an address at all, and a traversal dressed as one, are both refused
	// before any lookup: the string becomes a claim key and a policy value.
	for _, bad := range []string{"", "tito.io", "jelly@", "jelly@tito.io/../x"} {
		if _, err := ClaimAddressSender(ctx, s, "jam", "jelly", SenderAppID,
			bad, "", "owner@example.test", now); err == nil {
			t.Errorf("ClaimAddressSender accepted %q", bad)
		}
	}
}

// THE CLAIM IS TAKEN BEFORE THE RECORD IS WRITTEN, the order EnsureDomain
// takes for the domain claim and for the same reason: a sender record naming
// an address this account may not hold is a record that can never be enabled,
// and nothing would ever clear it.
func TestClaimAddressSenderWritesNoRecordWhenTheClaimIsRefused(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	now := time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)
	registerTitoIO(t, ctx, s, false) // closed to self-serve

	if _, err := ClaimAddressSender(ctx, s, "jam", "jelly", SenderAppID,
		"billing@tito.io", "", "owner@example.test", now); !errors.Is(err, ErrAddressNotOpen) {
		t.Fatalf("a self-serve claim on a closed identity = %v, want ErrAddressNotOpen", err)
	}
	if sn, _, err := GetSender(ctx, s, "jam", "jelly", SenderAppID); err != nil || sn != nil {
		t.Fatalf("a refused claim still wrote a sender: %+v %v", sn, err)
	}
	// The operator's grant is the recourse, and the member's own call then
	// succeeds against it — one record, not two code paths.
	if err := GrantAddress(ctx, s, "billing@tito.io", "jam", "jelly", SenderAppID, "operator@example.test", now); err != nil {
		t.Fatal(err)
	}
	if _, err := ClaimAddressSender(ctx, s, "jam", "jelly", SenderAppID,
		"billing@tito.io", "", "owner@example.test", now); err != nil {
		t.Fatalf("a claim against an operator grant: %v", err)
	}
	// A sibling app in the same account is refused as a conflict.
	if _, err := ClaimAddressSender(ctx, s, "jam", "other", SenderAppID,
		"billing@tito.io", "", "owner@example.test", now); !errors.Is(err, ErrAddressClaimed) {
		t.Fatalf("a sibling app = %v, want ErrAddressClaimed", err)
	}
}

// The env prefix is locked once delivered, exactly as Declare locks it
// (walk.go:516): moving it would leave the old variables standing in every
// instance's config and the app would keep reading the stale pair.
func TestClaimAddressSenderKeepsDeclaresEnvPrefixLock(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	now := time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)
	registerTitoIO(t, ctx, s, true)

	sn, err := ClaimAddressSender(ctx, s, "jam", "jelly", SenderAppID,
		"jelly@tito.io", "JELLY_SMTP", "owner@example.test", now)
	if err != nil {
		t.Fatal(err)
	}
	sn.Provisioned = &Provisioned{IAMUser: "carlos-mail-jam-jelly", KeyID: "AKIA", Active: true, At: now}
	if _, err := PutSender(ctx, s, "jam", "jelly", sn, ""); err != nil {
		// The etag is whatever GetSender would hand back; a test that cannot
		// write the fixture is a test failure, not a lock assertion.
		got, etag, gerr := GetSender(ctx, s, "jam", "jelly", SenderAppID)
		if gerr != nil {
			t.Fatal(gerr)
		}
		got.Provisioned = sn.Provisioned
		if _, err := PutSender(ctx, s, "jam", "jelly", got, etag); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ClaimAddressSender(ctx, s, "jam", "jelly", SenderAppID,
		"jelly@tito.io", "OTHER_SMTP", "owner@example.test", now); err == nil {
		t.Fatal("the env prefix moved after delivery")
	}
}

// A SENDER DOES NOT MOVE TO A DIFFERENT ADDRESS, and this is the test that
// pins why. Overwriting Address would leave the old one claimed by this
// account with nothing naming it: teardown releases only the address the
// record currently carries, so the orphan would refuse every sibling app in
// the account for ever and hold the identity's tenant association open by
// itself. `carlos email enable --from other@tito.io` against a sender
// already sending as jelly@tito.io is the exact command that would do it.
func TestClaimAddressSenderRefusesASecondAddressOnTheSameSender(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	now := time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)
	registerTitoIO(t, ctx, s, true)

	if _, err := ClaimAddressSender(ctx, s, "jam", "jelly", SenderAppID,
		"jelly@tito.io", "JELLY_SMTP", "owner@example.test", now); err != nil {
		t.Fatal(err)
	}
	if _, err := ClaimAddressSender(ctx, s, "jam", "jelly", SenderAppID,
		"other@tito.io", "JELLY_SMTP", "owner@example.test", now); err == nil {
		t.Fatal("a second address was adopted in place, stranding the first claim")
	}
	// Both halves of the leak: the first claim still stands and is still
	// this sender's, and the second was never taken.
	if c, _ := GetAddressClaim(ctx, s, "jelly@tito.io", "jam"); c == nil || c.App != "jelly" {
		t.Fatalf("the refusal disturbed the live claim: %+v", c)
	}
	if c, _ := GetAddressClaim(ctx, s, "other@tito.io", "jam"); c != nil {
		t.Fatalf("a refused claim was written anyway: %+v", c)
	}
	// The record is untouched, so the credential that is live keeps matching
	// the address its policy names.
	sn, _, err := GetSender(ctx, s, "jam", "jelly", SenderAppID)
	if err != nil || sn.Address != "jelly@tito.io" || sn.Declared.From != "jelly@tito.io" {
		t.Fatalf("the sender moved underneath its own policy: %+v %v", sn, err)
	}
}
```

**This closes a design gap the spec is being amended to match.** §7 describes the claim door as "Declare for an address sender" and Declare freely rewrites its From; for an address sender that is a claim leak rather than an edit, so both doors refuse a change of address and point at teardown. Task 9's `ensureAddressPrincipal` re-reads the claim on every enable, which is what makes "the record and the roster agree" an invariant rather than a hope.

**`Declare` is the same hole through the other door, and it is closed in this task too.** `Declare` overwrites `Declared.From` unconditionally (`walk.go:521`) and knows nothing about claims. On an address sender that splits the record in two: `_FROM` is delivered from `Declared.From` while the policy is rendered from `sn.Address`, so the app sends as an address its credential may not use and gets a 554 on every message — and `EnvDeliveredSender` keeps reading healthy, because it compares `_FROM` against `Declared.From`, which is exactly the value that moved. Add the refusal beside the env-prefix lock:

```go
	// An address sender's From is its CLAIM, not a field. Changing it here
	// would leave the delivered _FROM and the rendered policy describing
	// different addresses, which is a 554 on every message with nothing in
	// the record disagreeing about it. The address door is the only way in,
	// and it refuses a move of its own (ClaimAddressSender).
	if sn := rec.sender(); sn.Source == SourceAddress && sn.Address != "" && from != sn.Address {
		return nil, fmt.Errorf(
			"mail: %s/%s sends as %s under an identity this deployment does not own, so its From address is not declared here: claim a different address instead, or tear the sender down",
			acct, app, sn.Address)
	}
```

with a test beside the one above: declaring `other@tito.io` over a claimed `jelly@tito.io` is refused, and `Declared.From` still reads `jelly@tito.io` afterwards. A declare that repeats the SAME address is still success, so a re-run of any flow that declares before it claims is unaffected.

- [ ] **Step 2: Run it to verify it fails**

```bash
go test -run TestClaimAddressSender ./internal/mail/
```

Expected: build failure, `undefined: ClaimAddressSender`.

- [ ] **Step 3: Write the code**

`internal/mail/walk.go`, after `Declare` (`:487-526`):

```go
// ErrNoExternalIdentity is an address whose domain nobody registered. It is
// its own error because the recourse differs from every other refusal here:
// an operator has to register the identity, which is a conversation with the
// identity's owner, not something the member can retry into.
var ErrNoExternalIdentity = errors.New("mail: no external identity is registered for that address's domain")

// ClaimAddressSender is Declare for a sender that sends as ONE address under
// an identity CARLOS does not own (design §7).
//
// Claiming and declaring are ONE call, deliberately. Two calls could
// disagree: a claim with no declaration is an address nothing sends as, and a
// declaration with no claim is a From address no roster knows about and no
// policy will ever be rendered for. So this door sets Source, Address,
// Identity and Declared together or sets none of them.
//
// THE CLAIM IS TAKEN FIRST, before the record is written, which is the order
// EnsureDomain takes for the domain claim (walk.go:171) and for the same
// reason: a sender record naming an address this account may not hold could
// never be enabled, and nothing in the system would ever clear it. The
// reverse order buys nothing — the record write is the cheap half.
//
// It does NOT reach a backend. Like Declare, this is the member's half:
// nothing is provisioned, nothing is associated, and no credential exists
// when it returns. Enable is where the address, the identity and the tenant
// meet, and where SES first hears about any of it.
func ClaimAddressSender(ctx context.Context, s release.Store, acct, app, sender,
	address, envPrefix, actor string, now time.Time) (*Sender, error) {

	if !release.ValidAccount(acct) || !release.ValidApp(app) || !ValidSenderID(sender) {
		return nil, fmt.Errorf("mail: invalid account %q, app %q or sender %q", acct, app, sender)
	}
	// Lowercased before anything else looks at it: the claim key is a
	// function of the address, so two cases of one address must not become
	// two claims with two different holders.
	address = strings.ToLower(strings.TrimSpace(address))
	if !ValidAddress(address) {
		return nil, fmt.Errorf("mail: %q is not a sender address", address)
	}
	// Checked here for Declare's own reason (walk.go:503): the address is
	// delivered verbatim as <P>_FROM, and an unrenderable byte caught only
	// inside writeSMTPEnv would fail AFTER MintKey has run.
	if err := appconfig.ValidVarValue(address); err != nil {
		return nil, fmt.Errorf("mail: From %q is not EnvironmentFile-safe: %w", address, err)
	}
	if envPrefix == "" {
		envPrefix = DefaultEnvPrefix
	}
	if !ValidEnvPrefix(envPrefix) {
		return nil, fmt.Errorf("mail: invalid env prefix %q — want ^[A-Z][A-Z0-9_]{0,31}$", envPrefix)
	}
	ext, err := ExternalIdentityFor(ctx, s, AddressDomain(address))
	if err != nil {
		return nil, err
	}
	if ext == nil {
		return nil, fmt.Errorf("mail: %s: %w", address, ErrNoExternalIdentity)
	}
	sn, etag, err := GetSender(ctx, s, acct, app, sender)
	if err != nil {
		return nil, err
	}
	if sn == nil {
		sn = &Sender{ID: sender, Scope: ScopeApp}
	}
	if sn.Declared != nil && sn.Provisioned != nil && sn.Declared.EnvPrefix != envPrefix {
		return nil, fmt.Errorf("mail: env prefix is %q and cannot move after delivery", sn.Declared.EnvPrefix)
	}
	// A PROVISIONED DOMAIN SENDER DOES NOT CONVERT. Its live policy names
	// granted domains and its delivered bundle carries five variables; moving
	// Source underneath it would leave a credential whose policy and whose
	// delivered environment describe two different senders until the next
	// enable, and the failure in between is a 554 on every message. Tear the
	// sender down and claim the address instead.
	if sn.Source == SourceDomain && sn.Provisioned != nil {
		return nil, fmt.Errorf(
			"mail: %s/%s already sends at a verified domain, so it cannot be moved onto %s in place: tear it down first",
			acct, app, address)
	}
	// AND NEITHER DOES AN ADDRESS SENDER MOVE TO A DIFFERENT ADDRESS. This
	// is the same rule as the line above, and it is here because the
	// alternative leaks a claim for ever: overwriting Address would leave the
	// OLD address still claimed by this account, with nothing left in the
	// system naming it. Teardown releases only the address the record
	// currently carries, so nothing would ever release the old one, and it
	// would refuse every sibling app in the account with ErrAddressClaimed
	// while holding the identity's tenant association open on its own.
	// Releasing it here instead was the other option and is worse: the
	// release would have to happen before the new claim is taken, so a
	// failure in between would leave a sender that has given up an address
	// it is still sending as.
	if sn.Source == SourceAddress && sn.Address != "" && sn.Address != address {
		return nil, fmt.Errorf(
			"mail: %s/%s already sends as %s, so it cannot be moved onto %s in place: tear it down first",
			acct, app, sn.Address, address)
	}
	if err := ClaimAddress(ctx, s, address, acct, app, sender, actor, ext.Open, now); err != nil {
		return nil, err
	}
	sn.Source, sn.Address, sn.Identity = SourceAddress, address, ext.IdentityARN
	sn.Declared = &Declared{EnvPrefix: envPrefix, From: address, At: now, By: actor}
	if _, err := PutSender(ctx, s, acct, app, sn, etag); err != nil {
		return nil, err
	}
	return sn, nil
}
```

- [ ] **Step 4: Run it to verify it passes**

```bash
go test -run TestClaimAddressSender ./internal/mail/ && go test ./internal/mail/ -count=1
```

Expected: PASS, with every existing declare test unchanged.

- [ ] **Step 5: Gate and commit**

```bash
go build ./... && go vet ./... && go test ./... -count=1 && gofmt -l .
git add internal/mail
git commit -m "mail: ClaimAddressSender, where claiming an address and declaring it are one call (plan 3, task 8)"
```

---

### Task 9: `Enable`'s address branch, and the seven variables an address sender is delivered

**Files:**
- Modify: `internal/mail/walk.go` (`EnvDelivered` at `:576`, `Enable` at `:616`, `writeSMTPEnv` at `:795` and its two call sites at `:728` and `:902`), `internal/mail/walk_address_test.go`

**Interfaces:**
- Consumes: `ExternalIdentityFor`, `GetAddressClaim`, `CheckExternalIdentity`, `ErrForeignConfigSet`, `EnsureAddressUser`, `ConfigSetName` (`walk.go:375`), `TenantName` (`policy.go:84`), `UserPath`/`UserName` (`policy.go:24`, `:27`), and plan 2's `ConfigSetARN`, `AssociateTenantResource`, `(r *Record) sender()`.
- Produces:
  ```go
  func EnvNamesAddress(prefix string) (configSet, tenant string)
  func EnvDeliveredSender(ctx context.Context, s release.Store, acct, app string, sn *Sender, wantKeyID string) ([]string, error)
  func ensureAddressPrincipal(ctx context.Context, s release.Store, p Provisioner, d Deployment, acct, app string, sn *Sender) (user, arn, configSet, tenant string, err error) // unexported
  ```
  `writeSMTPEnv` gains a trailing `sn *Sender`. `Enable`'s signature does not change: plan 2 owns it, and this task only branches inside it.

- [ ] **Step 1: Write the failing test**

`internal/mail/walk_address_test.go` (append):

```go
// addressEnableFixture is the state an address sender's enable expects to
// find: a registered identity, a claim, and SES reporting the identity
// verified under the EXTERNAL predicate (no custom MAIL FROM, because CARLOS
// must never give it one).
func addressEnableFixture(t *testing.T) (context.Context, release.Store, *MemProvisioner, *ecdh.PublicKey, time.Time) {
	t.Helper()
	ctx := context.Background()
	s, p := release.NewDirStore(t.TempDir()), NewMemProvisioner("1")
	now := time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)
	_, pubB64, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	pub, err := appconfig.ParsePublicKey(pubB64, "test")
	if err != nil {
		t.Fatal(err)
	}
	registerTitoIO(t, ctx, s, true)
	if _, err := ClaimAddressSender(ctx, s, "jam", "jelly", SenderAppID,
		"jelly@tito.io", "JELLY_SMTP", "owner@example.test", now); err != nil {
		t.Fatal(err)
	}
	if _, err := p.EnsureIdentity(ctx, "eu-west-1", "tito.io", ""); err != nil {
		t.Fatal(err)
	}
	p.SetIdentityStatus("eu-west-1", "tito.io", Status{DKIM: "SUCCESS", MailFrom: "NOT_STARTED", Sending: "SUCCESS"})
	return ctx, s, p, pub, now
}

// SEVEN VARIABLES, NOT FIVE (design §7, spike answer 2). There is no
// tenant-level default configuration set, so a tenant-tagged send that does
// not name CARLOS's set falls back to the IDENTITY's default, which belongs
// to its owner, and is refused with a 554. And the policy's ses:TenantName
// condition means a send that omits the tenant header is refused outright.
// So the app must set both headers, and it can only do that if it is told
// both values.
func TestEnableDeliversTheSevenVariablesForAnAddressSender(t *testing.T) {
	ctx, s, p, pub, now := addressEnableFixture(t)
	rec, err := Enable(ctx, s, p, pub, testDeployment(), "jam", "jelly", now)
	if err != nil {
		t.Fatalf("Enable: %v", err)
	}
	if rec.Provisioned == nil || rec.Provisioned.KeyID == "" {
		t.Fatalf("nothing provisioned: %+v", rec)
	}
	man, err := appconfig.Get(ctx, s, "jam", "jelly")
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"JELLY_SMTP_HOST":       "email-smtp.eu-west-1.amazonaws.com",
		"JELLY_SMTP_PORT":       "587",
		"JELLY_SMTP_FROM":       "jelly@tito.io",
		"JELLY_SMTP_USER":       rec.Provisioned.KeyID,
		"JELLY_SMTP_CONFIG_SET": "carlos-jam",
		"JELLY_SMTP_TENANT":     "carlos-jam",
	} {
		if got := man.Vars[name]; got.Kind != "env" || got.Value != want {
			t.Errorf("%s = %+v, want env %q", name, got, want)
		}
	}
	if man.Vars["JELLY_SMTP_PASS"].Kind != "secret" {
		t.Error("PASS was not delivered as a sealed secret")
	}
	// The credential may send as ONE address, under an identity with no
	// DomainRecord anywhere in this account.
	doc := p.Users["carlos-mail-jam-jelly"].Policy
	for _, want := range []string{"jelly@tito.io", "carlos-jam", "StringEqualsIgnoreCase", "ses:TenantName"} {
		if !strings.Contains(doc, want) {
			t.Errorf("policy is missing %q: %s", want, doc)
		}
	}
	if strings.Contains(doc, "*@") {
		t.Errorf("an address sender was granted a whole domain: %s", doc)
	}
}

// The tenant is what the ses:TenantName condition names, so both resources a
// tenant-tagged send touches have to be associated with it: the identity, and
// the configuration set the message's own header names. Association is inert
// for the identity's owner in every respect except deletion (§4.1), which is
// the cross-team contract the registration step states.
func TestEnableAssociatesTheIdentityAndTheSetWithTheSendersTenant(t *testing.T) {
	ctx, s, p, pub, now := addressEnableFixture(t)
	if _, err := Enable(ctx, s, p, pub, testDeployment(), "jam", "jelly", now); err != nil {
		t.Fatal(err)
	}
	res := p.TenantResources["carlos-jam"]
	for _, want := range []string{
		"arn:aws:ses:eu-west-1:1:identity/tito.io",
		"arn:aws:ses:eu-west-1:1:configuration-set/carlos-jam",
	} {
		if !res[want] {
			t.Errorf("%s is not associated with carlos-jam: %+v", want, res)
		}
	}
	// And CARLOS never wrote the identity itself: no MAIL FROM was set and
	// its default configuration set is untouched.
	if st, _ := p.IdentityStatus(ctx, "eu-west-1", "tito.io"); st.ConfigSet != "" {
		t.Errorf("enable bound a configuration set to a borrowed identity: %q", st.ConfigSet)
	}
}

// The idempotence short-circuit counts the two extra variables, because a
// bundle missing either one is a credential that cannot send at all. A
// repair walk re-delivers rather than short-circuiting on the five.
func TestEnableRepairsAMissingTenantVariable(t *testing.T) {
	ctx, s, p, pub, now := addressEnableFixture(t)
	rec, err := Enable(ctx, s, p, pub, testDeployment(), "jam", "jelly", now)
	if err != nil {
		t.Fatal(err)
	}
	first := rec.Provisioned.KeyID
	// A second enable with everything delivered is a no-op: no fresh key.
	again, err := Enable(ctx, s, p, pub, testDeployment(), "jam", "jelly", now)
	if err != nil {
		t.Fatal(err)
	}
	if again.Provisioned.KeyID != first {
		t.Fatalf("an idempotent enable minted a second key: %q -> %q", first, again.Provisioned.KeyID)
	}
	if _, err := appconfig.Apply(ctx, s, "jam", "jelly", nil, []string{"JELLY_SMTP_TENANT"}); err != nil {
		t.Fatal(err)
	}
	sn, _, err := GetSender(ctx, s, "jam", "jelly", SenderAppID)
	if err != nil {
		t.Fatal(err)
	}
	missing, err := EnvDeliveredSender(ctx, s, "jam", "jelly", sn, again.Provisioned.KeyID)
	if err != nil || len(missing) != 1 || missing[0] != "JELLY_SMTP_TENANT" {
		t.Fatalf("EnvDeliveredSender = %v %v, want [JELLY_SMTP_TENANT]", missing, err)
	}
	repaired, err := Enable(ctx, s, p, pub, testDeployment(), "jam", "jelly", now)
	if err != nil {
		t.Fatal(err)
	}
	man, err := appconfig.Get(ctx, s, "jam", "jelly")
	if err != nil {
		t.Fatal(err)
	}
	if man.Vars["JELLY_SMTP_TENANT"].Value != "carlos-jam" {
		t.Fatalf("the repair walk did not re-deliver the tenant: %+v", man.Vars["JELLY_SMTP_TENANT"])
	}
	if repaired.Provisioned.KeyID == first {
		t.Log("the repair re-delivered without a fresh key, which is also correct")
	}
}

// Enable refuses BEFORE it mints, on each of the three things that would
// make the delivered credential useless.
func TestEnableRefusesAnAddressSenderItCannotMakeWork(t *testing.T) {
	ctx, s, p, pub, now := addressEnableFixture(t)

	// The identity's own default set belongs to its owner (§4.1, answer 2).
	if err := p.SetIdentityConfigSet(ctx, "eu-west-1", "tito.io", "classic-events"); err != nil {
		t.Fatal(err)
	}
	if _, err := Enable(ctx, s, p, pub, testDeployment(), "jam", "jelly", now); !errors.Is(err, ErrForeignConfigSet) {
		t.Fatalf("Enable = %v, want ErrForeignConfigSet", err)
	}
	if _, ok := p.Users["carlos-mail-jam-jelly"]; ok {
		t.Fatal("a refused enable still created a principal")
	}
	if err := p.SetIdentityConfigSet(ctx, "eu-west-1", "tito.io", ""); err != nil {
		t.Fatal(err)
	}

	// The claim has gone: the record says the address is this app's, the
	// roster says it is not, and the roster is the authority.
	if err := ReleaseAddressClaim(ctx, s, "jelly@tito.io", "jam", "jelly", SenderAppID); err != nil {
		t.Fatal(err)
	}
	if _, err := Enable(ctx, s, p, pub, testDeployment(), "jam", "jelly", now); !errors.Is(err, ErrAddressClaimed) {
		t.Fatalf("Enable with no claim = %v, want ErrAddressClaimed", err)
	}
	if err := GrantAddress(ctx, s, "jelly@tito.io", "jam", "jelly", SenderAppID, "op@example.test", now); err != nil {
		t.Fatal(err)
	}

	// A deployment with no SNS topic has no configuration set, and an
	// address sender must name one on every send or SES falls back to the
	// owner's.
	noSNS := testDeployment()
	noSNS.SNSTopicARN = ""
	if _, err := Enable(ctx, s, p, pub, noSNS, "jam", "jelly", now); err == nil {
		t.Fatal("Enable delivered an address sender on a deployment with no configuration set")
	}
}

// THE DOMAIN PATH DOES NOT MOVE. Its refusals are the same refusals, and a
// domain sender is still delivered exactly five variables.
func TestEnableLeavesTheDomainSenderAlone(t *testing.T) {
	ctx, s, p, pub, now := enableFixture(t)
	if _, err := Enable(ctx, s, p, pub, testDeployment(), "bag", "harbourmail", now); err != nil {
		t.Fatal(err)
	}
	man, err := appconfig.Get(ctx, s, "bag", "harbourmail")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"HARBOURMAIL_SMTP_CONFIG_SET", "HARBOURMAIL_SMTP_TENANT"} {
		if _, ok := man.Vars[name]; ok {
			t.Errorf("%s was delivered to a domain sender, whose policy has no tenant condition: every send would 554", name)
		}
	}
}
```

Add `"crypto/ecdh"`, `"strings"` and `"github.com/carlosframework/platform/internal/appconfig"` to this test file's imports.

- [ ] **Step 2: Run it to verify it fails**

```bash
go test -run 'TestEnableDeliversTheSeven|TestEnableAssociates|TestEnableRepairs|TestEnableRefusesAnAddressSender|TestEnableLeavesTheDomainSender' ./internal/mail/
```

Expected: build failure, `undefined: EnvDeliveredSender`.

- [ ] **Step 3: Write the code**

`internal/mail/walk.go`, beside `EnvDelivered` (`:576`):

```go
// EnvNamesAddress renders the two variables ONLY an address sender is
// delivered (design §7). They are not part of EnvNames because delivering
// them to a domain sender would be worse than useless: that sender's policy
// carries no tenant condition, so a tenant header would name a tenant the
// credential has no authority over, and the send would 554.
func EnvNamesAddress(prefix string) (configSet, tenant string) {
	return prefix + "_CONFIG_SET", prefix + "_TENANT"
}

// EnvDeliveredSender is EnvDelivered for one sender, and it is what the walk
// and the console both ask now.
//
// For an address sender it checks SEVEN variables rather than five, and it
// compares the two extra VALUES rather than just their kinds, for the reason
// _USER's value is compared (EnvDelivered's own doc comment): a bundle
// carrying the wrong tenant or the wrong configuration set is not a bundle
// that sends badly, it is one that does not send at all, and nothing else
// ever re-checks it.
//
// The two expected values are computed from the ACCOUNT rather than read off
// the record, because both are per-account by design (§5: "configuration sets
// stay per account") and an address sender is always the app sender until
// instance senders land in step 5. When they do, both come from
// SenderNames instead, and this is the one place that has to change.
func EnvDeliveredSender(ctx context.Context, s release.Store, acct, app string, sn *Sender, wantKeyID string) ([]string, error) {
	if sn == nil || sn.Declared == nil {
		return nil, ErrNotDeclared
	}
	missing, err := EnvDelivered(ctx, s, acct, app, sn.Declared.EnvPrefix, wantKeyID, sn.Declared.From)
	if err != nil || sn.Source != SourceAddress {
		return missing, err
	}
	man, err := appconfig.Get(ctx, s, acct, app)
	if err != nil {
		return nil, err
	}
	configSetName, tenantName := EnvNamesAddress(sn.Declared.EnvPrefix)
	if v, ok := man.Vars[configSetName]; !ok || v.Kind != "env" || v.Value != ConfigSetName(acct) {
		missing = append(missing, configSetName)
	}
	if v, ok := man.Vars[tenantName]; !ok || v.Kind != "env" || v.Value != TenantName(acct) {
		missing = append(missing, tenantName)
	}
	sort.Strings(missing)
	return missing, nil
}
```

`internal/mail/walk.go`, `ensureAddressPrincipal`, above `Enable`:

```go
// ensureAddressPrincipal is Enable's address half: everything from "this
// sender says it sends as jelly@tito.io" to "a principal exists that may".
//
// The order is refuse-before-write, the discipline EnsureDomain follows. The
// two reads that can refuse — the registration and the claim — happen before
// any backend call at all, and CheckExternalIdentity is next because it too
// only reads. Nothing durable happens until every one of them has passed.
//
// A CONFIGURATION SET IS REQUIRED, unlike the domain path where an empty one
// is the ordinary shape on a deployment with no SNS topic. The spike settled
// it (§4.1, answer 2): a tenant-tagged send that names no set falls back to
// the IDENTITY's default, which belongs to the identity's owner, and is
// refused with a 554 naming a set this credential has no authority over. A
// domain sender has no such problem because CARLOS owns its identity and
// binds its own set as that identity's default.
func ensureAddressPrincipal(ctx context.Context, s release.Store, p Provisioner, d Deployment,
	acct, app string, sn *Sender) (user, arn, configSet, tenant string, err error) {

	ext, err := ExternalIdentityFor(ctx, s, AddressDomain(sn.Address))
	if err != nil {
		return "", "", "", "", err
	}
	if ext == nil {
		return "", "", "", "", fmt.Errorf("mail: %s: %w", sn.Address, ErrNoExternalIdentity)
	}
	if ext.Region != d.Region {
		return "", "", "", "", fmt.Errorf(
			"mail: %s is registered in %s and this deployment sends from %s: tenants and identities are both per region",
			ext.Domain, ext.Region, d.Region)
	}
	// THE CLAIM IS THE AUTHORITY, not the sender record. The record is this
	// app's own file and this app can write it; the claim is the global
	// roster an operator reads and a deregistration clears. Re-checked on
	// every enable so that dropping a claim actually takes a credential's
	// authority away at the next walk.
	claim, err := GetAddressClaim(ctx, s, sn.Address, acct)
	if err != nil {
		return "", "", "", "", err
	}
	if claim == nil || claim.App != app || claim.Sender != sn.ID {
		return "", "", "", "", fmt.Errorf("mail: %s is not claimed by %s/%s: %w", sn.Address, acct, app, ErrAddressClaimed)
	}
	if d.SNSTopicARN == "" {
		return "", "", "", "", fmt.Errorf(
			"mail: this deployment has no SNS topic and therefore no configuration set, and a sender under %s must name one on every message or SES falls back to that identity's own default",
			ext.Domain)
	}
	configSet = ConfigSetName(acct)
	if err := CheckExternalIdentity(ctx, p, ext, configSet); err != nil {
		return "", "", "", "", err
	}
	if err := p.EnsureConfigSet(ctx, d.Region, configSet, d.SNSTopicARN); err != nil {
		return "", "", "", "", fmt.Errorf("mail: ensure config set %s: %w", configSet, err)
	}
	tenant = TenantName(acct)
	if err := p.EnsureTenant(ctx, tenant); err != nil {
		return "", "", "", "", fmt.Errorf("mail: ensure tenant %s: %w", tenant, err)
	}
	csARN, ok := ConfigSetARN(ext.IdentityARN, configSet)
	if !ok {
		return "", "", "", "", fmt.Errorf("mail: cannot build a configuration-set ARN from %q", ext.IdentityARN)
	}
	// BOTH resources, because a tenant-tagged send touches both and SES
	// authorises each in its own right (#271). Associating the identity is
	// also the cross-team contract: while it stands, its owner cannot delete
	// the identity, and teardown is what releases it.
	for _, res := range []string{ext.IdentityARN, csARN} {
		if err := p.AssociateTenantResource(ctx, tenant, res); err != nil {
			return "", "", "", "", fmt.Errorf("mail: associate %s with tenant %s: %w", res, tenant, err)
		}
	}
	user = UserName(acct, app)
	arn, err = p.EnsureAddressUser(ctx, user, UserPath, ext.IdentityARN, csARN, sn.Address, tenant)
	if err != nil {
		return "", "", "", "", fmt.Errorf("mail: ensure address user %s: %w", user, err)
	}
	return user, arn, configSet, tenant, nil
}
```

`internal/mail/walk.go`, `Enable`: the granted-domain walk (`:627-671`) moves inside an `else`, untouched otherwise, and the tail below it is shared:

```go
	// THE BRANCH, and it is the only one (design §7). Everything below it —
	// the idempotence short-circuit, the reap, the mint, the pause
	// enforcement, the delivery and the record write — is identical for both
	// kinds of sender, which is the point: an address sender differs in which
	// principal it gets and what its bundle carries, not in how a credential
	// is minted or delivered.
	sn := rec.sender()
	var user, arn, configSet, tenant string
	if sn.Source == SourceAddress {
		user, arn, configSet, tenant, err = ensureAddressPrincipal(ctx, s, p, d, acct, app, sn)
		if err != nil {
			return nil, err
		}
	} else {
		// ... :627-671 verbatim: grantedDomains, ErrNoDomains, the ARN and
		// name gather, the "From is not at any verified domain" refusal, and
		// EnsureUser. It assigns user and arn instead of declaring them.
	}
	// PLAN 2'S CALLER INDEX STAYS HERE, BELOW THE BRANCH, not inside the
	// else. Plan 2 task 5 writes it "right after EnsureUser and before
	// MintKey"; an address sender's principal is ensured in the other arm,
	// and a version of this that carried the PutCallerIndex call into the
	// domain branch along with the rest of :627-671 would leave every
	// address sender's IAM user unindexed. SES events name the bare IAM user
	// (§4.1), so an unindexed caller is a sender whose sends are attributed
	// to nothing and counted against nothing.
	if err := PutCallerIndex(ctx, s, user, acct, app, sn.ID, now); err != nil {
		return nil, fmt.Errorf("mail: index caller %s: %w", user, err)
	}
```

and the short-circuit at `:677-685` reads:

```go
	if rec.Provisioned != nil {
		missing, err := EnvDeliveredSender(ctx, s, acct, app, sn, rec.Provisioned.KeyID)
		if err != nil {
			return nil, err
		}
		if len(missing) == 0 {
			return rec, nil
		}
	}
```

`internal/mail/walk.go`, `writeSMTPEnv` (`:795`) gains a trailing `sn *Sender` and, after the `sets` map is built:

```go
	// An address sender is delivered TWO MORE variables, and only an address
	// sender is (design §7). Its policy carries a ses:TenantName condition,
	// so a message that does not name the tenant is refused outright; and
	// because there is no tenant-level default configuration set (§3), a
	// message that does not name CARLOS's set is attributed to the identity's
	// own default, which belongs to its owner, and is refused too. The app
	// sets both as headers. Neither value needs validating: both are
	// "carlos-" plus an account sqid, which is three to sixteen lowercase
	// letters.
	if sn != nil && sn.Source == SourceAddress {
		configSetName, tenantName := EnvNamesAddress(prefix)
		sets[configSetName] = appconfig.Var{Kind: "env", Value: ConfigSetName(acct)}
		sets[tenantName] = appconfig.Var{Kind: "env", Value: TenantName(acct)}
	}
```

Both call sites pass the sender the walk already holds: `Enable` (`:728`) passes `sn`, `Rotate` (`:902`) passes `rec.sender()`. A standalone credential is never an address sender in this plan, so `CreateStandalone` is untouched.

- [ ] **Step 4: Run it to verify it passes**

```bash
go test ./internal/mail/ -count=1
```

Expected: PASS, including every existing enable and rotate test unchanged.

- [ ] **Step 5: Gate and commit**

```bash
go build ./... && go vet ./... && go test ./... -count=1 && gofmt -l .
git add internal/mail
git commit -m "mail: enable's address branch, and the config-set and tenant variables it delivers (plan 3, task 9)"
```

---

### Task 10: `Teardown` disassociates and releases an address sender, and never deletes the identity

**Files:**
- Modify: `internal/mail/walk.go` (`Teardown` at `:1132`, before the `DeleteUser` calls at `:1139-1149`), `internal/mail/addressclaim.go`, `internal/mail/walk_address_test.go`

**Interfaces:**
- Consumes: `ReleaseAddressClaim`, `ExternalIdentityFor`, `AddressDomain`, `TenantName`, plan 2's `DisassociateTenantResource` and `(r *Record) sender()`.
- Produces: no new exported name.
  ```go
  func accountHoldsAddressUnder(ctx context.Context, s release.Store, domain, acct, exceptApp, exceptSender string) (bool, error) // unexported
  func teardownAddressSender(ctx context.Context, s release.Store, p Provisioner, acct, app string, sn *Sender) error // unexported
  ```

- [ ] **Step 1: Write the failing test**

`internal/mail/walk_address_test.go` (append):

```go
// TEARDOWN NEVER DELETES THE IDENTITY, and it disassociates BEFORE anything
// else (§4.1, answer 3). The association is the cross-team contract: while it
// stands, tito.io's owner cannot delete their own identity. So it goes first,
// before the claim and before the IAM user, and it goes even if the rest of
// the teardown then fails — a crash after it leaves the owner unblocked,
// which is the failure mode worth choosing.
func TestTeardownReleasesTheAssociationAndTheClaimAndKeepsTheIdentity(t *testing.T) {
	ctx, s, p, pub, now := addressEnableFixture(t)
	if _, err := Enable(ctx, s, p, pub, testDeployment(), "jam", "jelly", now); err != nil {
		t.Fatal(err)
	}
	if err := Teardown(ctx, s, p, dnsrec.NewMemWriter(), testDeployment(), "jam", "jelly"); err != nil {
		t.Fatalf("Teardown: %v", err)
	}
	if _, ok := p.Identities[identityKey("eu-west-1", "tito.io")]; !ok {
		t.Fatal("Teardown deleted an identity this deployment does not own")
	}
	if p.TenantResources["carlos-jam"]["arn:aws:ses:eu-west-1:1:identity/tito.io"] {
		t.Fatal("the tenant association survived teardown, so Classic still cannot delete its own identity")
	}
	// The account's own configuration set stays associated: it is CARLOS's,
	// it is shared with every other sender in this account, and it was never
	// the borrowed thing.
	if !p.TenantResources["carlos-jam"]["arn:aws:ses:eu-west-1:1:configuration-set/carlos-jam"] {
		t.Fatal("teardown disassociated the account's own configuration set")
	}
	if claim, err := GetAddressClaim(ctx, s, "jelly@tito.io", "jam"); err != nil || claim != nil {
		t.Fatalf("the address claim survived teardown: %+v %v", claim, err)
	}
	if _, ok := p.Users["carlos-mail-jam-jelly"]; ok {
		t.Fatal("the sending principal survived teardown")
	}
}

// THE ASSOCIATION IS PER TENANT, AND THE TENANT IS PER ACCOUNT. Two apps in
// one account may both send under tito.io, and they share carlos-jam. Tearing
// one down must not take the identity association away from the other, which
// would 554 every message the survivor sends from the moment it happened.
func TestTeardownKeepsTheAssociationWhileASiblingAppStillHoldsAClaim(t *testing.T) {
	ctx, s, p, pub, now := addressEnableFixture(t)
	if _, err := Enable(ctx, s, p, pub, testDeployment(), "jam", "jelly", now); err != nil {
		t.Fatal(err)
	}
	if _, err := ClaimAddressSender(ctx, s, "jam", "jam-billing", SenderAppID,
		"receipts@tito.io", "BILLING_SMTP", "owner@example.test", now); err != nil {
		t.Fatal(err)
	}
	if _, err := Enable(ctx, s, p, pub, testDeployment(), "jam", "jam-billing", now); err != nil {
		t.Fatal(err)
	}
	if err := Teardown(ctx, s, p, dnsrec.NewMemWriter(), testDeployment(), "jam", "jelly"); err != nil {
		t.Fatal(err)
	}
	if !p.TenantResources["carlos-jam"]["arn:aws:ses:eu-west-1:1:identity/tito.io"] {
		t.Fatal("tearing one app down cut the sibling's identity association")
	}
	// The departing app's own claim is gone; the sibling's is not.
	if claim, _ := GetAddressClaim(ctx, s, "jelly@tito.io", "jam"); claim != nil {
		t.Fatalf("the departing app's claim survived: %+v", claim)
	}
	if claim, _ := GetAddressClaim(ctx, s, "receipts@tito.io", "jam"); claim == nil {
		t.Fatal("the sibling's claim was released by someone else's teardown")
	}
	// And now the sibling goes: the last claim in the account releases the
	// association.
	if err := Teardown(ctx, s, p, dnsrec.NewMemWriter(), testDeployment(), "jam", "jam-billing"); err != nil {
		t.Fatal(err)
	}
	if p.TenantResources["carlos-jam"]["arn:aws:ses:eu-west-1:1:identity/tito.io"] {
		t.Fatal("the last sender's teardown left the association standing")
	}
}

// A deregistration between enable and teardown must not strand either the
// association or the claim: the sender record carries the identity ARN it was
// built with, so teardown needs the registration only to scope the sibling
// question.
func TestTeardownOfAnAddressSenderSurvivesDeregistration(t *testing.T) {
	ctx, s, p, pub, now := addressEnableFixture(t)
	if _, err := Enable(ctx, s, p, pub, testDeployment(), "jam", "jelly", now); err != nil {
		t.Fatal(err)
	}
	if err := DeleteExternalIdentity(ctx, s, "tito.io"); err != nil {
		t.Fatal(err)
	}
	if err := Teardown(ctx, s, p, dnsrec.NewMemWriter(), testDeployment(), "jam", "jelly"); err != nil {
		t.Fatalf("Teardown after deregistration: %v", err)
	}
	if p.TenantResources["carlos-jam"]["arn:aws:ses:eu-west-1:1:identity/tito.io"] {
		t.Fatal("a deregistered identity was left associated, blocking its owner for ever")
	}
	if claim, _ := GetAddressClaim(ctx, s, "jelly@tito.io", "jam"); claim != nil {
		t.Fatalf("the claim survived: %+v", claim)
	}
	if _, ok := p.Identities[identityKey("eu-west-1", "tito.io")]; !ok {
		t.Fatal("teardown deleted an identity this deployment never owned")
	}
}
```

Add `"github.com/carlosframework/platform/internal/dnsrec"` to this test file's imports.

- [ ] **Step 2: Run it to verify it fails**

```bash
go test -run 'TestTeardownReleasesTheAssociation|TestTeardownKeepsTheAssociation|TestTeardownOfAnAddressSender' ./internal/mail/
```

Expected: the association survives and the claim survives — both assertions fail.

- [ ] **Step 3: Write the code**

`internal/mail/addressclaim.go` (append):

```go
// accountHoldsAddressUnder answers the one question teardown has to ask
// before it disassociates: does anything ELSE in this account still send
// under this identity.
//
// It has to be asked because the tenant is per ACCOUNT (§5) and the
// association hangs off the tenant, not off the sender. Two apps in one
// account may both send under tito.io, and cutting the association when the
// first one leaves would 554 every message the second one sends from that
// moment on.
//
// The match is LABEL-AWARE, the same correction ExternalIdentityFor's walk
// carries: a claim on jelly@eviltito.io is a different zone entirely and must
// not hold tito.io's association open.
func accountHoldsAddressUnder(ctx context.Context, s release.Store, domain, acct, exceptApp, exceptSender string) (bool, error) {
	keys, err := s.List(ctx, addressClaimsPrefix)
	if err != nil {
		return false, fmt.Errorf("mail: list address claims: %w", err)
	}
	for _, key := range keys {
		raw, _, err := s.Get(ctx, key)
		if err != nil {
			// Loud, not skipped. A read failure here would otherwise read as
			// "no sibling", and the association would be cut out from under
			// an app that is still sending.
			return false, fmt.Errorf("mail: address claim %s: %w", key, err)
		}
		var c AddressClaim
		if err := json.Unmarshal(raw, &c); err != nil {
			log.Printf("mail: address claim %s: unparseable -> %v", key, err)
			continue
		}
		if c.Account != acct || (c.App == exceptApp && c.Sender == exceptSender) {
			continue
		}
		if d := AddressDomain(c.Address); d == domain || strings.HasSuffix(d, "."+domain) {
			return true, nil
		}
	}
	return false, nil
}
```

`internal/mail/walk.go`, `teardownAddressSender`, above `Teardown`:

```go
// teardownAddressSender is everything Teardown does for a sender under an
// identity CARLOS does not own, and it is defined as much by what it does not
// do: it never calls DeleteIdentity. CARLOS created nothing there. The
// ordinary teardown path destroys the identity because CARLOS made it; here
// that same call would destroy another product's mail.
//
// DISASSOCIATE FIRST (§4.1, answer 3). While the association stands, the
// identity's owner cannot delete their own identity — that is the cross-team
// contract the registration step states — so releasing it is the obligation
// this function owes somebody outside CARLOS, and it goes before the two
// things it owes CARLOS. A crash after it leaves a claim and an IAM user for
// a retry to clear; a crash before it would leave the owner blocked with
// nothing left in the system to point at, because the record is about to go.
//
// The identity ARN comes from the SENDER, not from the registration: a
// deregistration between enable and teardown must not strand the association.
// The registration is consulted only to scope the sibling question to the
// whole identity rather than to one address's domain.
func teardownAddressSender(ctx context.Context, s release.Store, p Provisioner, acct, app string, sn *Sender) error {
	domain := AddressDomain(sn.Address)
	identity := sn.Identity
	ext, err := ExternalIdentityFor(ctx, s, domain)
	if err != nil {
		return err
	}
	if ext != nil {
		domain = ext.Domain
		if identity == "" {
			identity = ext.IdentityARN
		}
	}
	if identity != "" {
		held, err := accountHoldsAddressUnder(ctx, s, domain, acct, app, sn.ID)
		if err != nil {
			return err
		}
		if !held {
			tenant := TenantName(acct)
			if err := p.DisassociateTenantResource(ctx, tenant, identity); err != nil {
				return fmt.Errorf("mail: disassociate %s from tenant %s: %w", identity, tenant, err)
			}
		}
		// The account's own configuration set stays associated whatever
		// happens here. It is CARLOS's, every other sender in the account
		// shares it, and it was never the borrowed thing.
	}
	return ReleaseAddressClaim(ctx, s, sn.Address, acct, app, sn.ID)
}
```

`internal/mail/walk.go`, `Teardown`, inside the `if rec != nil` block at `:1139` and **before** the `DeleteUser` calls:

```go
		// Before the principal goes, because everything this needs is read
		// off the record and the record's own delete is the last thing this
		// function does.
		if sn := rec.sender(); sn.Source == SourceAddress {
			if err := teardownAddressSender(ctx, s, p, acct, app, sn); err != nil {
				return err
			}
		}
```

The domain loop below needs no change: an address sender has no `DomainRecord` in the account by design, so `ListDomains(acct)` never names tito.io and `DeleteIdentity` is never reached for it. The orphan-claim sweep is already guarded (task 3).

- [ ] **Step 4: Run it to verify it passes**

```bash
go test ./internal/mail/ -count=1
```

Expected: PASS, including every existing teardown test unchanged.

- [ ] **Step 5: Gate and commit**

```bash
go build ./... && go vet ./... && go test ./... -count=1 && gofmt -l .
git add internal/mail
git commit -m "mail: teardown disassociates and releases an address sender, and never deletes the identity (plan 3, task 10)"
```

---

### Task 11: `svcrole.Mail`, and the service write budget behind the email doors

**Files:**
- Modify: `internal/svcrole/svcrole.go` (the const block at `:30-56`, `catalogue` at `:59`), `internal/console/apimail.go` (`mailWriteGates` at `:136`, its ten call sites, `registerEmailRoutes` at `:501` and the role table above it at `:448-500`), `internal/console/svcroutes_test.go`, `services.go` (`servicesUsage` at `:33`, the `--role` flag's usage at `:157`, `usageMsg` at `:164`)
- Create: `internal/svcrole/mail_role_test.go`

**The catalogue is spelled out by hand in three places in the root CLI, and they are the reason `services.go` is on this list.** `svcrole.Parse` (`services.go:174`) accepts anything in the catalogue, and the refusal beside it already lists `roleNames()`, which reads `svcrole.All()` — so the moment `Mail` joins, `carlos services create --role mail` works while all three strings a person reads say the role does not exist. Each becomes `<publish|instance|operate|service|mail|admin>` (`:33`, `:164`) and `publish, instance, operate, service, mail or admin` (`:157`). They are member-facing, so they go through the `copy-review` gate the same way tasks 14 and 15's strings do, before they land.

**Interfaces:**
- Consumes: `svcrole.Allow` (`svcrole.go:101`), `principalFrom` (`authcli.go:385`), `allowWrite` (`svcprincipal.go:394`), `(s *Server) doorsFor` (`apiservices.go:132`).
- Produces:
  ```go
  const Mail Role = "mail"                                        // internal/svcrole
  func (s *Server) mailWriteGates(w http.ResponseWriter, r *http.Request) bool // was (w, addr string)
  ```

- [ ] **Step 1: Write the failing test**

`internal/svcrole/mail_role_test.go` (create), the shape `service_role_test.go` already has:

```go
package svcrole

import "testing"

// Mail is mintable the moment it is in the catalogue: the mint door, the
// browser mint form and doorsFor all read All(), so nothing else has to
// change for an account owner to issue one (service_role_test.go's own
// observation, and the reason the catalogue is the single source).
func TestMailRoleIsMintable(t *testing.T) {
	got, ok := Parse("mail")
	if !ok || got != Mail {
		t.Fatalf("Parse(\"mail\") = %q, %v", got, ok)
	}
	var found bool
	for _, r := range All() {
		if r == Mail {
			found = true
		}
	}
	if !found {
		t.Fatalf("Mail is not in All(): %v", All())
	}
}

// A Mail door admits Mail — and Admin, by construction (Allow adds it to
// every set, svcrole.go:120). That is what makes this change safe to land
// without touching a single existing credential: today's Admin-role service
// principals keep reaching every email door they reach now.
func TestMailDoorAdmitsMailAndAdmin(t *testing.T) {
	s := Allow(Mail)
	if !s.Permits(Mail) || !s.Permits(Admin) {
		t.Fatalf("a Mail door permits %v", s.Roles())
	}
	for _, r := range []Role{Publish, Instance, Operate, Service} {
		if s.Permits(r) {
			t.Fatalf("a Mail door admits %q", r)
		}
	}
}

// The mirror, and the whole point of the role: a Mail credential onboards
// customer domains and does nothing else. It must not gain a deploy, an
// instance verb, or the platform's runtime services.
func TestMailReachesNoOtherRolesDoors(t *testing.T) {
	for _, door := range []Set{Allow(Publish), Allow(Instance), Allow(Operate), Allow(Service)} {
		if door.Permits(Mail) {
			t.Fatalf("%v admits Mail", door.Roles())
		}
	}
}
```

`internal/console/svcroutes_test.go` (append), the pin §6.1 asks for:

```go
// TestMailRoleReachesExactlyTheEmailDoors is the new role's door list,
// spelled out rather than derived, for closedDoors' own reason: a door that
// joined the family by accident and one that left it by accident pull in
// opposite directions, and only an equality catches both.
//
// The three closed email doors are deliberately absent. credentials
// create/revoke hand a plaintext sending secret to their caller and pause is
// the abuse brake — no role reaches either, and naming Mail on them would be
// a registration that lies about who gets in.
func TestMailRoleReachesExactlyTheEmailDoors(t *testing.T) {
	want := []string{
		"POST /api/cli/apps/{account}/{app}/email",
		"GET /api/cli/apps/{account}/{app}/email",
		"GET /api/cli/apps/{account}/{app}/email/events",
		"GET /api/cli/apps/{account}/{app}/email/events/push",
		"PUT /api/cli/apps/{account}/{app}/email/events/push",
		"DELETE /api/cli/apps/{account}/{app}/email/events/push",
		"POST /api/cli/apps/{account}/{app}/email/domains",
		"POST /api/cli/apps/{account}/{app}/email/domains/{domain}/verify",
		"POST /api/cli/apps/{account}/{app}/email/enable",
		"POST /api/cli/apps/{account}/{app}/email/rotate",
	}
	sort.Strings(want)
	got := newConsoleFixture(t).srv.doorsFor(svcrole.Mail)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("doorsFor(mail):\n got %q\nwant %q\n"+
			"A door that joined this family by accident is a widening; one that left it is a hub that cannot onboard.",
			got, want)
	}
	// Every one of them must still be reachable by admin, because Allow adds
	// Admin to every set and today's credentials hold exactly that.
	admin := map[string]bool{}
	for _, d := range newConsoleFixture(t).srv.doorsFor(svcrole.Admin) {
		admin[d] = true
	}
	for _, d := range want {
		if !admin[d] {
			t.Errorf("%s stopped being reachable by admin; every existing email credential just broke", d)
		}
	}
}
```

`internal/console/apimail_test.go` (append), the budget half:

```go
// §6.1's rate-budget correction. mailWriteGates keyed the PERSON's limiter on
// the audit string, so a hub bulk-onboarding customers drew down a budget
// sized for someone typing commands. The write gate now picks the limiter
// from the principal, which is what every other write door in the package
// already does (apiscan.go:235).
func TestMailWriteGatesSpendsTheServiceBudgetForAServicePrincipal(t *testing.T) {
	fx := newConsoleFixture(t)
	tok := serviceToken(t, fx.st, OpsAccountID, "hub", "jelly", svcrole.Mail)

	// The two budgets differ by four times (cliWriteBurst 30,
	// svcWriteBurst 120), which is what makes this observable from outside
	// without reaching into a limiter: a hub held to the person's budget
	// stops on the thirty-first declare.
	for i := 0; i < cliWriteBurst+2; i++ {
		if code := declareEmailAs(t, fx, tok); code == http.StatusTooManyRequests {
			t.Fatalf("declare %d of %d was refused: a service credential is drawing down the person-sized budget",
				i+1, cliWriteBurst+2)
		}
	}
}
```

`declareEmailAs` is whatever the package's existing email API tests already use to POST `.../email` with a bearer, returning the status code; add it beside them if there is no such helper yet. The assertion that matters is behavioural — `s.cli.write` is untouched and `s.cli.svcWrite` is the one that moves — and it is made with no access to a limiter's internals.

- [ ] **Step 2: Run it to verify it fails**

```bash
go test ./internal/svcrole/ && go test -run 'TestMailRole|TestMailWriteGates' ./internal/console/
```

Expected: build failure, `undefined: svcrole.Mail`.

- [ ] **Step 3: Write the code**

`internal/svcrole/svcrole.go`, in the const block before `Admin`:

```go
	// Mail is the email family and nothing else: declare a sender, bring a
	// sending domain into existence and verify it, enable, rotate, read the
	// status and the events.
	//
	// It exists because the email doors were Admin (apimail.go's role table)
	// and Admin is the union — so a credential that could onboard a
	// customer's sending domain could also ship that app, move its
	// instances, and mint its object store. For a hub whose only job is
	// onboarding (senders design §6.1), that inverts the reason those doors
	// were made Admin in the first place: Admin was chosen to be NARROWER
	// than Publish, so a deploy credential could not acquire a sending
	// identity. This role is the other half of that thought — a sending
	// credential that cannot deploy.
	//
	// It does NOT reach credentials create/revoke or pause: those are shut
	// to every role, for reasons about the doors' subjects rather than about
	// any role (svcroutes_test.go's mintDoors and policyDoors).
	Mail Role = "mail"
```

and `catalogue`:

```go
var catalogue = []Role{Publish, Instance, Operate, Service, Mail, Admin}
```

`internal/console/apimail.go`, `mailWriteGates` (`:136`):

```go
// mailWriteGates is mailAvailable plus the shared write budget, picked from
// the PRINCIPAL rather than keyed on the audit string.
//
// It used to key s.cli.write — the person's limiter — on the same address
// every other gate here takes, and for a person that is still exactly what
// happens (allowWrite's person branch keys on the address, svcprincipal.go).
// For a SERVICE it was wrong in both directions: a hub bulk-onboarding
// customers drew down a budget sized for someone typing commands, and it
// drew it down under a key that reads like a person's (senders design §6.1).
// allowWrite picks the right limiter from the principal, which is what every
// other write door in this package already does.
func (s *Server) mailWriteGates(w http.ResponseWriter, r *http.Request) bool {
	p, _ := principalFrom(r.Context())
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests — wait a minute and try again")
		return false
	}
	return s.mailAvailable(w)
}
```

Every call site becomes `if !s.mailWriteGates(w, r) {` — `:539`, `:799`, `:862`, `:910`, `:981`, `:1041`, `:1112`, `:1176`, `:1226` and `:1309`. Several of them then no longer read `addr` before the gate; leave `addr` where the handler still audits with it, and switch the one-use ones to `_` only where the compiler insists. The pause door (`:1309`) keeps its own `addr` from `cliUser` — its principal is a person by construction (`mailOperator` resolves an address), so the picked limiter is the same one it spends today.

`internal/console/apimail.go`, `registerEmailRoutes` (`:501`): every `svcrole.Allow(svcrole.Admin)` becomes `svcrole.Allow(svcrole.Mail)`. The three `svcrole.Set{}` doors do not move. The role table above it (`:448-500`) is rewritten to say so, and its two stale counts are corrected while they are being touched — there are thirteen doors here, not nine, and ten of them are open, not six:

```go
// registerEmailRoutes wires this file's thirteen doors onto s.mux, through
// the role gate (cliRoute) like every other /api/cli/ door.
//
// THE ROLE TABLE, and why each door reads as it does.
//
// The ten OPEN doors take Allow(svcrole.Mail) — the email family and nothing
// else. Because Allow adds Admin to every set (svcrole.go:120), every
// credential that reaches them today still does; what changes is that a hub
// which onboards customers can hold a credential that does this work and no
// other (senders design §6.1). Admin remains the union, so the reasoning
// that made these doors Admin rather than Publish is unchanged and is now
// stated by the role's own name.
//
// ... (the existing per-door paragraphs are unchanged: GET .../email names
// the estate, GET .../email/events names the recipients, the push doors
// decide whether those addresses leave the console, and the three CLOSED
// doors are closed for reasons about their subjects rather than any role.)
```

- [ ] **Step 4: Run it to verify it passes**

```bash
go test ./internal/svcrole/ ./internal/console/ -count=1
```

Expected: PASS, including `TestEveryCLIDoorNamesItsRoles` (`closedDoors` is unchanged: the three closed email doors stay closed) and `TestNoRoleReachesAMintFleetOrPolicyDoor` (which now iterates Mail too, and finds it reaching none of them).

- [ ] **Step 5: Gate and commit**

```bash
go build ./... && go vet ./... && go test ./... -count=1 && gofmt -l .
git add internal/svcrole internal/console services.go
git commit -m "console: svcrole.Mail, and the email write gate takes the service budget (plan 3, task 11)"
```

---

### Task 12: `apiexternal.go`, the operator's five doors

**Files:**
- Create: `internal/console/apiexternal.go`, `internal/console/apiexternal_test.go`
- Modify: `internal/mail/addressclaim.go` (`ListIdentityClaims`, and `accountHoldsAddressUnder` folded onto it), `internal/console/apimail.go` (`registerEmailRoutes` at `:501`), `internal/console/svcroutes_test.go` (`policyDoors` at `:77`, `closedDoors` at `:91`)

**Interfaces:**
- Consumes: `cliUser`, `store.IsOperator`, `mailOperator` (`apimail.go:190`), `AccountBySqid` (the viewer-independent lookup `mailPauseTarget` uses, `apimail.go:215`), `allowWrite` (`svcprincipal.go:394`), `auditSystem` (`apisystemupdate.go:134`), `mail.PutExternalIdentity`, `GetExternalIdentity`, `DeleteExternalIdentity`, `ListExternalIdentities`, `GrantAddress`.
- Produces:
  ```go
  // internal/mail
  func ListIdentityClaims(ctx context.Context, s release.Store, domain string) ([]*AddressClaim, error)

  // internal/console
  func (s *Server) mailExternalOperator(w http.ResponseWriter, r *http.Request) (string, bool)
  func (s *Server) handleAPIExternalRegister(w http.ResponseWriter, r *http.Request)
  func (s *Server) handleAPIExternalDeregister(w http.ResponseWriter, r *http.Request)
  func (s *Server) handleAPIExternalList(w http.ResponseWriter, r *http.Request)
  func (s *Server) handleAPIExternalClaims(w http.ResponseWriter, r *http.Request)
  func (s *Server) handleAPIExternalGrant(w http.ResponseWriter, r *http.Request)
  ```

  ```
  PUT    /api/cli/email/external-identities/{domain}          register
  DELETE /api/cli/email/external-identities/{domain}          deregister
  GET    /api/cli/email/external-identities                   list
  GET    /api/cli/email/external-identities/{domain}/claims   roster
  POST   /api/cli/email/external-identities/{domain}/claims   grant
  ```

- [ ] **Step 1: Write the failing test**

`internal/console/apiexternal_test.go` (create):

```go
package console

import (
	"net/http"
	"testing"
)

// THE REFUSAL IS THE SAME 404 THE PAUSE DOOR GIVES, and for the same reason
// (apimail.go's file comment): a 403 here would tell a prober "this route
// exists and you lack authority for it", which is the leak the byte-identical
// 404 exists to prevent everywhere else in this family. A signed-in member, a
// fleet operator who is not on CARLOS_MAIL_OPERATORS, and a service
// credential of every role must all read the same.
func TestExternalIdentityDoorsRefuseEveryoneButAMailOperator(t *testing.T) {
	// member token, operator-not-mail-operator token, and a service
	// credential holding svcrole.Mail: every door, every method, 404 or the
	// cliRoute 403 a closed door gives a service principal.
	// Registration with a valid body must not have happened either — assert
	// the bucket is still empty afterwards.
}

// Registering is the operator's attestation that this deployment does NOT own
// the identity. The record is validated the same way mail.PutExternalIdentity
// validates it (the ARN must name this domain in this region), so the
// operator hears about a typo while they are still typing.
func TestExternalIdentityRegisterWritesTheRecordAndIsIdempotent(t *testing.T) {
	// PUT with {region, identity_arn, open, note} -> 200, the record reads
	// back, By is the operator's address, At is set.
	// A second PUT with a changed Open flips it rather than 409ing: the door
	// reads the current etag and writes at it, so re-registering is how an
	// identity is opened or closed.
	// A PUT naming a different region's ARN is a 400 that names the mismatch.
}

// Deregistering is refused while any account still holds a claim under the
// identity. Without that, deregistration would silently remove the only
// record saying "CARLOS must not touch tito.io" while senders are still
// sending under it — and the NEXT EnsureDomain on that name would sail
// straight through the guard and adopt somebody else's identity.
func TestExternalIdentityDeregisterRefusesWhileClaimsStand(t *testing.T) {
	// claim jelly@tito.io for one account -> DELETE is a 409 naming the
	// count (never the accounts: this reply goes to an operator, but the
	// roster door is where that belongs).
	// release the claim -> DELETE is a 200, and a second DELETE is a 200
	// too, because a retried deregistration is not an error.
}

// The roster is the whole identity's, not one address's: an operator asking
// "who sends as anything under tito.io" is asking one question.
func TestExternalIdentityClaimsListsEveryAddressUnderTheIdentity(t *testing.T) {
	// claims on jelly@tito.io (two accounts) and receipts@mail.tito.io (one)
	// all appear, sorted by address then account, each naming account, app,
	// sender, whether it was a grant, and who made it.
}

// The grant is the recourse when Open is false, and it writes the same record
// the member's own claim would. The member's claim then succeeds against it,
// which is what keeps the two paths one record rather than two code paths
// that could disagree.
func TestExternalIdentityGrantOpensOneAppOnAClosedIdentity(t *testing.T) {
	// register closed -> POST {address, account, app, sender} -> 200, the
	// claim reads back with grant=true and By = the operator.
	// An unknown account is the family's byte-identical 404.
	// An address whose domain is not under this identity is a 400.
}
```

Fill each body in the shape `apimail_test.go`'s operator tests already use (the fixture, the operator allowlist, `serviceToken`), asserting status codes and the bucket's own state rather than reply prose.

- [ ] **Step 2: Run it to verify it fails**

```bash
go test -run TestExternalIdentity ./internal/console/
```

Expected: failures at every door — the routes do not exist, so each call is a 404 for the wrong reason.

- [ ] **Step 3: Write the code**

`internal/mail/addressclaim.go` (append), the listing both the roster door and teardown need:

```go
// ListIdentityClaims is every claim under one registered identity, whatever
// the address: an operator asking "who sends as anything under tito.io" is
// asking one question, and mail.tito.io is part of the answer.
//
// Sorted by address, then by account, so a roster reads the same way twice
// running. An unparseable object is logged and skipped, the discipline every
// listing in this package applies.
func ListIdentityClaims(ctx context.Context, s release.Store, domain string) ([]*AddressClaim, error) {
	if !ValidDomain(domain) {
		return nil, fmt.Errorf("mail: invalid domain %q", domain)
	}
	keys, err := s.List(ctx, addressClaimsPrefix)
	if err != nil {
		return nil, fmt.Errorf("mail: list address claims: %w", err)
	}
	out := make([]*AddressClaim, 0, len(keys))
	for _, key := range keys {
		raw, _, err := s.Get(ctx, key)
		if err != nil {
			// Loud, not skipped, unlike the per-address listing: this answer
			// decides whether an identity may be deregistered, and a read
			// failure that read as "no claims" would take the guard away
			// from an identity that is still in use.
			return nil, fmt.Errorf("mail: address claim %s: %w", key, err)
		}
		var c AddressClaim
		if err := json.Unmarshal(raw, &c); err != nil {
			log.Printf("mail: address claim %s: unparseable -> %v", key, err)
			continue
		}
		if c.Schema > Schema || AddressClaimKey(c.Address, c.Account) != key {
			continue
		}
		// Label-aware, the same correction ExternalIdentityFor's walk
		// carries: jelly@eviltito.io is a different zone entirely.
		if d := AddressDomain(c.Address); d == domain || strings.HasSuffix(d, "."+domain) {
			out = append(out, &c)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Address != out[j].Address {
			return out[i].Address < out[j].Address
		}
		return out[i].Account < out[j].Account
	})
	return out, nil
}
```

`accountHoldsAddressUnder` (task 10) becomes a filter over this rather than a second walk of the same prefix — one function owns the label-aware match, so the two cannot drift about what "under tito.io" means:

```go
func accountHoldsAddressUnder(ctx context.Context, s release.Store, domain, acct, exceptApp, exceptSender string) (bool, error) {
	claims, err := ListIdentityClaims(ctx, s, domain)
	if err != nil {
		return false, err
	}
	for _, c := range claims {
		if c.Account == acct && !(c.App == exceptApp && c.Sender == exceptSender) {
			return true, nil
		}
	}
	return false, nil
}
```

`internal/console/apiexternal.go` (create):

```go
// The operator's external-identity doors (senders design §7): registering an
// SES identity this deployment does NOT own, so that accounts may send as
// single addresses under it.
//
// EVERY DOOR HERE IS AN OPERATOR'S, and none of them is apiAccountApp's
// shape. Registration is a statement about the whole deployment — "CARLOS
// must never write this identity" — and there is no {account} it could be
// scoped to. The grant is about one account, but it is authority being handed
// out rather than a member's own verb, and the account it names is resolved
// WITHOUT requiring the operator to be a member of it (AccountBySqid, the
// viewer-independent lookup handleAPIEmailPause uses for the same reason).
//
// The gate is handleAPIEmailPause's, exactly: cliUser -> store.IsOperator ->
// mailOperator -> a bare, byte-identical http.NotFound. Both refusals give
// the SAME silent 404, never a speaking 403, for the reason that file's
// comment records: a 403 would be an oracle telling a prober "this route
// exists and you lack authority for it".
//
// Registered with svcrole.Set{} — closed to every role, admin included —
// because they already resolve an ADDRESS against CARLOS_MAIL_OPERATORS,
// which no service principal can ever hold. Naming a role would be a
// registration that lies about who gets in.
package console

// mailExternalOperator is the gate. Identical in shape to
// storeEntitlementOperator (apistore_entitlement.go:92) and to
// handleAPIEmailPause's inline version, and deliberately a helper here
// because five doors share it and five copies would drift.
func (s *Server) mailExternalOperator(w http.ResponseWriter, r *http.Request) (string, bool) {
	addr, ok := s.cliUser(w, r)
	if !ok {
		return "", false
	}
	isOp, err := s.store.IsOperator(addr)
	if err != nil {
		log.Printf("console: api external identity: is-operator: %v", err)
		http.NotFound(w, r)
		return "", false
	}
	if !isOp || !s.mailOperator(addr) {
		http.NotFound(w, r)
		return "", false
	}
	return addr, true
}
```

The five handlers, each: gate, then `s.allowWrite(Principal{Address: addr}, time.Now())` for the three that write, then `s.mailAvailable(w)`, then the work.

- **register** (`PUT`) reads `{region, identity_arn, open, note}`, defaults `region` to `s.cfg.MailDeployment.Region` (`apimail.go:1002` reads it the same way), reads the current record for its etag so a re-registration EDITS rather than 409s (that is how `Open` is flipped), and hands the rest to `mail.PutExternalIdentity`, whose own validation is the one that refuses an ARN disagreeing with the domain. `auditSystem(addr, "email-external-register", domain+" -> "+arn)`. This is the deployment-wide act, so it audits against the ops account like every other one.

  It also refuses a region that is not this deployment's, with a 400, rather than leaving that to enable:

  ```go
  	if region != s.cfg.MailDeployment.Region {
  		jsonError(w, http.StatusBadRequest, fmt.Sprintf(
  			"this deployment sends from %s. an identity in %s cannot be associated with a tenant here, because tenants and identities are both per region",
  			s.cfg.MailDeployment.Region, region))
  		return
  	}
  ```

  §7 is explicit that "the region must match the deployment's", and without this the mismatch is caught by `ensureAddressPrincipal` (task 9) instead: an operator registers, a member claims an address, and the first enable is what finally says the registration was never usable. Refusing at the registration puts the refusal in front of the person who can fix it, while they are still typing.
- **deregister** (`DELETE`) calls `mail.ListIdentityClaims` FIRST and refuses with a 409 while any claim stands. Deregistering underneath live senders would remove the only record saying "CARLOS must not touch this", and the next `EnsureDomain` on the name would sail through the guard and adopt somebody else's identity. The 409 names the count, not the accounts: the roster door is where those belong. An already-absent registration is a 200, because a retried deregistration is not an error.
- **list** (`GET`) answers `{"identities": [...]}`, never null.
- **claims** (`GET .../claims`) answers `{"domain": d, "claims": [...]}` from `ListIdentityClaims`, never null.
- **grant** (`POST .../claims`) reads `{address, account, app, sender}`, resolves the account with `AccountBySqid` (the family's 404 for an unknown one), refuses an address whose domain is not under `{domain}` with a 400, defaults `sender` to `mail.SenderAppID`, calls `mail.GrantAddress`, and audits against the TARGET account with `s.audit(acct, app, addr, "email-address-grant", ...)` — the account whose authority changed is the one whose trail should show it.

`internal/console/apimail.go`, `registerEmailRoutes`:

```go
	// The operator's external-identity family (apiexternal.go). No {account}
	// segment on four of the five, because registering an identity is a
	// statement about the deployment. Closed to every role, like pause and
	// for the same reason: the gate is an ADDRESS on CARLOS_MAIL_OPERATORS.
	s.cliRoute("PUT /api/cli/email/external-identities/{domain}", svcrole.Set{}, s.handleAPIExternalRegister)
	s.cliRoute("DELETE /api/cli/email/external-identities/{domain}", svcrole.Set{}, s.handleAPIExternalDeregister)
	s.cliRoute("GET /api/cli/email/external-identities", svcrole.Set{}, s.handleAPIExternalList)
	s.cliRoute("GET /api/cli/email/external-identities/{domain}/claims", svcrole.Set{}, s.handleAPIExternalClaims)
	s.cliRoute("POST /api/cli/email/external-identities/{domain}/claims", svcrole.Set{}, s.handleAPIExternalGrant)
```

`internal/console/svcroutes_test.go`: the five patterns join `closedDoors` (the list is an EQUALITY, so the suite fails until they are there), with the reason written beside them:

```go
	// Registering an identity CARLOS does not own, and granting an account
	// the right to send as an address under it, are deployment-wide operator
	// acts with no {account} to scope a credential to. They already resolve
	// an address against CARLOS_MAIL_OPERATORS, which no service principal
	// can hold, so a role named here would be a registration that lies about
	// who gets in. The grant is also an authority handover, which is the
	// same cut the store's approve door takes.
	"PUT /api/cli/email/external-identities/{domain}",
	"DELETE /api/cli/email/external-identities/{domain}",
	"GET /api/cli/email/external-identities",
	"GET /api/cli/email/external-identities/{domain}/claims",
	"POST /api/cli/email/external-identities/{domain}/claims",
```

and `policyDoors` gains one substring covering all five, because these are the INTENT-level pin that survives someone editing `closedDoors`:

```go
	policyDoors = []string{"/instances-manifest", "/{app}/routes", "/email/pause", "/build-probe", "/email/external-identities"}
```

**`closedDoors` is walked by a second test, and three more things in that file have to move with it.** `TestEveryClosedDoorRefusesAServiceCredential` (`svcroutes_test.go:753`) dials every pattern on the list over HTTP, so adding an entry is never bookkeeping alone:

- the wildcard filler at `:765-773` is a `strings.NewReplacer` that knows `{account} {app} {fleet} {label} {name} {host} {id}` and `t.Fatalf`s on anything left over (`:774-776`). Three of the five new entries carry `{domain}`, so add `"{domain}", "tito.io",` to the replacer. The value only has to be a well-formed domain: the role gate refuses before any handler looks at it, which is the whole point of the test.
- the count at `:790` reads `seen != len(closedDoors) || seen != 31`. Move `31` to `36` in both the condition and the message.
- the prose list in that same message enumerates the 31 by family. Extend it with `five external-identity doors`, in the place the reader expects it, beside the two email credentials and email pause.
- while the file is open, correct the stale count at `:40`: the comment says closedDoors says "these twelve are registered with the zero Set" and it has said thirty-one for a while. Make it "these are registered with the zero Set", with no number, so the sentence stops going stale every time a door is closed.

with the paragraph above the list extended to say why: the registration decides which identities CARLOS may never write, and the grant decides who may send as an address under somebody else's domain. Both are policy about the deployment, not work inside one app.

- [ ] **Step 4: Run it to verify it passes**

```bash
go test ./internal/console/ ./internal/mail/ -count=1
```

Expected: PASS, including `TestEveryCLIDoorNamesItsRoles` (the five new patterns are in `closedDoors`) and `TestNoRoleReachesAMintFleetOrPolicyDoor`.

- [ ] **Step 5: Gate and commit**

```bash
go build ./... && go vet ./... && go test ./... -count=1 && gofmt -l .
git add internal/console internal/mail
git commit -m "console: the operator's external-identity doors, register through grant (plan 3, task 12)"
```

---

### Task 13: the member's address door, and the reply that describes an address sender

**Files:**
- Modify: `internal/console/apimail.go` (`emailReply` at `:377`, `registerEmailRoutes` at `:501`, a new handler beside `handleAPIEmailDeclare` at `:534`), `internal/console/apimail_test.go`, `internal/console/svcroutes_test.go`

**Interfaces:**
- Consumes: `apiAccountApp` (`apicli.go:40`), `mailWriteGates` (task 11), `mail.ClaimAddressSender`, `mail.ErrNoExternalIdentity`, `mail.ErrAddressNotOpen`, `mail.ErrAddressClaimed`, `mail.EnvDeliveredSender`, `mail.EnvNamesAddress`, `mailEffectivePrefix` (`:253`).
- Produces:
  ```go
  func (s *Server) handleAPIEmailAddress(w http.ResponseWriter, r *http.Request)
  // POST /api/cli/apps/{account}/{app}/email/address   svcrole.Allow(svcrole.Mail)
  ```
  `emailReply` gains `env_names` entries for an address sender, an `identity` on the sender entry, and computes `missing_vars` through `EnvDeliveredSender`.

- [ ] **Step 1: Write the failing test**

`internal/console/apimail_test.go` (append):

```go
// The claim-and-declare door is ONE call (design §7): it sets Source,
// Address and Identity together, so a declared From address and the claim
// that authorises it can never disagree. It is Declare for an address
// sender, and enable, rotate, status and teardown are the doors that already
// exist — they read Source off the record.
func TestEmailAddressDoorClaimsAndDeclaresInOneCall(t *testing.T) {
	// register tito.io open, then POST .../email/address
	// {"address":"jelly@tito.io","env_prefix":"JELLY_SMTP"} as an account
	// member -> 200.
	// The reply's sender entry carries source=address, address=jelly@tito.io
	// and the identity ARN; env_names carries seven names including
	// JELLY_SMTP_CONFIG_SET and JELLY_SMTP_TENANT; missing_vars names all
	// seven, because nothing is delivered until enable runs.
	// The claim reads back from the bucket naming this account and app.
}

// Each refusal is its own answer, because each has a different recourse and
// a member who cannot tell them apart asks the wrong person.
func TestEmailAddressDoorRefusalsAreDistinct(t *testing.T) {
	// no registration for that domain            -> 409, "ask an operator"
	// registered but Open=false                  -> 409, "ask an operator to
	//                                                grant this app"
	// a sibling app in this account holds it     -> 409, names neither the
	//                                                sibling's owner nor any
	//                                                other account
	// "jelly@" / "" / "jelly@tito.io/../x"       -> 400 before any lookup
	// someone else's account, an unknown app     -> the family's byte-
	//                                                identical 404
}

// The wire shape is ADDITIVE. An older CLI reading this reply sees every
// field it already reads, unchanged and meaning what it meant.
func TestEmailReplyKeepsItsShapeForADomainSender(t *testing.T) {
	// declare + enable a domain sender, then assert env_names has exactly
	// the five, missing_vars is empty, and no address/identity field appears
	// on the sender entry.
}

// missing_vars is computed through EnvDeliveredSender, so the two extra
// variables are part of "can this app actually send" rather than a detail
// only the walk knows about.
func TestEmailStatusReportsAMissingTenantVariable(t *testing.T) {
	// enable an address sender, unset <P>_TENANT through appconfig, then GET
	// .../email -> missing_vars is exactly [<P>_TENANT].
}
```

`internal/console/svcroutes_test.go`: add the new pattern to `TestMailRoleReachesExactlyTheEmailDoors`'s `want` (task 11's list), which fails until the route is registered with `Allow(svcrole.Mail)`.

- [ ] **Step 2: Run it to verify it fails**

```bash
go test -run 'TestEmailAddressDoor|TestEmailReplyKeeps|TestEmailStatusReportsAMissing|TestMailRoleReaches' ./internal/console/
```

Expected: 404 at the address door, and `doorsFor(mail)` short by one.

- [ ] **Step 3: Write the code**

`internal/console/apimail.go`, the handler beside `handleAPIEmailDeclare`:

```go
// ---- address (claim and declare) -------------------------------------------

// handleAPIEmailAddress answers the member's first step for a sender under an
// identity this deployment does not own: claim one exact address and declare
// it, in one call.
//
// It is DECLARE for an address sender, not a second kind of declaration.
// Claiming and declaring separately could disagree — a claim with no
// declaration is an address nothing sends as, a declaration with no claim is
// a From address no roster knows about — so mail.ClaimAddressSender sets
// Source, Address, Identity and Declared together or sets none of them.
//
// The doors, in order, are handleAPIEmailDeclare's exactly: token — account
// and app 404 — the write budget — mailAvailable — the body's own validation.
// Nothing here reaches a backend: like declare, this is the member's half,
// and enable is where SES first hears about any of it.
//
// EACH REFUSAL IS ITS OWN ANSWER, because each has a different recourse. "No
// operator has registered that domain here" needs a conversation with the
// identity's owner. "Registered, but not open" needs an operator grant. "A
// sibling app already holds it" needs a different address. A single 409 for
// all three would send the member to the wrong person. None of them names
// another ACCOUNT: a claim held elsewhere in the deployment is not a refusal
// at all (the claim is not exclusive across accounts), so there is nothing to
// disclose and nothing to ask about.
func (s *Server) handleAPIEmailAddress(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	if !s.mailWriteGates(w, r) {
		return
	}
	var req struct {
		Address   string `json:"address"`
		EnvPrefix string `json:"env_prefix"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), mailTimeout)
	defer cancel()

	sn, err := mail.ClaimAddressSender(ctx, s.cfg.Releases, acct.Sqid, app, mail.SenderAppID,
		req.Address, strings.TrimSpace(req.EnvPrefix), addr, time.Now())
	switch {
	case errors.Is(err, mail.ErrNoExternalIdentity):
		jsonError(w, http.StatusConflict,
			"no identity is registered here for that address. ask a deployment operator to register it")
		return
	case errors.Is(err, mail.ErrAddressNotOpen):
		jsonError(w, http.StatusConflict,
			"that identity is not open for self-serve claims. ask a deployment operator to grant this app the address")
		return
	case errors.Is(err, mail.ErrAddressClaimed):
		jsonError(w, http.StatusConflict,
			"another app in this account already sends as that address")
		return
	case errors.Is(err, release.ErrCASConflict):
		jsonError(w, http.StatusConflict, "the email record changed underneath you. try again")
		return
	case err != nil:
		// The remaining failures are all about the body the caller just
		// sent: an address that is not one, an env prefix that is not one,
		// a prefix that cannot move after delivery. Safe to hand back
		// verbatim, the same judgement handleAPIEmailEnable makes for its
		// own "is not at any verified domain".
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.audit(acct, app, addr, "email-address", "claimed "+sn.Address+" under "+mail.AddressDomain(sn.Address)+" (cli)")
	// No bumpSerial: a claim and a declaration touch nothing a box reads.
	// Enable is what delivers, and it bumps.
	rec, _, err := mail.Get(ctx, s.cfg.Releases, acct.Sqid, app)
	if err != nil || rec == nil {
		log.Printf("console: api email address %s/%s: re-read: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway,
			"the address was claimed, but its status could not be read. run `carlos email status`")
		return
	}
	s.mailWalkReply(ctx, w, acct, app, rec)
}
```

registered beside the other member doors:

```go
	s.cliRoute("POST /api/cli/apps/{account}/{app}/email/address", svcrole.Allow(svcrole.Mail), s.handleAPIEmailAddress)
```

`internal/console/apimail.go`, `emailReply` (`:377`): the names and the missing set both come from the sender now.

```go
	prefix := mailEffectivePrefix(rec)
	host, port, user, pass, from := mail.EnvNames(prefix)
	names := []string{host, port, user, pass, from}
	// The app sender, read the way this function already reads senders:
	// mail.ListSenders. Record.sender is unexported and this is package
	// console, so hoist plan 2's own ListSenders call (its task 13 puts it
	// just before the returned map) up to here and let the senders loop
	// below reuse `all` rather than listing twice.
	all, err := mail.ListSenders(ctx, s.cfg.Releases, acct.Sqid, app)
	if err != nil {
		return nil, err
	}
	var sn *mail.Sender
	for _, cand := range all {
		if cand.ID == mail.SenderAppID {
			sn = cand
			break
		}
	}
	// An address sender is delivered two more, and they are part of "can
	// this app send" rather than a detail only the walk knows: its policy
	// carries a tenant condition, so a message that names no tenant is
	// refused outright, and a message that names no configuration set is
	// attributed to the borrowed identity's own default and refused too
	// (senders design §7). A nil sn keeps today's five-name answer: an app
	// with a record always has an app sender (ListSenders synthesises one
	// for an unmigrated record, plan 2 task 3), so this is a guard rather
	// than a branch anything reaches.
	if sn != nil && sn.Source == mail.SourceAddress {
		configSetName, tenantName := mail.EnvNamesAddress(prefix)
		names = append(names, configSetName, tenantName)
	}
	missing := []string{}
	if rec.Provisioned != nil && sn != nil {
		got, err := mail.EnvDeliveredSender(ctx, s.cfg.Releases, acct.Sqid, app, sn, rec.Provisioned.KeyID)
		if err != nil {
			return nil, err
		}
		missing = append(missing, got...)
	}
```

The `senders` entry each sender contributes gains `"identity": sn.Identity` beside the `source` and `address` plan 2 already puts there. Every other top-level field keeps its meaning, so an older CLI reads this reply exactly as it reads today.

- [ ] **Step 4: Run it to verify it passes**

```bash
go test ./internal/console/ -count=1
```

Expected: PASS.

- [ ] **Step 5: Gate and commit**

```bash
go build ./... && go vet ./... && go test ./... -count=1 && gofmt -l .
git add internal/console
git commit -m "console: the address door, where claiming and declaring are one call (plan 3, task 13)"
```

---

### Task 14: `carlos email external-identity`, the operator's five verbs

**Files:**
- Modify: `mail_cli.go` (`emailUsage` at `:60`, `runEmail`'s switch at `:137-159`, the `apiSession` wire calls from `:352`), `apimode.go` (the reply types, beside the store operator family at `:1786-1810`), `mail_cli_test.go`

**Interfaces:**
- Consumes: `requireMailAPISession` (`mail_cli.go:166`), `consoleOption` (`flags.go:39`), `appFlag`, `accountFlags`, `flagUsage`, `s.getJSON`/`postJSON`/`putJSON`/`deleteJSON` (`apimode.go:760`, `:822`, `:2360`, `:2710`), `pathEscape` (`mail_cli.go:517`).
- Produces:
  ```go
  func runEmailExternalIdentity(args []string)   // register|deregister|list|claims|grant
  type apiExternalIdentity struct{ Domain, Region, IdentityARN, Note, By string; Open bool; At time.Time }
  type apiAddressClaim struct{ Address, Account, App, Sender, By string; Grant bool; At time.Time }
  func (s *apiSession) externalIdentityRegister(ctx context.Context, domain, region, arn, note string, open bool) (apiExternalIdentity, error)
  func (s *apiSession) externalIdentityDeregister(ctx context.Context, domain string) error
  func (s *apiSession) externalIdentityList(ctx context.Context) ([]apiExternalIdentity, error)
  func (s *apiSession) externalIdentityClaims(ctx context.Context, domain string) ([]apiAddressClaim, error)
  func (s *apiSession) externalIdentityGrant(ctx context.Context, domain, address, account, app string) (apiAddressClaim, error)
  ```

**Note on the flag helper.** `main` has moved since this branch's base: every `fs.String("console", ...)` in this file is now `consoleOption(fs, ...)`, which registers `--destination`/`-d` alongside. New verbs use `consoleOption`. Read the current shape of each neighbouring verb rather than trusting a line number from an earlier task.

- [ ] **Step 1: Write the failing test**

`mail_cli_test.go` (append), in the shape this file's existing table tests use (a `httptest` console that records the method and path it was asked for):

```go
// Every verb hits the door §7 names, with the domain escaped into the path
// and nothing else invented. This is the whole contract between this binary
// and the console for the operator family.
func TestEmailExternalIdentityCallsTheOperatorDoors(t *testing.T) {
	// register  -> PUT    /api/cli/email/external-identities/tito.io
	// deregister-> DELETE /api/cli/email/external-identities/tito.io
	// list      -> GET    /api/cli/email/external-identities
	// claims    -> GET    /api/cli/email/external-identities/tito.io/claims
	// grant     -> POST   /api/cli/email/external-identities/tito.io/claims
	// and the register body carries region, identity_arn, open and note.
}

// A 404 from any of these doors is the operator gate, not a missing domain:
// the doors refuse a non-operator with a byte-identical 404 on purpose, so
// the CLI has to say what that means rather than "not found".
func TestEmailExternalIdentityExplainsTheOperatorRefusal(t *testing.T) {
	// a 404 with no body -> an error naming CARLOS_MAIL_OPERATORS.
	// a 409 with a body  -> the console's own sentence, verbatim.
}

// The domain is the one argument that becomes a path segment, so it is
// validated here too rather than only at the console.
func TestEmailExternalIdentityRefusesANonDomain(t *testing.T) {
	// "", "tito.io/../x", "not a domain" -> usage, no request made.
}
```

- [ ] **Step 2: Run it to verify it fails**

```bash
go test -run TestEmailExternalIdentity ./
```

Expected: build failure, `undefined: runEmailExternalIdentity`.

- [ ] **Step 3: Take the new strings through the copy-review gate**

Every string below is read by a person: the usage block, the printed tables, and each error sentence. Extract them, run the `copy-review` skill, and apply the result verbatim before writing the file. The repo's rules apply and are the reason the drafts below read as they do: no em dashes, full stop and a new sentence, lower case. Do not skip this because the audience is an operator — `carlos email pause`'s strings went through it too.

The strings to review:

- the `external-identity` block of `emailUsage`, five verbs;
- `registered <domain> in <region>. this deployment will never write that identity`;
- the cross-team contract, printed by `register` and by nothing else, because §7 says the registration step is where it is stated and this is that step: `while an app here is sending under <domain>, its owner cannot delete that identity at SES. the association is what blocks it, and `carlos email enable` is what creates one. tearing the last sender down releases it.` An operator who registers an identity is making a promise to somebody outside CARLOS, and this is the only place they are told what it is;
- `deregistered <domain>`;
- `<n> accounts still hold addresses under <domain>. run `carlos email external-identity claims <domain>` to see them`;
- `granted <address> to <account>/<app>`;
- `nothing registered. run `carlos email external-identity register <domain> --arn <arn>` to add one`;
- `no addresses are claimed under <domain>`;
- `not found. check the domain, and that your login is on this deployment's CARLOS_MAIL_OPERATORS list`;
- the column headings for the two tables: `domain  region  open  registered by  when` and `address  account  app  sender  how  when`, where `how` reads `claimed` or `granted`.

- [ ] **Step 4: Write the code**

`mail_cli.go`, the dispatch (`:137`) gains one case and the usage line gains the verb:

```go
	case "external-identity":
		runEmailExternalIdentity(args[1:])
```

`emailUsage`'s new block, after `resume`:

```
  external-identity register <domain> --arn <arn> [--region <r>] [--open] [--note <n>]
                          record that this deployment may send under an SES
                          identity it does not own. CARLOS never creates,
                          rewrites or deletes a registered identity, and
                          `carlos email domains add` refuses the name and
                          everything under it. --open lets any account here
                          claim an address under it for itself; without it,
                          grant is the only way in. Operator only.
  external-identity deregister <domain>
                          remove the registration. refused while any account
                          still holds an address under it.
  external-identity list  the registrations on this deployment.
  external-identity claims <domain>
                          every address claimed under the identity, and who
                          holds each one.
  external-identity grant <domain> --address <a> --account <sqid> --app <app>
                          let one app send as one address under a
                          registration that is not open.
```

The five sub-verbs, each its own `flag.FlagSet` named `email external-identity <verb>`, each taking `consoleOption(fs, ...)`, and `grant` taking `appFlag` and `accountFlags` as well. `register` takes `--arn` (required), `--region` (defaults to empty, which the console fills from its own deployment), `--open` and `--note`. Each resolves its session with `requireMailAPISession(*consoleFlag)` and prints through `stdout` with `text/tabwriter`, the way `runEmailCredentialsList` already does.

`apimode.go`, beside the store operator family, the wire calls and one error translator:

```go
// externalIdentityError is storeOperatorError's counterpart for the email
// operator family, and it exists for the same reason: these doors refuse a
// non-operator with a byte-identical 404 (apiexternal.go's gate), so "not
// found" on its own would send someone hunting for a typo in a domain name
// when the real answer is that their address is not on the deployment's
// operator list.
func externalIdentityError(status int, body []byte) error {
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &e) == nil && e.Error != "" {
		return errors.New(e.Error)
	}
	if status == http.StatusNotFound {
		return errors.New("not found. check the domain, and that your login is on this deployment's CARLOS_MAIL_OPERATORS list")
	}
	return fmt.Errorf("unexpected response (status %d)", status)
}
```

and `externalIdentityPath(domain, tail string) string` returning
`"/api/cli/email/external-identities/" + pathEscape(domain) + tail`, so the five calls cannot disagree about the path. `pathEscape`'s existing doc comment holds: a valid domain carries no `/`, and the escape is exact for the reserved set anyway.

- [ ] **Step 5: Run it to verify it passes**

```bash
go test -run TestEmailExternalIdentity ./ && go build ./...
```

Expected: PASS and a clean build.

- [ ] **Step 6: Gate and commit**

```bash
go build ./... && go vet ./... && go test ./... -count=1 && gofmt -l .
git add mail_cli.go apimode.go mail_cli_test.go
git commit -m "carlos: email external-identity register, deregister, list, claims and grant (plan 3, task 14)"
```

---

### Task 15: `carlos email enable --from jelly@tito.io` takes the address path

**Files:**
- Modify: `internal/console/apimail.go` (`handleAPIEmailAddress`, task 13), `mail_cli.go` (`runEmailEnableFlow` at `:652`, `printEmailStatus` at `:1129`, `printEmailEnabled` at `:1253`, `emailUsage`'s `enable` block at `:62`), `mail_cli_test.go`

**Interfaces:**
- Consumes: `sess.emailStatus`, `sess.emailEnable`, `apiMailError` (`mail_cli.go:312`), `apiEmailReply.Domains`/`DefaultHost`.
- Produces:
  ```go
  func (s *apiSession) emailAddress(ctx context.Context, a apiAcct, app, address, envPrefix string) (apiEmailReply, error)
  func mailRefusalReason(err error) string // "unregistered" | "not_open" | "claimed" | ""
  ```
  The address door's four refusals gain a machine-readable `reason` beside their `error`.

**Why the `reason` field lands here and not in task 13.** It has exactly one consumer: this flow, deciding whether the From address it was handed belongs to a registered identity or to an ordinary sending domain. Adding it in task 13 would have been a field with no reader, which is the kind of speculative surface this repo's wire-shape rule exists to prevent. It is additive: the body still carries `error`, and an older CLI reads the sentence exactly as it does today.

- [ ] **Step 1: Write the failing test**

`mail_cli_test.go` (append):

```go
// `carlos email enable --from jelly@tito.io` is the one command the whole of
// #147 exists to make work. It must NOT go near `domains add`: tito.io is an
// identity CARLOS does not own, EnsureDomain refuses it outright (task 3),
// and the only path that ends in a working credential is claim, then enable.
func TestEnableWithAnExternalAddressClaimsInsteadOfAddingADomain(t *testing.T) {
	// a console that answers the address door 200 and records every path:
	// want GET .../email, POST .../email/address, POST .../email/enable
	// and no POST .../email/domains anywhere in the trace.
	// The address door's body carries the address and the env prefix.
}

// An ordinary custom domain is untouched by any of this. The address door is
// tried, answers "unregistered", and the existing domain path runs exactly as
// it does today, including the verify wait.
func TestEnableFallsBackToTheDomainPathWhenNothingIsRegistered(t *testing.T) {
	// address door -> 409 {"error": "...", "reason": "unregistered"}
	// want POST .../email/domains, the verify poll, then POST .../email.
}

// A domain the app ALREADY has a record for skips the address door entirely:
// no wasted round trip on the path every existing app takes.
func TestEnableDoesNotAskTheAddressDoorForAKnownDomain(t *testing.T) {
	// status answers with domains: [harbourmail.bag.oncarlos.com]
	// want no POST .../email/address at all.
}

// The two refusals a member can act on are surfaced as themselves, with the
// console's own sentence, and nothing is attempted afterwards: adding tito.io
// as a sending domain is exactly what must not happen next.
func TestEnableSurfacesAClosedIdentityWithoutFallingBack(t *testing.T) {
	// address door -> 409 reason "not_open"  -> error names the operator
	//                                           grant, no domains call.
	// address door -> 409 reason "claimed"   -> error names the sibling app
	//                                           refusal, no domains call.
}

// An address sender is delivered seven variables, and the two extra ones are
// useless unless the member is told what to do with them: the app has to set
// both as headers on every message, or SES refuses the send outright (§4.1).
func TestEnabledOutputNamesTheTwoHeadersAnAddressSenderMustSet(t *testing.T) {
	// printEmailEnabled over a reply whose sender is an address sender names
	// <P>_CONFIG_SET and <P>_TENANT and says which header each one goes in.
	// Over a domain sender it prints exactly what it prints today.
}

// The honour system, said out loud (design §7). An address sender's events
// reach CARLOS only when the message names CARLOS's configuration set, and
// nothing here can enforce that, so zero counts have two explanations and the
// status must not quietly pick one. A domain sender's zero is not ambiguous
// and gains no line.
func TestStatusSaysWhenAnAddressSenderHasCountedNothing(t *testing.T) {
	// a provisioned address sender with all-zero counts -> the line appears.
	// the same sender with one send                     -> it does not.
	// a provisioned DOMAIN sender with all-zero counts  -> it does not.
}
```

- [ ] **Step 2: Run it to verify it fails**

```bash
go test -run 'TestEnableWithAnExternalAddress|TestEnableFallsBack|TestEnableDoesNotAskTheAddressDoor|TestEnableSurfacesAClosedIdentity|TestEnabledOutputNames|TestStatusSaysWhenAnAddressSender' ./
```

Expected: the trace shows `POST .../email/domains` for the external address, `printEmailEnabled` says nothing about headers, and the status prints no line about what it has not counted.

- [ ] **Step 3: Take the new strings through the copy-review gate**

This is member-facing copy, so the gate is not optional. Extract, review, apply verbatim. The drafts:

- `<domain> is an identity this deployment does not own, so <address> was claimed rather than added as a sending domain.`
- `your app must set two headers on every message it sends. X-SES-CONFIGURATION-SET from <P>_CONFIG_SET, and X-SES-TENANT from <P>_TENANT. a message missing either one is refused by SES, so this fails loudly rather than sending uncounted.`
- the status line for a provisioned address sender that has no counts at all: `nothing has been counted for this sender. either it has sent nothing, or it is sending without the X-SES-CONFIGURATION-SET header, and only the app can tell you which.` §7 asks for exactly this, and it is the honest half of the honour system: a domain sender with no counts has sent nothing, but an address sender with no counts might be sending perfectly well into somebody else's event destination, and a status that said "0 sends" flat would be stating something this deployment cannot know;
- the `enable` usage block's new sentence: `--from at a registered external identity claims the single address instead of bringing a sending domain into existence, and skips the verification wait entirely.`

- [ ] **Step 4: Write the code**

`internal/console/apimail.go`, `handleAPIEmailAddress`'s four refusals write the reason beside the sentence:

```go
	// The reason is for one caller: `carlos email enable`, deciding whether
	// the From address it was given belongs to a registered identity or to
	// an ordinary sending domain. It cannot tell from the sentence without
	// matching prose, and it cannot tell from the status code because all
	// four of these are conflicts. Additive: the body still carries error.
	case errors.Is(err, mail.ErrNoExternalIdentity):
		writeJSON(w, http.StatusConflict, map[string]string{
			"error":  "no identity is registered here for that address. ask a deployment operator to register it",
			"reason": "unregistered",
		})
		return
```

and likewise `not_open` for `ErrAddressNotOpen` and `claimed` for `ErrAddressClaimed`.

`mail_cli.go`, the decoder and the flow:

```go
// mailRefusalReason reads the address door's machine-readable reason off a
// refusal. Empty for every other error, including a transport failure, so a
// caller switching on it treats "something else went wrong" as itself rather
// than as any of the four it knows about.
func mailRefusalReason(err error) string {
	var me *apiMailError
	if !errors.As(err, &me) {
		return ""
	}
	return me.reason
}
```

`apiMailError` gains a `reason string` field, set by `mailAPIError` from the same body it already reads for the message.

`runEmailEnableFlow` (`:652`), after `from` and `domain` are resolved and before the `domains add` half:

```go
	// THE ADDRESS PATH (senders design §7). Asked only when the From
	// address's domain is one this app has no record of: every app that
	// already sends, and every app whose From is its own platform host,
	// takes the path it takes today with no extra round trip.
	//
	// "Unregistered" is the ORDINARY answer here, not a failure: it means
	// the member named a custom domain, which is what the rest of this
	// function has always been about. The other two refusals stop the flow
	// dead, deliberately: falling through to `domains add tito.io` after
	// being told the address is somebody else's would take a member who
	// needs an operator and hand them EnsureDomain's refusal instead.
	if from != "" && !knownSendingDomain(cur, domain) {
		res, err := sess.emailAddress(ctx, acct, app, from, envPrefix)
		switch mailRefusalReason(err) {
		case "":
			if err != nil {
				return fmt.Errorf("claiming %s: %w", from, err)
			}
			fmt.Fprintf(w, "%s is an identity this deployment does not own, so %s was claimed rather than added as a sending domain.\n",
				domain, from)
			return finishEmailEnable(ctx, w, sess, acct, app, res)
		case "unregistered":
			// An ordinary custom domain. Carry on below.
		default:
			return err
		}
	}
```

where `knownSendingDomain(cur apiEmailReply, domain string) bool` answers from `cur.Domains` and `cur.DefaultHost`, and `finishEmailEnable` is the existing tail: `sess.emailEnable` then `printEmailEnabled`. The address path skips `domains add` and the verification poll entirely, because there is nothing of CARLOS's to verify: the identity's owner verified it years ago, and `CheckExternalIdentity` is what confirms it at enable time.

`printEmailEnabled` (`:1253`) gains the header sentence when the reply's sender is an address sender, after the delivered names it already prints. It is the one thing a member cannot discover from anywhere else: the two variables arrive in the bundle, and nothing in the bundle says they are headers.

`printEmailStatus` (`:1129`) gains the counted-nothing line, on an address sender that is provisioned and whose counts are all zero. It reads off the sender entry plan 2's task 14 already prints a line per sender from, so it is one `if` inside that loop rather than a second pass.

`emailUsage`'s `enable` block gains the reviewed sentence.

- [ ] **Step 5: Run it to verify it passes**

```bash
go test ./ ./internal/console/ -count=1
```

Expected: PASS, including every existing enable-flow test unchanged.

- [ ] **Step 6: Gate and commit**

```bash
go build ./... && go vet ./... && go test ./... -count=1 && gofmt -l .
git add mail_cli.go mail_cli_test.go internal/console
git commit -m "carlos: enable --from at a registered identity claims the address instead of adding a domain (plan 3, task 15)"
```

---

## What this plan does not do

Step 3 ends here, with Jelly sending as `jelly@tito.io` from two accounts. The
things it stops short of are steps 4 and 5, and they are left out on purpose
rather than forgotten.

**The per-instance config layer (step 4, spec §6.2, §6.5).** There is no
third bundle layer at `apps/<acct>/<app>/instances/<host>.json`, no change to
`ConfigAck`, and no way for one instance of an app to be delivered different
variables from its siblings. Every sender this plan builds delivers into the
app's ONE bundle, which every instance renders, so an address sender is an
app-wide fact. That is exactly right for Jelly, which is one app sending as
one address, and it is the thing that has to change before an app can hold
more than one sender at a time.

**Instance senders and per-instance mode (step 5, spec §6.3, §6.4).** No
sender in this plan has `Scope == ScopeInstance`. `Sender.Slug` is always
empty and `SenderNames` therefore always returns today's names, which is why
`ensureAddressPrincipal` takes `UserName(acct, app)` and `TenantName(acct)`
directly and says so in a comment: when instance senders land, those two
values come from `SenderNames` instead, and `EnvDeliveredSender`'s two
expected values come from the sender rather than from the account. Nothing
here enters or leaves per-instance mode, there are no instance doors, and
`PerInstance` is carried forward by plan 2's record and read by nothing.

**The §8 pause verbs.** The spike proved a tenant can be paused directly and
that CARLOS can tell an SES-imposed pause from its own (§4.1, answer 4), but
this plan adds no `TenantStatus`, no `SetTenantSending` and no
`ses:caller-identity` attribution. An address sender pauses the way every
sender pauses today, through `SetKeyActive` on its own principal, and its
counts are the app's counts.

**The honour system around counting.** An address sender's events reach
CARLOS only when the message names CARLOS's configuration set, and nothing
here can force that. What this plan does instead is make the failure LOUD:
the `ses:TenantName` condition means a message missing either header is
refused outright rather than sent uncounted, and `<P>_CONFIG_SET` and
`<P>_TENANT` are delivered so the app has no excuse. The relay is what
removes the honour system, and it is out of scope (spec §10, §13).

**A `Local` allowlist on a registration.** `Open` is all-or-nothing per
identity, and the trade-off is recorded in §7: with it, any account in the
deployment can claim `billing@tito.io`. The mitigation is an allowlist on the
external-identity record, and it is deliberately not built now. The operator
grant is the answer until it bites.
