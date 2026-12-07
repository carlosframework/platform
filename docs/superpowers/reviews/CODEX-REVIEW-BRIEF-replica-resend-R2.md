# Review brief: branch replica-resend (#1777), round 2 of 3

Repo carlos/platform, branch `replica-resend`, tip: the commit named in the
prompt. Under review: `git diff origin/main...HEAD` (the branch now merges
current main). Authorities: `docs/superpowers/specs/2026-11-01-stateless-replicas-design.md`
§6.3 as on main; the branch adds one paragraph to it.

Everything in round 1's brief (`CODEX-REVIEW-BRIEF-replica-resend.md`)
still applies: the change, the fixed decision, items 1-6, severity, output
and verdict rules. Read it first.

## Round 2

Earlier rounds: round 1 had two reviewers, Astra
(`CODEX-FINDINGS-replica-resend.md`) and Fable 5.2
(`FABLE-FINDINGS-replica-resend.md`). First give one line per P1 and P2 from
both files: resolved, partly, or not. Carry forward anything unresolved at
its severity, then add new findings. P3s are on the follow-up list; do not
reopen them.

What changed since round 1:
- merged origin/main; the change was re-applied on main's transport
  (`replicaReach`, per-attempt body views, handoff and warm-up untouched);
- `GotFirstResponseByte: stopTimer` in the attempt trace;
- `TunnelHub.pingReplica` shares one in-flight ping per `tunnelConn`
  (`livePing`), each caller waiting to its own deadline;
- tests: slow live copy answers at 6.5 s; `TestReplicaHeadersWinTimerRace`
  rewritten to stream a 200 body across a failing check;
  `TestReplicaHeadersDuringFailedPing` added. Both race tests were watched
  to fail with their guard removed.
- census overlay regenerated on main's chain
  (`docs/superpowers/notes/census-proposal-replica-resend.md`); give the
  envelope verdict again on this tip.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents. Do
not run full suites (`go test ./internal/edge -run TestReplica` is fine).
