# Review brief: path routes across boxes design (#186), round 4 (Paul approved a fourth round, 2026-11-19)

Repo carlos/platform, branch `path-routes-across-boxes`, commit
085d28dcf9a23b1a4bb2905230ba99763a86f5f6 (spec rev 4).
Under review: `docs/superpowers/specs/2026-11-19-path-routes-across-boxes-design.md`.
Authorities: `docs/superpowers/specs/2026-09-02-path-based-routing-design.md`
and its plan `docs/superpowers/plans/2026-09-03-path-based-routing.md`;
`docs/superpowers/specs/2026-10-28-regional-domains-447-design.md`; the code
on `main` (this branch is main plus the spec). Do not review against
unmerged branches; if this work needs one, say so as a P1 and stop.

You are an independent reviewer. Read the document, then the code it
names, and check every claim against that code.

## Fixed: do not re-argue

- The 09-02 design's rulings: a prefix selects a route (no per-prefix
  settings), first segment only, both raw and cleaned spellings, no
  stripping, target in the claim's account, wholesale republish via
  `PUT .../domains/{host}/paths`, 10,000 cap. Report only mechanisms that
  fail to honour them.
- The goal itself: a path target may live on any box (discussion #186).
- "One hop, ever" between edges stays (the loop guard in `backhaul` and
  `backhaulTo`, `internal/edge/edge.go`).

- Scope cuts: aliases, catch-alls, platform aliases, regional and forward
  names never select across boxes (same-box behaviour kept);
  password-gated targets under a cross-box prefix are refused; door calls
  never select across boxes (Paul's go on 2026-11-19, round 2 P1-2).
  Report a mechanism that fails to keep one of these cuts, not the cut.
- Paul's rulings of 2026-11-19: rule 2's third option for round 2 P1-1
  (one invariant, the shared `PathFront`/`PathTarget` predicates, with a
  guard test); region HA fronts and targets are IN scope (§5.7).

## What to check

1. **Tenancy.** (Also: the new `route_account`/`route_app`/`route_ha` edges-file fields, §5.1, and the front-route and target-route rules, §5.3.) Can any box, under §5.1-§5.3, send a request for a prefix to
   a route in another account, or let one app's map select another app's
   route, now that rows for non-local hosts and targets are derived without
   a local route to check against? Check `homes.Owner` (`internal/edge/homemap.go`)
   actually returns what §5.3 relies on (account, app, dialable, serving
   box), including for HA, alias and wildcard names.
2. **Hop correctness.** §5.4: MAC over the request `Host`, dialled to the
   target's box, receiver re-resolves and accepts only a local answer.
   Check `acceptHop`, `signHop`/`verifyHopEitherKey` (`mesh.go`),
   `backhaulProxy` (Host, SNI, transport pool key), `backhaulTarget` and
   `backhaulAlternative`. Is there any path to a second hop, a loop, or a
   hop that lands on a box that serves a different app for the same Host?
3. **The ServeHTTP placement** (§5.5): the remote selection against the
   order in `ServeHTTP` (regional gate, `routeHAIngress`, the
   `!e.servesExactly(host)` ownership block, the far asset catch,
   `frontForwardHA`, the login POST re-resolution, the page cache and
   response cache). Anything that would now run with the wrong entry, or
   skip a check it needs?
4. **Derivation on every box** (§5.1): every `ListPaths` reader and every
   consumer of `route_paths` (registry, edgesfile `servedOwners`,
   `assetpolicy`, `apiroutes`, `Fingerprint`, `filterDemoRoutes`). Is the
   audit table complete and right? Any cost problem (the fast-converge
   pass, Fingerprint every 2 s) at the cap?
5. **Mixed-version roll** (§5.4's last paragraph, §8): old ingress, new
   home; new ingress, old target box; the `path-hops-1` capability via
   edges-file `capabilities`. Does any combination turn today's 200 into an
   error, or serve the wrong app?
6. **Regional names (#447)**: regional entries "carry no path map". Does
   §7.1 hold, including a regional name on a box where the regional table
   has no row, and a target that is itself a regional or forward row?
7. **Purge and the gate** (§7.2, §7.3): does the purge change keep the
   account requirement in `purge_header.go`; is the gate cut safe (no
   password judged by the wrong route, no cookie for the wrong host)?
8. **Rule 5 and rule 6 of AGENTS.md** (no dormant feature; something Paul
   can see lands first): does §1 and §9's dev witness meet them?

## Round 4

Earlier rounds: R1 (7 P1, 2 P2), R2 (2 P1), R3 (1 P1), findings in
`docs/superpowers/reviews/ASTRA-FINDINGS-path-routes-across-boxes-R{1,2,3}.md`.
Rev 4 changes only §5.4 (a pool readiness gate before the first hop),
§5.7 point 3, §8, §9 and §11 item 10, to answer R3 P1-1.

First give one line on R3 P1-1: resolved, partly, or not. Then check the
gate itself: does the home map actually expose T's pool membership in T's
region view and each member's capabilities (`boxInRegionView`,
`backhaulAlternative`, `handoverAlternative`, `wakeSnapshot` in
`internal/edge/`), so the gate is implementable as written; and does it
keep every earlier resolution intact. Name each finding's fault family and
say when it repeats an earlier one. Do not re-review unchanged sections
beyond what the gate touches.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The
  census, and review of any newly changed security, root, termination
  or production-storage behaviour, still check the fix; see AGENTS.md,
  "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem,
the evidence (file:line, verified), the failure scenario, a concrete
fix and the invariant or trust boundary it breaks (that is its fault
family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
