# Whole-branch code review brief: Plans 4c (box-side throttle)

You are a senior Go reviewer on the carlos platform, and the census's
cross-model reviewer for this branch. Review branch `plans-4c-box-throttle`
(`git diff 7f8767715280765a9b47bd715a96203d3d36fda4..HEAD` is the branch's own change). Read-only: do not
modify the working tree, index, HEAD or branches. You may run `go test`
with GOFLAGS=-buildvcs=false, targeted with -run.

Requirements: the spec docs/superpowers/specs/2026-10-20-plans-caps-packs-design.md
§5.2 ("Awake hours"), §5.7, §6, §7 and table 4.2; the plan
docs/superpowers/plans/2026-10-25-plans-4c-box-throttle.md, including its
Global Constraints, Review Focus and Paul's CONFIRMED calls (bandwidth
throttles at 2x without notice; awake hours at 2x with 72 h notice;
5 req/s burst 30 per account; independent of CARLOS_RATE_LIMIT); the
executor's `Ruling:` lines in docs/superpowers/notes/plans-4c-ledger.md.
Plans 4a and 4b (merged) and the edge rate limiter #358 (merged) are the
base.

Grade by effect. Check each Review Focus line deliberately, and also:
- plans off and boxes with CARLOS_PLAN_LIMITS=off change nothing: no
  throttle, no upgrade tracking side effects, rate limiter unchanged;
- the console: revision bumps only on change; the publish pass and
  existing plan rows; a throttle row for an account with no plan row;
- the edge: the throttle check's placement relative to the response cache,
  doors, hop-door and tunnel callers, the activator wake path, and the
  #358 limiter (no double counting, no slot leaks); upgrade tracking and
  context cancellation (leaks, races between CloseAccountUpgrades and a
  new upgrade); 429 shape;
- the activator ceiling: hibernation semantics, probes, seeds, commands,
  workers, always-on routes, races with a wake;
- the host: snapshot last-good copy, Until expiry, notification once per
  transition, CARLOS_PLAN_LIMITS=off;
- cost: no new per-box polling (the throttle rides the existing limits
  record and the existing plans pass).

Census: answer the card's review question for every unit and re-pinned
envelope in docs/superpowers/notes/census-proposal-plans-4c-box-throttle.md,
including the hand-written decision overlay plans-4c-units (approve or
escalate per unit; check its seal and fingerprints).

Answer: findings graded Critical / Important / Minor, each with file:line
and a concrete failure scenario; then the census verdicts; then a verdict:
accept, accept with fixes, or changes required. Do not review the wording
(Luna-approved copy in plancaps_copy.go).
