# A faster create for apps with private storage (#1653, item 1)

**Date:** 2026-12-02 · **Status:** revision 3; Step 0 and A-minimal
approved in round 2 of 3 subject to its two P2s, applied here; B and A2
not approved for implementation ·
**Branch:** `design-async-private-store-1653` from `origin/main`
`b66d2b765` · **Author:** Claude Opus 5.5, for Paul. Nothing here is built.

**Review history (stopping rules apply).**
- Round 1: Astra on revision 1 (`efcd89fb9`), **REJECT** as the basis for
  option A: 5 P1, 4 P2, 1 P3 (`~/.cache/fast-provisioning-2/design-review.md`;
  §6 answers each). Revision 1's option A moved the key reap ahead of the
  health short-circuit, and its option B left five P1s open.
- Revision 2 narrows the design to what is safe and measurable now:
  **Step 0** (measure), **A-minimal** (the read-only name scan made
  concurrent; the write walk untouched), **A2** (a claims backfill that
  removes the scan), and **B deferred** with its open problems listed and
  no design.
- Round 2: Astra on revision 2 (`17cb73869`), **APPROVED** Step 0 and
  A-minimal subject to two P2s (strict-inventory GETs; counts on early
  exits); B and A2 not approved for implementation. Revision 3 applies
  both P2s without reopening the review (§6). Round 2 had no P1, so the
  review stops here (stopping rule 1).

**Builds on (all merged):** `2026-09-22-instance-private-storage-design.md`
("the private-storage spec"; §7 is the store-before-record order, which
this revision keeps), and the name claims of #218 (`internal/objstore/nameclaim.go`).

**Stopping rule 5.** Who asks: Paul, discussion #1653, for `patrix-sites`
hosted sign-up (about 34 s to first page on the flagship, 12.6 s of it in
the create). What a user gets: Step 0 shows where the 12.6 s goes;
A-minimal makes the create faster by however much the scan costs. Neither
has a switch: each is live with the release that carries it.

Line citations are to `b66d2b765`.

## 1. What is known, and what is not

### 1.1 The path

`handleAPIInstanceCreate` (`internal/console/apiinstances.go:1585-2826`)
makes the store before it writes the record (comment at `:2440-2456`;
private-storage spec §7). On a first grant, in order:

| # | Phase | Where | Requests |
|---|---|---|---|
| 1 | Store ceiling | `apiinstances.go:2458-2463` | the app's store listing (pages) |
| 2 | Account lock, held to the end of the handler | `:2512` | none |
| 3 | Preflight: approval, scan rule, seal key | `instanceprivatestore.go:220`, `:413-435` | 1 GET, a registry read |
| 4 | Walk lock; approval again; prefix; store record | `:228-250` | 4 GET |
| 5 | Versioning choice, declare | `:318`, `:324` | 1 GET, 1 PUT |
| 6 | Walk (`GrantInFor`, `walk.go:1077`): record read | `walk.go:243` | 1 GET |
| 7 | Name claims (`claimStoreNames`, `nameclaim.go:243`): colliders, **the scan** (§1.2), claim reads and create-only PUTs | `walk.go:297` | 1 GET per hyphen split; the scan; 6 |
| 8 | Grant block | `walk.go:311` | 1 PUT |
| 9 | CreateUser, PutUserPolicy | `walk.go:336` | 2 IAM |
| 10 | `GrantHealthy` short-circuit (no read on a first grant) | `walk.go:366` | none |
| 11 | CreateBucket; versioning if asked | `walk.go:372`, `:380` | 1-4 S3 |
| 12 | ListAccessKeys (reap), CreateAccessKey | `walk.go:394`, `:397` | 2+ IAM |
| 13 | Seal and deliver (`writeEnv`) | `walk.go:402` | 4 |
| 14 | `Provisioned` | `walk.go:415` | 1 PUT |
| 15 | Record write, serial bump, 201 | `apiinstances.go:2741`, `:2814`, `:2825` | the plain create's |

Nothing in the code records how long each phase takes. Revision 1
estimated that the scan was most of the 12.6 s; that is a hypothesis
until Step 0 measures it (finding 7).

### 1.2 The scan, counted correctly

`storeNamingBucket` (`nameclaim.go:197-237`) runs on every first grant. It
looks for an unclaimed store record anywhere in the deployment naming the
same bucket (#191: an adopt from before claims, shaped like another
account's minted name). Sequentially, it:

- lists `apps/` with a delimiter (`ListDirs`, paginated at 1,000 prefixes
  a page, `release/store.go:1378`);
- for each valid account, lists that account's app prefixes (paginated);
- for each valid app, lists its stores (`StoreEnvironments`; a paginated
  `List`, or `StrictStoreEnvironments` on a claim console);
- for each app, **GETs the app-level store record whether or not it
  exists** (`nameclaim.go:216`, `append([]string{""}, envs...)`), then
  GETs each environment store record.

So, on a console whose store is not claim-enabled, the request count is
about `1 + A + 2P + S` with one page per listing, plus one more request
for every further page (A accounts, P apps, S environment stores), and
P of the GETs are mostly 404s.

On a claim-enabled console the store implements `AppMutationRunner`, so
`StoreEnvironments` is `StrictStoreEnvironments` (`objstore.go:429-463`).
It checks every listed key and GETs every listed record to validate it
(`StrictGetIn`, `:453`); the scan then GETs the same records again
(`nameclaim.go:220`). So the strict count is about `1 + A + 2P + 2S`.
The strict listing also fails, with `ErrStoreInventory`, on a malformed
key (no request) or on a listed record that is absent, and that ends the
scan as any error does.

Every request waits for the one before it. The sequential scan stops at
its first match (`ErrStoreNameTaken`) or first error
(`nameclaim.go:225`), so on those outcomes it makes fewer requests than
the formula. Any error fails the grant (fail closed).

### 1.3 The account lock

The create holds the account lock from `:2512` to the end of the handler,
store walk included. It is there for fleet key replacement, which checks
creates' records under that lock even with plans off, and, with plans on,
for the running-things count and the record write (comment at
`:2509-2511`). So two creates in one account on one console run one after
the other. How long the second waits has not been measured (finding 10).

## 2. Step 0: measure (ships first, on its own)

### 2.1 What it records

One trace per private-storage create, carried on the request's context
(`objstore.WithTrace(ctx, *Trace)`), safe for concurrent use. It records
durations and counts at the walk's own step boundaries, in the console
door and in `claimRawGrantIn`. It does **not** wrap the provisioner or the
store: callers type-assert both (`versionerFor`, `AppMutationRunner`), and
a wrapper would change those answers (`perfs3.go` says why).

- **Ceiling:** duration, list pages.
- **Locks:** wait for the account lock, wait for the walk lock.
- **Preflight and declare:** duration of each read and the PUT.
- **Scan:** total duration; list pages at each level (`apps/`, accounts,
  store listings); the scan's own GETs attempted, found, absent; on a
  strict store, the validation GETs `StrictStoreEnvironments` makes
  (attempted, found, absent) and its validation failures (malformed key,
  listed record absent); the counts A, P, S; the outcome (no match,
  match, error).
- **Claims:** colliders' GETs, claim GETs and PUTs.
- **Backend:** each call by name and duration: CreateUser, PutUserPolicy,
  CreateBucket, lifecycle read and write, PutBucketVersioning,
  ListAccessKeys (pages), CreateAccessKey. The IAM client gets an `iam`
  span through the same `perf.TimeDoer` the S3 clients use, so the
  existing speed table counts IAM too.
- **Deliver, `Provisioned`, record write, serial bump:** duration each.
- **Outcome:** ok, or the error class (never the error text, which can
  carry ARNs and request ids).

At the end, success or failure, the console logs one line:
`console: instance store timing <acct>/<app>/<env>: total=… lockwait=… ceiling=… preflight=… scan=…(pages a/b/c, gets n/found/absent) claims=… createuser=… putpolicy=… bucket=… versioning=… reap=… mint=… deliver=… record=… outcome=ok`.
It names no bucket, ARN or key id. The same phases are added to the
request's perf sample as named spans, so the over-budget warning the
console already logs (`perf/perf.go:314`, with `spans_ms` and `calls`)
carries them.

### 2.2 How to read it on the flagship

1. **Before any code:** the flagship console has probably already logged
   an over-budget warning for #1653's create (2026-12-01 about 23:24:28Z,
   `POST` on the instances route; one warning per route per minute). Its
   `calls.s3` and `spans_ms.s3` give the S3 request count and total S3
   time for that create. A count in the hundreds supports the scan
   hypothesis; it does not split the time.
2. **After Step 0 ships:** one throwaway `patrix-sites` create, as #1653's
   `relcheck` was, then its timing line read from the console's log by
   host. The create makes a real IAM user and bucket in the production
   account, so it needs Paul's scoped approval (AGENTS.md, production
   infrastructure), with its cleanup: `carlos instances delete` and
   `carlos store destroy --environment <label>` (§7, question 1).
3. If the flagship console's log can be read only through an SSM
   session, that is a gap under the "operate via API and CLI" rule; §7,
   question 3 asks whether Step 0 should also keep the last few timings
   on an operator page.

Census: `internal/objstore` is in the root binary (`go list -deps .`), so
Step 0 needs a census card. It adds no read and changes no decision; it
only counts and times.

## 3. A-minimal: the name scan, concurrent

**Only `storeNamingBucket` changes.** `GrantInFor` and everything it calls
(the grant block, IAM user and policy, the health short-circuit, bucket,
versioning, reap, mint, delivery) stays exactly as it is, in the same
order, sequential. That is what finding 1 requires: no destructive call
moves, and a healthy re-grant still returns at `walk.go:366` before any
reap.

The scan becomes a bounded walk of the same tree:

- **The same requests, on a complete scan.** Each listing page,
  validation GET, app-level GET and environment GET is a request the
  sequential scan makes. On a scan that finds no match and meets no error
  over a tree that does not change while it runs, no request is added or
  skipped, so Step 0's counts are identical and only the wall time
  changes. On a match or an error they can differ: the sequential scan
  stops at the first one (`nameclaim.go:225`), while concurrent work may
  already have issued requests past that point, or not yet issued ones
  the sequential order would have made first. The number and order of
  requests may change then; the verdict may not (below).
- **Concurrent by level.** Accounts are listed in parallel once `apps/`
  is listed; each app's store listing and its record GETs start as soon as
  its account's listing returns. A listing's later pages follow its
  earlier ones (S3 continuation tokens are sequential).
- **Bounded globally.** One console-wide semaphore (32 in flight) is
  shared by every scan, so ten creates at once still put at most 32 scan
  requests in flight, not 320.
- **Fail closed.** The first error cancels the rest, waits for every
  goroutine, and returns that error; the grant fails as it does today. A
  scan never answers "not taken" unless every listing and every GET
  succeeded.
- **Same verdict, never a false "not taken".** Any record naming the
  bucket refuses with `ErrStoreNameTaken`, whichever goroutine finds it.
  An error refuses too (with a match and an error both found, either
  refusal will do: both fail the grant). "Not taken" is answered only
  after every listing page and every GET has succeeded and none matched.

**What it saves.** With R requests at latency L, the scan takes about
`R × L` today, and about `max(D × L, R × L / 32)` after, where D is the
longest chain of dependent requests (about four levels plus any extra
pages). Step 0 supplies R, L and the scan's share of the 12.6 s. Only
then can the saving be stated as a number. For illustration only: if
Step 0 showed 700 requests at 15 ms (10.5 s), the scan would drop to
about 0.35 s. If Step 0 shows the scan is small, A-minimal is not worth
building, and this section says so in its next revision.

Census: a reordering of existing reads in root-binary code; a card, and
the reviewer decides.

## 4. A2: skip the scan with a claims backfill

The scan exists only because stores granted before #218 hold no name
claims. A one-time pass would claim every granted store's bucket and IAM
user. It writes `objstore/name-claims/complete.json` only when it
finishes with no conflict, and reports any conflict instead. With the
marker present, a first grant skips the scan, because every grant since
#218 takes its claims before any backend call, so the create-only claim
PUT is again the whole uniqueness check. That removes the O(deployment)
cost altogether, A-minimal's bounded version included. The pass writes a
record per store in a production bucket once, so it waits for Paul
(§7, question 2). It needs its own design before it is built: how it
proves completeness, and what a conflict blocks.

## 5. B is deferred

Writing the record first and making the store in the background
(revision 1's option B) is not designed here. Round 1 showed it needs
answers to six problems first. Each is a finding, and each is open:

1. **A commit protocol** for the record and its pending index, so that a
   crash at any write boundary (index, record, serial bump, the sibling
   re-check's rollback) leaves work the sweep finds (finding 2).
2. **A release bound to this store's delivered bundle and generation**,
   region and endpoint included, rendered without racing config sync
   (`host/agent.go:2014`), verified in the installed file before an
   ownership-checked release (finding 3).
3. **One lock order** across every door: the store provision door takes
   the account lock, then the walk lock (`console/apistore_provision.go:37-40`),
   while keeping the seal-key-to-delivery protection (finding 4).
4. **A durable, store-scoped lease** that every operation able to reap or
   mint for a store honours (create, store doors, credential rotation,
   delete and re-create, other instances naming the environment), with
   stated clock-skew and in-flight-call fencing (finding 5).
5. **Ceiling admission across consoles** (today the ceiling is checked
   at `apiinstances.go:2459`, before the account lock at `:2512`), and a
   **rollout barrier** that verifies every console writer and every box
   before the switch (finding 8).
6. **The hold path itself**: today's held mint calls ConfigGate
   (`provision/reconcile.go:2849`); install and config sync under a hold;
   hold ownership against moves; release under the host lock; retry
   scheduling and durable attempts; and an observable readiness check for
   a new key rather than a fixed delay (finding 9).

B is reconsidered only after A-minimal's numbers are in, if #1653's 5-8 s
target still needs the store's time hidden.

## 6. Round 1 findings

Each finding names the invariant it is against (stopping rule 2).

| # | Sev | Finding (invariant) | Disposition |
|---|---|---|---|
| 1 | P1 | Option A's lanes reap before the health short-circuit and can delete a live key (a delivered key is never reaped) | **Fixed.** The lanes are cut. The write walk is unchanged (§3), and a guard test pins that a healthy re-grant never reaps or mints (§8). |
| 2 | P1 | B's index and record have no commit protocol (pending work is never lost) | **Deferred with B**, §5 item 1. |
| 3 | P1 | B's release checks names, not this store's bundle (a ready route runs with this store's credentials) | **Deferred with B**, §5 item 2. |
| 4 | P1 | B reverses the account-then-walk lock order (one lock order) | **Deferred with B**, §5 item 3. Confirmed at `apistore_provision.go:37-40`. |
| 5 | P1 | B's lease is per record, not per store (one walk per store) | **Deferred with B**, §5 item 4. |
| 6 | P2 | The scan's request model undercounts (measurement) | **Fixed**, §1.2: app-level GETs for every app, paginated listings. A-minimal keeps every request and fails closed (§3). |
| 7 | P2 | The 9-10 s attribution and 2-4 s prediction are unmeasured (measurement) | **Fixed.** Step 0 comes first, and no saving is claimed until it has measured (§2, §3). |
| 8 | P2 | B's ceiling and rollout barriers (admission) | **Deferred with B**, §5 item 5. |
| 9 | P2 | B's hold path calls ConfigGate; a fixed IAM delay proves nothing (a ready route runs with working credentials) | **Deferred with B**, §5 item 6. Confirmed at `reconcile.go:2849`. |
| 10 | P3 | The account lock's description is incomplete (documentation) | **Fixed**, §1.3: fleet key replacement named; "about 25 s" removed. |

None is disputed.

**Round 2** (Astra on `17cb73869`): Step 0 and A-minimal **approved**,
subject to two P2s, both fixed in revision 3; B and A2 not approved for
implementation. P2 (measurement): the model omitted
`StrictStoreEnvironments`' validation GETs (`objstore.go:453`) before the
scan's own (`nameclaim.go:220`): **fixed**, §1.2, with Step 0 counting
both and the validation failures (§2.1). P2 (fail closed): "no request is
added or skipped" cannot hold when a match or error ends the scan early
(`nameclaim.go:225`): **fixed**, §3 now limits identical counts to a
stable, complete, no-match scan and keeps only the verdict invariant on
early exits, with tests for a concurrent match and a concurrent error
(§8).

## 7. Questions for Paul

1. Step 0's measuring create on the flagship makes one IAM user and one
   bucket in the production account, then deletes the instance and
   destroys the store. Approve that scope?
2. A2's backfill: write one name claim per existing store in the
   production bucket, once, after its own design? Go or no go?
3. Step 0's timings: log only, or also the last few on an operator page
   (which then needs the UX pass)?
4. After A-minimal's numbers: is the create then fast enough, or should
   B be designed against §5?

## 8. Test plan

**Step 0.**
- With a trace on the context, a private create's line names every
  phase. The scan's page and GET counts equal the requests the S3 fake
  saw under those prefixes (`perflatency_test.go`'s counter).
- A failed walk logs its line too, with an error class and no ARN,
  bucket name or key id.
- With no trace, nothing changes: the existing grant and name-claim
  tests stay green unmodified.

**A-minimal.**
- The same verdict as the sequential scan over fixtures with a match in
  another account, a #191-shaped adopt, a match on an app-level store, a
  match on a later page (over 1,000 keys in the S3 fake), and no match.
- Fail closed: an error injected at each level (`apps/` listing, an
  account listing, a store listing, an app-level GET, an environment GET)
  returns that error, never "not taken".
- The global bound: a probe store counts requests in flight across
  several concurrent scans and never sees more than 32.
- Every goroutine has returned when the scan returns, on success, match
  and error.
- A concurrent match: a match found while other goroutines are mid-
  request refuses with `ErrStoreNameTaken`, cancels and waits for the
  rest, and never answers "not taken"; likewise a match and an error
  found together. A concurrent error: an error while other goroutines are
  mid-request (including a strict validation failure, a malformed key or
  an absent listed record) returns an error, never "not taken". Each runs
  many times under `-race` with randomized fake latency.
- Strict stores: on a claim-enabled fixture the scan's validation and
  record GETs are both counted, and the count matches `1 + A + 2P + 2S`
  on a one-page tree.
- `TestPerfWriteRoutesMeetTheBudget` gains a private create on a stable
  tree with no match: its request count is identical before and after
  A-minimal, and its median drops.
- A guard for the untouched walk (finding 1): a healthy re-grant through
  `GrantInFor` makes no `ReapKeys` and no `MintKey` call (MemProvisioner
  records calls), and the delivered key still works.
