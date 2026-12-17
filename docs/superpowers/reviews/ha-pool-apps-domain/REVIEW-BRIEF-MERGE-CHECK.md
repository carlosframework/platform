# Merge check and census verdict: ha-pool-apps-domain (#1091)

Read-only: change nothing, write nothing. This is a merge check, not another
review round. The branch was reviewed through tip b183660d5 (two rounds:
`ASTRA-CODE-R1.md`, `FABLE-CODE-R1.md`, `ASTRA-CODE-R2.md`, `FABLE-CODE-R2.md`
in this folder; plan `docs/superpowers/plans/2026-12-11-ha-pool-apps-domain-1091.md`).
Since then main (113 commits) was merged in at 72f2563b9, and the approved
runbook section was added at 2906e9687 (`docs/region-ha-runbook.md`, "Group
members: the apps domain").

## 1. Merge check

Did anything main changed between the old merge base (96a2192fd) and the
current one break what was reviewed? Look at:

    git diff 96a2192fd..origin/main -- internal/hostenv internal/host internal/edge internal/domains

and judge it against the branch's own diff (`git diff origin/main...HEAD`).
Specifically:

- hostenv: `PLATFORM_APPS_DOMAIN` in Optional and SharedKeys,
  `validateAppsDomain` at Assemble, Seed and AssembleGroup, and the Seed skip
  for an empty value. Did main add a door, a key list, a Seed path or a
  render path the value bypasses?
- the domains loop: `domainsLoopArms` gates `domainsLoop` before any public-IP
  lookup or store read. Did main add work to the loop, or a second DNS/TLS
  stamper, that runs on a member?
- the pending page's bucket look: `pendingNudges` limits `nudgeMiss` on a
  member to names under a static parent. Did main add another caller of
  `nudgeMiss`, or another request-driven bucket read on an unknown host?
- the member maintenance path: `localConfiguration` → `AssembleGroup` and
  agent start via `validateGroupEnvironment`. Did main change either so the
  apps domain is no longer validated, or so a member now refuses it?
- the edges-file publisher: a member's route rows stay unmarked for DNS.
  Did main change `dns_pointing` publishing or its readers?

Also check that the conflict resolutions are right: the census chain
(`internal/provision/testdata/plan14-root-reads-chain.tsv`, our overlay last)
and `internal/host/group_names_test.go` (our `edgesFileWriteClaims` hash,
main's hashes everywhere else).

## 2. Census verdict

The card is `docs/superpowers/notes/census-proposal-ha-pool-apps-domain.md`
(re-proposed on the merged base; claims in
`docs/superpowers/notes/census-claims-ha-pool-apps-domain.tsv`). Give a
verdict for each unit and each re-pinned envelope per the card's Review
paragraph.

## Output

For the merge check: findings as P1 (blocks the merge) / P2 / P3, each with
file:line and a concrete failure scenario, or "no findings". Then one census
line per unit and envelope: APPROVE or REJECT with one sentence.
