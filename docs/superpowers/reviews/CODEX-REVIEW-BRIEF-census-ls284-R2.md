# Review brief: census ruling ls284 (litestream-oom-284), round 2 of 3

Repo carlos/platform, branch `litestream-oom-284`, commit
7120ca1555ad7e1f4ae1ff48bc6cf4b2ab49a36e (the fix and the re-proposed
overlay; this brief is the commit after it and changes nothing in scope).
Under review: the census card
`docs/superpowers/notes/census-proposal-ls284.md` at that commit and the
diff `origin/main...7120ca15` for the files round 1 named, plus
`internal/host/restartwatch_test.go`. `origin` is amadan.net.

Everything else, "Fixed: do not re-argue", "What to check", "Severity" and
"Output", is as in round 1's brief,
`docs/superpowers/reviews/CODEX-REVIEW-BRIEF-census-ls284.md`. Read it.

## Round 2

Earlier rounds: round 1, `docs/superpowers/reviews/CODEX-REVIEW-FINDINGS-census-ls284.md`
(one P1: a root-run agent follows agent-writable restart-state paths;
`loadRestartWatch` and the `internal/host` envelope rejected; everything
else approved). The round number counts every earlier review of this
change, under any file name or reviewer.

First give one line for round 1's P1: resolved, partly, or not. The fix is
`restartWatchFile` / `newRestartWatchFile` in `internal/host/restartwatch.go`
and its use in `metricsLoop` (`internal/host/metrics_loop.go`), with the
guard test `TestRestartWatchFileRootNeverTouchesThePath`. Carry it forward
if unresolved, then add new findings. Units approved in round 1 whose code
did not change since 67042203 keep their verdict unless you find new
evidence; say "unchanged, approved in round 1" for them in the table.

End with exactly one verdict: READY, READY AFTER FIXES, or NOT READY.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
