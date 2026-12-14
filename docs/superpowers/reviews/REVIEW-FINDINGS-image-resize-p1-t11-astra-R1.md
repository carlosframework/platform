Review of `3af7fba20c5a91743441b87c62f3cc42bc7508db`, Task 11, round 1. Read-only inspection; no builds, tests or edits. No P1 findings.

**P2-1: Previously stored assets replay the app’s `Carlos-Image`.**

The new scrub in [assetadmit.go:228](internal/edge/assetadmit.go:228) applies when storing responses. Existing disk entries survive reopening ([store.go:179](internal/assetcache/store.go:179)), and [assetserve.go:49](internal/edge/assetserve.go:49) copies their headers without scrubbing. Both local and far cache hits use this path.

Failure scenario: an older release caches an ordinary asset carrying the app’s `Carlos-Image: resized`. After upgrading, a cache hit still sends that value to the visitor. The serving box runs this release, so the brief’s exception for an older home does not cover it.

Fix: scrub stored app headers on replay, then apply trusted image diagnostics before committing the response. Preserve the edge’s own value currently supplied by `serveImageEntry`. Add regression coverage that seeds an older entry, reopens the store, and checks local and far hits.

Fault family: **app-controlled stored metadata crossing the platform diagnostic boundary**.

**P2-2: Unarmed far-edge fixtures leak their asset sweep goroutine.**

[newImageE2E:60](internal/edge/image_backhaul_e2e_test.go:60) clears `edge.assets` after `newAssetE2E` has armed the far cache. Arming starts `assetSweepLoop`; the registered cleanup calls `stopAssetSweep`, which looks up the current state and does nothing when it is nil ([assetarm.go:36](internal/edge/assetarm.go:36), [assetarm.go:42](internal/edge/assetarm.go:42)).

Failure scenario: every `newImageE2E(t, false)` leaves its sweep goroutine and ticker running after cleanup, retaining the fixture until the test process exits.

Fix: call `x.b.edge.stopAssetSweep()` before clearing `assets`, or construct the fixture without arming that cache.

Fault family: **test-owned background work must remain reachable by cleanup**.

READY AFTER FIXES