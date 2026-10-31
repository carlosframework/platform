# Review brief: durability plan 3a (sealed instance secrets, publish classifier, escrow), round 1 of 3

Repo carlos/platform, branch `design-carloku-durability`, commit cdeccd08a3bb11a017c8136e58c111c99f416076.
Under review: `docs/superpowers/plans/2026-10-30-durability-step3-escrow-fence-restore.md` (plan 3a in full; 3b is an outline only, check it only for ordering).
Authorities: the spec `docs/superpowers/specs/2026-10-23-durability-design.md` rev 4.2 on this branch (reviewed by you in
three rounds; Paul's rulings R1-R8 in §11), plus on main the region HA spec and plans
(`docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md`, `docs/superpowers/plans/2026-10-26-region-ha-p1a-first-slice.md`,
`2026-10-29-region-ha-p1b2-forwarding.md`) and `docs/superpowers/specs/2026-10-29-fleet-secrets-key-design.md`; AGENTS.md.

You are an independent reviewer. Read the plan, then the code it names, and check every claim against that code.

## Fixed: do not re-argue

- The spec's rulings and refusals (§3.1, §11), and Paul's stopping-rule-2 choice "refuse, and check at restore".
- The 3a/3b split.

## What to check

1. **Secrets never leave unsealed.** After 3a, can any path still upload `<host>.env`, `instance.key`, `report.token`,
   `<host>.config.env` or a sidecar env in plaintext (publish, Final, moves, relocation, escrow)? Is the classifier the one
   place, and does the go/packages guard test actually catch a new staging call that skips it?
2. **Never lose the only copy.** Escrow restore only when the local file is missing; absence never deletes an escrow; a
   layout migration mid-rename; first-launch hold on a failed escrow write; no mint while an escrow holds the secret;
   scheduled ticks never mint. Can any ordering mint a second instance key or token while a valid escrow exists?
3. **Keys.** Sealing to the box's own `CARLOS_SECRETS_KEY`: correct for fleet-placed apps (fleet key) and platform apps? What
   happens on a box with no key? The keyed HMAC digest: does it leak anything, and is its key appropriate?
4. **Mixed versions and the #477 cleanup.** Older boxes seeing `env.sealed` items; deleting the plaintext objects already in
   the bucket (no data loss, no race with a publisher on an older release).
5. **Cost.** "0 requests while unchanged" across restarts; the 30 s sweep and the 32-host cap; HA's ~1 s cadence with
   randomized sealing.
6. **Tests.** Production-wired witnesses (AGENTS.md), cross-compile, census steps, each task independently testable.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3, each with the task, problem, evidence (file:line, verified), failure scenario, fix and fault
family. End with exactly one verdict: READY, READY AFTER FIXES, or NOT READY.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
