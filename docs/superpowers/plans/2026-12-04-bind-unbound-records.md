# Plan: bind unbound promotion records in bulk (#1684, option B)

Spec: `docs/superpowers/specs/2026-12-04-bind-unbound-records-design.md`.
Branch `h3m2-unbound-accept`, pushed to amadan as `h3m2-bulk-bind`. One
slice, one merge; ships in v0.46.0 tonight (Paul's GO on option B,
2026-12-04).

## Task 1: release package (census scope)

Files: `internal/release/promotion.go`, new
`internal/release/bindrecords.go`, test `bindrecords_test.go`.

- `verifyRecord(pub, raw, acct, app, version, acceptUnbound) (*PromotionRecord, *GrantUnboundError, error)`
  is ReadPromotionRecord's verification body. ReadPromotionRecord calls it
  with `false`; its behaviour and errors are unchanged.
- `type RecordBindLine struct { Version, RecordDigest, Grant string; GrantMintedAt time.Time; Channel string; At time.Time; ManifestDigest, Skip, Detail string }`.
  `Skip` is "" for a line to bind, else a reason code: `refused`,
  `no-build`, `digest-mismatch`, `invalid-manifest`, `unread`.
  `RecordDigest` is the sha256 of the record bytes the plan read.
- `PlanRecordBinds(ctx, s, pub, acct, app, after string, limit int) (lines []RecordBindLine, next string, err error)`:
  sorted keys after `after`, at most `limit` processed; bound, root-signed
  and absent records produce no line. `next` is "" when done.
- `(sg Signer) BindRecord(ctx, s, acct, app, version, recordDigest string) (already bool, err error)`:
  root signer only; reads the raw record and its etag; strict read OK
  means `already`; otherwise the bytes must hash to `recordDigest` (the
  plan line's, so the console's credential check and the signature apply
  to the same record: Astra round 1, P1-1), `verifyRecord(..., true)` must
  give a `GrantUnboundError`, and the manifest must hash to the record's
  digest; writes `{payload: same, sig: root}` with `ifMatch` = the read
  etag.

Tests first: plan lists unbound with grant/channel, skips bound/root, marks
no-build, digest-mismatch and other refusals, pages; bind makes the strict
read pass with the identical payload and no grant; bind refuses a scoped
signer, a grant-name mismatch, a digest mismatch, a gone build, a rung the
grant doesn't cover; bind is `already` on a bound record; bind fails, and
writes nothing, when the record changed after the read (conditional put).

## Task 2: console (out of census scope)

Files: `internal/console/apibindrecords.go`, `routedecls.go`,
`svcprincipal.go` (store method), tests.

- `Store.DeployCredentialLiveAt(accountID int64, app, name string, at time.Time) (bool, error)`:
  a `cli_tokens` row, kind service, role deploy, this account, `app` = ""
  or this app, `name` = name, `created_at <= at`, and `revoked_at = 0 OR
  revoked_at >= at`.
- `GET|POST /api/cli/apps/{account}/{app}/releases/unbound`, `Allow:
  svcrole.Set{}` (person-only), `apiSystemRoller` then `apiAccountApp`, as
  `handleAPIAuthorize`. Query `after`, `limit` (default 200, max 500).
  POST body `{"grants": [...]}`, one write-budget draw. Each line gets
  `result`: `bind`/`bound`/`already` or `skip` with a reason, which adds
  `not-requested` and `not-deploy-credential` to Task 1's codes. A POST
  writes one activity line when it binds anything. Context 2 min.

Tests: non-operator 404; service credential refused; GET lists; POST binds
only lines whose grant passes the credential check; another account's
same-named credential, a credential created after the mint or revoked
before it, and a non-deploy role are all skipped; idempotent re-POST says
`already`; the `grants` filter; paging.

## Task 3: CLI (census scope: root package)

Files: `releases_authorize.go`, a session method beside `authorizeSign`,
`internal/updatewords/words_authorize.go`, test.

`--all` with optional `--app` (else every app `GET /api/cli/apps` lists
for the account), repeatable `--grant`, and `--yes`. Without `--yes` it
pages GET and prints the lines and totals. With `--yes` it pages POST
until `next` is empty, then prints totals. Exits 1 if any line was
skipped for a reason other than `not-requested`. Direct-store mode
refuses.

## Task 4: census, reviews, CI, merge

`make census-card`, CLAIMS, `make census-propose NAME=h3m2-bulk-bind`.
Astra: the census verdict plus one whole-branch review (Tasks 1 and 3
touch a root-signing path). Fable 5.2: whole-branch review in parallel.
Stopping rules apply. Then green amadan CI and a squash merge.

## Task 5: release v0.46.0 and the Tito runbook

v0.45.0 published first (4ce87ee). Then cut v0.46.0 from main HEAD,
with the passkey gate if it merged by 19:00Z. The Tito runbook goes with
the release handoff to carlos-infrastructure.
