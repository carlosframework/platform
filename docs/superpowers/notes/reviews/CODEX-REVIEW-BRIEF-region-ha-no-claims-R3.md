# Review brief: region HA without claims (spec), round 3 of 3

Repo carlos/platform, branch `design-region-ha-no-claims`, the commit named in the reviewer's prompt (the commit that adds this brief).
Under review: `docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md` (rev 4).
Authorities: the code on this branch, which is `origin/main` at ddf3b929 plus this spec and its review notes. Do not review against unmerged branches. The claims-cleanup plan on `origin/design-live-moves-ha` and the nearest-region spec on `origin/design-nearest-region-199` are unmerged; this spec must not depend on them. If it does, say so as a P1 and stop.

You are an independent reviewer. Read the document, then the code it names, and check every claim against that code.

## Fixed: do not re-argue

- Paul's rulings in the spec's §2.1: H1, H3 to H6, H20 to H22, H24, the roll order, and N-HA1 to N-HA6. N-HA6 (2026-10-26) confirms that the batched and daily replication classes stay available under HA and lose up to their interval. Report only mechanisms that fail to honour them.
- Scope cuts made in rev 4: the N-box moves and seed-import designs are out (§14 keeps only refusals and requirements), and automatic replacement on S3 loss (A22) is cut. Do not ask for either to be designed here.
- Findings declined in earlier rounds, with reasons in the spec's disposition table. Raise one again only with new evidence.

## What to check

1. **I1 and I3, single writer and lease authority.** No path lets a second box, or a restarted agent on the same box, write a host's replica or files while another may still run it. Check the HA acquire (§9.4), the release marker against the pinned leaser (`litestream@v0.5.14/s3/leaser.go`) and every reader in `internal/lease`, the retry queue for failed marker writes (§5.2), the same-box emptiness proof (§9.6) and the clock-skew bound (§9.7).
2. **I2, no stale serving.** The keep decision (§5.3) is the only place a local DB or files tree is reused, and it requires a clean, complete marker naming this box and this lifetime. Check the staging-promotion order and the reused-hostname refusal.
3. **Duty coverage (§7.4).** Every sleeping host with a due time or a once-timer stays covered through release, termination and transfer.
4. **The failover bound (§9.8, §10, §12.1).** A terminated box and a hung box, including one that hangs just after first service, recover within the stated bound. Check the lifecycle hook and the security groups.
5. **The first slice (§19).** It can switch on alone on dev's two IE boxes without the rest of P1, and it closes the stale-copy hazard there.
6. **The refusals in §14** stop moves and imports before anything is stopped or copied.

## Round 3

Earlier rounds: `docs/superpowers/notes/reviews/ASTRA-FINDINGS-region-ha-no-claims-r1.md` (rev 1) and `-r2.md` (rev 3). The round number counts every earlier review of this design under any file name or reviewer.

First give one line per P1 and P2 from round 2: resolved, partly, or not. Carry every unresolved or partly resolved finding forward at its current severity, then add new findings. The verdict covers everything outstanding, earlier rounds included.

## Severity

- **P1**: unsafe, or it would not work. Blocks the plan.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section, the problem, the evidence (file:line, verified), the failure scenario, a concrete fix and the invariant or trust boundary it breaks (that is its fault family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: one or more P1s, listed.

This is round 3, so a NOT READY also says whether the P1s share one cause, and whether refusing the case up front or cutting the feature would remove them.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites. Leave GOCACHE unset.
