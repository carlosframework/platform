# Review brief: #447 design, round 1 of 3

Repo carlos/platform, branch custom-domain-placements-447.
Base: a9536235caa1679132d866f80b7076e9aed8bcf9 (merged amadan main).
Under review: implementation/custom-domain-placements-447.md at the commit
named in the launch prompt. This is a design-only branch; no implementation.
Author family: OpenAI GPT-6 Astra. Reviewer: Anthropic Opus or Fable.
Authorities: AGENTS.md on the base; merged implementation in internal/domains,
internal/console, internal/provision, internal/registry, internal/host,
internal/edge, internal/edgesfile and internal/activator. Relevant merged
specs: 2026-08-27-managed-custom-domains-design.md,
2026-10-24-rootfs-apps-design.md, 2026-10-26-region-ha-without-claims-design.md
under docs/superpowers/specs. Check whether their promises are implemented;
a merged specification alone is not evidence of an available API.
Never assume an unmerged branch interface. If needed, report P1 and stop.

Read the proposal and verify its claims against actual code. The first
read-only Opus discovery launch hit a weekly provider limit and produced no
review. No rounds are completed, no findings exist and none were declined.

## Fixed: do not re-argue

- Paul selected #447 for this session. World handles its own replication;
  every region accepts writes; unique state may be proxied by Woodstar.
- General member API/CLI contract only: no direct AWS or box workaround.
- No production authorization. Do not alter DNS, resources, running
  services, credentials or route records. Read-only local investigation.
- H24 does not authorize moving Woodstar off the platform box. A migration
  needs an explicit scoped approval; the design merely recommends instances.
- One session owns one bounded slice. No dormant preparation merge.

## What to check

1. Is explicit per-domain region-to-normal-instance binding the smallest
   safe useful shape? Does a simpler existing supported surface satisfy the
   ask? Challenge unnecessary mechanisms and scope, not just missing guards.
2. Two acknowledged unresolved prerequisites: stable member-visible serving
   endpoints, and older-serving-version exclusion across startup/rollback.
   Identify concrete existing seams or the minimum added contract. If either
   cannot be made concrete from merged code, name it P1; do not mark ready.
3. No cross-region forwarding: misses, wildcard/exact precedence, asset
   fallback, verified hops, door requests, cold start and incomplete reads.
   Can the proposed denial policy itself mask another tenant's exact route?
4. Claim schema/read-write census: every consumer class, proof, acquisition,
   attach/capabilities/paths/verify, browser, and first-route detach. Ensure
   Route retained as metadata cannot leak into old or alternate dispatch.
5. Map lifetime pinning, CAS, deletion/move races, region-home normalization,
   multiple boxes per region, owner/account/app boundaries, role reach.
6. TLS and certificate-publication authority: new regional roles, exact
   certificate eligibility, wildcard budget, and no invented SNI admission.
7. Storage and replica-role claims: ordinary instances keep normal identities
   and backups. Existing replica home-key rules must not be bypassed.
8. API/CLI verify must prove the named regional instance and current policy,
   not a generic 200. Is its authenticated probe sufficiently specified?
9. Identify any root authority change hidden by the proposed table/reader,
   and the actual census scope. The proposal must not imply census approval.
10. Test witnesses: can removing the no-backhaul guard fail the promised
    counter test? Does the rollout test prove more than heartbeat freshness?

## Severity and budget

P1: unsafe, would not compile, a test fails, or it would not work; blocks.
P2: wrong or missing; fixed without reopening. Required review of newly
changed security/root/termination/storage behaviour and census still applies.
P3: clarity/polish; follow-up, never another round.

Every finding names the invariant/trust boundary (fault family), verified
file:line evidence, failure scenario and concrete fix. Do not inflate P2 to
P1 to keep a review open. First round with no P1 stops. Two consecutive
rounds in the same fault family stop fixes; fourth round needs Paul.

## Output

Ranked P1/P2/P3 findings, then exactly one verdict:
READY (no P1/P2), READY AFTER FIXES (no P1; apply P2 without another round),
or NOT READY (one or more P1).

Do not edit repository files, post externally or spawn agents/reviewers.
No full test suites. Return the review on stdout only.
