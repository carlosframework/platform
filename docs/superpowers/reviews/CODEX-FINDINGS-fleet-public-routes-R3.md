- R1-1 (P1): **resolved** — canonical binding keys and the conditional write bind placement and active membership.
- R1-2 (P1): **resolved** — forward rows enter the hub’s rate-limit and throttle selectors.
- R1-3 (P1): **resolved** — forward hosts bypass login parsing, re-resolution, gate handling and caches.
- R1-4 (P1): **resolved** — egress skips only inert forward rows and retains independent runtime checks.
- R1-5 (P1): **resolved** — the floor judges first publication and serializes publication against fleet creation.
- R1-6 (P1): **resolved** — serving and publication share eligibility, including derived names.
- R1-7 (P1): **resolved** — conversion is cut; existing non-forward rows retain ownership.
- R1-8 (P1): **resolved** — uncertainty preserves rows; retirement requires confirmation and production guards.
- R1-9 (P2): **partly** — instance catch-all reads remain unbudgeted; finding 2.
- R1-10 (P2): **resolved** — `Slug` is retained and converged.
- R1-11 (P2): **resolved** — platform-name minting and both domains removal grounds have disjoint ownership.
- R1-12 (P2): **resolved** — the accountless exception checks the raw account first.
- R1-13 (P2): **partly** — the census inventory still omits required writer changes; finding 3.
- R2-1 (P1): **resolved** — excluding forward rows from `loginPost` preserves the body through both existing readers.
- R2-2 (P1): **resolved** — nil-current publication is judged under `fleetFloorMu`; both interleavings are covered.
- R2-3 (P1): **resolved** — `SetFleetBoxIf` checks placement, kind and membership in one statement.
- R2-4 (P2): **resolved** — canary reads are excluded and forward trash prefetch is marker-only.
- R2-5 (P2): **resolved** — domains’ trash loop explicitly preserves forward rows.
- R2-6 (P2): **partly** — the 65-field persisted shape is exhaustive, but its writer inventory is incomplete; finding 1.
- R2-7 (P2): **partly** — release-publication units are added, but other required changed units remain absent; finding 3.

No P1 findings.

1. **P2 — §4.2: the claimed exhaustive writer list omits transactional writers.**  
   The blanket requirement to guard every writer is sound, but the enumeration at [spec:278](./docs/superpowers/specs/2026-10-29-fleet-public-routes-design.md#L278) is incomplete. Missing examples include `InstallLifetimeIf`, whose zero-pair condition can match an inert forward row ([registry.go:1885](./internal/registry/registry.go#L1885)); `AdoptClaimRoute`, which can add forbidden ownership fields ([claimrows.go:82](./internal/registry/claimrows.go#L82)); and the import replacement transaction ([importjournal.go:324](./internal/registry/importjournal.go#L324)). Also omitted are hold/lifetime helpers, import commit/restore operations, claim retirement/recovery, and platform-socket writers.  
   **Failure scenario:** implementing or testing only the enumerated inventory leaves mutation paths outside the promised shape protection. **Fix:** explicitly inventory these operations and their transaction helpers, including dynamically constructed route deletes; refuse forward inputs before transactional side effects and guard the route writes. **Fault family:** R2-6 — every registry mutation must preserve forward-row shape and ownership.

2. **P2 — §6: instance catch-alls introduce an omitted bucket listing.**  
   The budget declares the alias pass unchanged at [spec:732](./docs/superpowers/specs/2026-10-29-fleet-public-routes-design.md#L732), and the comparative pass set omits alias reconciliation. However, a qualifying forward row makes `deriveInstanceAliases` call `labelHosts` ([aliases.go:179](./internal/domains/aliases.go#L179)). Production supplies `InstanceLabelCountsJudged` ([aliases.go:722](./internal/domains/aliases.go#L722)), which lists the app’s instance prefix ([claims.go:322](./internal/domains/claims.go#L322)); duplicate labels can additionally require lifetime observations ([claims.go:406](./internal/domains/claims.go#L406)).  
   **Failure scenario:** attaching an instance catch-all to a newly represented fleet app adds hub reads on alias passes despite the table’s zero increment. **Fix:** budget these reads and include production alias reconciliation, with catch-all and duplicate-label cases, in the comparative counting test. **Fault family:** R1-9 — request accounting must include every affected production reader.

3. **P2 — §7: the census inventory still excludes units that the writer rule requires changing.**  
   The registry inventory at [spec:779](./docs/superpowers/specs/2026-10-29-fleet-public-routes-design.md#L779) covers `registry.go` and remote dispatch, but omits writer units in other files. For example, guarding `Registry.SwapForImport` changes a declaration containing registry reads ([importjournal.go:291](./internal/registry/importjournal.go#L291)); guarding `Registry.AdoptClaimRoute` does likewise ([claimrows.go:59](./internal/registry/claimrows.go#L59)). Both are already census units. The scanner fingerprints each declaration with read sites independently ([plan14_root_reads_test.go:387](./internal/provision/plan14_root_reads_test.go#L387)); the registry envelope alone does not cover their unit dispositions.  
   **Failure scenario:** applying §4.2’s full protection produces census changes absent from §7’s promised inventory. **Fix:** add the omitted per-file writer units, including import and claim transactions, and reconcile them against the implementation’s census card. **Fault family:** R1-13 — census claims must describe every changed unit in scope.

READY AFTER FIXES