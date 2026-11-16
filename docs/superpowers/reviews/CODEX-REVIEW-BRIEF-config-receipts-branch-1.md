# Review brief: config receipts Plan 1 branch, round 1 of 3, plus census

Repo carlos/platform, branch `config-receipts-1`, commit d39015d3ab591324537159f30333cf77d949f8a5.
Under review: the diff `5394c7f958e4c10f93c94f923211c0814680ff4d..HEAD` (Go code, tests, docs/site/cli.md, census overlay). Spec and plan are part of the branch but already reviewed; review the implementation against them.
Authorities: `docs/superpowers/specs/2026-11-02-config-receipts-design.md` (APPROVED rev 6, §4 is Plan 1) and `docs/superpowers/plans/2026-11-03-config-receipts-plan-1.md`. Code on main at 5394c7f958e4c10f93c94f923211c0814680ff4d.

You are an independent reviewer (Astra; the author is Claude). Read the plan and spec §4, then the diff, and check every claim against the code.

## Fixed: do not re-argue

- Paul's rulings in the spec (§7, revisions list). The controller's rulings in `docs/superpowers/reviews/config-receipts-1-ledger-minors.md` (lines starting "Ruling:"); report only a mechanism that fails to honour one, or new evidence that one is unsafe.
- Copy wording: a separate copy pass is running. Judge whether a string is true, not how it reads.

## What to check

1. The conditional write: one read guards the Put on both paths (applyAt, owned path); CAS loss with a precondition is a 412; nothing written on any refusal; no credential minting on a refused team write.
2. Authority: cross-account and unknown hosts are the gate's byte-identical 404 on GET, PUT and config/effective; team credentials never see default or overlay information.
3. Confidentiality: no envelope, plain value, version or digest in any log line, audit row or error; a secret's envelope never in a response, including the CLI's --json outputs.
4. Compatibility: existing callers of Apply/ApplyEnvironment/ApplyEnvironmentOwned/ApplyInstance/SetExecDeliveryAt and the unconditional PUT behave exactly as before; older consoles and older CLIs interoperate (absent fields, ignored if_version guarded by the CLI).
5. The effective view equals the box merge (owned standalone, overlay on top).
6. Triage the deferred minors in `docs/superpowers/reviews/config-receipts-1-ledger-minors.md`: say which must be fixed before merge (as P2) and which can wait (P3).
7. **Census:** the card is `docs/superpowers/notes/census-proposal-config-receipts-1.md`. Give a verdict (approve or reject) for every unit and every re-pinned envelope it lists, by its review question: does any change let root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name, or weaken a check the basis relies on?

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3, each with section/file:line, problem, evidence, failure scenario, fix, and fault family. Then the census verdicts, one line per unit and envelope. End with exactly one verdict: **READY**, **READY AFTER FIXES** (no P1; listed P2s fixed without another round) or **NOT READY**.

Do not edit files. Do not spawn subagents. Do not run the full test suites; focused `go test -run` is fine.
