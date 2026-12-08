# Review brief: app alerts addendum (#1790), round 3 of 3

Repo carlos/platform, branch `app-alerts-1790`, the commit that adds this brief
(rev 3 of the addendum).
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
- The scope cut under stopping rule 2 (coordinator 8a3d302, 2026-12-07, recorded
  in the addendum §11 and on discussion #1790): slice 1 is Copy unhealthy alone;
  Errors is slice 1b, judged PER BOX and counted WHERE THE APP IS SERVED, with two
  stated blind spots (low-traffic apps spread across boxes; 5xx a sending edge
  makes itself when a hop fails). Do not ask for fleet-wide Errors or ingress
  counting back; report only mechanisms that fail the narrowed design.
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

## Round 3 (the last)

Earlier rounds: round 1 on rev 1 (3bc2a7f05) and round 2 on rev 2 (c8c7cdd6b):
`docs/superpowers/reviews/CODEX-FINDINGS-app-alerts-addendum-R1.md`,
`FABLE-FINDINGS-app-alerts-addendum-R1.md`,
`CODEX-FINDINGS-app-alerts-addendum-R2.md`,
`FABLE-FINDINGS-app-alerts-addendum-R2.md`.

First give one line per round-2 P1 and P2 (both files): resolved, partly, not, or
lapsed with the scope cut. Carry every unresolved finding forward at its current
severity, then add new findings, each with its fault family. Focus: the
copySignal invariant and function (§3.3), the readability rule (§3.4), and the
per-box Errors judgement (§4.3), including idempotent ingest, expiry and app
lifetime. In round 3 a NOT READY also says whether the P1s share one cause, and
whether refusing the case up front or cutting the feature would remove them.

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
