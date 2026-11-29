# Review brief: public shares (`carlos share`) design, round 2 of 3

Repo carlos/platform, branch `public-share`, commit 3b98b6a045743776de88eedbc33da3b1f6440998.
Under review: `docs/superpowers/specs/2026-11-28-public-share-design.md`.
Authorities: `docs/superpowers/specs/2026-11-10-linked-deployments-design.md`
(built in 01d6ca782), `docs/superpowers/specs/2026-10-30-tunnel-websockets-design.md`,
`docs/superpowers/specs/2026-10-30-devbox-mode-design.md`,
`docs/superpowers/specs/2026-11-25-hub-ha-design.md`, and AGENTS.md. All
merged on main. Do not review against unmerged branches; if this work needs
one, say so as a P1 and stop.

You are an independent reviewer. Read the document, then the code it
names, and check every claim against that code (line citations are to
origin/main at e210550b1, which is this branch's base).

## Fixed: do not re-argue

- Paul asked for a public share through Carloku (2026-11-28). The command
  name `carlos share`, a URL under the account's own apps domain, an
  outbound-only tunnel, and auth through the member's CLI login are the
  brief, not choices to revisit.
- The defaults and switch in §5 and §10 are listed for Paul. Report only a
  mechanism that fails to enforce them, not a preference for other numbers.

## What to check

1. The central claim (§2.1): a share can be a link of kind `share` with
   one publication, with **no change** to internal/edge, internal/host or
   internal/registry. Check the hub's link verdict, the link proxy, channel
   auth and the forward row against that: does anything on the hub assume
   a link's home is a CARLOS box (for example headers the home link
   handler needs, `ClaimHomeLink`, the edge pinned pipeline), so that a
   bare `tunnelclient.Loop` plus `httputil.ReverseProxy` in the CLI would
   fail to serve, or serve unsafely? Do WebSocket upgrades work with a
   plain ReverseProxy behind `tunnelclient.Serve`?
2. The trust boundary (§3 anti-goals, §6): can the share credential (a
   `PrincipalLink`) reach anything beyond its link's doors and channel?
   Can a share hold any hostname other than its one platform name? Can
   public traffic reach anything on the member's machine other than the
   named target?
3. The person-only mint door (§4.1) and AGENTS.md's "a credential never
   mints a credential": is the spec's reading right, given
   `internal/console/svcroutes_test.go` (closedDoors, mintDoors) and the
   existing person mints?
4. Ending (§4.4, §6.5): does reusing `unlink` (accountlinks.go:316) from a
   sweep, the CLI's `DELETE /api/link`, the owner's Unlink and an operator
   stop actually revoke the credential, close the channel and remove the
   forward row and app row in every case? Are the stated time bounds true,
   including when the registry is unreachable? Is "channel down longer
   than the grace" computable from what the console can read today?
5. Quotas (§4.1, §6.3): can a person exceed the live-share limit or the
   create budget by racing the door, or by minting share links that never
   publish? Is the count taken under the right lock?
6. TLS (§6.1): is it true no share orders a per-host certificate, given
   `internal/edge/wildcard.go` and `certwarm.go`?
7. Anything the spec claims exists that does not (functions, doors,
   headers, columns).

## Round 2

Earlier rounds: round 1, `docs/superpowers/specs/CODEX-FINDINGS-public-share-R1.md`
(against rev 1, f1b2cb82). The round number counts every earlier review of
this design, under any file name or reviewer. The spec's §12 maps each
round 1 finding to where rev 2 answers it; check the answer, not the map.

First give one line per P1 and P2 from round 1: resolved, partly, or not.
Carry every unresolved or partly resolved finding forward at its current
severity, then add new findings. The verdict covers everything
outstanding, round 1 included. Name the fault family beside each finding;
R1-1 (atomic limits), R1-2 (liveness evidence for termination) and R1-3
(durable revocation and truthful termination guarantees) are the families
to watch, since a second round in one of them stops the fixing.

Also check the new mechanisms for new failures: the conditional inserts
(§4.1, §4.3), the heartbeat and its grace (§4.2 step 6, §4.4), the skipped
pre-sync on a share's self-unlink (§4.3), and the request budget (§6.7).

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The
  census, and review of any newly changed security, root, termination
  or production-storage behaviour, still check the fix; see AGENTS.md,
  "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem,
the evidence (file:line, verified), the failure scenario, a concrete
fix and the invariant or trust boundary it breaks (that is its fault
family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

In round 3, a NOT READY also says whether the P1s share one cause, and
whether refusing the case up front or cutting the feature would remove
them.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
