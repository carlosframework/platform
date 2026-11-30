- **P2 — T6 does not test a response spanning midnight.** In [usagemeter_instances_test.go:46](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/edge/usagemeter_instances_test.go:46), `TestRecordPlacesHourAtCompletion` calls `Record` directly twice, moving the clock between calls. It proves hour bucketing, but never exercises the serving path’s completion timing. A regression that records a response before it finishes could assign a midnight-spanning download to the previous day while this test still passes.
  
  **Fix:** Add a channel-controlled response through `ServeHTTP`: start before midnight, write part of the body, advance the fake clock past midnight, finish the response, and wait for `ServeHTTP` to return. Assert one request and all bytes appear exclusively in the new hour.
  
  **Fault family:** Exchange completion-time attribution (§5, T6).

No P1 findings. Inspection found the shared locking, atomic drain, caller attribution, hop subsets, disable behavior, and compression/upgrade ordering consistent with the brief.

The targeted tests could not start: the read-only sandbox prevented Go from creating its build work directory. Runtime and race validation remain unverified.

**READY AFTER FIXES**