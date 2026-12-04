# Review brief: S3 polling part 5 (Tier 1 LIST/PUT) spec, round 2 of 3

Repo carlos/platform, branch `s3-polling-5`, commit 44ed01f2cec4194e9a07e21aaeba46bb326d3b6e.
Under review: `docs/superpowers/specs/2026-11-28-s3-polling-5-tier1-design.md` (rev 3).
Authorities (merged on main): `docs/superpowers/specs/2026-10-21-s3-change-index-design.md`,
`docs/superpowers/specs/2026-11-27-s3-polling-3-design.md` (merged e210550),
and the code on this branch (which is main at e210550 plus the spec).
Part 2 (`2026-10-25-s3-polling-2-design.md`, branch `s3-polling-336-2`) never
merged; the spec borrows two of its accepted rules and restates them in full, so
review the restated text, not the branch.

You are an independent reviewer. Read the document, then the code it names,
and check every claim against that code.

## Fixed: do not re-argue

- Paul's budget ruling R5 (part 2): an idle app should cost pennies a month.
- Caches may only nominate; destructive or authority-changing steps need a live
  read (spec A1). Report mechanisms that fail to honour it.
- The 30-minute backstop as the bound on a lost change-index bump.
- Out of scope: part 4 (slot GETs), the §1.4 rows beyond measuring them.

## What to check

1. §3.3 domains app index: is the fence sound? Can any path (lost bump,
   data-prefix-only app, empty scope, refresh failure, lease movement, a stale
   watch, an account that materialises later) make `domains.Reconcile` remove
   a route, retire a canary host, purge, or stamp an account wrongly, or mint
   something it should not, where today's flat walk would not? Check every use
   of the listing's keys in internal/domains/reconcile.go, not only the three
   the spec names.
2. §3.3 cost: does the per-app refresh plus the backstop build really cost what
   §3.3 says, given how `control/changes.json` and `ChangeWatch` behave
   (internal/release/changeindex.go, changewatch.go)?
3. §3.1 expiry pass: is the evidence probe equivalent to `bucketEvidence` over
   the full listing for every bucket, and are per-row existence GETs
   equivalent to the listing for `settleSweep`? Anything else in the expiry
   pass that used the listing?
4. §3.2 overlay cache: can a cached host set ever deliver a wrong config
   (internal/appconfig/instances.go, sync.go, syncexec.go)? Is `ReadGate`
   (changewatch.go) used correctly (capture before read, failure handling)?
5. §3.4 trash sweep from the console view: does every app with a valid trash
   marker appear in a Complete snapshot (internal/provision/recordview.go,
   recordview_store.go, internal/console/recordview.go), and is the purge
   still guarded by a live read?
6. §3.5 log prune skip rule against internal/host/logretention.go and
   logship.go/errship.go: can it miss a drop the current code makes?
7. §3.7 meter changes against internal/s3meter/meter.go and the lease's
   Litestream client: workable as described?
8. The request budgets and §7 numbers: wrong by more than ~2x anywhere?

## Round 2

Earlier rounds: round 1, `docs/superpowers/specs/CODEX-FINDINGS-S3-POLLING-5-R1.md`
(3 P1, 2 P2). First give one line per P1 and P2 from round 1: resolved,
partly, or not. Carry every unresolved or partly resolved finding forward
at its current severity, then add new findings. The verdict covers
everything outstanding.

Rev 3's central rule (A1, §3.2, §3.3): a cached listing certifies only
"nothing to do"; domains runs its apps-dependent steps as a plan over the
index and redoes any pass whose plan holds a mutation from a fresh flat
listing; SyncExec re-lists an app's overlays live before any write or
restart. Check that rule is sufficient and that the plan mode is
buildable against internal/domains/reconcile.go. This is round 2 of 3: a
P1 in round 3 ends the review and goes to Paul.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section, the problem, the evidence
(file:line, verified), the failure scenario, a concrete fix and the invariant
or trust boundary it breaks (its fault family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
