- **R1 P1-1 — Partly resolved.** Refreshed boxes reject an import-gated front, but stale boxes can still serve its prefixes without checking the gate.
- **R1 P1-2 — Resolved under the stated ruling.** `haRouteName` uses the target identity only beneath a front route; catch-alls and attached aliases retain the request hostname.
- **R1 P2-3 — Resolved.** Home-map publication, mesh-key changes and map installation now trigger upgrade revalidation. The fix includes a structural guard and witnesses that require no subsequent `Reload`.

Reviewed `5e4b79c3..ba87593d`. The checkout’s later commits add review briefs only.

**Residual concerns**

- **Import propagation:** remains a blocker, detailed below. Approximately 35 seconds describes healthy propagation, not a maximum.
- **Ineligible, hibernating HA target intercepting a catch-all request:** confirmed pre-existing in main’s `!known` branch. Keep deferred under the ruling to preserve that behavior.
- **Demo expiry without a sweep trigger:** pre-existing and unchanged by this fix. Keep deferred; the new guard should not be interpreted as covering time-driven invalidation.

**P1 — Import refusal still depends on every receiving box refreshing successfully**

Tasks 6/8; import-gate fix.

**Evidence:** The new [PathFront check](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/registry/pathroute.go:20) excludes a gated route locally and from subsequent publications. However, [case 3 selection](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/pathselect.go:451) trusts the cached `fi.Front` value. On a target box without the front’s local row, [importGateAdmit](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/importgate.go:38) substitutes the target for the front and admits an ungated target.

The stale permission has no 35-second expiry: [refreshHosts retains the previous publication after read or parse failures](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/homemap.go:641). The new [import test setup](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/path_across_import_test.go:36) calls `publish`, which [refreshes every box](/home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/path_across_e2e_test.go:247), so its assertions begin after this failure window.

**Failure scenario:** H on A initially publishes `path_front=true`; `/acme` selects ungated T on B. A installs the import gate and reloads. Before B refreshes, a request for `H/acme/x` arriving directly on B still selects and serves T without a verify token. C can also forward it to B while both maps are stale. Failed publication reads can preserve this behavior beyond the normal polling interval.

This is verified by tracing the source, not by an executed reproduction.

**Concrete fix:** Enforce the transition before `SwapForImport`: withdraw cross-box front eligibility and require evidence that receiving boxes can no longer use the old authority; refuse the import when that cannot be established. Add a witness that gates and reloads A while leaving B/C stale, including failed refreshes. Waiting a fixed 35 seconds is insufficient.

**Fault family:** front admission must survive path selection and relocation — **repeats R1 P1-1**. Rule 2 now applies: stop another incremental fix cycle and obtain Paul’s choice. I recommend the upfront refusal option unless withdrawal can be established reliably.

No additional P2 or P3 findings in the fix wave.

**Deferred-item triage**

- **Must resolve before merge:** the remaining import-transition bypass above.
- **Addressed:** home-map and mesh-key upgrade invalidation.
- **Keep deferred:** memo lifetime, SQL duplication, mutable fixtures, guard/test-strength improvements, logging/comments, certificate serial generation, mixed-case Host coverage and benchmark defaults.
- **Keep as operational follow-ups:** same-file restore epochs, concurrent intermediate-schema migration, rollout-checker eligibility/authority limitations and the broader HA upgrade model.
- **Retain accepted rulings:** cold Reload cost, platform-alias canonicalization, regional fallback, cross-box response-cache removal and login refusal semantics.

Targeted tests stopped before compilation because Go attempted to update `go.mod` on the read-only filesystem. Go diff whitespace checks passed. No files changed, no full suites ran, and `GOCACHE` remained unset.

NOT READY