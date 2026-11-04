# Region HA P2b-1 whole-branch review, round 1 of 3

Reviewer: independent Opus reviewer. Branch `region-ha-p2b-build`, code under review
`6209ce43..14c6a0e5` (tip 28013110 adds only the brief). Read-only; no tree changes.

## What I checked and ran

- Read the binding extract `p2b1-design.md`, the ledger rulings R1-R10, the approved
  copy, and the code: `hacapacity.go`, `hacapacity_observe.go`, `regioncapacity.go`,
  `awsregionmetric.go`, `nocapacity.go`, `hostclaimops.go`, `cmd/console/main.go`,
  the create doors in `apiinstances.go`, `apisidecars.go`, `domainattach.go`,
  `domainbuy.go`, the browser/API attach response paths (`apidomains.go:465-470`,
  `appdomains.go:150-157`), and T0's `internal/host/edgesfile.go`.
- Confirmed by diff filter that every other touched console file
  (lifetimes*, policy*, team*, rootfs*, seed*, apiinstanceimport/seed, domain*,
  egressfleet, fleetfloor, etc.) changes only positional `doorRefusal` literals to
  keyed ones.
- Focused runs (default TMPDIR; /tmp/g not writable):
  - `go test ./internal/console -run 'HACapacity|HACreateCapacity|DomainPurchaseHACapacity|RegionCapacities|CapacityCloudWatch|PlacementChooserIsScoped'` ok (313 s).
  - `go test ./cmd/console -run HACapacity` ok.
  - `go test ./internal/host -run 'EdgesNamedPools|EdgesFileRawWireBody|EdgesFileEligibility'` ok.
  - `go test ./internal/provision -run 'TestPlan14RootReadCensus$'` ok (overlay
    `plan14-root-reads-region-ha-p2b.tsv` and chain entry load).
  - `go vet ./internal/console ./cmd/console` clean.

## Checklist results

1. **I5 end to end.** `requireHACreateCapacity` has exactly three callers
   (`apiinstances.go:2340`, `apisidecars.go:422`, `domainattach.go:235`); the
   purchase apex reaches it through `attachDomain` (`domainbuy.go:579`). In the
   instance door every check that precedes capacity is a read or a refusal
   (`doorLifetime`, `environmentBindingRefusal`, `storeCeiling`, `admitDataCreate`,
   `hostsTargetRefusal`, `checkRunningThings`, leftover rail); the first protected
   writes (`MarkFleetBoxLabelled`, store walk, claim/lifetime/record writers,
   `createFrom`/`createImport`) all follow `:2340`. The permanent HA import and
   seeded-placement refusals run before capacity (`:2330-2339`). The deferred
   armed-region 400 runs after capacity only for HA regions (`:2010`, `:2345`).
   Sidecar: capacity after duplicate/paused/shape/leftover, before
   `beginClaimCreate`/`createSidecarMarked`. First route: after `heldElsewhere`,
   before the claims/lifetimes/plain branch and before any pending claim write;
   existing-route aliases return at `:176-195` without the gate, and a standing
   first-route record skips it (`:229-237`). Retry-After is stamped on API
   (`apidomains.go:467`), browser (`appdomains.go:156`), instance and sidecar doors.
   No wake/enable/restart/deploy/retry path calls the helper (grep). The precedence,
   wake, pending-proof, binding, seeded/private-storage and rootfs witnesses use the
   real `observe` over fixture bytes, not an injected verdict.
2. **I2/I4.** `Decide` allows only on a counted positive witness; complete-zero needs
   every file classified (`hacapacity.go:285-307`). Malformed bodies, unknown
   versions, null placement, missing identity/status, conflicting refs/instances,
   unverifiable identity (R7) and missing/null pools (R8) are unknown. Known
   exclusions are limited to validated scope facts, self-stale edges, stale status,
   proven-invalid/unbound identity, explicit role/admitted/drained values and
   boxchoice headroom. Pool narrowing requires `accepts_inbound=true` plus
   `serves_shared_pool` or `named_pools` membership (`:490-518`), so an inbound=none
   box with a named pool never admits (T0 carry). Absent headroom totals exclude via
   `boxchoice.Placeable` (`policy.go:67-68`). Unknown pages nothing; only complete-zero
   reaches `noRoom`. The metric emits only `Complete` regions (`regioncapacity.go:31-40`).
3. **I3.** One observer per console via `sync.Once` (`hacapacity_observe.go:618`,
   `regioncapacity.go:62`), started from serve before `ConfigureClaimRuntime`
   (`main.go:649` vs `:726`) and independent of HostClaim; the nested start is gone
   from `StartClaimRecoveryPass`. Requests only `Load()` the atomic generation. 60 s
   ticker, 45 s deadline, 120 s expiry from pass start, failure replaces success
   immediately (`:571-592`). S3 client and CloudWatch client use `NopRetryer` with
   one attempt. One LIST per prefix (201 edges keys; 1000 raw status entries with
   truncation), 1 MiB edges/status bodies, 64 KiB identity bodies, 200-key caps, 24 h
   horizon before the cap, no second page, no `ListMod` fallback (`haStatusView`
   hides it).
4. **Identity binding.** Identity is verified with the configured AWS region and
   `Config.AWSAccount`; fixed pins bind region and instance; non-pinned refs must
   equal the exact `g-` derivation, else unbound (C11); duplicate instances across
   refs are unknown. AWS region, data bucket and CloudWatch destination come only
   from `CONSOLE_HA_CAPACITY_CONFIG`; a file's own `region` that disagrees is unknown,
   never a destination.
5. **T0.** `named_pools` comes from the same `provisionTickConfig` parse as
   `serves_shared_pool`, filtered to nonempty `ValidPool` names, sorted, unique,
   always an array (`edgesfile.go:953-958`, `:1073-1085`). No strict decoder reads
   edges files, so the field is additive. Census overlay loads and passes.
6. **Merge fix 479c4031.** Seven positional-to-keyed `doorRefusal` literals in
   `appcopies.go` and `copiespublication.go`; identical values; no behaviour change.

## Findings

### P1

None.

### P2

None.

### P3 (follow-up list; never a reason for another round)

- **P3-1, T1, I3 (bounded observation).** `haJSON` recurses once per nesting level
  with no depth cap (`internal/console/hacapacity.go:59-110`); it runs before
  `json.Unmarshal` (which caps depth at 10000) on every edges/status body up to 1 MiB
  (`hacapacity_observe.go:240`, `:381`). A box-written body of ~1M `[` drives a
  deep goroutine stack (hundreds of MB) in the console each minute. Fix: refuse
  depth > 10000 in `haJSON`. This is ledger P3-4; it is the deferred minor I would
  take first.
- **P3-2, T2, copy/config.** A metrics-only console (`CARLOS_REGION_METRICS=cloudwatch`,
  no `CONSOLE_HA_REGIONS`) starts the observer, fails config and logs C05 with an
  empty list ("invalid for ."), then logs metric failures every tenth pass
  (`hacapacity_observe.go:622-623`, `regioncapacity.go:65-69`). Previously the metric
  only armed with `RegionHA` plus claims. Fix: skip the observer and metric when no
  HA regions are configured, or log a distinct line. Check flagship's env on the card.
- **P3-3, T1, D2.** The universe is `CONSOLE_HA_REGIONS` united with every config
  region (`hacapacity.go:161-167`); the plan says exactly `CONSOLE_HA_REGIONS`. An
  extra config region gets a metric datum (`regioncapacity.go:35`). Fix: reject
  config regions outside `CONSOLE_HA_REGIONS`, or exclude them from the universe.
- **P3-4, T1, diagnostics.** On S3, more than 200 edges keys returns
  `IsTruncated=true` and is reported as `edges_list_failed`
  (`hacapacity_observe.go:158-159`), so `edges_list_capped` (`:307-309`) only fires
  at exactly 201 keys. Both are unknown; the dev card's cap remedy keys off the code.
  Fix: return a typed capped error on truncation.
- **P3-5, T1, diagnostics.** A known `serves_shared_pool=false` exclusion returns an
  empty code (`hacapacity.go:503`), so `CreateBlockers` lists nothing for that file
  (`:330`). Fix: return `shared_pool_excluded`.

## Deferred-minor triage (ledger-minors-rulings.md)

None must be fixed before merge. Reasons:

| Minor | Triage |
|---|---|
| T0 one-off PUT per box | Stated in the census claim; keep for the card/runbook. Follow-up. |
| T0 golden role fields via fake RoleSource | Accepted; real seam. Follow-up none. |
| T1 P3-4 haJSON depth | Follow-up, first in line (P3-1 above). Bounded by the 1 MiB body, written by root-run box agents; no crash at that bound, but a large transient stack. |
| T1 P3-5 unbounded shutdown wait | Follow-up. Both SDK clients honour the cancelled context; DirStore reads are local. |
| T1 P3-6 exact-key edges reads | Follow-up. Only a non-Go writer or a hostile box emits case-variant keys; the effect needs a hostile publisher who could already lie about headroom. |
| T1 P3-7 unknown-scope ref conflicts | Follow-up; fail-safe. |
| T1 P3-8 empty secrets_key_fp unknown | Follow-up; fail-safe (refuses, never admits). Card: verify every HA box publishes a fingerprint. |
| T1 P3-9 config limit constant name | Follow-up; cosmetic. |
| T1 test gap: identity record absent | Follow-up; code path is `identity_missing` = unknown (`hacapacity_observe.go:414-416`). |
| T1 dirPage scratch toward bound, C11 flap, empty signature excluded, DirStore subdirs | Follow-up; each fail-safe or within R7. |
| T3 extra GETs per HA create | Follow-up; disclose on the card (`apiinstances.go:2281`, `apisidecars.go:391`, `domainattach.go:229`). Record reads, not capacity reads. |
| T3 400 region list with nil cands | Follow-up; message completeness only in a rare app-derived case. |
| T3 checkPlacement reads under lockAccount | Follow-up; latency only. |
| T3 reattach tested plain-only, auth 404 not byte-compared | Follow-up test gaps. |
| T3 claims-mode 409 behind capacity | Design-mandated; no action. |
| T3 purchase attach panic not counted | Follow-up. Jobs recover panics (`jobs.go:234`), so a panicking attach would retry without the 10-attempt alert; the revision CAS still prevents concurrent loss. Fix later by counting up front and refunding capacity refusals. |
| T4 copy: no alias/reattach sentence | Copy follow-up; no behaviour gap. |

## Verdict

**READY**
