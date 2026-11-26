P1: None. R1 P1 is resolved at `internal/lease/continuity.go:434`: an abandoned `life` returns an error before success handling or retries.

P2: None new.

P3: None.

Verified:
- Timeout cancellation still waits for `Sync` to finish (`continuity.go:423–428`).
- Non-continuous failures terminate; continuous failures retry only while `life` remains active.
- Success leaves `life` uncancelled; deferred cancellation affects only `sctx`.
- The envelope re-pin (`internal/provision/testdata/plan14-root-reads-replica-read-lock-1443.tsv:3`) introduces no new root-accessible paths, inputs or operations, and weakens no checks.

Static review only; tests were not run in this read-only session. No files changed. Round 2 has no P1, so review stops here.

VERDICT: READY  
CENSUS internal/lease: APPROVE