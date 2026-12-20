# Review brief: edge image resizing plan 2, Task 6 (delivery, units and arming), round 1 of 3

Repo carlos/platform, branch `edge-image-resize-2`, commit d014f6ffef827e0677ae4a9da4575999917a3b85.
Under review: the diff `1042c54d375577664470ba01fbc91c57b93c32c4..d014f6ffef827e0677ae4a9da4575999917a3b85`, which is Task 6 alone:
`internal/host/imageensure.go`, `internal/host/units/carlos-image.socket`,
`carlos-image@.service`, `carlos-image-ensure.service`, the one `Wants=` in
`carlos-edge.service`, the changes to `internal/host/imagearm.go`,
`claimunit.go`, `systemunits.go`, `internal/managedboot/units.go` and
`system.go`, their tests, and the parity rows.

Authorities: `docs/superpowers/specs/2026-11-10-edge-image-resize-design.md`
§8 and §9, merged on main; plan 1
(`docs/superpowers/plans/2026-11-10-edge-image-resize-plan-1-edge.md`,
merged, with its arming in `internal/host/imagearm.go` and its edge side in
`internal/edge`); and plan 2's Global Constraints and Task 6
(`docs/superpowers/plans/2026-11-10-edge-image-resize-plan-2-engine.md`,
on this branch; Task 6 there ends with "Built (2026-12-18)", the choices the
task left open). The helper itself, `image-helper/`, and the pin in
`internal/imagehelper/pin.go` are Tasks 3 to 5 and not under review.

You are an independent reviewer. Read the documents, then the code, and check
every claim against the code. The models for this task are on main and
merged: `internal/host/runscensure.go` and `carlos-runsc.service` (a pinned
file fetched by root), and `carlos-dbread.socket` with `carlos-dbread@.service`
(a per-connection worker that decodes tenant bytes).

## Fixed: do not re-argue

- The helper is an optional Rust program, not part of `carlos`, pinned by
  sha256 and fetched only by a box that asks (Paul, 2026-12-14; plan 2's
  opening note).
- Tasks 3 and 4 closed without a fourth review round (Paul, 2026-12-18;
  plan 2's review log).
- The limits under real systemd (Task 6 Step 3) are checked at R3 on the
  dev box, not here.
- No helper is published yet, so the pin is empty and no box resizes until
  R0. Review the code for the day it is not.

## What to check

1. **Root's inputs (census rules).** `carlos system image-ensure` runs as
   root. Can a tenant, an app or the box agent make it fetch, write, rename,
   remove or start anything it otherwise would not? Its inputs are
   `/etc/carlos/host.env`, the pin compiled into the binary, the deployment
   bucket (or the fleet door) and `/var/lib/carlos-image`. Check the
   directory check, the handling of a link or another file type at the
   helper's path, the `.next` temporary, the rename and the sync, and the
   unasked path that removes the file.
2. **The worker's sandbox.** `carlos-image@.service` decodes untrusted
   pictures. Compare it with `carlos-dbread@.service`: is anything of the box
   readable or writable to it, can it reach a network, can it outlive
   `RuntimeMaxSec` or take more than its memory? Does `BindReadOnlyPaths=` of
   one file under `TemporaryFileSystem=/var/lib:ro` with `DynamicUser=yes`
   work as written, and does a worker keep its file across a rename?
3. **Who reaches the socket.** It is `carlos:carlos 0600` under
   `/run/carlos`, which every tenant unit hides. Is that true of every unit
   that runs tenant code today, including the claim-bound and gVisor ones?
4. **`MaxConnections` equals the edge's slots.** The render in
   `claimUnitContent`, read with `sandboxEnvironmentValues`, against the
   agent's `imagewire.SlotsFrom(os.Getenv, runtime.NumCPU())`. Look for a
   host.env, a CPU count or an install path (bootstrap, `system apply`, the
   adopt pass, an older updater installing this release) where the two
   differ, and say which way: a socket that admits more than the edge's
   admission is worse than one that admits fewer. The adopt pass's
   `NeedDaemonReload` question; whether a `daemon-reload` alone puts a new
   `MaxConnections` into effect on a listening socket (the plan defers the
   live check to R3; say if you know otherwise).
5. **The adopt pass stays quiet.** An armed box must make no systemctl call
   and write no file on a pass with nothing to change. Can the new
   comparison flap?
6. **Arming.** `armEdgeImageResize` now asks for as long as the agent runs.
   Check that it cannot arm on an engine other than the pinned one, that it
   ends with the agent and with the edge's shutdown, that it does not hold
   anything the serving path needs, and that it logs a bounded amount.
7. **Managed fleets and groups.** The socket and installer are maintenance
   units and the worker is gated. Can a box that is not admitted start a
   worker, or a group member install or start something outside its
   maintenance permit?
8. **The tests.** Does each prove what its name says, and would it fail
   without the behaviour? The existing tests changed here (counts of the
   adopt pass's questions, the embedded unit list, the tenant carriers, the
   runsc fixtures now rendering the socket): is each change the least that
   keeps its point?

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

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
