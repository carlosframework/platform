Reviewed `origin/main...fa2f549501` using the brief at `f924d7f9`. No tracked files changed. No P1 findings.

1. **P2 — Shared-read budget is not enforced.**  
   Evidence: `internal/console/analyticsview.go:419–425` checks the memo, reads storage, then populates it without coordinating concurrent misses. Two tabs refreshing an expired key together both perform the LIST and day-file reads, contradicting “one read a minute per app and view.”  
   **Fix:** coalesce concurrent loads by memo key and add a concurrent-miss witness.  
   **Fault family:** storage request budget.

2. **P2 — Returning to a visible tab can trigger requests one second apart.**  
   Evidence: `internal/console/templates/app_analytics.html:187–204`. The visibility handler calls `refresh()`, but the fixed interval does not check `lastRun`. A Node harness executing this script produced requests at 119,000 ms and 120,000 ms.  
   **Fix:** enforce the minimum interval inside `refresh()`, or reschedule one timeout after each attempt.  
   **Fault family:** browser request budget.

3. **P2 — Dates and day navigation become stale across midnight.**  
   Evidence: `internal/console/templates/app_analytics.html:29–40` puts the span and day navigation outside the refreshed element; line 196 replaces only its contents. An active Today page crosses midnight and displays the new day’s counts beneath yesterday’s date. A past-day page can retain “Next day → today” after that link should name yesterday.  
   **Fix:** refresh the period label and day navigation alongside the numbers.  
   **Fault family:** displayed timeframe must match the data.

4. **P2 — Past-day restart warnings incorrectly say “today.”**  
   Evidence: the new day view calls `restartNote(sum.Days)` at `internal/console/analyticsview.go:442`; `internal/console/analyticsdisplay.go:459–460` describes every single-day restart as happening today. Opening a historical day with `Restarted=true` therefore gives the wrong date.  
   **Fix:** name the actual day, or pass the current date and reserve “today” for a matching date.  
   **Fault family:** historical-day accuracy.

The account gate restricts reads to a member’s account and claimed app. Rendered visitor strings use escaped templates; I found no injection or open redirect.

Request cost is two settings GETs per live request. A memo miss adds a box listing, requested unsettled day files, and settled files absent from the cache. Hidden and idle pages skip new fetches, although an existing fetch can finish. The concurrency and timing findings above prevent the stronger stated budget.

Targeted query, neighbour, chart, insight, timing, and memo tests passed. HTTP tests were blocked by the sandbox refusing loopback sockets; their behavior remains unverified.

**READY AFTER FIXES**