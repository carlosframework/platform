# Review brief: the implementation plans for region labels (round 1)

You are an independent second reader of two implementation plans for the
CARLOS platform (this repository). Nothing is built yet. Your job is to find
what would stop a fresh implementer, working task by task, from building
what the spec says, and what the plans would ship broken.

**Plans**, at the commit named in your prompt:

- `docs/superpowers/plans/2026-10-25-region-labels-1-console.md`: the pure
  helper (`internal/regionlabel`), the console's region name map, every
  console page and every console API label field (11 tasks);
- `docs/superpowers/plans/2026-10-25-region-labels-2-cli.md`: every `carlos`
  surface printing what the console sends (8 tasks). Needs plan 1.

**Spec:** `docs/superpowers/specs/2026-10-25-region-labels-design.md`, rev 4,
which you accepted in round 4 (`CODEX-FINDINGS-REGION-LABELS-R4.md`). Read
`AGENTS.md`, then the spec, then plan 1, then plan 2.

**Baseline:** the plans build on `console-remote-instances`
(`origin/console-remote-instances`, tip `18b5884b`), still in review, not on
`main`. Its design note is `docs/superpowers/notes/console-remote-instances.md`
on that branch. `pageRecords`, `remoteSource`, `addRemoteRows`, the
`twoBoxes` fixture (`internal/console/remoteinstances_test.go`) and
`TestRemoteInstanceRequestBudget` exist only there. Every line number in the
plans is at `18b5884b`. Check code citations against that tip, and against
`origin/main` where a plan says `main`.

## Fixed: do not re-argue

- **The spec's design, rev 4,** including §4's wire shapes and §5's surface
  list. Report a plan that fails to build what the spec says, or builds
  something it rules out.
- **Paul's ruling (Q1, 2026-10-25):** the label reads "London (uk)".
- **The request budget:** no new per-box polling; labels add no store read
  to a page view or an API call; the name map reads `control/edges/` at most
  every 10 minutes on a change-index generation change, else on the
  30-minute backstop (±10%).
- **The repository's rules** each plan carries as Global Constraints:
  production-wired tests, targeted local runs with CI as the full gate,
  cross-compiles, the census as an approval (`make census-card`,
  `make census-propose`, a cross-model reviewer), copy through a Luna pass,
  no em dashes, no tenant names, `t.Parallel` rules, test weights, an
  amadan task per plan task.

## What to check

1. **Spec coverage.** Every §4 door, every §5 surface (1 to 11 and 31 in
   plan 1; 15 to 30 in plan 2; 12, 13, 14, 6 and 32 unchanged), every §6
   copy row and every §10 test lands in a task whose steps would build it.
   Name any that does not.
2. **Would it compile and pass against the baseline.** Every function,
   field, type, file, helper and line a step names exists at `18b5884b` with
   the signature the step uses (for example `Store.CreateAppInRegion`,
   `Store.SetAppPlacement`, `registry.Registry.CreateFleet`, `signInAs`,
   `postForm`, `rawReq`, `getJSON`, `instancesURL`, `sidecarsURL`,
   `newDBFFixture`, `putShopRecord`, `fakeOfflineConsole`, `offView`,
   `inFlight`, `e2eDeviceLogin`, `captureStdout`). Every new top-level
   identifier was checked with `git grep` against `origin/main` and
   `origin/console-remote-instances` for a same-package declaration; report
   any collision that check missed. Report a test whose fixture cannot reach
   the state it asserts (a create the placement gate would refuse, an
   allow-list that excludes the region, a page whose read the test assumes
   is absent).
3. **Tests that would pass on the defect.** For each Review Focus line and
   each §10 test, would the named test fail if the behaviour were wrong? In
   particular: `TestRegionNamesRequestBudget`'s bounds, the "same store
   calls with labels as without" tests, the zero-store-call `/list` test,
   `TestEveryMoveStateHasAPhrase`'s parse of the two const blocks, and the
   CLI's "older console, today's bytes" tests.
4. **The request budget in code.** Does any step add a store read to a page
   view, an API call or the `/list` door? Does the name map ever poll the
   change index itself, or read edges more often than the schedule? Does
   anything new call `appDefault`?
5. **Tenant boundary.** RC-15's "also in" counts, `/list`'s per-app facts,
   the legacy route fallback (`fleetFromRoutes`, raw account compare as
   `appPlacement` does), and the platform fleet page's app labels (names are
   unique per account only). Can one account's region or fleet reach another
   account's view?
6. **Older consoles and older CLIs.** A new CLI against a console without
   the fields prints today's bytes; an old CLI ignores the new fields. Name
   any surface that would print an empty cell, "()" or a changed line.
7. **Codes in printed commands.** No label reaches a command the operator
   might paste (`--to`, `--region`).
8. **The repository's existing gates.** Will the plans' steps leave
   `approved_copy_test.go` (the nearest-region record),
   `approved_db_forward_copy_test.go`, `approved_moves_copy_test.go` and its
   scan tests, `TestPlan14RootReadCensus`, `internal/docsite` and
   `TestRemoteInstanceRequestBudget` green, and is each update to a copy
   record or a pinned inventory in the plans?
9. **The plans' "Interpretations" sections** (11 in plan 1, 8 in plan 2).
   For each, say whether it holds against the spec, or what the spec
   requires instead. Plan 2's item 3 asks a question outright: should RC-8
   drop "Use --region to choose another." on a switch-off console, where
   `--region` is ignored?

## Report

- **Findings:** P0 (would not build, or ships a defect a person meets),
  P1 (a spec requirement missing or wrong), P2 (a test that would not catch
  its defect, a gate left red, an unclear step an implementer would get
  wrong). Number them from 1. Each: severity, plan and task, a citation
  (`file:line` in the plan, and in the code at the baseline), and the
  breaking case. No P3s.
- **Interpretations:** one line each, `plan N item M: holds` or what the
  spec requires.
- End with one line: READY, READY WITH CHANGES, or NOT READY.

Write `docs/superpowers/specs/CODEX-FINDINGS-REGION-LABELS-PLANS.md`. If your
sandbox cannot write it, print it in full as your final answer. This is a
source review: you may run `go build ./...` or a targeted `go test -run` in
a scratch checkout if your sandbox allows, never `make test`, and change no
file in the repository.
