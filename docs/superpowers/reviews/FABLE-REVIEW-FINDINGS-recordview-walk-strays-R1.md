# Fable review, round 1: fix/recordview-walk-strays at 41d51105

Verdict: READY AFTER FIXES. No P1.

- P2-1: publishHAIngressSnapshot runs sn.HAIngressRoutes (ListAllRecordsStrict, getEach, forEach) after Refresh/Rebuild returned, outside every net; with forEach re-raising, a panic there still ends the armed agent. Fix: recover there and publish the error. FIXED (internal/host/haingress.go haIngressRoutesOf).
- P2-2: the per-scope recover and recoverLocked log only %v, dropping the stack. FIXED (panicStack: the worker's stack for a forEachPanic, else debug.Stack()).
- P3: forEachPanic.Error embedded the whole stack. FIXED (one line).
- P3: a deterministic panic in one scope alternated full walks with panicking refreshes. FIXED (per-scope net in readScope, holding the scope as unknown via failedApp).
- P3: stray() quadratic on a flat store. FIXED (set).
- P3 (follow-up, not changed): reconcileMu sites in internal/host (replicaplacement.go, movesoffline.go, movesoffline_land.go) unlock without defer; a panic recovered above them would leave the mutex held. None calls forEach between lock and unlock; the risk predates this branch.

Security: no tenant-controlled path to an unparsable apps/ prefix found (store door canonicalKey and aclWriteAppFamily, applog.CheckApp builders); release.appPrefix and ~30 builders rely on callers validating names, not each door audited. Adjacent, pre-existing, low: aclWriteAppFamily does not require ValidApp, so a fleet box can create arbitrarily named but parsable app directories (walk cost only).
