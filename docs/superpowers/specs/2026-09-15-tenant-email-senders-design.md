# Tenant email: senders

Design for amadan `carlos/platform` discussions **#147** (send as an
address under an SES identity CARLOS does not own) and **#148**
(tenant email per instance: domain, credential, cap and pause for each
customer of a multi-tenant app).

Base: `origin/main` at 520fcc04. Author: Paul Campbell with Claude.
Date: 2026-09-15. Revised after two reviews: one against the code, one
against the AWS documentation.

## 1. The problem

Tenant email today is keyed by (account, app) everywhere: `email.json`,
the IAM user `carlos-mail-<acct>-<app>`, the `DailyCap`, the pause, the
`mail_counts` rows, and the delivery of `CARLOS_SMTP_*` into the app's
default config bundle. Two requests do not fit that shape.

**#147.** Jelly runs as an app in two accounts (`jam` and `stripe`) and
both must send as `jelly@tito.io`. `tito.io` is a verified SES identity
that Tito Classic has owned for years in the same AWS account. The
existing walk would adopt it and then rewrite it: `EnsureIdentity`
moves MAIL FROM to `mail-eu-west-1.tito.io` (`aws.go:292`),
`SetIdentityConfigSet` binds `carlos-<acct>` as the identity's default
configuration set (`walk.go:301`), the domain claim is first-come
(`domainclaim.go:119`), and `Teardown` calls `DeleteIdentity`
(`walk.go:1205`).

**#148.** titogo runs one instance per customer under a single app.
Each customer needs their own domain, credential, cap and pause. Today
`EnsureUser` writes one policy listing every domain granted to the app
(`walk.go:634`), delivered to every instance through the app's default
bundle (`walk.go:818`), so code in one customer's instance can send as
every other customer's domain.

## 2. Decisions taken before this document

1. **Extend the IAM-per-sender model now, and iterate towards a
   platform SMTP relay.** The relay is wanted anyway, as a layer over
   SES that could front a different SMTP provider. §10 keeps that door
   open rather than building it.
2. **Per-instance mode.** Once an app has instance senders, instances no
   longer receive the app's credential at all.
3. **titogo's backend drives domain onboarding through the console
   API**, with the CLI as a wrapper over the same doors.
4. **For #147, an operator registers the external identity once and may
   mark it open; accounts then claim addresses under it themselves.**
5. **A central hub does the onboarding, holding one credential** (§6.1).
   Customer instances never call these doors, so the doors keep today's
   `Allow(svcrole.Admin)` and no per-instance machine token is needed.
6. **Instance backing is mixed today, and moving to the isolating one is
   the intent.** So `enable` checks the route's backing rather than
   assuming it (§6.4).

## 3. What the AWS documentation actually says

The first draft of this design got three of these wrong, so they are
recorded here with their sources.

- **Condition keys.** The v1 action set, which is what SMTP authorises
  against, has `ses:ApiVersion`, `ses:FeedbackAddress`,
  `ses:FromAddress`, `ses:FromDisplayName` and `ses:Recipients`. SES v2
  adds `ses:TenantName` and `ses:MultiRegionEndpointId`. **No condition
  key names a configuration set.** The configuration set is a *resource*
  on the send action, which constrains which set may be named but cannot
  force one to be named — so a credential cannot be compelled to publish
  events.
- **`ses:TenantName` is documented for `SendEmail` and `SendBulkEmail`
  only.** The `SendRawEmail` row, which is what the SMTP interface
  authorises against, does not list it, although an AWS blog publishes a
  policy that uses it there. This is the first spike (§4).
- **There is no tenant-level default configuration set.** A send on
  behalf of a tenant must either name a configuration set associated
  with that tenant, or use an identity whose *default* set is associated
  with it. So per-sender configuration sets on a shared identity are
  impossible, and an address sender under a borrowed identity can only
  publish events if the message names CARLOS's set.
- **Associating a resource with a tenant does not modify it**, and one
  identity may belong to many tenants. It has one side effect on the
  owner: an identity cannot be deleted while an association exists.
- **SES pauses tenants by itself.** Every new tenant gets the Standard
  reputation policy, which auto-pauses on high-severity findings, and
  Trust & Safety can pause one too. `SetKeyActive(true)` cannot lift
  that. Sending quotas remain account-wide per region; the account
  suppression list still applies unless a tenant opts into its own.
- **`ses:caller-identity` names the IAM user** on Send, Bounce,
  Complaint, Delivery and Reject, but only for events published through
  a configuration set, and not on Rendering Failure or DeliveryDelay.

## 4. Spike first

Half a day against the Tito deployment's AWS account, on a throwaway
identity and tenant. It is blocking, because two of its answers change
the policy this design writes.

1. **Send over SMTP with `X-SES-TENANT` set, under a policy conditioned
   on `ses:TenantName`.** Then send again without the header. Three
   outcomes: both succeed (the key is not populated for SMTP, so the
   condition buys nothing); tagged succeeds and untagged is refused (the
   design works as written); both are refused (SES does not populate the
   key at all and the condition denies everything). In outcome one and
   three the tenant condition comes out of the policy, and isolation
   rests on `ses:FromAddress` plus SES's own tenant-association
   validation.
2. **Send under a tenant without `X-SES-CONFIGURATION-SET`** on an
   identity whose default set is not associated with that tenant, to
   confirm it is refused, and with the header to confirm events arrive.
3. **Associate an identity created outside CARLOS** and confirm its MAIL
   FROM, DKIM and default configuration set are unchanged, and that
   sends on it *without* a tenant still work — Classic's mail must not
   change behaviour the moment CARLOS associates `tito.io`.
4. **Pause a tenant** with `UpdateReputationEntityCustomerManagedStatus`
   and confirm `GetTenant.SendingStatus` reflects it, so §8 can adopt it
   as the pause verb.

Record the outcomes in this document before plans are written.

## 5. The sender

A **sender** owns a From address, a credential, a cap, a pause and a set
of counts.

```go
// internal/mail/sender.go
type Sender struct {
    Schema   int    `json:"schema"`   // 1
    ID       string `json:"id"`       // "app", or provision.InstanceID(host)
    Slug     string `json:"slug"`     // AWS-safe name component, see below
    Scope    string `json:"scope"`    // ScopeApp | ScopeInstance
    Host     string `json:"host,omitempty"`
    Source   string `json:"source"`   // SourceDomain | SourceAddress
    Declared    *Declared     `json:"declared,omitempty"`
    Grant       *GrantBlock   `json:"grant,omitempty"`
    Provisioned *Provisioned  `json:"provisioned,omitempty"`
    Standalone  []*Standalone `json:"standalone,omitempty"`
    Identity  string `json:"identity,omitempty"`   // external identity ARN
    Address   string `json:"address,omitempty"`    // exact address, lowercased
    TenantARN string `json:"tenant_arn,omitempty"` // from CreateTenant
    PerInstance bool `json:"per_instance,omitempty"` // app sender only, §6.3
}
```

`Declared`, `GrantBlock`, `Provisioned` and `Standalone` keep their
current shapes and move inside the sender unchanged.

**Records.** `apps/<acct>/<app>/email/senders/<id>.json`, one object per
sender, each with its own CAS etag so two instances never contend.

**Names.** The first draft's names were invalid: SES caps tenant and
configuration-set names at 64 characters of `[A-Za-z0-9_-]`, IAM caps a
user name at 64, and an instance id is the host itself when it is 40
characters or less, dots included — `carlos-mail-<acct>-<app>+i+<id>`
reaches 104 characters. So each sender gets a `Slug`, computed once at
creation and stored on the record:

- app sender: `Slug = ""`, names unchanged
  (`carlos-mail-<acct>-<app>`, tenant and set `carlos-<acct>`).
- instance sender: `Slug = <first 8 of base32(sha256(acct/app/id))>`,
  giving IAM user `carlos-mail-<acct>-<app>+i+<slug>` and tenant
  `carlos-<acct>-<app>-<slug>`, both bounded at 12 + 16 + 1 + 32 + 3 + 8
  = 72 — still over 64 for the longest account and app, so the app
  component is itself truncated to 24 characters with the hash carrying
  uniqueness. The exact rule lives in one function, `SenderNames`, with
  a test that enumerates the bounds.

`SenderNames` also covers standalone credentials, whose current name
(`carlos-mail-<acct>-<app>+s+<name>`, `policy.go:92`) already reaches 95
characters against IAM's 64 with nothing checking it. The bounds test
enumerates every form.

Because the slug is a hash, nothing parses it back, and a 40-bit slug
needs collision detection. Both are served by a create-only reverse
index at `email/callers/<iamuser>.json` → (account, app, sender),
written **before** `MintKey`: its create-only Put is the collision check,
and it is what `SenderOfCaller` (§8) reads, so attributing an event costs
one Get rather than a listing.

**Configuration sets stay per account** (`carlos-<acct>`), because an
identity has only one default set and §3 rules out per-sender sets on a
shared identity. Each sender's tenant is associated with that set, and
the set's ARN stays in the sender's policy `Resource`.

**Migration.** `mail.Get(acct, app)` prefers `senders/app.json` and
falls back to `email.json`; `mail.Put` **always** writes
`senders/app.json`, create-only on first write since the old etag does
not carry over. `email.json` is left in place, unwritten, for one
release and then deleted by a sweep. A console rolled back after the
first sender write loses writes made in between — a pause or a rotation
would have to be redone — which is recorded here and in the roll notes.

## 6. #148: instance senders

### 6.1 The caller is a hub, not the customer instances

titogo's own backend onboards every customer, so the instance email
doors are `Allow(svcrole.Admin)` — the same role the app-level email
doors carry today — and the hub holds one named service credential with
that role, bound to the titogo app.

That credential must not be delivered into customer instances. Today
`handleAPIInstanceToken` mints a token bound to (account, app) and its
documented delivery path is `carlos secrets set -app <app>`
(`apiinstances.go:1367`), the bundle every instance renders, so anything
delivered that way reaches every customer. The hub's credential lives
wherever the hub runs — a different app, or an instance with its own
overlay once §6.2 exists — and the operator check at enable time is
simply that the app in question is not delivering an admin credential
through its default bundle.

Two consequences worth stating plainly. If customer code ever needs to
call these doors for itself, tokens bound to (account, app, instance)
become a prerequisite again, and this design is shaped so that is a
later change to the door's role set and nothing else. And separately,
the app-wide `CARLOS_INSTANCE_TOKEN` that customer instances already
hold reaches the existing instance create, patch and delete doors
(`authcli.go:612`, `:628`), so one customer's code can already delete a
sibling instance. That is not introduced here and not fixed here; it is
worth its own discussion.

### 6.2 Per-instance config delivery

A third bundle layer, resolved after the named environment:

```
apps/<acct>/<app>/config.json                        default
apps/<acct>/<app>/environments/<name>.json           environment
apps/<acct>/<app>/instances-config/<host>.json       instance   ← new
```

- Same `Manifest` shape, same sealed envelopes, same name and value
  rules. `ExecDelivery` is **not** read from this layer, matching the
  ruling at `appconfig.go:61-69`.
- `LoadMerged` keeps its signature; `LoadMergedHost(ctx, s, acct, app,
  env, host)` adds the third overlay, and `Sync`/`SyncExec` call it per
  route after resolving the group base, so a pass costs one extra bucket
  read per instance that has an overlay and none for instances that do
  not.
- Writing the layer bumps the app's generation object, as
  `SetExecDeliveryAt` does, so the fast loop converges.
- Guards that assume a two-layer merge and must be revisited:
  `lostKeys`/`defaultMissing` (`sync.go:260`, `:388`), the mass-removal
  guard (`syncexec.go:351`), `AwaitingRestart` (`syncexec.go:712`) and
  `allShadowed` (`syncexec.go:813`). `ConfigRouteFingerprints`
  (`routefingerprint.go:58`) digests registry columns only and cannot
  see a bucket-side change; the generation bump is that layer's signal.
- Only the platform writes this layer: no CLI verb, no console door. It
  exists so a credential can be scoped to one instance.

### 6.3 Entering per-instance mode

A prefix listing cannot decide this without racing an app-sender enable,
so the app sender carries `PerInstance bool`, and the transition is one
CAS write on `senders/app.json` that sets `PerInstance` together with
`Active = false` and `PauseKind = PauseKindPerInstance`, then:

1. **`ReapKeys(user, nil)` on the app sender's IAM user and on every
   standalone user** — list-and-delete, not `SetKeyActive(false)` on the
   recorded ids. Deactivating recorded ids is not enough, because
   `Enable` mints and delivers a key *before* its own CAS `Put`
   (`walk.go:717-738`): an enable racing the transition leaves an
   active, unrecorded key in every instance's bundle that nothing would
   ever reap. Deleting whatever keys exist makes the racing delivery
   inert. Instance `Enable` re-runs the same reap.
2. Unsets the app sender's `CARLOS_SMTP_*` vars from the default bundle.

`PauseKindPerInstance` matters because `resumeStaleCapPause`
(`mailcounts.go:160`) runs on the status read and reactivates *every*
key including standalones (`walk.go:973`); a cap-paused app sender would
otherwise re-arm the credential every instance still holds on the next
UTC day roll. `SetPaused(false)` and `resumeStaleCapPause` both refuse
while `PerInstance` is set.

App-sender `Enable` refuses when `PerInstance` is set, under that same
etag. Instance `Enable` requires it. Leaving per-instance mode, once the
last instance sender is gone, is one CAS that clears `PerInstance`, sets
`Active = true` and clears `PauseKind`, followed by a normal enable —
otherwise `Enable` carries the false `Active` forward (`walk.go:698`)
and mints a dead key.

`grantedDomains` filters on the domain record's new `Senders` list, not
`Apps`, and an instance sender's claim never adds the app to `Apps`. So
the app sender's policy can never name a customer domain.

### 6.4 The doors, and what they check

```
POST   /api/cli/apps/{account}/{app}/instances/{host}/email             declare
POST   .../instances/{host}/email/domains                               attach
POST   .../instances/{host}/email/domains/{domain}/verify
POST   .../instances/{host}/email/enable
POST   .../instances/{host}/email/rotate
GET    .../instances/{host}/email                                       status
DELETE .../instances/{host}/email                                       teardown
```

All are `Allow(svcrole.Admin)`, like the app-level email doors, so the
`Instance` role pin is untouched and no widening is recorded. Pause,
resume and cap changes stay operator-only through the existing
`POST …/email/pause`, which gains an `instance` field.

Two checks at `enable`, both refusals with an explaining message:

- **A uid of its own.** The predicate is not "unit-backed" — a host_role
  app runs its units as `User=carlos-<app>` with `DynamicUser=no`
  (`caps/render.go:101-112`), one uid per *app*, and `ProtectProc`
  hides other users' processes, not a sibling's at the same uid. The
  check is that this instance's process gets a uid no sibling shares:
  `DynamicUser=yes` with no host_role grant, or an exec route under an
  isolated-exec layout with a per-instance uid. Plain exec routes share
  the agent's uid and `<dataDir>/<host>.config.env` is readable by every
  sibling (`internal/activator/admintoken.go:6-12`), so a per-instance
  credential buys nothing there. This is the dependency on #126.
- **Delivery.** The instance's box must be running an agent that renders
  the instance layer (§6.5).

**Domain attach.** `claimDomain` gains a `Sender` field and refuses a
re-claim whose (app, sender) differs from the holder's, *including
within the same account* — today a same-account re-claim is a silent
no-op (`domainclaim.go:137`), which would let one instance attach
another's verified domain. `EnsureDomain` refuses a domain that has an
external-identity record before it claims anything, and the orphan-claim
sweep in `Teardown` matches on sender and skips external domains, so a
refused `EnsureIdentity` can never wedge an app's teardown.

### 6.5 Confirming delivery

`ConfigAck` gains `Schema int` and `InstanceConfigETag string`: the etag
of the instance overlay the agent rendered. The console compares it with
the etag its own `Put` returned, which is decidable — unlike a key-id
map, which cannot distinguish an old agent from a new agent rendering a
route with no mail vars.

An ack is written only when a pass changes a file (`configack.go:66`),
so a fresh instance, or one whose config has not moved since its agent
was rolled, has no ack at all — absence cannot mean "old agent". Two
changes follow: the agent rewrites the ack with its `Schema` on every
pass, changed or not, and the enable-time check reads the box record's
agent version, so its refusal names the box and the version rather than
guessing. `carlos email status --instance <host>` reports delivered,
stale or never delivered.

## 7. #147: a sender under an identity CARLOS does not own

**The external identity** is registered once per deployment by an
operator at `email/external-identities/<domain>.json`: domain, region,
identity ARN, `Open bool`, who registered it and when. The region must
match the deployment's, because tenants and identities are per region.

CARLOS never calls `CreateEmailIdentity`,
`PutEmailIdentityMailFromAttributes` (both inside `EnsureIdentity`),
`SetIdentityConfigSet` or `DeleteIdentity` for a registered identity. A
provisioner wrapper refuses those verbs for any domain with such a
record, and a test pins the refusal. `EnsureDomain` refuses the domain
before claiming it (§6.4), so the refusal can never strand a claim.

**Enable takes an address branch.** Today `Enable` resolves granted
domains and refuses with `ErrNoDomains` when there are none
(`walk.go:627`), then insists the From address sits at a granted domain
name (`:647`), and `SendPolicyJSON` requires each identity name to be a
granted domain or a parent of one (`policy.go:167`). An external
identity has no `DomainRecord` in the account by design, so an address
sender needs its own branch in both: the identity ARN comes from the
external-identity record, the From address from `Sender.Address`, and
the policy renderer gets an address form whose identity check is that
the address's domain is the identity or a child of it.

**Verification.** `Status.Verified()` requires `MailFrom == "SUCCESS"`
(`provisioner.go:45`), which an identity with no custom MAIL FROM never
reaches. External identities are checked with a relaxed predicate: DKIM
and sending enabled, MAIL FROM ignored.

**Address claims.** `email/address-claims/<address>/<acct>.json`, where
the address is lowercased and validated to the same grammar `Declared`
already enforces. The claim is **not** exclusive: `jam` and `stripe` may
both hold `jelly@tito.io`. It names the account, app, sender and who
claimed it, and `ListAddressClaims` gives the operator the roster.
Claiming requires `Open == true`; otherwise an operator writes the same
record as a grant. The policy condition is
`StringEqualsIgnoreCase ses:FromAddress`, since SES's `StringEquals` is
case-sensitive and a From address is not.

**Counting an address sender depends on the app.** Because there is no
tenant-level default set (§3) and CARLOS may not touch `tito.io`'s
default, events only reach CARLOS when the message names CARLOS's
configuration set. So the sender's env bundle gains
`<P>_CONFIG_SET`, documented as a header the app must set, and
`carlos email status` says plainly when a sender has sent nothing —
the honour-system limitation you accepted, and one the relay removes.
If the spike leaves a `ses:TenantName` condition in the policy, the
message must carry `X-SES-TENANT` as well, so the bundle also gains
`<P>_TENANT`; if the condition comes out, it does not.
Enable also reads the external identity's default configuration set: if
it has one that is not associated with the sender's tenant, a
tenant-tagged send is refused outright, so enable refuses first, with
that explanation.

**The cross-team contract.** While CARLOS's tenant association exists,
Classic cannot delete the `tito.io` identity — `DeleteEmailIdentity`
fails until the association goes. The registration step says so, and
teardown removes the association.

**The trade-off you accepted.** With `Open`, any account in the
deployment can claim any address under `tito.io`, including
`billing@tito.io`. The cheap mitigation if it bites is an optional
`Local []string` allowlist on the external-identity record; it is not
built now.

## 8. Counting, caps and pauses per sender

**Attribution by caller.** Every sender has its own IAM user, and SES
stamps `mail.tags["ses:caller-identity"]` with the user name on Send,
Bounce, Complaint, Delivery and Reject. `SenderOfCaller(caller)` reads
the reverse index `email/callers/<iamuser>.json` (§5) — one Get per
event, against today's walk of every account's domain records — and
resolves it to (account, app, sender), covering the address-sender case
where the domain names Classic, not CARLOS.
`recordAndEnforceMail` counts there once, and falls back to
today's domain-wide loop only when the caller is unknown, skipping any
app in per-instance mode so its events are never charged to the app
sender.

**Counts.** A new table, because SQLite cannot widen a primary key:

```sql
CREATE TABLE IF NOT EXISTS mail_sender_counts (
  account TEXT NOT NULL, app TEXT NOT NULL, sender TEXT NOT NULL,
  day TEXT NOT NULL, sends INTEGER NOT NULL DEFAULT 0,
  bounces INTEGER NOT NULL DEFAULT 0, complaints INTEGER NOT NULL DEFAULT 0,
  rejects INTEGER NOT NULL DEFAULT 0, deliveries INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (account, app, sender, day));
```

Backfilled once from `mail_counts` with `sender = 'app'`; `mail_counts`
stays, unwritten, and is dropped a release later. The rename and
transfer sweeps key on a timestamp column (`mailAppTimeColumn`), which
this table does not have, so it gets a special case comparing `day`
rather than being added blindly to `mailAppTables` — which also closes
today's gap, where `mail_counts` rows survive an app rename.

**Caps and pauses.** `TierCap` and the thresholds are unchanged and now
apply per sender. A pause calls `SetKeyActive(false)` on that sender's
keys alone, so one customer's bounce rate pauses that customer.
`resumeStaleCapPause` keeps its rule: cap pauses lift on the UTC day
roll, rate and manual pauses never do.

**SES's own pauses.** A tenant carries the Standard reputation policy
and SES can pause it independently, which `SetKeyActive` cannot lift.
`EnsureTenant` stores `TenantArn`; status reads `GetTenant.SendingStatus`
and reports an SES pause distinctly from a CARLOS pause; and if spike
item 4 confirms it, `UpdateReputationEntityCustomerManagedStatus`
becomes the pause verb for senders that have a tenant, with
`SetKeyActive` as the fallback for those that do not.

**Status.** `carlos email status --app <app>` prints the app sender as
today plus a line per instance sender; `--instance <host>` prints one.
The API reply gains a `senders` array while its existing top-level
fields keep describing the app sender, so an older CLI still works.

## 9. Testing

- `MemProvisioner` grows tenants with associations and reputation
  status, and refuses the forbidden verbs for a registered external
  identity; a test pins that refusal and one pins that `EnsureDomain`
  refuses before claiming.
- Walk tests per sender kind: address enable and teardown never call the
  forbidden verbs; instance enable writes only the instance layer;
  entering per-instance mode deactivates the app key and every
  standalone, and unsets the vars in the same pass.
- Race test: an app enable that mints and delivers before its CAS `Put`,
  interleaved with the per-instance transition, leaves no usable app
  credential — the reap deleted the key even though the vars landed.
- A cap-paused app sender that enters per-instance mode is not
  reactivated by the next UTC day roll.
- Name tests enumerating the IAM and SES bounds, including the longest
  legal account and app.
- Policy tests: address condition (case-insensitive), tenant condition
  present and absent, and the existing refusals.
- Attribution tests: caller names an instance sender; per-instance mode
  never charges the app sender; unknown caller keeps today's behaviour;
  an event type with no caller tag.
- Door tests: an app-scoped `Instance`-role token is refused at every
  instance email door, and a stranger's 404 is byte-identical to the
  refusal for an instance that exists in another account.
- Config tests: three-layer precedence, an old agent ignoring the layer,
  the revisited `lostKeys` and mass-removal guards, and the ack carrying
  the overlay etag.
- Door tests in `svcroutes_test.go`, the `Instance` role pin exemption,
  and the backing and delivery refusals at enable.

## 10. What this leaves for the relay

The relay becomes a third `Source` on the same sender: `SourceRelay`.
The app still reads `<P>_HOST`, `<P>_PORT`, `<P>_USER`, `<P>_PASS` and
`<P>_FROM`, so moving a sender onto it is a credential swap and a host
change, invisible to the app's code. It enforces the cap before the send
rather than after, removes the `<P>_CONFIG_SET` honour system for
address senders, spends one IAM user for the fleet rather than one per
sender, and is where a non-SES SMTP provider attaches.

## 11. Order of work

1. **Spike** (§4). Blocking; changes the policy and the pause verb.
2. **Senders** (§5): the record, the migration, the naming, per-sender
   counts, caps, pauses and status. No new capability, and it lands
   `mail_sender_counts` and attribution by caller.
3. **#147** (§7): external identities, address claims, the provisioner
   wrapper, the address branch through enable and the policy renderer,
   `<P>_CONFIG_SET`. Unblocks Jelly and depends only on step 2.
4. **Per-instance config layer and acks** (§6.2, §6.5).
5. **#148** (§6.3, §6.4): instance senders, per-instance mode, the
   doors, the uid check.

## 12. Quotas and costs to watch

- IAM users: 5,000 per AWS account, **not adjustable**. One per instance
  sender plus one per standalone credential. At titogo's scale this is
  the ceiling that eventually forces the relay.
- IAM inline policy: 2,048 characters per user, all policies aggregated.
  This bites sooner than it looks: every granted domain contributes the
  *same* account configuration-set ARN and nothing dedupes it
  (`walk.go:634`, `:343`, `policy.go:205`), so a twelve-domain app is
  already over. `slices.Compact` after the sort in the three callers
  takes that to about twenty, and `SendPolicyJSON` refuses with the
  count rather than letting IAM reject the policy.
- Configuration sets: 10,000 per region, not adjustable. Per account
  here, so not a constraint.
- SES tenants: 10,000 per region, adjustable. Associations per tenant
  are undocumented — ask AWS before relying on many.
- The SES control plane is throttled to one request per second for
  everything except sends, so an enable that creates a tenant, two
  associations and IAM resources needs backoff, and bulk onboarding is
  serial.
- SES charges per tenant per month on top of per-message pricing.

## 13. Out of scope

- The relay itself.
- Per-instance sending domains under the platform suffix; an instance
  sender needs a custom domain or a registered address.
- Inbound email (#138), event push per sender, per-sender billing.
- `Local` allowlists on an external identity (§7).
