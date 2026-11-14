# Review brief: G6 pool path branch and its census card, round 1 of 3

Repo carlos/platform, branch `g6-pool`, commit named in the reviewer's prompt.
Under review: the diff `ab4d773b5bea4ed13aa823adb17af42d8961a1e7..<tip>` (the branch against main after main was
merged in), plus the census card `docs/superpowers/notes/census-proposal-g6-pool.md` and its overlay.
Authorities: `docs/superpowers/specs/2026-11-11-g6-pool-path-design.md` (rev 3), the plan
`docs/superpowers/plans/2026-11-12-g6-pool-path.md` (rev 3), `docs/superpowers/specs/2026-11-11-g6-us-capacity-design.md`
§3 (swap concurrency 1), RHA §23 (B10), and AGENTS.md (census, stopping rules, console security gate order).

You are an independent reviewer. Read the spec and plan, then the diff and the code it touches (internal/console,
cmd/console, the root package CLI), and check every claim against that code.

## Fixed: do not re-argue

- Paul's rulings 2026-11-12: `CONSOLE_HA_POOL_ACCOUNTS` env list, unset or empty = nobody; fresh create in pool `ha`
  on flagship US, no migration; the checkbox text names the 15-minute bound.
- The gate keys on the POOL NAME: a pool is restricted if any region's `ha_pools` names it, whatever
  `CONSOLE_HA_REGIONS` says; a broken config fails closed (plan round 1 fix).
- Copy: every user-facing string is a COPY-PENDING placeholder until Paul approves it (Tasks 8 and 9, not done).
- Controller rulings and deferred minors: lines starting "Ruling" and "Task <N>: minor" in the ledger the prompt names.

## What to check

1. **Pool admission (security).** No path lets an account not on the list create, place, move or enable a record into
   a restricted pool: instance create (every arm: plain, --from, import, restore, host-claim, lifetime), standalone
   sidecar create, the enable door, app create with `ha`, and any door the plan said cannot reach a restricted pool
   (domain-attach first route, demo claims, demo publish, moves, seeded instances, carlos run). Refusals before any
   bucket/DB write or data-bucket LIST; non-members keep the identical 404; console security gate order
   (session -> CSRF -> owner -> requireFreshAuth last) unchanged.
2. **Binding (G6-2.5).** A born-HA app's row region, manifest Pool and Regions cannot diverge: create (region binding
   race fixed with `beforeClaimRegion`), enable (first create only, incarnation pinned), both region doors and the
   store's conditional update, the place door (three layers) and the placement backfill (guarded write), swap
   concurrency at both doors. Trash and recreate never inherits `ha_pool`.
3. **Person-only.** A Publish service credential cannot create an HA app; plain creates unchanged.
4. **Legacy unchanged.** Apps without `ha_pool` (the flagship canaries are store-mode manifests with pool `ha` and
   account `bab`) behave as before at every door; accounts not on the list see no UI change.
5. **Web UI.** Server re-checks every form field (`ha`, `ha_region`, region); templates render placeholders only;
   styleguide classes only.
6. **Census (AGENTS.md "The census: the reviewer decides").** Verdict for every unit and envelope on the card, citing
   lines read. Reject if root can open, run, query or follow anything new from a tenant-, app- or agent-writable input,
   or a check root relies on is weakened. The card re-pins only the root package envelope `.` (apps.go, apimode.go:
   the CLI's `--ha`).
7. **Tests prove the change**: every refusal test would fail if its gate were missing or after a write; race tests are
   deterministic; positive controls repeat the same request.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The census, and review of any newly changed security,
  root, termination or production-storage behaviour, still check the fix; see AGENTS.md, "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives file:line, the problem, the evidence (verified), the failure scenario, a
concrete fix and the invariant or trust boundary it breaks (its fault family). Then the census verdict table. Triage
the deferred minors (must any be fixed before merge?). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn subagents of your own. Do not run the full test suites.
