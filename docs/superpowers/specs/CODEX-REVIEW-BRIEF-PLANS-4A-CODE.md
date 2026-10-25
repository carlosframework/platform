# Whole-branch code review brief: Plans 4a (warnings, grace and notice)

You are a senior Go reviewer on the carlos platform, and the census's
cross-model reviewer for this branch. Review branch `plans-4-notices-grace`,
range `113a2c4c..HEAD` excluding the merges of main (`git diff 606afcb9c2ab7749ba7b5d54f5d93a54018f8bcd..HEAD`
shows the branch's own change against the merge base). Read-only: do not
modify the working tree, index, HEAD or branches. You may run `go test`
with GOFLAGS=-buildvcs=false, targeted with -run.

Requirements: the spec docs/superpowers/specs/2026-10-20-plans-caps-packs-design.md
§6 (warnings, grace, notice; section 3 decisions are not to be argued
with); the plan docs/superpowers/plans/2026-10-25-plans-4a-warnings-and-grace.md,
including its Global Constraints and Review Focus; the executor's
`Ruling:` lines in docs/superpowers/notes/plans-4a-ledger.md. Plan 4a only
warns: after-grace stages are Plan 4b, which reads afterGraceDue.

Grade by effect. Check each Review Focus line deliberately:
1. a clock (first_over, grace_ends, notice_at) never resets by itself;
2. a new period (UTC day for email, UTC month for bandwidth and awake
   hours) starts clean, and counts and sizes never roll;
3. notice before the cap went over, or a member's notice, never counts;
4. one reminder a day, not one per pass; no email when mail is not
   configured, and no notice then;
5. an old CLI that never prints the warning earns no notice.

Also look hard at:
- plans off changes nothing: no rows, no header, no banner, no mail;
- measurement correctness: units (GB = 1e9), unswept stores, a missing
  statement, the storage lookback;
- concurrency between the hourly pass and page views and CLI requests
  recording notice;
- email content: owner addresses only, no other account's data;
- the CLI transport: the request header is a promise, so is every
  response warning printed; does it change any other request behaviour
  (redirects, streaming uploads, timeouts)?
- cost: the pass reads one statement and up to 3 storage day files per
  account per hour. Is that acceptable against "no new per-box polling"?
  It is console-side, not per box.

Census: answer the card's review question for every unit and envelope in
docs/superpowers/notes/census-proposal-plans-4-notices-grace.md, including
the hand-written decision overlay plans-4a-store. Does any root read now
open, run, query or follow a path or input a tenant, app or box agent can
create, write or name, or weaken a check the basis relies on? Give
approve or escalate per unit, and check the overlay seals and fingerprints.

Answer: findings graded Critical / Important / Minor, each with file:line
and a concrete failure scenario; then the census verdicts; then a
verdict: accept, accept with fixes, or changes required. Do not review
the wording (Luna-approved copy in plancaps_copy.go).
