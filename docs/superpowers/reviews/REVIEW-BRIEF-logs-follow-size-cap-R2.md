# Review brief: logs follow bound and answer size cap (#1830 slice A), round 2 of 3

Repo carlos/platform, branch `fix/logs-follow-size-cap`, commit
8084aa833d1f77ec95c30294c2d797f7dd88806d.
Under review: the diff `b6e5b42ab..8084aa833` (one console file and its
test); the round 1 fixes are `fe6fc0f61..8084aa833`. Authorities: `docs/superpowers/specs/2026-09-07-errors-and-analytics-design.md`
is not touched; the logs API is spec 2026-08-10 §6 (private repo), whose
behaviour this keeps except as below. Discussion #1830 has the
measurements and Paul's ruling (option B: this slice lands first; the
summaries move to the boxes in a later slice).

You are an independent reviewer. Read the diff and the code it relies
on (`internal/applog/read.go` ReadWindow, `cursor.go`, `filter.go`,
`internal/host/logship.go` for how chunks are keyed, the browser follow
endpoint `handleAppLogsData` in `internal/console/server.go`, and the CLI
follow loop in `logs.go`), and check every claim in the comments.

## Fixed: do not re-argue

- A follower more than an hour behind skips to an hour ago and the
  answer says `gap`; an old CLI ignores `gap`. Before this, every follow
  poll on a busy app was a 502.
- A follow whose filter matched nothing moves its cursor to 15 minutes
  before now; a matching line shipped more than 15 minutes late can be
  missed. Before this, its reads grew without bound.

## What to check

1. Is the follow read bounded as claimed, and does it return exactly the
   records after the cursor that ReadWindow would have returned for an
   unbounded since, given chunks spill at most a flush past their hour?
2. The idle cursor: can it ever move a cursor backwards, skip a record
   that had already shipped and matched, or break the old CLI's loop?
3. The byte cap: old CLIs (1 MiB read) always get a parseable answer;
   `max_bytes` clamps; one record is always kept; tail drops oldest,
   follow drops newest, and the cursor still moves.
4. Any behaviour change for the tail (no cursor) besides the cap.
5. Tests prove the claims and would fail on the old code.

## Round 2

Earlier rounds: `docs/superpowers/reviews/REVIEW-logs-follow-size-cap-R1-astra.md`
(yours) and `REVIEW-logs-follow-size-cap-R1-fable.md`. First give one line
per round 1 P1 and P2 (both files): resolved, partly, or not. Carry
unresolved ones forward, then add new findings. The verdict covers
everything outstanding.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list; never a reason for another
  round.

## Output

Findings ranked P1, P2, P3, each with evidence (file:line), failure
scenario, fix and fault family. End with exactly one verdict: READY,
READY AFTER FIXES, or NOT READY.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
