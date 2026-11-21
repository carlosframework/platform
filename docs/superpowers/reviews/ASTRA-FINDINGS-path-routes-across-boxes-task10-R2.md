R1 P1-1 — **resolved**: foreign catch-all purges are denied through explicit hosts, `*`, cap degradation, and `all` expansion.  
R1 P1-2 — **partly resolved**: steady-state shadowed responses bypass the LRU, but an in-flight response can still be stored after shadowing and become unpurgeable.

1. **P1 — The cache predicate does not protect the namespace across routing changes.**

   **Evidence:** [edge.go:2989](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/edge.go:2989) evaluates `caseThreeCacheable` before proxying. The captured boolean subsequently permits [storage at edge.go:3051](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/edge.go:3051), without rechecking or fencing a reload. Meanwhile, [purge_header.go:899](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/purge_header.go:899) judges purge authority against the new table.

   **Failure scenario:** T begins a cacheable GET under unshadowed H. A foreign catch-all appears before the response finishes. The response is nevertheless stored. T then changes the underlying data and purges H; the purge is refused. Remove the catch-all before expiry, and T’s next GET can replay the invalidated response. This reproduces R1 P1-2 through the race explicitly acknowledged in the report.

   Existing entries also survive the opposite transition. The new test caches W’s foreign-account `/other` response, deletes W’s wildcard, and enables T’s caching under H. Reload does not clear W’s entry. T’s subsequent whole-host purge deletes it too; the test checks only T’s `/acme/page`. Thus the claimed exclusive namespace is not established merely by changing the predicate’s result.

   **Fix:** Enforce the existing structural ruling across namespace transitions: clear affected host entries when their cache authority changes, and fence outstanding recordings so they cannot repopulate the previous namespace. Coordinate publication, cache admission and storage; a standalone store-time check still leaves a check/store race. This can use host-level fencing without adding account tags to LRU entries. Add deterministic tests for an in-flight response crossing shadowing and for foreign entries surviving unshadowing.

   **Invariant / fault family:** **Shared-host cache authority**, repeating round 1. The namespace used for lookup, storage and purge must remain consistent across routing changes, not merely within one snapshot.

The **foreign catch-all losing purge access to its own entries** is an acceptable consequence of the fixed ruling, with freshness bounded by TTL. The **in-flight store race is not acceptable as implemented**: it violates “a shadowed case 3 response is not stored” and recreates the failed-invalidation case.

This is the second consecutive round in the same fault family, so stopping rule 2 applies before another fix. I recommend enforcing the already chosen invariant at the namespace transition boundary with guard tests.

No files edited. Focused tests could not start because Go’s work directory was read-only; no full suite ran. GOCACHE remained unset.

NOT READY