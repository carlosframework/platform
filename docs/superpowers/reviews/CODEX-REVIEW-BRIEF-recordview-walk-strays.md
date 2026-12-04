# Review brief: branch fix/recordview-walk-strays, round 1 of 3

Repo carlos/platform, branch `fix/recordview-walk-strays`, commit named in
the reviewer's prompt. Under review: the diff `origin/main..HEAD`.
Authorities: the S3 change-index design as built on main
(`internal/provision/recordview.go`, `internal/host/changeindex.go`,
`internal/console/recordview.go`), AGENTS.md (census section),
discussion #1652.

You are an independent reviewer. Read the diff, then the code it names,
and check every claim against that code.

## Background

On 2026-12-02 a production roll armed `CARLOS_CHANGE_INDEX=read`.
carlos-edge panicked about a second after start, on both v0.44.1 and the
v0.43.11 rollback target, at `(*RecordView).walk.func3` (the forEach
closure). The deployment bucket holds one key with an empty app segment,
`apps/<acct>//errors/<box>/<hour>/<seq>-<size>.jsonl.gz`, written on
2026-09-22 by a pre-v0.28.0 box agent for an app-less route (the writer
was fixed in e8e961dd4, v0.28.0: `applog.ErrBadKeySegment`). In the
bucket-shaped walk, `ListDirs("apps/<acct>/")` yields `apps/<acct>//`, a
`found[(acct,"")]` entry was created, its scope `apps/<acct>/` failed
`ScopeApp`, the lookup returned nil and the closure dereferenced it on a
worker goroutine, ending the process.

## What the branch does

1. The walk treats every apps/ prefix that does not parse as
   `apps/<a>/<b>/` (bucket-shaped and flat branches) as a stray: skipped,
   recorded in `ViewSnapshot.appStrays`, logged once per walk; it never
   becomes a scope. An empty account (`apps//`) is not added to the
   account set either.
2. `forEach` catches a worker panic and raises it again on the caller's
   goroutine after all workers finish (`forEachPanic`).
3. The walk's per-app closure recovers and fails only that scope.
4. `Refresh` and `Rebuild` recover any panic into the call's error, set
   `rebuildDue`, and republish the previous snapshot with `walkErr` so it
   is not Complete. Callers (`viewStore` on the box, `recordWalkStore` on
   the console) already read the bucket on any refresh error.
5. Census overlay for the re-pinned `internal/provision` envelope.

## What to check

1. Correctness: can any apps/ listing shape still produce a scope whose
   listings are nil, or a nil dereference anywhere in RecordView,
   ViewSnapshot or the snapshot store? Does skipping strays change what a
   record consumer reads over the snapshot versus the bucket in any case
   that matters (Reconcile, ListAllRecords*, removal authority: a record
   under a stray prefix must never let the view answer "absent" for a
   record the bucket walk would see and act on)?
2. The panic nets: is re-raising in forEach safe for every other forEach
   caller in internal/provision (no deadlock, no lost semaphore slot, no
   change in behaviour on the non-panicking path)? Does recoverLocked
   leave RecordView's state (applied, pending, rebuildDue, epoch) such
   that the next Refresh walks and nothing is published Complete wrongly?
   Is anything in RecordView or release.ChangeWatch still able to panic on
   a goroutine the nets do not cover?
3. Fallback: confirm that with this branch a binary whose view errors or
   panics behaves as an unarmed one (reads the live bucket), on the box
   and on the console.
4. Security question (from the incident coordinator): can anything
   tenant-controlled create a key under the deployment bucket's apps/
   that the walk cannot parse? Look at app and account name validation
   (release.ValidApp/ValidAccount, console doors), error/log/analytics/
   usage shipping (internal/applog, internal/apperr, internal/analytics,
   internal/host logship/errship/usage), the edge store door
   (internal/edge/storedoor.go canonicalKey, aclWrite), fleet boxes, and
   the CLI. If yes, it is a security finding: rate it and say whether this
   branch closes it.
5. Census: the overlay re-pins the internal/provision envelope only.
   Approve or reject per AGENTS.md "The census" (does the change let root
   open, run, query or follow anything new from tenant/app/agent input,
   or weaken a check root relies on?).

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list; never a reason for another
  round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the problem, the evidence
(file:line, verified), the failure scenario, a concrete fix and the
invariant or trust boundary it breaks. Then the security answer (item 4)
and the census verdict (item 5). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn reviewers or subagents of your own. Do
not run the full test suites; targeted `go test ./internal/provision -run
<name>` runs are fine.
