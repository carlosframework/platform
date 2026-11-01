# Review brief: rootfs apps Plan 6 (interactive sessions, carlos run on rootfs and fleet boxes), whole branch and census, round 1 of 3

Repo carlos/platform, branch `rootfs-apps-6-interactive`, commit 098df29cb (run `git rev-parse HEAD` for the full sha).
Under review: the diff `6f1f6ca6..098df29c`, where 6f1f6ca6 is origin/main as merged in 48336f06. Also the census proposal `docs/superpowers/notes/census-proposal-rootfs-apps-6.md` and the overlay `internal/provision/testdata/plan14-root-reads-rootfs-apps-6.tsv`, seal c86929d0.
Authorities: the plan `docs/superpowers/plans/2026-10-24-rootfs-apps-6-interactive.md` (amended rev 1-4, Astra plan reviews), the rootfs apps specs merged on main, and the copy deck `docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md`. The build ledger `.superpowers/sdd/2026-10-24-rootfs-apps-6-interactive/progress.md` holds every ruling, and the per-task review files beside it hold earlier findings and census verdicts.

You are an independent reviewer. Every task (2-15) was reviewed on its own already. This review covers what only shows across the whole branch, and Task 16, which had no per-task review (it was folded into this one).

## Fixed: do not re-argue

- Paul's rulings: R7 (`carlos run` on fleet boxes over the box door); interactive sessions off by default, turned on per app by an owner; refused attempts are audited (2026-10-31); the verification budget.
- Controller rulings in progress.md:
  - the lease-loss kill join;
  - AfterSettled is asynchronous;
  - the handoff listener lives until the settle;
  - release admission refuses during either role's start window;
  - ended ids are pruned after PickupBy;
  - the admission bound is OpenWait plus the change-index tail;
  - End is sent only after the writer drains;
  - the orphan-grant scan runs daily;
  - lifetime 0 is a value (0 == 0 matches);
  - a signal exit is 128+n;
  - 429s and strangers are journalled, not audited;
  - the host-claim C35 refusal is not audited.
  Report only mechanisms that fail to honour them.
- Known limits recorded: a fleet box door accepts any active box of the account-owned fleet (the record names no box); a sleeping HA host that no box holds awake expires its session (dev only); SIGKILL mid-session leaves the tty non-blocking.
- The root-runner witnesses passed under real systemd (Task 15 report).

## What to check

1. **Task 16 end to end** (apirunsbox.go, runrelay.go, the runSink, the grant Kind, run relays, the sweep):
   - Can a fleet box make, or cause, a bucket write for a run that isn't its own: another app, host, run id or incarnation, or after the run ended?
   - Is every console write on the box's behalf judged and admitted like the bucket path?
   - Is the run directory removed only after proof?
   - Are the request budgets (13 judged / 11 legacy console, 2+3 box) real at the wire?
   - The departures to rule on: the console's End after result.json; the run-ended log line moved after the done CAS; RUN-C21 retired via runCopyRetired.
2. **Trust across the three doors** (CLI session door, box session door, box run door): authentication, account and fleet ownership, grant scope and expiry. Can one door's credential, grant or id be used at another?
3. **Termination:** every session and run end path stops the unit, proves it gone, and only then removes files, writes the end row and frees the slot. No unit outlives its lease, and no kill hits a successor.
4. **Requests and cost:** no new per-box polling; every recurring request budgeted.
5. **Audit completeness:** start, end and refused rows written exactly once.
6. **Cross-compile:** darwin and windows builds of the root binary, and linux-only code behind tags with stubs.
7. **Census:** for each unit on the card and each re-pinned envelope, APPROVE or REJECT with evidence. Earlier per-task verdicts are in the task review files. Approve the Task 13 fix round 2 claims (openSession, fdInput.Read, root envelope at 3e6d53be) and Task 16's three new claims here.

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

Findings ranked P1, P2, P3. Each gives the task, the problem,
the evidence (file:line, verified), the failure scenario, a concrete
fix and the invariant or trust boundary it breaks (its fault family).
Then the census verdicts. End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
