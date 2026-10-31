# Review brief: durability design (every byte off the box, every box rebuildable), round 3 of 3, FINAL

Repo carlos/platform, branch `design-carloku-durability`, commit 9c4a6b6e (rev 4). Earlier rounds: `docs/superpowers/reviews/CODEX-FINDINGS-durability-R1.md` and `CODEX-FINDINGS-durability-R2.md`.
Under review: `docs/superpowers/specs/2026-10-23-durability-design.md` (DRAFT rev 4, 2026-10-30; §12 and §13 map each round 1 and round 2 finding to its answer).
Authorities, all on main: `docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md` and the plans
`docs/superpowers/plans/2026-10-26-region-ha-p1a-first-slice.md`, `2026-10-27-region-ha-p1b1-takeover.md`,
`2026-10-29-region-ha-p1b2-forwarding.md`; `docs/superpowers/specs/2026-10-29-fleet-secrets-key-design.md`; AGENTS.md
(stopping rules, provider-neutral core, S3 request budget). Do not review against unmerged branches; if this design needs
one (for example #284 slice A on `litestream-oom-284`), say so as a P1 only if the design cannot proceed without it, and
otherwise note it as an ordering dependency.

You are an independent reviewer. Read the document, then the code it names, and check every claim against that code.
Section 4.2's live facts were gathered read-only from the flagship on 2026-10-30; you cannot re-check those, so judge
them for internal consistency only.

## Fixed: do not re-argue

- **Stopping rule 2 and Paul's choice (2026-10-30).** Four families (P1-2, P1-6, P2-9, P2-10) drew findings in two
  rounds running. Paul chose **"refuse, and check at restore"**. Rev 4 therefore:
  - holds a recovery create with one durable seed state, `recovering`, at one gate (the registry row: seed reconcile
    mints none, and every launch and mint path acts only through a row), proved by a guard test, a `go/ast` inventory
    and a seeded simulation, and released only after the database set, files, original secrets and private-store
    copy are installed and verified;
  - stops tracking dependencies at copy time: restore and `--at` choose the newest version whose complete transitive
    set verifies, with the code that verifies it today (pointer, verified manifest, every artifact; files manifest,
    every payload), falling back and reporting otherwise; a pass record is only "a full pass finished at T";
  - classifies what file publication may carry in one place (`internal/layout`), with guard tests: generated config,
    sidecar environments and the raw trio are never published raw;
  - never reports "current" from a drill (integrity, replica age and proved staleness only; "current" waits for a
    replication-position witness, #290), and keeps the alert for repeated unknowns;
  - gives the drill host a separate writable status bucket, with backup data read-only;
  - declares group-box registries rebuildable through region HA, outside the replication set.
  A refusal or a restore-time check is a valid answer. Review whether each is stated, enforced in one place, and
  honest about what it costs; do not ask for the copy-time or counter-based mechanisms rev 4 removed.
- Paul's rulings in §11 (R1: the off-account copier is a Hetzner server pulling from AWS, 2026-10-23), the targets in §2
  ("nothing hypercritical": RTO under 4 hours per box by runbook, one working day for every box), and the non-goal of hot
  standby or automatic failover (§3; cross-region failover stays #251).
- Region HA rulings recorded in the region HA spec and plans (N-HA4 to N-HA10; claims are shelved).
- The open questions in §11 (Q2 to Q8) are Paul's to answer. Review whether each option is described correctly and
  whether the recommendation is safe; do not choose for him.

- The coordinator's rulings on round 1, one per finding. Review whether rev 3 carries each out soundly; do not re-argue
  the choice:
  - **P1-1 fencing:** restore-box refuses without a recorded, enforceable fence on the old box. AWS adapter: an
    explicit deny-all inline policy on the dead box's instance role (IAM is global, so it works while the region is
    down); also stop or terminate the box when its region is reachable. Provider-neutral core: revoke or rotate that
    box's storage credentials, as a manual step the operator records. restore-box needs a distinct replacement box
    reference, refuses group boxes outright (they recover through region HA takeover, never restore-box), and keeps
    the agent and snapshot publisher stopped until installation finishes. The deny policy stays until an operator
    retires the old box.
  - **P1-2 region-loss restore of HA hosts:** never copy lock.json into a new region's bucket as live coordination
    state. A host from a lost region comes back through the existing seeded-instance path (f97898f; self-serve offline
    moves), which mints a fresh lifetime and lease. If that path cannot take a born-HA host yet, the host returns as a
    fixed-box host, re-born HA later, and the gap is named.
  - **P1-3 multi-database:** the simplest safe rule, justified. Rev 3 refuses more than one replicated database on a
    born-HA host until the keep proof covers the set. Fixed boxes get a durable database inventory, distinct replica
    subprefixes and whole-set restore. ActivatorLeased() stays the box-wide exclusion.
  - **P1-4 files:** a complete inventory for flat and nested layouts, sibling trees included (layout/extras.go). Files
    over the 64 MiB hostfiles limit are reported uncovered with an alert and the host is not called durable; chunking
    is a later slice.
  - **P1-5 discovery:** bounded discovery of every eligible bucket and prefix within the RPO, with a stated request
    budget. If nothing fits the budget, the target for newly active prefixes changes honestly and is a question for
    Paul (Q8), not a silent gap.
  - **P1-6 checkpoints:** payloads copied and verified before manifests, version-pinned or conditional reads, and a
    destination checkpoint advanced only when its dependency set is complete. `--at` reads completed checkpoints only,
    and a failed pass keeps the earlier one.
  - **P2-7 to P2-13:** fixed as round 1 said. For P2-13 the order is: escrow plus a minimal fenced restore-box and a
    rehearsal early, as one slice with the publication foundation they need, then wider coverage; the copier's
    development is separate from its readiness dependencies.
  - Rounds are capped at three: where a case can be refused rather than handled, rev 3 refuses it up front (§3.1).
    A refusal is a valid answer; review whether it is stated, enforced in one place, and honest about what it costs.

## Round 3 (final)

Earlier rounds: `CODEX-FINDINGS-durability-R1.md` (round 1) and `CODEX-FINDINGS-durability-R2.md` (round 2), both in
`docs/superpowers/reviews/`. The round number counts every earlier review of this design.

First give one line per P1 and P2 from round 2 (P1-2, P1-6, P1-14, P2-9, P2-10, P2-15): **resolved**, **partly** (say
what is left) or **not resolved**. Carry every unresolved or partly resolved finding forward at its current severity,
then add new findings. The verdict covers everything outstanding, earlier rounds included.

This is the last round. In round 3, a NOT READY also says whether the P1s share one cause, and whether refusing the
case up front or cutting the feature would remove them.

## What to check

1. **Two writers.** Can a restored box (`restore-box`, §5.6) and the box it replaces, or a born-HA holder, ever write the
   same replica prefix, lock.json or files publication at once? What fences a dead box that comes back after its
   replacement started, in the same region and after a region loss? Is "restore-box only for fixed boxes" enforced or
   only stated?
2. **Completeness of the replication set (§5.1).** Every database a box holds, including extra databases a route does
   not name, instance-dir trees and addr routes (#353), plus the console's own state. Does the design's generator find
   them on every box kind (fixed, born-HA group, fleet)? Is there any byte the restore in §5.6 needs that §5.1 to §5.5
   never copies?
3. **Secrets (§5.4).** The rule "a secret is sealed to a key only if everyone holding that key may already hold the
   secret": is it applied consistently (release key, relay masters, CLI-update and apt signing keys, DNS token, fleet
   keys, per-instance `CARLOS_INSTANCE_KEY`, `<host>.env`)? The rev 2 finding that born-HA hosts publish `<host>.env`
   unsealed (`internal/hostfiles/publisher.go`): is the proposed handling right, and does the off-account copy ever
   receive a plaintext secret?
4. **The copy outside the account (§5.5).** Trust boundary of the copier: read-only except one write to
   `control/offsite.json`. Can that write be abused? Deletion handling: can an attacker with AWS write access, or a bug,
   delete or corrupt the copy before object lock protects it? Does Q3 (data location) leave any region uncopied by
   default?
5. **Proof (§5.2).** Would the drills and alerts actually catch the stale 1Password archive, a replica that stopped, or
   the copier falling behind? Is any alert delivered only through the box or console that just died?
6. **Cost (§9).** Check the stated S3 requests per box per day, including Litestream 0.5's retention checks and the
   copier's LISTs. No new per-box polling outside the change index unless budgeted.
7. **Provider boundary (§7).** Core never imports the AWS SDK; every AWS-only feature is an adapter with a stated
   fallback.
8. **Region loss (§8).** Is what it promises true given §5.5 and §5.6 (restore elsewhere from the off-account copy,
   stated RTO and RPO), and is what it leaves to #251 stated honestly?
9. **Order (§6).** Does each step deliver something on its own, and are the dependencies right (escrow and restore-box
   early)?

## Severity

- **P1**: unsafe, would not work, or loses data the design promises to keep. Blocks.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section, the problem, the evidence (file:line, verified), the failure
scenario, a concrete fix and the invariant or trust boundary it breaks (its fault family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
