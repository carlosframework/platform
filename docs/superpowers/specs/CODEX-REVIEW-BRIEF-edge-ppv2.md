# Review brief: PROXY protocol v2 on the region HA NLBs (spec), round 3 of 3 (the last)

Repo carlos/platform, branch `design-edge-ppv2`, the commit named in your prompt.
Under review: `docs/superpowers/specs/2026-11-12-edge-proxy-protocol-design.md`.
Authorities (merged on main): `docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md` (§12),
`docs/superpowers/specs/2026-10-15-region-ha-two-box-regions-design.md`,
`docs/superpowers/specs/2026-11-10-fixed-edge-ingress-drain-design.md` (W6). Code at `origin/main` ae1b8cca.

You are an independent reviewer. Read the document, then the code it names, and check every claim against that code.
Background evidence (read only if useful): `~/.cache/lost-post/REPORT.md`, `~/.cache/drain-syn/REPORT.md`,
live NLB attributes in `~/.cache/ppv2/aws/`.

## Fixed: do not re-argue

- Paul approved the direction: client IP preservation off plus PROXY protocol v2 on both TGs of each region NLB,
  edge parses on :80 and :443 trusting only the NLB's private addresses. Cross-zone off is NOT an option.
- Design only; no infra change is part of this review.
- Decided after round 2 under stopping rule 2 (spec §14, §11): option A, PROXY protocol is one-way
  (rollback ends at S1, PPv2 never goes off); keep the A21 hairpin redirect; direct aws rollback only for
  preservation ON; timing as in §11. The cost (no build below vN on an NLB target after A80) is accepted.
  Report only mechanisms that fail to honour these, not the choices themselves.

## What to check

1. The trust rule (§4.2): can any party other than the NLB get a header trusted? Tenants on boxes in the VPC,
   cross-region backhaul to members' public 443, fixed boxes' EIPs, hairpin, health checks.
2. The cutover states (§6.2): is every new connection handled correctly in S0, S1 and S2 and across each
   single-attribute step, including propagation where nodes disagree? Is S3 really unreachable or bounded?
   Is the S1 "ignore untrusted header" rule safe?
3. Blocking (§4.3): does anything on net/http's accept goroutine (ConnContext, ConnState, hairpin Accept,
   connDrain) call RemoteAddr or Read on a wrapped connection? Check Go 1.26 net/http and crypto/tls.
   Interaction with Server.Shutdown / W6 CloseIngress for connections still reading a header.
4. §5: is any client-address reader missing, or one that reads the socket rather than r.RemoteAddr?
5. §4.6 (rev 2): a trusted connection without a client address answers only the health check. Can any other
   request on it reach routing, limits, analytics or forwarding?
6. Tofu (§8): attribute names and in-place updates in the AWS provider; the group.tf precondition change;
   the ENI data source; ordering against the pinned module refs in the two roots.
7. Host-env delivery (§6.1): do members and fixed boxes really get the key the way the spec says?
8. Witness (§10): does it prove the fix and the zero-downtime claim as far as the spec claims?

## Round 3

Earlier rounds: round 1 `docs/superpowers/specs/ASTRA-FINDINGS-edge-ppv2-R1.md` (NOT READY: P1 F1, six P2s),
round 2 `docs/superpowers/specs/ASTRA-FINDINGS-edge-ppv2-R2.md` (NOT READY: P1 F1 again, two P2s). The spec's
§12-§14 give each disposition.

First give one line per P1 and P2 from round 2: resolved, partly, or not. Carry every unresolved or partly
resolved finding forward, then add new findings. The verdict covers everything outstanding.

Rev 4 answers F1 with option A: allowed moves S0->S1, S1->S2, S2->S1 only (§6.2, §6.3); the trust-violation
metric and alarm for the whole armed lifetime (§4.5, §8.1); `close-trusted` containment (§4.7, §6.5); and the
cost section with a box-side activation guard and release/roll checks (§7.3). Check in particular: can any
allowed move, mid-propagation, put a node in S3? Is the alarm's signal real in S3? Does close-trusted close
every connection that could carry a forged identity? Does the activation guard cover every way a binary
reaches a target (apply, rollback, install-channel at member boot, channel pointers)?

This is round 3. A NOT READY must also say whether the P1s share one cause, and whether refusing the case up
front or cutting the feature would remove them.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section, the problem, the evidence (file:line, verified), the failure
scenario, a concrete fix and the invariant or trust boundary it breaks (its fault family). End with exactly one
verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test
suites. Do not make any AWS call that changes anything.
