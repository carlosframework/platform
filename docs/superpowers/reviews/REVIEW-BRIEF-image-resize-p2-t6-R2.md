# Review brief: edge image resizing plan 2, Task 6 (delivery, units and arming), round 2 of 3

Repo carlos/platform, branch `edge-image-resize-2`, commit cd8e663af (the fixes; this brief follows it).
Under review: the diff `d014f6ffe..cd8e663af`, the fixes for round 1
(`docs/superpowers/reviews/REVIEW-FINDINGS-image-resize-p2-t6-astra-R1.md`),
and Task 6 as a whole at cd8e663af (`1042c54d3..cd8e663af`) where a fix
reaches beyond the lines it changed.

Authorities as in round 1 (`REVIEW-BRIEF-image-resize-p2-t6-R1.md`): spec
§8 and §9, plan 1, and plan 2's Global Constraints and Task 6. Plan 2's
review log now has a "Task 6" section with each round-1 finding's
disposition; read it first.

You are an independent reviewer. Check every claim against the code.

## Fixed: do not re-argue

- Everything in round 1's "Fixed" list.
- **R1 P1-1 is declined**, with the reason in the review log: a flat tenant
  runs as the agent's own uid with `/run/carlos` writable
  (`internal/host/layoutleg.go`, "Why flat is not an admission default"),
  so it already reaches every co-resident tenant's files and every
  agent-only socket, the db-read worker's included. "No untrusted flat
  code" is the platform's open item #370, with Paul. Raise it again only if
  this task makes a flat tenant able to do something it could not already
  do as the agent's uid.
- **A group box has no image resizing** in this version: the installer is
  masked there with the other automatic units, and does nothing if run by
  hand.
- R1 P2-2's "preserve the installed count when host.env cannot be read" is
  taken as "render the shipped 1": fewer jobs than the edge admits, never
  more. A box whose host.env cannot be read is broken in other ways too.
- The live systemd checks are at R3; the review log's Task 6 Step 3 lists
  them, including round 1's new ones.

## What to check

1. **Each round-1 fix.** Is it complete, and does its test fail without it?
   In particular:
   - P1-3: `imageEnsure.run` and `install` check `current` before the
     rename and at the end. Is there an order of an update, a rollback or a
     host.env change against a run in flight that still leaves the box
     serving pictures under the wrong engine, or listening when unasked?
     `imageEnsureCurrent` compares `/proc/self/exe` with
     `/opt/carlos/carlos` and re-reads host.env: is that the right identity
     for how a release is installed and rolled back
     (`internal/host/systemapply.go`)?
   - P1-4 and P2-2: the socket's count on every install path (bootstrap
     live and staged, `system apply` install and rollback, the adopt pass,
     an older carlos copying what this one staged).
   - P1-5: `groupAutomaticUnits` now includes the installer. Does that
     change anything else that reads the list (bootstrap's enable list,
     `installUnits`, the adopt pass's arming), and is the edge's `Wants=`
     of a masked unit harmless?
   - P2-3: cleanup through a checked directory, reuse through
     `execsandbox.OpenRootFile`.
2. **What the fixes broke.** The adopt pass must still make no call and
   write no file on a converged box; the changed fixtures in
   `runsc_update_dirs_linux_test.go` and `systemunits_test.go`: is each
   change the least that keeps the test's point?
3. **The sandbox lines.** `TemporaryFileSystem=/tmp:ro /var/tmp:ro
   /dev/shm:ro /dev/mqueue:ro` beside `DynamicUser=yes` (which implies
   `PrivateTmp=yes`), `PrivateIPC=yes`, `KillSignal=SIGKILL`, and
   `TriggerLimitIntervalSec=0` on the socket. Say if systemd 257 resolves any
   of them other than as the comments say.

## Severity

As in round 1: P1 blocks merge (unsafe, would not compile, a test fails,
or it would not work), P2 is fixed without reopening, P3 is a follow-up.
A P1 states its failure scenario and the evidence (file:line). Do not raise
a P2 to P1 to keep the review open. Name each finding's fault family, and
say if it is one round 1 also had.

## Output

Findings ranked P1, P2, P3, each with the problem, the evidence
(file:line, verified), the failure scenario, a concrete fix and its fault
family; then which round-1 findings you mark resolved. End with exactly one
verdict: **READY**, **READY AFTER FIXES** (no P1; the P2s listed), or **NOT
READY** (the P1s listed).

Do not edit files other than your findings file. Do not spawn subagents. Do
not build or run tests.
