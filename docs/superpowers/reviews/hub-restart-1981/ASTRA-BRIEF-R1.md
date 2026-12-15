# Review brief: branch hub-restart-1981, round 1 of 3

Repo carlos/platform, branch `hub-restart-1981`, commit named in the
reviewer's prompt. Under review: the diff `origin/main..hub-restart-1981`
(one change commit, plus this brief).
Authorities: the code on main; discussion #1981 (the incident and the
plan); AGENTS.md ("The census", "Stopping rules").

You are an independent reviewer. Read the diff, then the code it touches
and calls, and check every claim in the commit message against that code.

## What happened (evidence, fixed)

Every instance unit template is `BindsTo=carlos-edge.service`. The unit
comment says that is stop-only, but systemd propagates a restart of the
edge to bound units as a stop and then a start. On an agent restart
(`restartEdge`, internal/host/systemapply.go, and Restart=always) every
awake instance came back ~60 ms after the new edge started, with nobody
having asked. The new agent's startup sweep
(`instancectl.Server.handleSweep`) then stopped them one at a time under
the client's 60 s `DeadlineSweep`; on a hub with 15 awake instances the
sweep ran out, marked nothing swept (`startupSwept`), and sites waited
about two minutes.

Ruled out: stop-then-start of the edge. carlos-edge.service holds the
hub's :80/:443 in systemd's file-descriptor store, which a stop releases
(FileDescriptorStoreMax=2, never FileDescriptorStorePreserve=yes), so
connections would be refused during the gap.

## What the change does

1. The root control service marks each instance unit it starts:
   `guardStarts` (its single systemctl choke point) and the egress
   asserter's try-restarts call `markStarts`, which creates an empty file
   `/run/carlos-control/started/<unit>` for every `carlos-instance*` unit
   named by a start verb, before systemd is asked. A mark that cannot be
   written refuses the start. Control creates the directory (0700) at
   start-up (`EnsureStartMarks`); with no directory nothing is marked.
2. Every edge-bound instance template gains
   `ConditionPathExists=|/run/carlos-control/started/%n` and
   `ConditionPathExists=|!/run/carlos-control/started`: it starts only if
   marked, or if the directory is absent (boot before control runs; a
   release that writes no marks).
3. carlos-edge.service gains
   `ExecStartPre=-+/usr/bin/find /run/carlos-control/started -mindepth 1 -maxdepth 1 -delete`:
   the edge's start forgets every mark before any start job ordered
   after it can run, so systemd's own relaunch finds no mark and the unit
   stays inactive with a skipped condition (not failed; the edge's restart
   job still succeeds). Verified on systemd 257 with throwaway user units.
4. An agent that gave up its startup sweep logs that it is unswept every
   minute (`remindUnswept`), not once.

Measured with throwaway user units on docs-t1 (15 instances, 3 s drain
each, the sweep stopping serially as today): first site served 48.6 s
after the restart began before the change, 3.2 s after.

## What to check

1. Every path that starts an edge-bound unit: does each go through
   `guardStarts` or the egress asserter's wrapped systemctl, so it is
   marked? Look for other systemctl callers in instancectl (claims, seeds,
   tty, cmd, gens, gVisor, probes, legacy start) and in internal/host or
   internal/activator that start `carlos-instance*` units directly. An
   unmarked start with the directory present is a unit that silently
   never starts (systemctl exits 0 on a skipped condition).
2. Ordering: can a bound unit's start job run before the edge's
   ExecStartPre has emptied the directory, in a restart, a
   Restart=always auto-restart, a boot, or `restartEdge` after
   `restartInstanceControl`? Can a mark for the NEW agent's start be
   deleted by the ExecStartPre (a start requested before the edge's
   start job has finished)?
3. Rollback and mixed versions: an old control process with the new
   units (the window between `installUnits` and `restartInstanceControl`,
   a rollback, a control restart that fails), and new control with old
   units. Name any state in which an agent's requested start is skipped.
4. Requirements from the coordinator, each to be true:
   (a) on a fleet box every app and worker unit is bound to the edge and
   the new agent restarts workers: a worker must come back, no later than
   today, and the 18 s stop must be unchanged; (b) a box reboot and a cold
   agent start (no previous edge) still start always-on and rootfs
   instances as today; (c) a wake the new agent asks for in its first
   second is not refused by anything reading the old edge's identity.
5. `%n` and file names: escaped instance names (`\x2d`, `:` in worker
   units) must match what control passes to systemctl.
6. Security: the directory is under /run/carlos-control (root, hidden
   from instances by InaccessiblePaths). Can a tenant, an app or the
   agent (uid carlos) create, remove or name a mark, or make root follow a
   link there (find -delete as root; OpenFile as root)?
7. Census: the card is
   `docs/superpowers/notes/census-proposal-hub-restart-1981.md`. Give a
   verdict for each unit and each re-pinned envelope (`internal/host`,
   `internal/host/units`, `internal/instancectl`), per AGENTS.md "The
   census".
8. Tests: `internal/instancectl/startmarks_test.go` and
   `TestUnsweptAgentKeepsSayingSo`. Do they pin the behaviour above, and
   fail without the change?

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
family). Then the census verdicts. End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites; targeted `go test -run` on the
changed packages is fine.
