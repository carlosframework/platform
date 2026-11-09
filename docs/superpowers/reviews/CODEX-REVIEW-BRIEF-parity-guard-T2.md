# Review brief: parity guard slice 3, Task 2 (console route declarations and scanners), round 1 of 3

Repo carlos/platform, branch `design-parity-guard`, commit b3317546a703ac92c7347647b972af524b74c7d8.
Under review: the diff `3d226e39..b3317546` (12 commits; `git diff 3d226e39..b3317546`), limited to `internal/console/`, `internal/provision/parity_guard_census_test.go`, `internal/provision/plan9_b8_census_test.go` and `docs/superpowers/notes/2026-11-09-parity-guard-mutations.md`.
Authorities: the spec `docs/superpowers/specs/2026-11-09-parity-guard-design.md` rev 3.1 (approved by Paul 2026-11-09; section B is this task), the plan `docs/superpowers/plans/2026-11-09-parity-guard.md` Task 2, and AGENTS.md. Both are on this branch; the spec was approved as written, so review the code against it.

You are an independent reviewer. Read the spec section B and the plan task, then the code, and check every claim against the code.

## Fixed: do not re-argue

- Paul approved spec rev 3.1 and the cut that moved the CLI registry to slice 4.
- Builder rulings (plan "Decisions the builder made"): one `Pattern` string as registered plus a `Handler` field instead of the spec's two `Method` fields; `Build` for cli kinds may return any expression (the person-only body scan stays plain-only, as before this branch).

## What to check

1. **Behaviour is unchanged.** Every route registered before this branch (main at `3d226e39`'s parent tree) is registered after it with the same pattern, the same handler, the same wrapper (`registerRoute`, `cliRoute`, `cliRouteJournaled`, `cliScopedRoute`, with the same `allow`, `target`, `refused`) and under exactly the same configuration conditions (`HostClaim`, `RegionHA` nested in `HostClaim`, `MovesEnabled`, `Demo.Enabled || Demo.BoxMode()`, `!HostClaim`). Any route lost, added, re-gated, or moved to a different wrapper is a P1. Check the `sourceAdmission` special case, the team-role panics, and the statements moved in `NewServer` (state set before registration that registration or handlers read).
2. **The security scanners did not get weaker** (spec B5). Compare old `scanCLISource`, `TestEveryCLIDoorNamesItsRoles`, `TestAuthCLIFamilyResolvesOnlyPersons`, `TestClaimConsoleMuxHasOneRegistrar` and `billingDoorRoutes` with the new ones: bypass detection (an `/api/cli/` door outside a cli kind; a registration or mux call outside the loop and helpers), every cli door names its roles with the gated-door lists now read from `Gate`, person-only over every plain handler with unreadable handlers failing, named presence checks, non-vacuity. Name any input that the old scanners caught and the new ones miss. Check that a `routeDecl` composite literal outside `routeDecls`, or a second list, cannot register a route the scanners do not see.
3. **The equality test (spec B3)** really compares the runtime register with the declarations whose gate holds, in every configuration, flips every gate both ways, and its negative fixtures exercise the logic production uses rather than a copy.
4. **The mutation note** lists ten mutations, each with the test that fails; spot-check at least three by reading the test code that would catch them.
5. **The record-write census re-pin** (`internal/provision/parity_guard_census_test.go`): no write site was added or dropped; the three units really moved into `var routeDecls` and nothing else changed class or kind.
6. Security gates order (AGENTS.md: session, CSRF, owner, `requireFreshAuth` last) cannot have changed, since handlers are untouched; confirm handlers are untouched.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The census, and review of any newly changed security, root, termination or production-storage behaviour, still check the fix; see AGENTS.md, "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem, the evidence (file:line, verified), the failure scenario, a concrete fix and the invariant or trust boundary it breaks (that is its fault family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites (targeted `go test -run` on a named test is fine).
