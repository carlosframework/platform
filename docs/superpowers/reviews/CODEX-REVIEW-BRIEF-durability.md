# Review brief: durability design (every byte off the box, every box rebuildable), round 1 of 3

Repo carlos/platform, branch `design-carloku-durability`, commit 4a7540cea5b2836133406285718d61066723c00f.
Under review: `docs/superpowers/specs/2026-10-23-durability-design.md` (DRAFT rev 2, 2026-10-30).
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

- Paul's rulings in §11 (R1: the off-account copier is a Hetzner server pulling from AWS, 2026-10-23), the targets in §2
  ("nothing hypercritical": RTO under 4 hours per box by runbook, one working day for every box), and the non-goal of hot
  standby or automatic failover (§3; cross-region failover stays #251).
- Region HA rulings recorded in the region HA spec and plans (N-HA4 to N-HA10; claims are shelved).
- The open questions in §11 (Q2 to Q7) are Paul's to answer. Review whether each option is described correctly and
  whether the recommendation is safe; do not choose for him.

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
