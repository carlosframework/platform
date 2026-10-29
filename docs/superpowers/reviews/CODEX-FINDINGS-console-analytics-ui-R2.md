Round-one findings:

- P1, before-noon chart tests: **resolved**.
- P2, Overview latency: **partly resolved**, carried forward below.
- P2, missing-count units: **resolved**.
- P2, bot exclusion claim: **resolved**.
- P2, five-minute loss bound: **resolved**.

1. **P2 — Overview still waits beyond the page’s remaining budget.**  
   [server.go:4248](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/console-analytics-ui/internal/console/server.go:4248) starts an additional 250 ms wait after other page work finishes. A cold page otherwise ready at 400 ms can therefore take 650 ms, exceeding its 500 ms budget. The [new test:286](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/console-analytics-ui/internal/console/analyticsdisplay_test.go:286) only rejects durations above two seconds.  
   **Fix:** enforce one deadline measured from request start, reserve rendering time, and test the remaining-budget case. **Fault family:** optional data must respect page latency limits. This family remains outstanding for a second round; central enforcement with a guard test is the recommended cut.

2. **P2 — “Busiest hour so far” can name a future hour.**  
   [analyticsdisplay.go:187](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/console-analytics-ui/internal/console/analyticsdisplay.go:187) searches all 24 hours, while the chart excludes future hours. With an ahead-of-time box clock, the insight can name an hour absent from the chart. The passing [test:142](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/console-analytics-ui/internal/console/analyticsdisplay_test.go:142) explicitly expects 14:00 as busiest at 10:00.  
   **Fix:** exclude hours after the current UTC hour for today, matching the chart; correct the test expectation. **Fault family:** chart and insight must use the same eligible time window.

No P1 findings. Eleven targeted arithmetic/cache tests passed. HTTP-backed tests were blocked by prohibited listening sockets, including the analytics cache witness. No full suites or cross-platform builds ran. No files were edited.

Fix the P2s without reopening review.

**READY AFTER FIXES**