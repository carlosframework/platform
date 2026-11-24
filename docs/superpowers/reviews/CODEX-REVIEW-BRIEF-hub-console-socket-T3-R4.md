# Review brief: Task 3, root's console fleet step, and the socket's identity, round 4 (narrow; approved by Paul, no fifth round)

Repo carlos/platform, branch `console-addr-from-install`, commit 5c78a1e4b2510951045f530df2286944393aad06.
Under review: the diff `79075f0cae57a0e8354b3404ce1f6c044c78066f..5c78a1e4b2510951045f530df2286944393aad06` in
`internal/edge/replicaconsole.go` (`dialConsoleFleet`, `newReplicaConsoleSocketProxy`,
`routeReplicaConsole`, `consoleFleetSource.ready`), `internal/edge/replicaconsole_peer_linux.go`,
`internal/edge/replicaconsole_peer_other.go`, `internal/edge/replicaconsole_socket_test.go`,
`internal/edge/replicaconsole_peer_rootrunner_linux_test.go`, `internal/edge/replicaconsole_scan_rootrunner_linux_test.go`, `internal/edge/replicaconsole_socket_linux_test.go`, `internal/edge/replicaconsole_socket_other_test.go`, `internal/host/consolefleet.go`,
`internal/host/consolefleet_test.go`, `internal/host/consolefleet_dropin_rootrunner_linux_test.go`.
Authorities: the spec `docs/superpowers/specs/2026-11-24-hub-console-address-from-install-design.md`
(§15 records Paul's cut of 2026-11-24) and the code on `main`.

You are an independent reviewer. This round is narrow: it checks that
Paul's cut closes the fault family, and that round 2's P2s are fixed.

## Fixed: do not re-argue

- **Paul's cut 3 (2026-11-24): check the peer.** Before the edge writes
  anything to the console's fleet socket, one dial function proves with
  `SO_PEERCRED` that the listening process runs as root's recorded
  console uid. Report only mechanisms that fail to deliver that.
- Everything else in the design (spec §12, §14) and the earlier rounds'
  dispositions (spec §15).

## What to check

Round 3 (`docs/superpowers/reviews/CODEX-FINDINGS-hub-console-socket-T3-R3.md`)
found three P1s. Paul approved this fourth round with these fixes (spec
§15):

1. P1-1: the route scan skips a console route whose socket is under
   `/run/carlos-console`, and for any other socket route builds a proxy
   (`newRouteScanSocketProxy`) whose dial refuses a listener whose
   kernel-reported name (`getpeername`) is under `/run/carlos-console`,
   whatever path reached it. Does any path from a box call to the fleet
   socket now skip `dialConsoleFleet`'s peer check?
2. P1-2: root refuses `exclusive` when the console's uid is 0. With a
   non-root console uid, can a listener carrying that `SO_PEERCRED` uid be
   anything but a process that ran as that uid (or root, which is trusted)?
3. P1-3: success tests are Linux-only; refusal checks run elsewhere.
4. Do the new regression tests fail if each fix is removed?

Give one line per round 3 finding: resolved, partly, or not. Then new
findings. There is no fifth round: a P1 here stops the work for Paul.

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

Findings ranked P1, P2, P3. Each gives the problem, the evidence
(file:line, verified), the failure scenario, a concrete fix and the
invariant or trust boundary it breaks (that is its fault family). End with
exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed. Say whether the P1s share one
  cause, and whether refusing the case up front or cutting the feature
  would remove them.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
