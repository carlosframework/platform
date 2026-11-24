# Review brief: Task 3, root's console fleet step, and the socket's identity, round 3 of 3 (narrow)

Repo carlos/platform, branch `console-addr-from-install`, commit d370ead4a0bd941cde31c1d8c853de8b47b99dea.
Under review: the diff `79075f0cae57a0e8354b3404ce1f6c044c78066f..d370ead4a0bd941cde31c1d8c853de8b47b99dea` in
`internal/edge/replicaconsole.go` (`dialConsoleFleet`, `newReplicaConsoleSocketProxy`,
`routeReplicaConsole`, `consoleFleetSource.ready`), `internal/edge/replicaconsole_peer_linux.go`,
`internal/edge/replicaconsole_peer_other.go`, `internal/edge/replicaconsole_socket_test.go`,
`internal/edge/replicaconsole_peer_rootrunner_linux_test.go`, `internal/host/consolefleet.go`,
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

1. **The family** ("live socket ownership must follow the console's
   identity"): with the peer check, can any process other than one running
   as the console's recorded uid receive a byte of a box call through the
   socket? Consider: a foreign listener surviving a re-chown; connection
   reuse across a console restart or a changed record (keep-alives are
   off for the socket proxy); the uid reaching the dial (request context
   through `httputil.ReverseProxy` and `http.Transport`'s dial); a
   listener created by a process that then changes uid; any other path to
   the socket that skips `dialConsoleFleet`.
2. Is `SO_PEERCRED` on the dialling end the listener's credentials as
   claimed (Linux semantics), and is the non-Linux stub fail-closed?
3. Round 2's P2s: symlink and hard-link drop-ins repaired
   (`readConsoleFleetDropInAt`); the inactive-console directory refusal
   restored; numeric `User=`.
4. Do the regression tests exercise the real dial (not a seam) and would
   they fail if the check were removed?

## Round 3

Earlier rounds: `docs/superpowers/reviews/CODEX-FINDINGS-hub-console-socket-T3-R1.md`,
`docs/superpowers/reviews/CODEX-FINDINGS-hub-console-socket-T3-R2.md`.
First give one line per round 2 finding: resolved, partly, or not. Then new
findings. A fourth round needs Paul.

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
