# Review brief: PQ secrets slice 1a plan, round 2 of 3

Repo carlos/platform, branch `pq-slice1a-plan`, commit c14ceeeafa93404ef8b252cf1d23ca983c4c886a.
Under review: `docs/superpowers/plans/2026-12-06-pq-secrets-slice1a.md`.
Authorities: the spec `docs/superpowers/specs/2026-12-06-pq-secrets-envelope-design.md` (revision 5, APPROVED by Paul, merged on main as b8b538a), AGENTS.md, and the code on this branch. Do not review against unmerged branches; if this work needs one, say so as a P1 and stop.

You are an independent reviewer. Read the plan and the spec, then the code the plan names, and check every claim and line reference against that code. Go toolchain 1.26.10; its source is under `~/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.10.linux-amd64/src`.

## Fixed: do not re-argue

- The spec's design and Paul's rulings in its §11 (suite, platform-only scope, operator-prepared switch-on, no retirement, no DBR2, no v1 conversion). Report only where the plan fails to honour them.
- Slice 1 is split: this plan is 1a (inert readers, status, CME2, caps, the console's pre-activation CSB3 refusal). The box protocol, floor, PointLive fence, unit environment, bootstrap admission, render refusal, local CSB3 writers, bucket policy and history read are slice 1b, a later plan. Do not report their absence; do report anything in 1a that would be unsafe or wrong without them.

## What to check

1. **Release R safety.** After 1a ships and before 1b exists, can anything write CSB3, or can any box, console or CLI behave differently for existing CSB2 or v1 secrets (delivery, receipts, escrow restore, moves, accounts migrate, forks, placement)? A regression in CSB2 delivery is a P1.
2. **Crypto and wire.** Task 1's exact byte layouts (wire, info, AAD, fingerprint) against spec decisions 1-3, HPKE API use, golden vectors and the draft-vector cross-check (crypto/hpke/testdata/hpke-pq.json).
3. **Opener coverage.** Does Task 3/6/7 reach every production site that opens or shape-checks an envelope (`Open`, `CheckEnvelope`, `EnvelopeBound`, `ParsePrivateKey`, `archive.boundEnvelope`, `hostfiles` `sealedV2` including `sealedMatches`)? Is the `LoadKeys` guard test sound?
4. **Console write door (Task 8).** Does the fleet branch now check exactly CSB2, and is CSB3 refused for every placement, under the existing write lock, without changing any CSB2 acceptance?
5. **Status (Tasks 4-5).** Correct claims (format counts, claimed vs verified recipients, what it does not measure), the operator-only API door's authorization, and that it reads nothing it should not.
6. **CME2 (Task 10).** Overhead shared with OpenResult; no production caller; vector provenance.
7. **Plan quality.** Signatures consistent across tasks; each task's tests prove its deliverable; census and CI steps per AGENTS.md; nothing that requires running the full suite locally more than once.

## Round 2

Earlier round: round 1 (`CODEX-FINDINGS-pq-secrets-slice1a-R1.md`), NOT READY, 10 P1 and 7 P2. Revision 2's note at the top of the plan gives the disposition of each. Four cuts are the author's decisions and are fixed: status is direct mode only in 1a (no console route), the direct-write fleet refusals are untouched, escrow coverage is reported rather than assumed, and no KEM key goes into host.env in 1a. Report a cut only if it leaves 1a unsafe or unworkable.

First give one line per P1 and P2 from round 1: resolved, partly, or not. Carry every unresolved or partly resolved finding forward at its current severity, then add new findings. Name each finding's fault family.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the task, the problem, the evidence (file:line, verified), the failure scenario, a concrete fix and the invariant or trust boundary it breaks (its fault family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
