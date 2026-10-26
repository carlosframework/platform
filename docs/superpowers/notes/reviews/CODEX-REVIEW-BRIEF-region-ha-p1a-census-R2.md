# Review brief: census approval for region HA P1a, round 2 of 3

Repo carlos/platform, branch `design-region-ha-no-claims` on the amadan.net remote, the commit named in the reviewer's prompt.
Under review (SCOPED): only the units, envelopes and record-write re-pins listed in `docs/superpowers/notes/census-region-ha-p1a-delta-r2.md` (changed since the approved proposal 48a6412a by the final fix wave 9c7b537a..c0d7ddfa and commit 709ba857), in the re-proposed card `docs/superpowers/notes/census-proposal-region-ha-p1a.md`, overlay `internal/provision/testdata/plan14-root-reads-region-ha-p1a.tsv`, and the new record-write layer `internal/provision/region_ha_p1a_census_test.go`. Round 1 approved every other unit (`docs/superpowers/notes/census-review-region-ha-p1a-r1.md`); do not re-review those.
Authorities: AGENTS.md "The census: the reviewer decides" on this branch (main's process, C2 re-base 7c9e9d6). The approved design is `docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md`; do not review against other unmerged branches.

You are the independent census reviewer (Astra, other family than the Claude author). Paul does not rule on census units; you decide every class.

## Fixed: do not re-argue

- The design (spec §2.1 rulings, P1a scope N-HA7) and the P0 removal of joining mode, the enrolment pass and the claim arm of beginExecutableChange.

## What to check

For every unit and envelope on the card, a verdict citing the lines you read. Reject, as a finding, if the change:
1. lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name;
2. weakens a check, refusal, validation, argument or environment root relies on;
3. gives a new unit a disposition wrong for its reads;
4. shows a removed or left unit that moved rather than went;
5. or the diff cannot settle any of these.
Look hardest at: the seven new units (haHostEmpty, captureLaunchEnv, ensureAdminTokenFor, haMintGuard, launchEnvLayer, giveBackAfterStart, retainUnprovenWake); prepareKeyedAt now bounding the instance-key bucket read at 30 s; captureLaunchEnv reading the env file uncapped on the flat layout (HA hosts are nested-only); haLaunchHooks test hooks in production code (nil in production); the eight record-write re-pins (classes and site kinds must be unchanged).

## Severity

- **P1**: unsafe for root, or the census would not pass. Blocks merge.
- **P2**: wrong or missing claim/disposition. Fixed without reopening this review.
- **P3**: clarity. Follow-up list only.

## Output

A table: unit or envelope, class, verdict (APPROVE / REJECT), lines read. Then findings ranked P1, P2, P3 with evidence and a fix. End with exactly one verdict:

- **READY**: approve all; no P1 and no P2.
- **READY AFTER FIXES**: no P1; the listed P2s are fixed without another round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites. Leave GOCACHE unset.
