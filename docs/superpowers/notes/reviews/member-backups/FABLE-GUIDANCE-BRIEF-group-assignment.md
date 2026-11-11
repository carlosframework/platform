# Guidance brief for Fable: who drills which instance on group boxes

Context: slice 2a of `docs/superpowers/specs/2026-11-11-member-backups-design.md`
arms a nightly restore drill on every box. On group (region HA) boxes every
box adopts every host of the region, so exactly one box must test each
host. Plan: `docs/superpowers/plans/2026-11-11-member-backups-slice2a.md`
rev 3, Task 2 and Task 5 (marked P2-9). Astra's round 2 finding that
forced this is R1-9 in
`docs/superpowers/notes/reviews/member-backups/CODEX-FINDINGS-member-backups-plans-R2.md`.
Paul chose to build an authoritative assignment source now rather than
defer group boxes.

The design in rev 3: the agent, every 5 minutes, runs the same per-host
view function it gives the HA duties (`internal/host/agent.go:1267`,
`Edge.DutySnapshot` / `SidecarDutySnapshot`, `internal/edge/wakeplacement.go`)
over every HA route, takes `boxchoice.HRW(host, Serving refs)` (today's
`dutyHRW`, `internal/activator/haduties.go:401`), and writes the result to
`<data>/monitor/verify-assign.json`. The nightly oneshot drills only hosts
assigned to its own ref; stale, missing or unusable assignments become
`not_reached`/`no_assignment`, which the 7-day coverage alert eventually
surfaces.

Questions:
1. Is this sound? Will boxes in one region compute the same winner for a
   host from their own edges snapshots, and what happens when they
   disagree briefly (a host drilled twice, or by none, for a night)? Is
   that acceptable, or does it need more?
2. Is reusing the HA duty's evidence and HRW the right call, or is there a
   simpler, more authoritative source already in the repo (verify in the
   code)? Could it be simpler still, e.g. the box holding the host's
   lease or last release marker drills it?
3. Failure modes we are missing: draining boxes, a box joining or leaving,
   sidecars, hosts only some boxes advertise, a quiet region, clock skew.
4. Is the end-to-end test in Task 2 (edges-file fixture through
   `computeAssignment` to the drill) the right proof?

Verify claims against the code (file:line). Under 700 words: a verdict
(SOUND, SOUND WITH CHANGES, or RETHINK), then numbered recommendations,
most important first. Read-only: change no files. Do not spawn other
models.
