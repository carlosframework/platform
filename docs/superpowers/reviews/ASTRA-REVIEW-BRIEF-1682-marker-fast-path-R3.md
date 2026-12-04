# Review brief: branch fix/1682-marker-fast-path (spec rev 3 + code), round 3 of 3

Repo carlos/platform, branch `fix/1682-marker-fast-path`, base main 1f8c8874a.
Under review: the spec `docs/superpowers/specs/2026-12-04-marker-fast-path-design.md` at rev 3 and the whole diff `1f8c8874a..HEAD`, plus the census card `docs/superpowers/notes/census-proposal-1682-marker-legs.md`.
Authorities on main: `internal/host/changeindex.go` (passLegs.run), `internal/host/instancesfloor.go`, `internal/host/runs.go`, `internal/host/runrelay.go`, `internal/host/interactive.go`, `internal/host/movespass.go`, `internal/provision/run.go` and `internal/provision/interactive.go` (RunAdmit, InteractiveAdmit), AGENTS.md ("Stopping rules", "The census").

You are an independent reviewer. Read the spec, then the diff and the code it names, and check every claim against that code.

## Fixed: do not re-argue

- Paul chose option 3 (2026-12-04): this change (legs right after reconcile, one dispatch wrapper, per-worker lock, bounded store calls) now; an independent fast path only later and only if measurement says so. Do not ask for the fast path.
- Rev 3 is a new design for rounds 1–2's problem; their cached-eligibility findings do not apply (no cache exists). Round history and findings: `docs/superpowers/reviews/*-1682-marker-fast-path-spec-R1.md`, `*-R2.md`.

## What to check

1. **Reorder safety.** Runs and interactive legs now run before build states, telemetry, plans and moves in both the pass set and the floor. Does any of those stages produce something the legs (or consider, pickup, exec, session start) read in the same pass? In particular moves: can a run or session be picked before a move that, in the old order, would have started first and changed the outcome? Cite RunAdmit/InteractiveAdmit and the moves start gates.
2. **Session ordering.** Is `dispatch` the only path to `consider`? Does the per-host newest-marker rule refuse every older session that could cancel a newer one, while never refusing the session the console currently holds (the same id again, or a genuinely newer one)? Is PickupBy a sound order for sessions admitted by one console, and what happens across consoles?
3. **Lock.** `passMu` around every consider, both workers: any deadlock (a consider path that re-enters pass, or a lock order against `mu`), any path that now holds it unbounded?
4. **Bounds.** Are the new deadlines (request read, bucket pickup CAS and read-back, closeInterrupted) safe: none of them reaches the launched run's or session's own context, and the relay box is untouched?
5. **Census.** Unit `runsWorker.pickupOwned` (body: bounded read) and the internal/host envelope: verdict per AGENTS.md "The census".
6. **Tests.** Do the guard tests (leg order, consider-only-through-dispatch) and the dispatch and lock tests bite? Is the one changed existing test (`TestInteractiveWorkerReaderGivesUpWhenReplacedDuringOpen`: the replacement is now built when it is admitted, after the first session) a faithful fix rather than a weakening?

## Round 3

Earlier rounds reviewed revs 1–2 (a different design). Give one line on whether each round-2 finding still applies to rev 3 (most cannot, as there is no fast path or cache). Then new findings. This is the last round in the budget: a fourth needs Paul's go.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3, each with evidence (file:line, verified), failure scenario, fix and fault family. Then the census verdict (unit and envelope). End with exactly one verdict: **READY**, **READY AFTER FIXES**, or **NOT READY**.

Do not edit files. Do not spawn reviewers or subagents of your own. Do not run the full test suites.
