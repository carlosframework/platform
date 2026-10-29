# Review brief: fleet secrets key design, round 3 of 3 (LAST)

Repo carlos/platform, branch `design-fleet-secrets-key`, commit named in your prompt.
Under review: `docs/superpowers/specs/2026-10-29-fleet-secrets-key-design.md` (rev 4).
Authorities: the code on this branch (main 0c39af30 plus the spec), `AGENTS.md`, and the merged rootfs spec `docs/superpowers/specs/2026-10-24-rootfs-apps-design.md`. Do not review against unmerged branches. Do not edit files.

You are an independent reviewer. This is the last round allowed (AGENTS.md "Stopping rules"). Round 2 tripped stopping rule 2 in two fault families, and Paul made the cut that rev 4 records in §2.1.

## Fixed: do not re-argue

- Paul's ruling (2026-10-29, #366): a per-fleet key, private half only on the fleet's boxes, public half on the fleet record.
- Paul's stopping-rule-2 cut (2026-10-29, §2.1): **I1 confidentiality is the hard invariant; I2 availability is best effort.** A path that can leave a value sealed to a key the app's boxes do not hold, without breaking I1, is NOT a finding unless §5.7 fails to show it with a working fix. Do not raise further direct-mode, copy-path or race findings against I2.
- The calls in §10. Challenge one only with an I1 failure it causes.

## What to check

1. Round 1 and round 2 dispositions: one line per P1 and P2 from `CODEX-FINDINGS-fleet-secrets-key-R1.md` and `-R2.md`: resolved (including "resolved by the §2.1 cut"), partly, or not.
2. **I1 only, hard:** is there any path (console seal sites, background walks, team credentials, relay, scan, plan storage, `rotateWebhookBudget`, offline moves, the CLI in either mode, fleet registration) by which a value for app X of account A can be sealed to a key held by a box outside A's fleets and platform boxes? Is `sealKeyFor` plus the unique index plus the guard test really sufficient, and is the guard test specified tightly enough to catch a new seal site?
3. §5.7 and the new `carlos secrets fingerprint`: does every I2 miss end in a visible REASON with a fix that works?
4. Anything else that would make the design not work (P1 by the severity rules).

## Severity

- **P1**: unsafe (an I1 break), would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list.

A P1 states its failure scenario and the evidence (file:line). Name the invariant beside each finding. Do not raise a P2 to P1 to keep the review open.

## Output

Dispositions first, then findings ranked P1, P2, P3, each with section, problem, evidence (file:line) and fix. Then one verdict line: READY, READY AFTER FIXES (no P1), or NOT READY (one or more P1). A P1 here goes to Paul; there is no round 4 without his go.
