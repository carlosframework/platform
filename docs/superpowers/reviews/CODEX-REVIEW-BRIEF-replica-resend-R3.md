# Review brief: branch replica-resend (#1777), round 3 of 3

Repo carlos/platform, branch `replica-resend`, tip: the commit named in the
prompt. Under review: `git diff origin/main...HEAD`. Round 1's brief
(`CODEX-REVIEW-BRIEF-replica-resend.md`) still sets the change, the fixed
decision, items 1-6, severity, output and verdict rules. Read it first.

Earlier rounds: round 1 (Astra `CODEX-FINDINGS-replica-resend.md`, Fable
`FABLE-FINDINGS-replica-resend.md`), round 2 (Astra
`CODEX-FINDINGS-replica-resend-R2.md`). This is the last round in the
budget. First give one line per P1 and P2 from round 2: resolved, partly,
or not. Carry forward anything unresolved, then add new findings. Round-1
items already marked resolved in round 2 are not reopened without new
evidence; P3s are on the follow-up list.

Round 2 fixes:
- R2-1 (failed PING holds the write lock; `replicaChannelLost` -> `State()`
  waits): the attempt records `probeFailed` when the timer cancels on a
  failed check while the client is still there; the eject condition tests
  it first and ejects without calling `replicaChannelLost`. Test "hub writes
  stall" wraps the hub end of the tunnel; with the bypass removed it fails
  (bounded, no hang).
- R2-2 (sleep / code health): `TestReplicaHeadersDuringFailedPing` orders
  probe-start -> headers -> RoundTrip-return -> failed check with channels;
  `make code-health` passes locally.
- R2-3 (shared ping slot): the shared ping runs to ack or connection close
  (30 s backstop), so the slot stays taken while its writer can be blocked.
- R2-4: slow-live and black-hole tests call the real `pingReplica` through
  the `alive` seam and assert its result; the slow copy answers on the
  ping's success, the black-holed copies must fail it and leave the set.

Census: overlay regenerated; give the `internal/edge` envelope verdict on
this tip.

In round 3, a NOT READY also says whether the P1s share one cause, and
whether refusing the case up front or cutting the feature would remove them.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents. Do
not run full suites (`go test ./internal/edge -run TestReplica` is fine).
