# #1716 fleet instance metrics: round 4, READY

Round 4 (Paul's go), at 15c709aa2, scope b569592aa..15c709aa2. Reviews:
`REVIEW-1716-fleet-instance-metrics-R4-astra.md` (READY) and
`...-R4-fable.md` (READY). No P1, no P2. Every round-3 P1 and P2 is
resolved. Census: Astra (the cross-family reviewer) approves
`cli.go const statusUsage` and envelope `.`; Fable concurs.

## Follow-up list (P3s, all rounds; no round)

- `fleetChunkStore.Get` passes a non-raw-chunk key through unchecked;
  unreachable today (the sweep builds only raw chunk keys). Refuse there.
- Fleet chunk reads use `release.OpenObject`, which can fall back to a
  whole `Get` on a store that cannot stream; every production store
  streams. Use `OpenObjectStreaming` (the test `countStore` needs `Open`).
- `metricsview.go` comment on `sweepBoxIn` still says a fleet sweeps with
  its own chunk cache; it has none now.
- Request-rate reads are uncached (two usage-day GETs per box, account
  and app on every call).
- The registry's fleet boxes are listed before the fleet cache is
  consulted.
- The tagged app name is not checked on the console (the CLI quotes it).
- The fleet cache mutex wait is not context-aware.
- The 48h mean covers samples present with the same tag, not 48 wall
  hours; the table note does not say so.
- Follow-up feature: per-copy CPU and memory on the app's Running tab;
  fleet boxes' per-instance requests in the app's Usage tab.

## After round 4

CI at 5103f92f0 failed only `TestIdentityFoldGuard`: the strict reader's
three `strings.EqualFold` key matches (`samples`, `at`, `units`) are folds
outside the identity contract. They match JSON field names the way
encoding/json does, which both reviewers checked in rounds 3 and 4 (Fable
ran `ſampleſ` and upper-case keys). Reviewed into
`identityFoldExceptions` with the reason `whyJSONField`; no code change.
