# Review brief: fleet secrets key design, round 2 of 3

Repo carlos/platform, branch `design-fleet-secrets-key`, commit named in your prompt.
Under review: `docs/superpowers/specs/2026-10-29-fleet-secrets-key-design.md` (rev 3).
Authorities: the code on this branch (main 0c39af30 plus the spec), `AGENTS.md`, and the merged rootfs spec `docs/superpowers/specs/2026-10-24-rootfs-apps-design.md`. Do not review against unmerged branches; if this work needs one, say so as a P1 and stop.

You are an independent reviewer. Read the document, then the code it names, and check every claim against that code. Do not edit files.

## Fixed: do not re-argue

- Paul's ruling (2026-10-29, amadan #366): each fleet gets its own secrets key; its private half lives only on the fleet's boxes, its public half on the fleet record; the CLI and the console seal a fleet-placed app's secrets and store credential to it. Not taken: giving a fleet box the deployment key; carrying secrets as plain config.
- Rootfs rulings R1 (rootfs apps only on boxes the customer owns) and R5, and AGENTS.md "Stopping rules". Report only mechanisms that fail to honour them.
- The calls in §10 are the author's; challenge one only with a failure it causes.

## What to check

1. Tenant isolation: can any path seal a value for app X to a key that a box outside X's account, or outside X's placement, can open? Can a fleet box open anything sealed for another account? Include console background walks, team credentials, relay, scan callback, plan storage, `rotateWebhookBudget`, offline moves, and the direct-bucket CLI path.
2. Fallbacks: is there any path where a fleet-placed app's value is sealed to the deployment key (a keyless fleet, an old CLI, the terminal's `CARLOS_SECRETS_PUBKEY`, a placement read that fails, the route fallback in `appPlacement`)? A silent fallback is a P1.
3. `sealed_to` and the PUT check (§5.3): does refusing an absent `sealed_to` for fleet apps break any existing writer (console-side writes, team credentials, environments, `env adopt`, imports, moves)? Is the check before the first store call?
4. The authority to set or replace a key (§5.1, §5.6): who can, and does it match `fleets add-box` in the code?
5. §5.7's join of box `config_refusals` into instance rows: is the tenant boundary right (fleet box snapshots readable only by the fleet's account)?
6. The claim of no box change (§6, §9): does a fleet box with `CARLOS_SECRETS_KEY` really run the config sync loop and the config guard over the store door, render `<host>.config.env`, and hand it to rootfs and binary instances? Name anything on the box that assumes the deployment key (fingerprint checks, `replica-home-keys`, adopt, claim paths).
7. Anything missing that a planner would need, where a wrong guess would matter.

## Round 2

Earlier rounds: round 1, `docs/superpowers/specs/CODEX-FINDINGS-fleet-secrets-key-R1.md` (4 P1, 2 P2; all accepted, marked A1-A6 in rev 3). The round number counts every earlier review of this design, under any file name or reviewer.

First give one line per P1 and P2 from round 1: resolved, partly, or not. Carry every unresolved or partly resolved finding forward at its current severity, then add new findings. Name the invariant beside each finding (stopping rule 2). The verdict covers everything outstanding, earlier rounds included.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The census, and review of any newly changed security, root, termination or production-storage behaviour, still check the fix; see AGENTS.md, "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section, the problem, the evidence (file:line), and the fix you would make. Then one verdict line: READY, READY AFTER FIXES (no P1), or NOT READY (one or more P1). This is round 2 of at most 3; a round with no P1 ends the review.
