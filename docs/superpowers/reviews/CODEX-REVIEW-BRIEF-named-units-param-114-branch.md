# Review brief: branch named-units-param-114 (whole branch + census), round 1 of 3

Repo carlos/platform, branch `named-units-param-114`, commit 7b440f71fd4b23d175524397652176ffbfac2e52.
Under review: the diff `0acb2767..7b440f71fd4b23d175524397652176ffbfac2e52` (merge base with main), and the census card docs/superpowers/notes/census-proposal-named-units-param-114.md.
Authorities: the spec docs/superpowers/specs/2026-11-19-named-units-from-parameters-design.md and plan docs/superpowers/plans/2026-11-19-named-units-from-parameters.md (both on this branch, approved by Paul 2026-11-19; the plan already passed two Astra rounds, findings in docs/superpowers/reviews/CODEX-FINDINGS-named-units-param-114-plan-R1.md and -R2.md). #114's merged design: docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md on main.

You are an independent reviewer. Read the diff, then the code it reaches, and check every claim against that code.

## Fixed: do not re-argue

- Paul's rulings: a root-owned declaration decides, the registry never authorises (2026-10-28, #114); approach A, an operator-written SSM parameter /carlos/host/named-units/<instance-id> read by root (2026-11-19); outcomes reach the operator through the heartbeat (2026-11-19).
- Controller rulings during the build are listed in docs/superpowers/reviews/named-units-param-114-deferred-and-rulings.md. Report a ruling only if its mechanism is unsafe.
- Copy was reviewed (Luna, delegated by Paul); do not review wording.

## What to check

1. Authority: can anything on a box (the agent as uid carlos with IMDS reach, a tenant, a registry or bucket row, a file the agent can write) make root install declarations an operator did not write, read a different parameter, or skip the gates? Is every branch of the fetch step fail-safe (absent, error, equal bytes, invalid, held, failed)?
2. Release path: proofnamed.go now uses namedunits.Decode and guardNames. Is it behaviour-identical (errors, binding evidence, guard read)? Does declarationBindingInUse faithfully mirror when the recovery code would still compare the file identity? Can a new file identity strand a rollback or history completion?
3. Locking and ordering in runAdoptUnderRootRelease and adoptConfigSync: the step after the restart-only return, outside the CARLOS_SECRETS_KEY branch, status written before ParsePublicKey; the config-sync flock taken by the step and then by SyncUnits; InstallNamedUnits guard check under the lock.
4. SyncUnits outcomes: exactly once per declared host with the final state on every exit; no printed output changed; nil hook safe.
5. Heartbeat and CLI: nothing reads the status record as authority; put never runs the box-local guard rule; console rows stay behind the system-operator gate.
6. Census: give a verdict (approve or reject) for every unit and every re-pinned envelope on the card, per AGENTS.md "The census: the reviewer decides", citing the lines you read.
7. Triage the deferred minors in named-units-param-114-deferred-and-rulings.md: say which, if any, must be fixed before merge (as P2), and leave the rest as P3.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the file, the problem, the evidence (file:line, verified), the failure scenario, a concrete fix and the invariant or trust boundary it breaks. Then the census verdicts, one line per unit and envelope. End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
