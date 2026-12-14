# Review brief: edge image resize plan 1, Task 8 (the helper wire, the helper client, the stub helper), round 1 of 3

Repo carlos/platform, branch `edge-image-resize-1`. Under review: the branch's tip commit, "edge: run one image helper job over the wire (image resize Task 8)" (`git show HEAD`).
Worktree: `/Users/paulcampbell/.paseo/worktrees/08xifxyk/edge-image-resize`.

Authorities: `docs/superpowers/specs/2026-11-10-edge-image-resize-design.md` revision 5 (§8, §9) and `docs/superpowers/plans/2026-11-10-edge-image-resize-plan-1-edge.md` (Global Constraints, spec gaps 8, 10 and 12, Task 8 including its "Built" paragraph, which wins over the text below it; Task 9 for what `release(proven)` feeds).

You are an independent reviewer. Read the diff, then the code it names (`internal/assetcache`, `internal/unixdial`), and check every claim against the code. **Do not build or run tests** (shared machine; CI runs them). Read only; write no file.

## Fixed: do not re-argue

- One job per connection, a socket-activated worker per job, the frame format, the caps and the 10 s job limit.
- The edge never closes first; exit is proven by the end of the connection within the grace plus one second, and an unproven exit drains admission (gap 12).
- **Not built yet, by plan:** admission (Task 9), the request handler (Task 10), the `info` call and arming (Task 13), the real worker (plan 2). "Nothing calls it" is not a finding; a shape those tasks cannot use safely is.

## What to check

1. **`release` is called exactly once on every path**, after the connection has ended or been given up on and before the edge closes it, and `proven` is true only when the worker has exited. Look for a path that reports proven while a worker may still run, including the reset cases, a deadline that fires late, and a cancelled context racing `awaitImageExit`'s own deadline.
2. **Nothing leaks:** the reservation, the temporary file, the source reader, the connection, a goroutine, on every path and on a panic.
3. **The output is trusted only when whole:** the cap before the reservation, the reservation before the first byte, exactly `Len` bytes, nothing past them, the media type.
4. **Busy against invalid.** Busy is a 503 the visitor may retry; invalid is a 422 about the image. Is each failure on the right side? On Linux, what do a write and a read return when systemd closes the accepted connection at once, with the request unread, and when the worker dies part way?
5. **Time bounds.** The longest `runImageJob` can take; any call with no deadline.
6. **The frame parser** against a hostile worker: sizes, trailing data, memory.
7. **Tests verify behaviour.** A test that would pass with a broken implementation, or be flaky under load on a 2-core CI box, is a finding.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the problem, the evidence (file:line, verified), the failure scenario, a concrete fix and the invariant or trust boundary it breaks (its fault family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: at least one P1.
