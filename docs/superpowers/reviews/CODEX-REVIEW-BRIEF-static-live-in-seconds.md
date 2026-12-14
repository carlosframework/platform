# Review brief: branch static-live-in-seconds, round 1 of 3

Repo carlos/platform, branch `static-live-in-seconds`, its tip.
Under review: the diff `706a13f59..HEAD`.
Authority: discussion #1964. A static site's promote took up to nine
minutes to reach far regions. Paul's ruling on it: changes are to be live
within seconds. The CLI's misleading "in every region" line is the second
half of #1964 and comes in a branch of its own; its absence here is not a
finding.

You are an independent reviewer. Read the diff, then the code it touches,
and check every claim in its comments against that code.

## The cause

`staticSite.currentDir` resolved the channel and downloaded the release on
the visitor's request context with the handler's lock held. A client that
hung up (a health checker waits about 2 s) cancelled the download, `stale`
then waited 60 s, and every other visitor was blocked meanwhile.

## What to check

1. `internal/edge/static_refresh.go`: one refresh at a time per handler, on
   a detached context. Locking: `mu` is never held across I/O, no lost
   wake-up, no deadlock with `staticTrees.mu` or an app lock, no data race
   on what only the running refresh writes (`version`, `digest`, `name`,
   `oversized`), no goroutine that cannot end.
2. The signature, ratchet, digest and sha256 checks run in the order they
   did, and nothing is served that they refused.
3. The sweep (`static_trees.go`, `static_sweep_unix.go`) can never remove a
   tree that is being chosen, served or answered from.
4. A request is answered at least as fresh as before in the ordinary case
   (no change index, few visitors), within `staticPatience`.
5. The change-index follower: no move is missed (the generation is taken
   before the pointer is read), it costs no extra index reads while the
   agent's loops poll, and an index that moves for other reasons costs at
   most one pointer read per handler in use.
6. A reload reusing a live handler (`Edge.staticLive`): it never hands a
   route another account's, app's, channel's, store's or key's handler.
7. `ChangeWatch.PollIfOlder` and its effect on the watch's other users.
8. Failure: retry backoff, a stalled store, a panic in a refresh.
9. The tests prove what they say and cannot flake on a loaded machine.
10. The census: for every unit and envelope in
    `docs/superpowers/notes/census-proposal-static-live-in-seconds.md`, one
    line, approve or reject with the reason, by that file's Review rule.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the problem, the evidence
(file:line, verified), the failure scenario, a concrete fix and the
invariant it breaks. Then the census verdicts. End with exactly one
verdict: **READY**, **READY AFTER FIXES** or **NOT READY**.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
