# Review brief: static-alias-gate branch (#1760), round 2 of 3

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

## Round 2

Round 1 findings: `docs/superpowers/reviews/ASTRA-FINDINGS-static-alias-gate-R1.md`
(5 P1, 1 P3; census rejected PlatformAliasFold and the edge envelope). The rule
was revised (channel-independent; bound apex refused; static refusals carried into
FleetArmVerdict.Refused; pins refreshed). First give one line per round-1 finding:
resolved, partly, or not. Carry anything unresolved forward, then add new findings,
including any the fixes introduced. Re-give the census verdict for every unit on the
regenerated card. Round 3 is the last without Paul's go.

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
