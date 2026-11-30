# Instance senders on mail submission (#148)

**Date:** 2026-11-30 · **Status:** **APPROVED by Paul, 2026-11-30**, revision 5 (his rulings, §12; no review round, as they are rulings, not fixes) ·
**Branch:** `instance-senders-submission` from `origin/main` `43dce353f`
· **Author:** Claude Opus 5.5, for Paul.

**Review history (stopping rules apply).**
- Round 1: Astra on revision 1 (`cf3a28e4a`), NOT READY: 5 P1s, 3 P2s
  in five fault families (`CODEX-FINDINGS-instance-senders-R1.md`).
- Round 2: Astra on revision 2 (`6bb283e9a`), NOT READY: 4 P1s, 2 P2s
  (`CODEX-FINDINGS-instance-senders-R2.md`). Two families had findings
  in both rounds, **"ownership across authorization boundaries"** (R1
  P1-3, R2 P1-1) and **"deletion versus live tenant associations"** (R1
  P1-5, R2 P1-2), and both arose only from per-instance SES tenants. A
  third, **"global reservations need an owner-scoped recovery path"**
  (R1 P2-8, R2 P1-3), also recurred. **Stopping rule 2 applies to all
  three; revision 3 writes no third fix.** It takes rule 2's options:
  - **cut** per-instance SES tenants (decision 9), which removes both
    tenant families, and recorded for Paul to reverse (§12);
  - **refuse up front** address grants on a domain another app shares
    (decision 6), so no instance operation touches another app's
    resource;
  - **state the invariant, enforce it in one place, guard it with a
    test** for reservations (decision 15) and for enforcement
    inventories (decision 16).
- Round 3: Astra on revision 3 (`456201938`), NOT READY: 1 P1, 2 P2s
  (`CODEX-FINDINGS-instance-senders-R3.md`). Every round-2 finding was
  resolved except the authorization family, now in its **third** round:
  removing an instance-owned domain runs `RemoveDomain`, whose policy
  refresh admits every app sharing any of the app's other verified
  domains (`walk.go:2365`, `claim_gate.go:302-357,389-395`). It affects
  owned domains (slice 2) only. Revision 4 applies round 3's two P2s
  without reopening the review and writes **no fix for the P1**: the
  options are put to Paul (§12 item 3). **The review has stopped; a
  fourth round needs Paul's go.**
- **Paul's rulings, 2026-11-30** (§12): option (a) for round 3's P1
  (decision 17), the tenant cut accepted for v1 (decision 9, follow-up
  #1546), and single-app address grants confirmed (decision 6).
  Revision 5 records them. No review round follows a ruling.

**Builds on (all merged):**
`2026-11-12-platform-mail-submission-design.md` (the mailer, decisions
1–11), `2026-09-15-tenant-email-senders-design.md` (the sender record §5,
counts and pauses §8). **Supersedes, for apps switched to submission:**
the senders spec §6 (instance senders by IAM user, the per-instance
config overlay, `ConfigAck`), and
`docs/superpowers/plans/2026-09-15-tenant-email-5-instance-senders.md`,
which was never built.

**Stopping rule 5.** Who asks: Paul, for keymail (#148 reply,
2026-11-30), and titogo (#148, 2026-09-15). What they get: one instance
per customer, each with its own sending addresses and domains, its own
cap, pause, rate and counts, and no way to send as a sibling. When it
switches on: keymail's move to one CARLOS instance per mailbox
(designed on `keymail/keymail`), at its first canary mailbox. keymail
is blocked on this; until it lands keymail keeps sending through its
own SES path.

---

## 1. The problem

Tenant email has two kinds of sender today: the app sender, and, on
paper, the instance sender. Only the first exists (`sender.go:33-37`:
"An app sender on a domain the account verified is the only combination
this release produces").

Since platform mail submission merged (`9eec02360`), every instance of a
switched app sends as the **app sender** (submission decision 5). The
mailer reads one sender per app (`internal/mailer/policy.go:231-243`),
counts and rate-limits against `acct/app/app` (`policy.go:196`), and
tags every send `sender=app` (`internal/mailer/ses.go:83`). So for a
multi-tenant app:

- every instance can send from every domain granted to the app, as any
  local part on it;
- one customer's bounces pause every customer (`enforceMailLimits`,
  `internal/console/mailcounts.go:333`, keyed by sender);
- every customer shares one daily cap and one rate bucket.

Two consumers need the opposite:

- **titogo** (#148): one instance per customer account, each customer
  on their own domain.
- **keymail** (#148 reply): one instance per mailbox. Every mailbox
  sends as its own `<local>@keymail.dev`, and its owner can attach any
  number of their own domains (the first real case is three on one
  mailbox) and send from any address on them. One mailbox must never be
  able to send as another's address or domain.

## 2. The design in one paragraph

**An instance sender is a sender record keyed by an instance, and the
mailer picks it by the route it already stamps.** The agent stamps every
submitted message with the route that owns the control socket
(submission decision 1). In an app switched to **per-instance mode**,
`admit` reads the sender whose id is that route's instance id, never
the app sender, and applies that sender's pause, From rule, rate and cap,
and tags the send with that sender. Nothing new is delivered into the
instance: no IAM user, no key, no config overlay. An instance sender's
From rule has two parts: **domains it owns** (claimed for that sender
alone, verified like any CARLOS domain) and **exact addresses** on a
domain only its app holds. The doors that manage them admit a new
service role, `mail`, so an app's backend can onboard its customers
without holding Admin.

## 3. Approaches

| | Approach | For | Against |
|---|---|---|---|
| A | **Plan 5: an IAM user, key and config overlay per instance** (senders spec §6) | Designed and reviewed; works for unswitched apps | 5,000 IAM users per account, not adjustable (senders spec §12); a credential in every instance, readable by flat siblings (submission §1.3); needs the overlay layer, which has no writer (`internal/appconfig/instances.go:386`, no callers outside tests) and `ConfigAck` work; never built |
| B | **Instance senders keyed by the stamped route, on submission** | No credential anywhere; isolation is the stamp the mailer already trusts (submission §6); reuses the sender record, per-sender counts (`mail_sender_counts`) and per-sender pauses; the mailer's IAM and bucket grants already cover it (`infra/modules/region-host/mailer.tf:64,81`) | Only for apps switched to submission |
| C | **One owned environment per customer** (team-scoped credentials §3a) | Exists today: an owned environment gets its own SMTP user | Binding an instance into an owned environment is a person's act (`docs/site/cli.md`, carlos env); still one IAM user and one credential per customer; replaced by submission for switched apps (submission "Replaces") |

**Chosen: B.** Both consumers are building new on submission, and B is
the only one that needs no credential and no new delivery path. An
unswitched app that wants per-instance senders switches to submission
first; A stays unbuilt, and this document closes Plan 5.

## 4. Decisions

| # | Decision | Rejected |
|---|---|---|
| 1 | **Instance senders exist only in an app switched to submission.** Creating one is refused while the app sender's `Submission` is off; `submission off` is refused while any instance sender exists (it would strand them with no channel and no credential). | Instance senders for SMTP apps (approach A) |
| 2 | **Per-instance mode is a switch on the app sender, and it fails closed on an old mailer.** `carlos email per-instance on|off --app <a>`, Admin only, like `submission on`. **On** is one CAS write on the app sender that sets the existing `PerInstance` field (`sender.go:92`) **and** `Pause{Kind: per-instance}` (`mailwire.PauseKindPerInstance`, `mailwire.go:40`). A mailer that predates this design never reads `PerInstance` (`policy.go:137-155`), so it meets the pause at step 3 and refuses every send `429 PAUSED`: mail is delayed on a box that has not rolled, never sent as the app sender. A mailer that has rolled branches on `PerInstance` before it reads the app sender's pause (§6). An instance with no sender is refused `403 NO_SENDER`; there is no fallback to the app sender. **Off** is refused while any instance sender exists (decision 16's strict inventory); it clears both fields in one CAS. Rolling the mailer back below this design therefore also fails closed. `on` is refused while the app-level IAM user still exists (submission §7.4's week, `mailwire.Submission.AppUserReapedAt`, `mailwire.go:74`), so no SMTP credential bypasses the mode. | A mixed mode with fallback to the app sender; a box-version precondition (the pause makes one unnecessary, and covers later placement and rollback, which a check at the flip would not) |
| 3 | **The record.** `apps/<acct>/<app>/email/senders/<id>.json`, `id = provision.InstanceID(host)` (`provision.go:3263`; a host of 40 characters or less is its own id, `:3229`), `Scope: instance`, `Host: <host>`. The shape is today's `Sender` (`sender.go:64`); it uses `Grant.Domains`, `Grant.DailyCap` and `Pause`, and gains `Grant.Addresses []string` (`addresses`), `Reserving []string` (`reserving`), `Releasing []string` (`releasing`) and `Removing *time.Time` (`removing`), all additive. `Provisioned`, `Standalone`, `Environments`, `Submission`, `TenantARN` and `Salt` are always empty on an instance sender. Inside the app prefix, so `release.PurgeApp` sweeps it (`sender.go:146-150`). | A new record family |
| 4 | **Two kinds of From.** (a) **Owned domains** (`Grant.Domains`): claimed and verified for this sender alone; any address on them. (b) **Exact addresses** (`Grant.Addresses`): a canonical address (decision 6) whose domain is granted to and sendable by the **app sender** (`CheckFromDomain` on the app sender's grant), e.g. `paul@keymail.dev`. A From must satisfy one of the two. | Domains only, which would leave every keymail mailbox either unable to send as `@keymail.dev` or able to send as all of it |
| 5 | **Instance ownership of a domain is exclusive; app sharing is unchanged.** Today several apps of one account may share a domain (`EnsureDomain` adds the app, `walk.go:221`, pinned by `walk_domain_test.go:117`), and that stays exactly as it is between **app senders**. What is new is that a domain is either app-held (non-empty `Apps`) or held by exactly one instance sender (`Senders`, decision 7), never both. The global claim gains `Sender` (omitempty, `sender`), written only for an instance-held claim. An instance sender's `domains add` is refused with the neutral `ErrDomainClaimed` when the domain record has any `Apps` or another `Senders` entry, or the claim names another (app, sender); the app sender's `domains add` is refused when the record has any `Senders`. `claimDomain`, `takeLapsedClaim` and `VerifyDomain` apply the same rule, so a lapsed instance claim is taken only as a whole and a same-account re-claim by another sender is no longer a silent success (`domainclaim.go:306`). Existing records have no `Senders` and no claim `Sender`, so nothing that exists today changes owner or loses authority. | Exclusivity between apps too, which would retire live shared domains |
| 6 | **Addresses are canonical, held by one sender, and only on a domain no other app shares.** Canonical form: `net/mail.ParseAddress` of exactly one address with no display name, ASCII only, at most 254 bytes, the domain `ValidDomain`, and the **whole address lowercased**. Every door canonicalises before it validates, reserves, grants, revokes or cleans up, and stores only the canonical form; the mailer lowercases the From before comparing (it already compares case-insensitively, `policy.go:283`). **Refused up front (rule 2; confirmed by Paul, 2026-11-30, §12 item 2):** an address grant whose domain record's `Apps` is anything other than exactly `[<this app>]`, and another app's `domains add` of a domain on which this app holds any address grant. The second refusal reads, under the gate, a strict inventory (decision 16 (b)) of every instance sender's `Grant.Addresses`, `Reserving` and `Releasing`, so a pending reservation blocks sharing as a grant does (round 3 P2-3). So an address's domain belongs to one app, and its uniqueness is per app: a create-only key `apps/<acct>/<app>/email/addresses/<canonical>.json` → `{sender}`, inside the app prefix (so `release.PurgeApp` sweeps it), whose write is the uniqueness check. Reservation and release follow decision 15. The mailer never reads it. | Account-wide keys outside the app prefix (round 2 P1-3); grants on shared domains, which needed every sharing app's authority (round 2 P1-1); case-sensitive keys |
| 7 | **The domain record names its instance senders.** `DomainRecord` gains `Senders []string` (`senders`), entries `<app>/<sender id>`. `mailwire.DomainView` gains `Senders`. An instance-held domain's identity is associated with the **account tenant** exactly as an app-held one is today (`walk.go:354-374`), so its removal is today's path (`walk.go:1669-1676`) with nothing added. | Reusing `Apps`, which every app-sender path reads as an app grant |
| 8 | **The mailer's From rule for an instance sender** is one new pure function beside `CheckFromDomain` (`mailwire.go:242`): `CheckInstanceFrom(sender, appSender, from, app, region, dvFrom)`. Owned: domain in `sender.Grant.Domains`, record lists `<app>/<id>` in `Senders`, verified with identity and configuration set in the region. Address: canonical match in `sender.Grant.Addresses` (never `Reserving` or `Releasing`), and `CheckFromDomain(appSender.Grant.Domains, domain, app, region, dv) == FromSendable`. Same verdict codes; `403 FROM_NOT_ALLOWED` either way. | Two rules in two places |
| 9 | **Cut: no per-instance SES tenant.** An instance sender sends with the app sender's tenant, exactly as every instance does today (`ses.go:86-87`). `admit`'s decision therefore carries the tenant **from the app sender** in its own field, separate from the instance record used for authorization and limits, because `sendInput` today derives it from `d.sender.TenantARN` (`ses.go:86`), which is empty on an instance sender (round 3 P2-2). Isolation of cap, rate, pause and counts is CARLOS's own (decision 10) and does not depend on SES tenants; what is given up is SES's own per-tenant reputation pause. Per-instance tenants were the sole source of round 1 P1-5 and round 2 P1-1 and P1-2 (association ownership across shared identities, legacy association inventories, tenant migration), and the per-identity association quota is unknown (§12). They become their own design once that quota is read. **Accepted by Paul for v1, 2026-11-30** (§12 item 1); per-instance tenants are follow-up #1546. | Per-instance tenants (revisions 1–2) |
| 10 | **Counts, caps, pauses and rate per instance sender, with no new mechanism.** The mailer's counter and rate key become `acct/app/<sender id>` (`policy.go:196`). The console already counts and enforces per sender (`sesevents.go:563-631`, `mailcounts.go:333`) and believes the tag only from the mailer (`SenderOfCaller`, `sender.go:510-519`). One change: `CanSend` (`sender.go:142`) is true for a `Scope: instance` sender that is not `Removing`, since one exists only in a switched app (decision 1); today it would read false and `enforceMailLimits` would never pause one. | Counting per app |
| 11 | **The `sender` tag is encoded, because an instance id is a hostname.** SES documents tag values as `[A-Za-z0-9_-]` (SDK `types.go:2065-2069`, `API_MessageTag`), and an instance id usually contains dots. Submission §9.0 found a dotted value accepted in practice; this design follows the documented contract, not the observation. `mailwire.SenderTag(id)`: `app` for the app sender (unchanged on the wire, so events from today's mailer still attribute), otherwise `i-` followed by the lowercase, unpadded base32 of the id (alphabet `a-z2-7`; at most 105 characters for a 64-byte id, inside SES's 256). `mailwire.SenderFromTag(tag)` is its exact inverse: `app` → `app`; `i-` + valid base32 whose decoding passes `ValidSenderID` and is not `app` → that id; anything else → invalid. `SenderOfCaller`'s mailer branch decodes with it, and an invalid tag goes to `logMailerUntagged` as an untagged event does today. Base32 is injective and `i-` cannot begin `app`, so the encoding is collision-free. | Sending the raw id |
| 12 | **The `mail` role.** One new catalogue entry, `svcrole.Mail`, inside Admin's union (so every Admin credential keeps reaching it), as the senders spec §6.1 designed it. It reaches the instance-sender doors in §5 and nothing else. A keymail or titogo backend holds a `mail` credential beside its `instance` one; neither can deploy with it. The mail write gate takes the service budget for service principals (senders spec §6.1, "Rate budget"). | Admin for the backend, which can deploy (senders spec §6.1) |
| 13 | **Removal is ordered, retry-safe, and refused while anything depends on it.** *Instance delete* is refused (`409`, "remove its email sender first") while the instance has a sender, in `handleAPIInstanceDelete` (`apiinstances.go:3444`) before anything is retired. *Sender delete* first CASes `Removing` onto the record (from then on the mailer refuses its sends `403 NO_SENDER` and `CanSend` is false), then, each step idempotent and re-run from the top on retry: release every address (decision 15); remove each owned domain by `RemoveDomain`'s rules (identity deleted only if this claim created it, account tenant disassociated as today, claim released, stale DNS records printed); delete the record last. *App-sender `domains rm`* is refused while any instance sender's address grant, reservation or release uses that domain (`409`, naming the count). *App teardown* (`Teardown`, `walk.go:2339`) runs sender delete for every instance sender in decision 16's strict inventory, then the app sender as today; an incomplete inventory fails the teardown rather than skipping a sender. | Cascading from instance delete, which would tear down SES state as a side effect of a route retirement that deliberately keeps data (`apiinstances.go:3439-3443`) |
| 14 | **Every instance write is owned by its own app alone, and the boundaries say so.** By decisions 5, 6 and 9, no instance-door operation touches a resource another app holds: an owned domain has no `Apps`, an address grant's domain has `Apps == [app]`, and no tenant association is added. So scope (account, app) is the complete admission set. Two readers must still learn the new shapes, or they refuse them: the storage classifier's and the backend guard's `domainRecordApps` (`internal/hostops/mutation_classifier.go:295`, `internal/console/claim_backends.go:440`) also return `AppScope{account, app}` for each valid `Senders` entry's app (an instance-held record has empty `Apps`, which `ownerUnion` would refuse, `mutation_classifier.go:248`), and the address key, being under `apps/<acct>/<app>/`, classifies to its app by its path. **Guard test:** every instance door's writes, through the production wrappers, classify to exactly `{(account, app)}`. | Admission across sharing apps (round 2 P1-1), made unnecessary by refusing the shared case |
| 15 | **Invariant: every address key a sender owns is named on its record until the key is gone.** One function, `mail.SetAddress(ctx, acct, app, id, canonical, grant bool)`, is the only writer of `Grant.Addresses`, `Reserving`, `Releasing` and the address keys. **Grant:** CAS the address into `Reserving` → create the key `{sender: id}` (an existing key naming this sender is success; naming another is the uniqueness refusal, and the address leaves `Reserving`) → CAS it from `Reserving` into `Grant.Addresses`. **Revoke:** CAS it from `Grant.Addresses` into `Releasing` → delete the key if it names this sender (`DeleteIfMatch` on the read etag) → CAS it out of `Releasing`. **Recovery:** every door and sender delete first completes any address left in `Reserving` or `Releasing` by re-running its remaining steps; a key whose body names another sender is never deleted. The mailer honours only `Grant.Addresses`. **Guard test:** a randomized test injects a failure at every step of every interleaving of grant, revoke, recovery and sender delete, and checks after each run that every key is named on its sender's record or absent, and that no two records hold one address. | Reserve-then-grant with no durable inventory (round 2 P1-3) |
| 16 | **Enforcement and completeness never rest on a best-effort listing.** `ListSenders` skips an unreadable non-app sender (`mail.go:337-346`). (a) **The plan pause does not list instance senders.** It writes one field on the app sender, `InstancesPause *Pause` (`instances_pause`, additive), which the mailer reads at step 3 for every instance sender of the app, and `resumePlanMail` clears it by the same rule (`planMailSpent`) as today's plan holds (`planmail.go:93-109,174`). So the account-wide plan pause reaches every instance by one read the mailer already makes. (b) **Mode switches and teardown use `ListSendersStrict`**, which fails if any listed key cannot be read or decoded: "no instance sender exists" and "every instance sender removed" are answered only from a complete read. **Guard test:** an injected read failure on one instance sender makes `per-instance off`, `submission off` and teardown fail, and does not stop the plan pause. | Pausing each instance sender through `ListSenders` (round 2 P1-4) |
| 17 | **Owned domains only in an app that shares no domain (Paul's ruling, 2026-11-30, §12 item 3, option (a)).** An instance sender's `domains add` is refused while any of the app's domain records lists another app; the app sender's `domains add` of a domain whose record lists another app is refused while any instance sender of the app holds a domain, reserved, held or releasing. Both are read under the mail gate, from a strict `ListDomains` and decision 16 (b)'s strict sender inventory. So `RemoveDomain`'s refresh closure (`walk.go:2042,2365`; `claim_gate.go:302-357`) is the app alone whenever an instance-owned domain is removed, and single-app admission (decision 14) is complete. keymail and titogo share no domains. | A removal path without the policy refresh (option (c), needing a fourth review round); cutting owned domains (option (b)) |

**`PerInstance` already has readers, and they keep their meaning.** A
resume aimed at the app sender is refused with `ErrPerInstance`
(`walk.go:1298,1362`), so nothing lifts decision 2's pause except
`per-instance off`; `resumeStaleCapPause` skips a per-instance app
sender (`mailcounts.go:266`); the domain-wide event fallback skips it
(`sesevents.go:663`); the plan pause's per-sender loop skips it
(`planmail.go:105`), and decision 16 (a) replaces that skip with the
`InstancesPause` write.

## 5. The doors

All under `/api/cli/apps/{account}/{app}/instances/{host}/email`,
`Kind: kindCLI`, `Allow: svcrole.Allow(svcrole.Mail)`, each with its
`parity/parity.tsv` row and `docs/site/cli.md` heading:

```
POST   .../email                              create the sender (idempotent); body {addresses?}
GET    .../email                              status: addresses, domains with DNS records and per-region state, pause, today's counts
DELETE .../email                              remove the sender (decision 13)
POST   .../email/domains                      {domain}: claim, ensure identity, return the records to publish
POST   .../email/domains/{domain}/verify      poll SES
DELETE .../email/domains/{domain}             release (RemoveDomain's rules)
PUT    .../email/addresses/{address}          grant an exact address (decisions 6, 15)
DELETE .../email/addresses/{address}          revoke it
```

App-level, Admin only:

```
POST   /api/cli/apps/{account}/{app}/email/per-instance   {on: bool}   decision 2
```

Every write goes through the mail claim gate (`ClaimMailStore`,
`claim_gate.go:91`) with scope (account, app), which decision 14 makes
complete. The host is checked with `provision.ValidHostShape` and must
name an existing instance record of the app at create (not at delete or
status, which outlive the record as instance delete does). An address
in a path is canonicalised (decision 6) before anything else reads it.

Pause and cap stay operator-only: the existing closed
`POST .../email/pause` (`routedecls.go:1431`) gains an optional
`host`, and `carlos email pause` gains `--host`.

**CLI.** `carlos email instance create|status|rm --app <a> --host <h>`,
`carlos email domains add|verify|rm --app <a> --host <h> <domain>` (the
existing verbs, scoped by `--host`), `carlos email addresses add|rm
--app <a> --host <h> <address>`, `carlos email per-instance on|off
--app <a>`. `carlos email status --app <a>` gains one line per instance
sender (the API reply's `senders` array; existing top-level fields keep
describing the app sender, so an older CLI still works).

## 6. The mailer, step by step

**Wire projection.** `mailwire.SenderView` (`mailwire.go:99`) gains
`Scope` (`scope`), `Host` (`host`), `Removing` (`removing`) and
`InstancesPause` (`instances_pause`); `GrantView` (`mailwire.go:83`)
gains `Addresses` (`addresses`); `DomainView` gains `Senders`
(`senders`). Every name equals `mail.Sender`'s and `mail.DomainRecord`'s,
and the wire-parity tests decode real persisted JSON of both shapes,
old and new, and check the legacy defaults (absent `scope` reads as the
app sender).

`admit` (`policy.go:123`) keeps steps 1 and 4 and changes the rest:

1. Route on this box (unchanged).
2. Read the app sender (unchanged). Not switched: `403 SUBMISSION_OFF`.
   **If `PerInstance`:** read `SenderKey(acct, app, InstanceID(host))`
   through the same TTL cache; absent, `Scope != instance`,
   `Host != req.Host`, or `Removing` set: `403 NO_SENDER`. That record
   is "the sender" for every step below. Otherwise the app sender is,
   as today.
3. Pause. For the app sender, its `EffectivePause`, as today. For an
   instance sender, its own `EffectivePause`, else the app sender's
   `InstancesPause` (decision 16 (a)); the app sender's own
   per-instance pause (decision 2) is not read.
4. One From (unchanged).
5. From rule: `CheckFromDomain` for the app sender (unchanged),
   `CheckInstanceFrom` for an instance sender (decision 8). Address
   grants read the app sender's domain record, owned domains their own.
6. Rate, 7. cap: keyed `acct/app/<sender id>`.

The send names the app sender's tenant, carried in the decision's own
field (decision 9), and tags
`sender=SenderTag(id)` (decision 11). The mailer's bucket reads are
unchanged (`mailer.tf:81-84`: senders, instance records, domain
records). The mailer is in the root binary's dependency set, so each
slice that touches it carries a census card (AGENTS.md, "The census").

**Rollout order.** The mailer release ships and rolls before any app
turns per-instance mode on. Decision 2 makes the order a matter of
availability, not safety: a box still on the old mailer holds that
app's mail (`429 PAUSED`, which the app's queue retries) until it
rolls.

## 7. What this protects, and what it does not

- **An instance sends only as its own sender.** The sender is chosen by
  the stamped route (submission §6), never by the body, and per-instance
  mode leaves no fallback, on a new mailer or an old one (decision 2).
- **An instance sends only from its own domains and addresses.** A
  domain or canonical address is held by one sender (decisions 5, 6,
  15), and the From rule checks the sender's own grant (decision 8).
- **One instance's abuse pauses that instance.** Its counts, cap and
  rate are its own (decision 10). The account-wide plan pause still
  stops every instance (decision 16 (a)). SES's own reputation
  enforcement still acts on the account tenant, as today (decision 9).
- **The backend's reach.** A `mail` credential can create senders, claim
  domains and grant addresses for any instance of its app. It cannot
  deploy, read recipients (`GET .../email/events` stays Admin), pause,
  raise a cap, switch modes or mint a credential. A domain it claims
  sends nothing until its DNS proves control.
- **Residual, unchanged:** submission §6's same-box residual (a
  compromised flat instance can submit as a neighbour on its box) now
  reaches that neighbour's sender rather than the app sender. Its cap,
  pause and From rule bound it.

## 8. Testing

1. **Chosen by route.** In per-instance mode, a message on host A's
   socket is sent as A's sender, counted and rate-limited under
   `acct/app/A`, tagged `SenderTag(A)`, and named with the app
   sender's account tenant although A's `TenantARN` is empty (fake SES).
2. **No fallback, and fail-closed.** Per-instance mode, an instance with
   no sender, a record whose `Host` differs from the stamp, or a
   `Removing` sender: `403 NO_SENDER`, no SES call. Today's `admit`,
   kept as a test fixture, given an app sender written by
   `per-instance on`: `429 PAUSED`, no SES call.
3. **From rule.** Owned domain: sendable; another instance's domain,
   unverified domain, or a domain the record does not list for this
   sender: `403`. Address: canonical grant sendable in any case of the
   From; an address only in `Reserving` or `Releasing`, another local
   part on the same domain, or an address whose domain the app sender
   lacks: `403`. Table test over `CheckInstanceFrom`.
4. **One owner.** An instance sender's claim of an app-held or
   other-sender-held domain, and the app sender's `domains add` of an
   instance-held one, are refused, including through `takeLapsedClaim`
   and `VerifyDomain`; a same-sender re-claim is idempotent; two apps
   still share a domain as today. Decision 17: an instance sender's
   `domains add` in an app with any shared domain is refused, and an
   app's `domains add` of a shared domain is refused while an instance
   sender holds a domain; removing an instance-owned domain admits
   exactly `{(account, app)}` through the production wrappers. An address grant on a domain whose
   `Apps` is not exactly `[app]` is refused, and so is another app's
   `domains add` of a domain with this app's address grants, or with
   only a reservation or release pending (also in decision 15's
   failure-injection scenarios). `Paul@x`
   and `paul@x` granted to two senders, in either order and through
   both create-with-addresses and address add: the second is refused.
5. **Reservations (decision 15's guard).** The randomized
   failure-injection test.
6. **Tags.** `SenderTag`/`SenderFromTag` round-trip short dotted hosts,
   long hashed ids and `app`; malformed tags (`i-` with bad base32, a
   decoding that fails `ValidSenderID`, `i-` decoding to `app`) are
   invalid; a mailer event tagged `SenderTag(A)` is counted against A; a
   forged tag from a non-mailer caller is counted against its caller
   (guard 8.11, extended).
7. **The switches.** Create refused while submission is off; submission
   off and per-instance off refused while any instance sender exists;
   per-instance on refused while the app-level IAM user exists; resume
   of the app sender refused while per-instance.
8. **Limits per sender.** `CanSend` true for an instance sender, false
   once `Removing`; an instance sender over its cap or bounce rate is
   paused alone; the plan pause sets `InstancesPause` and the mailer
   refuses every instance sender `429 PAUSED`; resume clears it.
9. **Inventories (decision 16's guard).** The injected read failure.
10. **Removal.** Instance delete refused while a sender exists; app
    `domains rm` refused while an address grant, reservation or release
    uses the domain; sender remove leaves no identity, claim, address
    key or record, and finishes when re-run after a failure injected at
    each step; app teardown removes every instance sender.
11. **Boundaries (decision 14's guard).** Through the production
    wrappers, every instance door's writes classify to exactly
    `{(account, app)}`; an instance-held domain record write is not
    refused by `ownerUnion`.
12. **Roles.** `svcroutes_test.go` pins `mail` to exactly the §5
    instance doors; `instance`, `operate`, `publish` and `deploy` are
    refused; Admin reaches them; pause and per-instance stay off `mail`.
13. **Wire additivity.** A sender, claim or domain record written before
    this change parses and behaves as today.
14. **CLI and docs.** Parity rows and `cli.md` headings; `docsite` and
    parity tests green.

## 9. Order of work

Each slice is one branch, landed before the next starts (stopping
rules 6 and 7). Nothing in a slice is dormant: each switches on for
keymail's canary when it lands.

1. **An instance sends as its own address (visible first).** Decisions
   1, 2, 3, 4(b), 6, 10, 11, 12, 15, 16, the address and teardown parts
   of 13 (including the app-sender `domains rm` refusal for address
   grants), and the address-key part of 14; per-instance mode;
   `instance create|status|rm` and `addresses add|rm`; the mailer's
   choice, pause read, address rule, keys, tag and wire projection.
   What Paul can see: `carlos email status` with a line and counts per
   instance, and a keymail canary mailbox sending as itself and refused
   as its neighbour.
2. **Owned domains.** Decisions 4(a), 5, 7, 8's owned half, 17 and the
   domain parts of 13 and 14; the domain doors and CLI. Visible: a
   custom domain's records printed, verified, and sent from by one
   instance only.

## 10. Out of scope

- Instance senders for apps on SMTP credentials (approach A).
- Per-instance SES tenants (decision 9's cut; follow-up #1546).
- Inbound mail, and anything keymail does with it.
- #147's addresses under identities CARLOS does not own; decision 4(b)
  is only for domains the app sender holds.
- A console page for instance senders. The CLI and API come first; a
  page is a later UI change with its own UX pass.
- Per-instance uids (submission §11, item 1), which would close §7's
  residual.

## 11. Facts for the tenant follow-up

The cut design (per-instance tenants) needs, before it is written: the
SES quotas on tenants per account and region, and on resource
associations per tenant and per identity (every keymail mailbox's
tenant would be associated with the one `keymail.dev` identity). Both
are read-only reads of Service Quotas, needing no approval.

## 12. Paul's rulings (2026-11-30)

1. **Decision 9's cut: accepted for v1.** Instance senders share the
   account's SES tenant; SES's own reputation pause acts on the account,
   while CARLOS's cap, rate, bounce and complaint pauses act per
   instance. Per-instance tenants are a separate Feature Request,
   **#1546**, after §11's quota read.
2. **Decision 6's refusal: confirmed.** Address grants only on a domain
   held by one app. keymail's `keymail.dev` and titogo's platform domain
   are each held by one app.
3. **Round 3's P1: option (a), refuse up front** (decision 17). Options
   (b), cutting owned domains, and (c), a removal path without the
   policy refresh and a fourth review round, were declined. Slice 2 is
   planned with decision 17.

Related request filed for keymail's use of instances: **#1547**, that an
armed one-shot timer due within the idle window keeps an instance
resident (documented and guaranteed), or an explicit keep-awake signal.

---

## Appendix A — round 1 (Astra, revision 1 `cf3a28e4a`)

| Finding | Family | Answer (revision 2; revision 3 where it changed) |
|---|---|---|
| P1-1 instance ids are not valid SES tag values | sender identity through transport | Decision 11; test 8.6. Resolved in round 2 |
| P1-2 no mailer-version precondition | every enforcement point understands the switch | Decision 2's fail-closed pause; test 8.2. Resolved in round 2 |
| P1-3 classifier and guard reject the new shapes | ownership across authorization boundaries | Decision 14. Round 2 found it partly resolved; revision 3 takes rule 2 (Appendix B) |
| P1-4 address equality | address equivalence | Decision 6. Resolved in round 2 |
| P1-5 removal ignores instance-tenant associations | deletion vs live associations | Revision 3 cuts per-instance tenants (decision 9), so no association is added and removal is today's |
| P2-6 shared legacy domains | ownership migration | Decision 5. Resolved in round 2 |
| P2-7 mailer wire projection | projection parity | §6. Resolved in round 2 |
| P2-8 caller-index reservation | global reservation cleanup | No caller-index entry exists after the cut (no slug, no tenant) |

## Appendix B — round 2 (Astra, revision 2 `6bb283e9a`)

| Finding | Family | Answer (revision 3) |
|---|---|---|
| P1-1 holding the gate does not admit every owner of a shared identity (carries R1 P1-3) | ownership across authorization boundaries, **second round: rule 2** | Refuse up front: address grants only on single-app domains (decision 6), and no tenant associations (decision 9), so (account, app) is complete; stated and guarded (decision 14, test 8.11) |
| P1-2 `Tenants` has no legacy default (carries R1 P1-5) | deletion vs live associations, **second round: rule 2** | Cut: per-instance tenants and `Tenants` are gone (decision 9); removal is today's path (decision 7) |
| P1-3 address cleanup loses retry information | global reservations need recovery, **second round with R1 P2-8: rule 2** | Invariant in one function with a randomized failure-injection guard (decision 15); keys inside the app prefix (decision 6) |
| P1-4 `ListSenders` is not a complete inventory | completeness of enforcement inventories | `InstancesPause` on the app sender for the plan pause; `ListSendersStrict` for switches and teardown; guarded (decision 16) |
| P2-5 slice 1 defers the address guard on `domains rm` | slice dependencies | Moved into slice 1 (§9) |
| P2-6 no tenant migration for existing senders | rollout migration | Moot after the cut |

## Appendix C — round 3 (Astra, revision 3 `456201938`)

| Finding | Family | Answer (revision 4) |
|---|---|---|
| P1-1 `RemoveDomain`'s refresh admission exceeds (account, app) (carries R2 P1-1) | ownership across authorization boundaries, **third round** | No fix written (rule 2). Paul ruled option (a): decision 17 refuses the shared case up front |
| P2-2 tenant selection lost when the instance record is "the sender" | transport preserves enforcement resources | Decision 9: the tenant travels from the app sender in its own decision field; test 8.1 |
| P2-3 the sharing refusal ignores pending reservations | exclusivity through recoverable transitions | Decision 6 reads `Grant.Addresses`, `Reserving` and `Releasing` strictly; test 8.4 and decision 15's scenarios |

**P3 follow-up list:** none raised.
