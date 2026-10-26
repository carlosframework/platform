# Review brief: census approval for region HA P1a, round 1 of 3

Repo carlos/platform, branch `design-region-ha-no-claims` on the amadan.net remote, the commit named in the reviewer's prompt.
Under review: the census card `docs/superpowers/notes/census-proposal-region-ha-p1a.md`, its overlay `internal/provision/testdata/plan14-root-reads-region-ha-p1a.tsv` and chain line, and the CLAIMS file `docs/superpowers/notes/census-region-ha-p1a-claims.md`, against the branch diff `git diff origin/main...HEAD`.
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
Look hardest at: `retireUnits` (new, bootstrap, root-run); `beginExecutableChange` and `RunSystemApply`/`systemApplier.install` (body: the region-HA deferral is gone); `SetObligationDir`/`persistLocked` (agent re-sends marker writes named by files under /data/.ha-owed); `restoreFilesClean`/`ImportWake` (env file and wake state written from the hibernate bucket's manifest: can an app write that prefix?); the envelope re-pins carrying `claimwiring.startRegional` and `newProductionFilesStore`.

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
