R1 P1-1 — **Resolved by the cut:** case 3 creates no response-cache entries for a catch-all owner to purge.  
R1 P1-2 — **Resolved by the cut:** case 3 creates no cached responses requiring cross-box purge authority.  
R2 P1-1 — **Resolved by the cut:** case 3 remains non-cacheable throughout the request, including across routing reloads.

No P1, P2 or P3 findings.

Verified against `0e426102..56b808cd`:

- The revert restores `internal/` byte-for-byte to the pre-Task-10 base. Purge and cache implementation files remain unchanged; the final changes add the bypass, tests and a behavior-preserving selection-helper extraction.
- Every successful case 3 local selection sets `up.front` at [pathselect.go:444](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/pathselect.go:444). The bypass makes `cacheable` false before the sole response-LRU lookup at [edge.go:2987](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/edge.go:2987).
- All three store calls respect that decision. Both hibernation paths retain `rec.cacheable == false`, and [maybeStore:3232](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/edge.go:3232) returns before storage. Reload cannot enable an in-flight case 3 recording.
- There is no separate conditional-revalidation or stale-serving LRU path. Held streams and asset catches do not read or populate this LRU. Page-cache eligibility independently excludes `up.front != nil`.
- Case 1 retains its previous cache behavior. The guard allowlists match the production callers, including the single caller of `unservedFrontTarget`.

Focused tests were attempted but could not start: Go could not create its work directory on the read-only filesystem. The report’s test results therefore remain independently unverified. No files changed, no full suites ran, and GOCACHE remained unset.

READY