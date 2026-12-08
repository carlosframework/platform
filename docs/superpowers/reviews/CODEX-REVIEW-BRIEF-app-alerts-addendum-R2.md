# Review brief: app alerts addendum (#1790), round 2 of 3

Repo carlos/platform, branch `app-alerts-1790`, the commit that adds this brief
(rev 2 of the addendum).
Under review: `docs/superpowers/specs/2026-12-07-app-alerts-addendum.md`.
Authorities: `docs/superpowers/specs/2026-10-30-fleet-alerts-and-traffic-design.md`
(merged), `docs/superpowers/specs/2026-11-01-stateless-replicas-design.md`
(merged), the code on this branch (== main 345d85ade). Do not review against
unmerged branches. The addendum deliberately does not depend on the unmerged
`fleet-alerts-2-traffic` branch; it adopts two of Paul's rulings recorded in
amadan discussion #497 (quoted in the addendum §2, §4.1, §4.3).

You are an independent reviewer. Read the addendum, then the code it names,
and check every claim against that code.

## Fixed: do not re-argue

- Paul's go for #1790 (2026-12-07): build the parent spec's Plan 3 alerts
  (down, errors, too busy, slow) plus copy unhealthy and per-app thresholds.
- Constraints from the brief: no new probes and no new per-box polling;
  counters ride existing per-box writes; S3 request budget stated.
- #497 rulings 9 and 10 (fleet 5xx closes itself an hour after the last
  crossing and never clears on missing data; traffic counted once, at
  ingress, by final status). Report only mechanisms that fail to honour them.

## What to check

1. Copy unhealthy (§3): is `BoxMetrics.ReplicaCopies` in the hub's heartbeat
   really the right and only needed source? Check the prober state machine
   (`internal/edge/replicaprober.go`) against the claim that a box restart or
   deploy swap shorter than N cannot fire, given `state_since` resets on every
   State change. Any path where a copy reads `down`/`failed` for minutes in
   normal operation (drain, retire, hub restart, tunnel reconnect storms,
   assignment changes)? Any path where a genuinely dead copy never reads
   down/failed (stuck in unknown or starting forever)?
2. Errors (§4): counting once at the visitor's edge via the reqrec counting
   point (`internal/edge/reqrecords.go`): double counts or misses (replica
   re-sends, backhaul, fleet public routes, held streams, websockets, static
   routes)? Judging with durable crossings: can a missing, late, repeated or
   forged window ever produce a false close or an invented crossing? Is the
   fleet-ownership trust check (§4.3) sufficient
   (see memory: bucket records are not a tenancy boundary)?
3. Engine fit: does the incident step (`internal/console/alertengine.go`,
   `alertengine_pass.go`, `alertsignals.go`) support what §3, §4.3 and §7 need
   (fleet rules defaulting off, a "no further reports" close for a
   non-gone member, per-app settings, gone members for copies)? Name any
   engine change the addendum hides.
4. Thresholds (§5) and no-traffic behaviour (§6): coherent, complete?
5. Request budget (§9) and heartbeat size (§4.2): honest? The status object
   cap is 1 MiB (`engineBoxBodyBytes`); what else is in the heartbeat today?
6. Slicing (§7): does slice 1 stand alone and give an operator value?

## Round 2

Earlier rounds: round 1 on rev 1 (3bc2a7f05):
`docs/superpowers/reviews/CODEX-FINDINGS-app-alerts-addendum-R1.md` (Astra)
and `docs/superpowers/reviews/FABLE-FINDINGS-app-alerts-addendum-R1.md`
(Fable). The round number counts every earlier review of this design under
any reviewer. The addendum's §11 maps each R1 fault family to where it now
lives.

First give one line per P1 and P2 from BOTH round-1 files: resolved, partly,
or not. Carry every unresolved or partly resolved finding forward at its
current severity, then add new findings. The verdict covers everything
outstanding. Stopping rule 2 applies: name the fault family beside each
finding, and say if a new finding is in the same family as a round-1 one.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a
P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section, the problem, the evidence
(file:line, verified), the failure scenario, a concrete fix and the invariant
or trust boundary it breaks (its fault family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn reviewers or subagents of your own. Do not run
the full test suites.
