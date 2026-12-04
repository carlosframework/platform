# Bind unbound promotion records in bulk (hunt H3-M2, #1684)

Status: design, 2026-12-04. Branch `h3m2-unbound-accept` (pushed as
`h3m2-bulk-bind`). Discussion carlos/platform #1684.

## Problem

Consoles before v0.44.2 signed every deploy-credential promote under a
`deploy.<credential>` key grant that names no account. v0.44.2+ consoles
and boxes refuse what such a grant signed (`ErrGrantUnbound`,
`docs/superpowers/notes/2026-11-30-scoped-key-account-rollout.md`).

Tito production (console v0.44.1, boxes v0.43.11) holds 1,458 promotion
records and 2 edge heads signed that way, all under the account's own
deploy credentials (`deploy.ci`, `deploy.classic-ci`, `deploy.pro-ci`).
The heads are repaired by a member same-version promote, which v0.44.2+
re-signs bound without a retry (`release.go`, the `unboundGrant` repeat
branch). The records have no bulk repair:

- `carlos releases authorize` is one POST per version, operator-only, on
  the per-person write budget;
- it writes `Authorized: true`, a record that makes the build installable
  on every channel. That is wider than the edge promotion it replaces;
- it shows no grant, so the operator's check ("is this grant plainly the
  account's own deploy credential?") is a separate manual step per line.

## What this adds

A bulk, idempotent, dry-run-first repair that runs through the console
with the root key the console already holds:

```
carlos releases authorize --all [--app <app>] [--grant deploy.<name> ...] [--yes]
```

Without `--app` it covers every app of the account the console lists.
Without `--yes` it is a dry run: it prints each line it would bind or
skip, with the grant, its mint time and the reason, and counts.

It **binds** a record: re-signs the record's own signed payload, byte for
byte, with the root key, and drops the grant. Channel, time, actor and
manifest digest stay as they were, so the record means exactly what it
meant before, now bound. It never writes an authorization.

### Which records it binds

A record is bound only when every one of these holds:

1. It reads under the strict verifier except for the account binding: the
   root signed the grant, the grant's key signed the payload, the payload
   names this account, app and version, the grant covers the record's
   channel at the record's time (`allowsRung`). The only failure set aside
   is `GrantUnboundError`.
2. The build is still there and its canonical manifest hashes to the
   record's digest. (A record for other bytes or a gone build is listed,
   never signed.)
3. The operator named the grant (`--grant deploy.ci`, repeatable) in the
   POST. `--yes` without `--grant` is refused: the operator decides what
   is bound, after reading the dry run, and the console's checks only
   narrow it (Paul's ruling A, 2026-12-04, after whole-branch review
   round 2). The dry run shows each line's grant, mint time, and whether
   the audit row in 4 matched.
4. The grant is the console's own deploy grant, shown by evidence only
   the console holds (whole-branch review round 1: Astra P1-1, Fable
   P2-1). A name and a mint date alone prove nothing: an operator may have
   minted a builder key called `deploy.ci` for any account. So:
   - the console holds, for this account, a deploy credential `<name>`
     (role `deploy`, bound to this app or account-wide) that was live
     when the grant was minted: `created_at <= minted_at`, and not revoked
     before `minted_at`. Revoked credentials count, since their rows are
     kept as tombstones. Otherwise: `not-deploy-credential`;
   - the grant lives exactly `deployGrantTTL` (5 minutes), the lifetime
     every console deploy grant has had. Otherwise: `not-console-grant`;
   - the console's own audit table has the row its CLI promote door
     writes after that promote: action `promote`, this account and app,
     target the record's channel, detail `promoted <version> to <channel>
     (cli)`, under the actor the door writes for that credential,
     `service:<sqid>/<name>` (a person's own promote is audited under
     their address and never matches), recorded between
     the grant's mint and a minute past its end. The audit table is in the
     console's database, which bucket write doesn't reach, so a planted
     record has no such row. Rows are best-effort, so a genuine record
     without one is left for the operator. Otherwise: `no-console-record`.

   These checks filter; they don't prove the exact record. The audit row
   names the version, channel, credential and time, not the record's
   bytes. A version name can be pruned and reshipped, so rule 2 (the
   build still hashes to the record's digest) is what ties the record to
   the bytes it names. The final attribution is the operator's, by naming
   the grant after the dry run (rule 3). A builder key minted with a
   console grant's name and lifetime, inside the window of a genuine
   promote of the same version and channel, would pass the filter; its
   record would then say the same thing about the same build.
   Per-customer platform credentials (audited as `platform:<p>/<name>`)
   are not service rows, so their records are always listed, never
   bound.
5. The record is exactly the bytes the plan read (the plan line's
   `RecordDigest`, a sha256 of the object), so the credential check in 4
   and the root signature apply to the same record. The write is also
   conditional on the bind's own read (its etag).
6. The signed payload is exactly the record's canonical encoding
   (`json.MarshalIndent` of `PromotionRecord`, as every record writer has
   produced since records began). The root signs the payload's bytes and
   every signed document shares one wrapper, so a payload with extra or
   repeated fields could carry a second document's meaning under the root
   signature. One that re-encodes to itself can only be this record.

Every other line (another refusal, a gone build, a digest mismatch, an
invalid manifest, a non-canonical payload, a grant that fails 3 or 4, a
store error) is listed with its reason and
left alone. The existing `carlos channels digests` scan stays the gate.

### Why this is safe to hand the console

- Operator-only and person-only, like `releases authorize` (R19, R20):
  `apiSystemRoller`, then account membership, and no service credential
  may call it.
- Rule 4 narrows the note's "Before you re-sign anything" check with
  evidence only the console holds: the credential was this account's and
  live at the mint, the grant has a console deploy grant's lifetime, and
  the console's own audit trail records a matching promote. It filters;
  the operator decides by naming the grants (rule 3). Lines that fail it
  stay for the operator's manual check and the single-version
  `releases authorize`.
- The bound record says nothing the unbound one did not: same payload,
  same channel. The only change is that a v0.44.2+ reader accepts it.
- Idempotent: a bound record reads strictly and is reported "already".

### Paging

Each request handles at most `limit` records (default 200, max 500; the
CLI asks for 25), starting after a version cursor, and returns the next
cursor. The CLI loops until the cursor is empty. A POST is one
write-budget draw (30 a minute); the CLI waits out a refused page and
asks for it again. A page's work stops at 25 seconds, inside the CLI's
30-second client, and answers its unreached lines as "error".

## Surfaces

- `internal/release`: `verifyRecord` (ReadPromotionRecord's body with
  `acceptUnbound`, ReadPromotionRecord unchanged), `PlanRecordBinds`,
  `Signer.BindRecord`.
- Console: `GET|POST /api/cli/apps/{account}/{app}/releases/unbound`;
  `Store.DeployCredentialLiveAt`; one activity line per POST that binds
  anything.
- CLI: the `--all` mode of `releases authorize` (Paul named it, #1684 option B; its help says it binds only unbound deploy-credential records), console mode only. In
  direct-store mode it refuses and points at the console or at the
  single-version authorize.

## Not in scope

- Heads: a member same-version promote re-signs them (exists since
  v0.44.2).
- Relaxing any refusal: boxes and consoles keep refusing unbound grants.
  This is option B in #1684. The two-release split stays undone.
- `verifyPredecessor`'s acceptance (Fable P3 in the note) is untouched.
