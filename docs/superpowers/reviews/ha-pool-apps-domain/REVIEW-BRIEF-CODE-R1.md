# Branch review brief, round 1: ha-pool-apps-domain (#1091)

You are reviewing the whole branch `ha-pool-apps-domain` against `origin/main`
(merge base 96a2192fd). Read-only: change nothing, write nothing.

    git diff origin/main...HEAD -- internal/

## What the branch is for

Region HA group members (CARLOS_BOX_REFERENCE=group) should serve every
account's apps-domain wildcard names (`<sqid>.<apps>`, `<name>.<apps>`), not
only the canary account's static `CARLOS_WILDCARD_DOMAINS`. The way in: the
member's host.env may carry `PLATFORM_APPS_DOMAIN` (seeded per AWS region into
the shared SSM parameter), so the wildcard manager derives parents for pool
hosts. The plan, after three plan rounds and a scope cut, is
`docs/superpowers/plans/2026-12-11-ha-pool-apps-domain-1091.md` (rev 4). Read
it first; its D1-D6 are the decisions, and its Tasks 1-5 are what was built.
The runbook text (Task 4) is still in copy review and is not on the branch;
the rollout gate (D6) is operator procedure, not code.

## The code

- `internal/hostenv`: `PLATFORM_APPS_DOMAIN` in Optional and SharedKeys;
  `validateAppsDomain` refuses a malformed value in Assemble, Seed and
  AssembleGroup (D1).
- `internal/host/agent.go`: `domainsLoopArms`; members never arm the domains
  loop (D2 rev3: no StampHealth, no EdgeIPs fold from members).
- `internal/edge/pending.go`, `edge.go`: on a group member, the pending page's
  early home-map look (`nudgeMiss`, a bucket read) fires only for names under
  a static wildcard parent, so a stranger cannot drive bucket reads with
  invented names once the member answers the whole apps domain (D5).
- Tests pinning the issuer path, the member's own derivation, alias rows for
  local HA routes, and member/fixed-box serving of derived names (D3, D4).

## What to look for

1. Correctness: does each change do what the plan says, on every path (agent
   start via validateGroupEnvironment, maintenance via localConfiguration,
   Seed, Fetch)? Anything the plan promised that the code or tests miss?
2. Behaviour on boxes that are not members: fixed boxes, the hub, a box
   without the key. Nothing should change for them.
3. Tests: does each test fail if the behaviour it names is removed? Point out
   any test that passes vacuously.
4. Bucket budget: no new timer, no new poll, no read driven by request input.
5. Census (Astra only; Fable may skip). The card is
   `docs/superpowers/notes/census-proposal-ha-pool-apps-domain.md` and the
   claims `docs/superpowers/notes/census-claims-ha-pool-apps-domain.tsv`.
   Give a verdict for the unit and each re-pinned envelope
   (internal/edge, internal/host, internal/hostenv) per the card's Review
   paragraph: reject if the change lets root open, run, query or follow
   anything it did not before from a path or input a tenant, app or box agent
   can create, write or name, or weakens a check the basis relies on.

## Output

Findings as P1 (must fix before merge), P2 (should fix), P3 (nit), each with
file:line and a concrete failure scenario. Then a verdict: READY, READY AFTER
FIXES, or NOT READY. Astra adds a census verdict line per unit and envelope:
APPROVE or REJECT with one sentence.
