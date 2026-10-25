# Whole-branch code review brief: Plans 4b (email and storage after-grace stages)

You are a senior Go reviewer on the carlos platform, and the census's
cross-model reviewer for this branch. Review branch `plans-4b-after-grace`
(`git diff c3a34e32f9b13d60456f22bafd756abb3a97a026..HEAD` is the branch's own change). Read-only: do not
modify the working tree, index, HEAD or branches. You may run `go test`
with GOFLAGS=-buildvcs=false, targeted with -run.

Requirements: the spec docs/superpowers/specs/2026-10-20-plans-caps-packs-design.md
§5.5, §5.6 and §6; the plan docs/superpowers/plans/2026-10-25-plans-4b-email-and-storage-stages.md,
including its Global Constraints, Review Focus and the two calls Paul
CONFIRMED (the email pause at 2x skips the notice wait; storage at 2x is a
hard ceiling); the executor's `Ruling:` lines in
docs/superpowers/notes/plans-4b-ledger.md. Plan 4a (merged) is the base:
plan_cap_state, afterGraceDue, the grace pass.

Grade by effect. Check each Review Focus line deliberately, and also:
- plans off changes nothing: no pause, no policy change, no record field;
  existing per-sender caps, rate pauses, manual pauses and scanning
  denies behave exactly as before;
- the account pause: races between SES events, an account with many apps,
  per-instance senders, a sender paused for another reason;
- resume: only plan and cap pauses from an earlier UTC day, never rate or
  manual; the hourly sweep cost;
- the storage policy: reads, lists and deletes still allowed; the
  anti-forgery and scanning denies intact; MinIO uses the same policy;
- convergence: set and clear idempotent; a regrant failure halfway (record
  marked, policy not rewritten); env stores; claim mode (claimAppCall);
- the banner and CLI stage lines match what enforcement does.

Census: answer the card's review question for every re-pinned envelope in
docs/superpowers/notes/census-proposal-plans-4b-after-grace.md. Give
approve or escalate per envelope.

Answer: findings graded Critical / Important / Minor, each with file:line
and a concrete failure scenario; then the census verdicts; then a verdict:
accept, accept with fixes, or changes required. Do not review the
wording (Luna-approved copy in plancaps_copy.go).
