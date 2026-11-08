# Review brief: branch fix-activator-backoff-flake, round 1 of 3

Repo carlos/platform, branch `fix-activator-backoff-flake`, commit: the commit
that adds this file. Under review: the diff `c0a65b0e..HEAD`.

Context: CI flake (amadan discussion 662) in
internal/activator/claimloop_linux_test.go
TestStartAdmittedLoopStopsAfterFiveStartsWithDoublingBackoff, which measured
real time with +200 ms tolerance. The fix adds a seam for the start loop's
backoff wait in internal/activator/claimwake.go (startAdmitted) so the test
records the requested durations exactly.

Check:
1. Production behaviour is unchanged: same durations (claimStartBackoff <<
   attempt), and every select branch the old inline timer had (deadline,
   ctx cancel, stop, timer fire) behaves exactly as before, including timer
   cleanup (no leaked timers, no changed ordering).
2. The tests now prove the doubling deterministically and the deadline-cuts-
   the-wait test still proves a real cut.
3. CENSUS: docs/superpowers/notes/census-proposal-fix-activator-backoff-flake.md
   (unit Service.startAdmitted body change, internal/activator envelope
   re-pinned). Give the verdict the card asks for, per unit and envelope.

Severity P1/P2/P3 as usual. End with exactly one verdict: READY, READY AFTER
FIXES, or NOT READY. Do not edit files. No subagents. Targeted go test -run
only.
