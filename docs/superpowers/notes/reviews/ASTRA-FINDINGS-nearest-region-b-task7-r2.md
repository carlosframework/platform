Round 1 P1 — **partly resolved**: failed writes eventually latch invalidation, but concurrent creates can still proceed before that latch is set.  
Round 1 P2 — **partly resolved**: region, sidecar, closed-fleet and automatic-placement witnesses were added; seed/import S4 witnesses remain missing.

1. **P1 — Failed invalidation leaves creates enabled while paging.** Task 7, spec §4, brief check 5.

   A failed mode write clears cached state and releases the mutex at [hostsused.go:333](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/hostsused.go:333). `invalidateHosts` then calls `alerting.Page` **before** setting the latch at [hostsused.go:214](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/hostsused.go:214). Paging synchronously invokes network sinks at [alerting.go:126](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/alerting/alerting.go:126).

   **Failure scenario:** recovery detects an absent mark; the invalidation PUT fails without landing; paging stalls. A concurrent request for another app and hostname reloads the store’s unchanged `active` mode, passes admission and marking, and publishes despite the detected breach.

   **Concrete fix:** establish the invalidated state and latch under the same mutex that protects admission, before releasing it on persistence failure. Page afterward. Verify with a blocked alert sink and a concurrent real create request. The existing test waits for recovery to return before creating at [hostsused_active_test.go:291](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/hostsused_active_test.go:291), so it misses this interval.

   **Fault family:** a detected history breach must keep data-kind creates refused until re-inventory—the same family as round 1’s P1.

2. **P2 — Seed/import S4 enforcement still lacks door-level witnesses.** Task 7, brief checks 4 and 6.

   `TestUnexaminedTargetRefusedAtEveryDoor` explicitly skips every fixture except region and sidecar at [hostsused_active_test.go:319](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/hostsused_active_test.go:319). Its additional fleet case exercises an ordinary instance.

   **Failure scenario:** a seed/import dispatch regression that bypasses S4 can pass these tests.

   **Concrete fix:** exercise seed and import requests with an explicit unexamined region, lifetimes off and on; assert S4 and absence of marks and published records.

   **Fault family:** enforcement must be witnessed at the publishing doors.

Stopping rule 2 applies; review stopped at the repeated P1 family. The recommended choice is one atomic enforcement point with a concurrency guard test. The alternatives are refusing the case before work starts or cutting the feature.

No files changed. Targeted tests were attempted with `GOCACHE` unset, but the read-only sandbox prevented Go from creating its work directory; no tests ran.

**NOT READY**