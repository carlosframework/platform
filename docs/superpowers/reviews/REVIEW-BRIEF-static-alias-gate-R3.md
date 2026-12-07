# Review brief: static-alias-gate branch (#1760), round 3 of 3

Repo carlos/platform, branch `static-alias-gate`, commit named in your prompt.
Under review: the diff `origin/main..HEAD` (run `git diff origin/main...HEAD`).
Authorities: AGENTS.md (census section, "Rules this repo has paid for"), the
password gate spec `docs/superpowers/specs/2026-09-07-password-gate-design.md`,
and the platform-alias rule documented in `internal/edge/platformalias.go`.

You are an independent reviewer (other model family from the author), doing two
jobs: a security review of a gate fix, and the census verdict.

## The bug

A gated static app whose instance record sits at a custom domain was served open
at its minted platform address `<app>.<sqid>.<apps-domain>` and the derived
account-name alias, because `PlatformAliasFold` skipped socketless rows. The
branch's first test (`TestGatedStaticAppIsGatedOnItsPlatformAliases`) failed on
main with 200 "secret docs" on both aliases.

## What to check

1. Does the fix close the bypass on every serving path: the edge table
   (`Reload`, `foldPlatformAliases`), fleet arm (`FleetArmVerdict`), the edges file
   (`internal/host/edgesfile.go`), the asset publisher (`internal/host/assetpolicy.go`)?
   Any other reader that serves or advertises a minted static row without the fold?
2. Can a gated static app still be reached open by another derived name (catch-all
   derived names, route_aliases to the minted host, path maps on the minted host)?
3. Does the rule change behaviour for ungated static apps or socket aliases (it must
   not)? Is "refused" safe for availability where a gated app has two static owners
   on one channel, or a non-ready owner?
4. Channel keying: a static minted row copies `src.Channel`. Can a gated owner on
   one channel and an ungated owner on another leave the minted row open?
5. Census: read `docs/superpowers/notes/census-proposal-static-alias-gate.md` and give
   a verdict per unit and envelope, citing the lines read, under the AGENTS.md census
   rejection criteria.

## Round 3 (the last without Paul's go)

Earlier rounds: `ASTRA-FINDINGS-static-alias-gate-R1.md` (5 P1) and
`ASTRA-FINDINGS-static-alias-gate-R2.md` (4 P1, 1 P2). Stopping rule 2 triggered
after round 2; Paul chose the cut (option A, 2026-12-07, recorded on #1760):

**Fixed, do not re-argue:** one invariant enforced in `PlatformAliasFold`: a minted
static platform name is served only when its gate status is affirmatively
established, otherwise refused (fail closed). Specifically: no owner -> refused;
no gated owner -> unchanged from main; any gated owner -> bound apex refused,
canary apex refused, else fold only onto the single ready unbound gated owner with
no ready unbound ungated owner beside it, else refused; names attached to a refused
static apex are excluded from catch-all lookup and publication. A seeded
randomized simulation (`platformalias_sim_test.go`) checks the invariant. Report
only cases where the code fails that invariant or changes behaviour for apps with
no gated static route.

First give one line per round-2 P1/P2: resolved, partly, or not. Then new findings.
In round 3 a NOT READY must also say whether the P1s share one cause and whether
refusing the case up front would remove them. Re-give the census verdict per unit.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list.

A P1 states its failure scenario and evidence (file:line). Do not raise a P2 to P1.

## Output

Findings ranked P1, P2, P3, each with evidence, failure scenario, fix and fault
family. Then the census verdict per unit. End with exactly one verdict: **READY**,
**READY AFTER FIXES**, or **NOT READY**.

Do not edit files. Do not spawn reviewers or subagents. You may run targeted tests
(`go test ./internal/edge/ -run 'PlatformAlias|Static' -count=1`); not the full suite.
