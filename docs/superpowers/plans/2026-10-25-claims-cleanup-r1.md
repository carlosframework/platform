# Claims cleanup R1: move the live slices out of the claim packages

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** No claims-off production caller imports a claim package (hostclaim, park, hostops, hostbox, hostactors) for live behaviour, with no behaviour change. One dependency stays on purpose: the offline door's host claim check keeps `hostclaim.Read`, because telling a malformed claim (502) from a valid one needs hostclaim's full decode and `Validate`. It goes when R6 removes the claim objects' writers.

**Architecture:** Each live slice gets a neutral home (`provision`, `regionname`, `console`, `host`, `instancectl`). Claim packages that still use a symbol keep it as a thin delegate to the new home, or as a test-pinned twin where the import direction forbids delegation. Golden vectors land first and must pass unchanged after every move.

**Tech Stack:** Go.

**Spec:** `docs/superpowers/notes/claims-inventory.md` (on design-live-moves-ha) §2.4, §3, §4 row R1; `docs/superpowers/plans/2026-10-25-claims-cleanup.md` row R1.

## Global Constraints

- Claims-off behaviour byte-identical: Incarnation bytes (legacy and created forms), placement codes, offline-door statuses and messages.
- Targeted tests only locally (`nice -n 19 go test ./internal/<pkg>/ -run <X>`); `go build ./...` plus `GOOS=darwin` and `GOOS=windows` before the push; `go vet` on touched packages.
- Census: `make census-card`, CLAIMS file, `make census-propose NAME=claims-cleanup-r1`. A refused class (`removed`, `new`, `reads`, `other`) stops the branch for a report.

## Review Focus

- A present-but-malformed `control/hosts/<host>.json` stays a 502: the claim object is still read through `hostclaim.Read`, because only the claim schema can tell a malformed object from a claim. Pinned by `TestOfflineDoorAbsenceChecksRefuseAndFail`. The admission and backfill checks are console-local.
- A backfill plan at phase `done` must still be allowed; the console-local verify must re-encode canonically, so the local plan type copies `hostops.BackfillPlan`'s shape exactly (pinned by a test that signs a `hostops.BackfillPlan` and reads it locally).
- An invalid host or account shape must still give 502 on the claim and admission checks.
- `hostclaim.Incarnation` must keep returning `hostclaim.ErrMalformed` for its claim callers.

---

### Task 1: Golden vectors

**Files:** Test: `internal/provision/incarnation_test.go`, `internal/regionname/region_golden_test.go`, `internal/host/boxreference_golden_test.go`

- [ ] Pin `hostclaim.Incarnation` today for one legacy (zero time) and one created (`2026-10-01T12:34:56.789Z`) record, plus one malformed account, as literal hex strings (computed from main before any move).
- [ ] Pin `HomePlacementCode`, `PlacementRegion`, `SameRegion`, `PlacementMatches` over a table (home "", "ie"; codes "", "ie", "uk", "@home", "Bad", 17 chars) through `park.*`.
- [ ] Pin `hostactors.GroupBoxReference("123456789012", "i-0a61f580df1acfa65")` and `hostbox.RequestLimit == 120s`.
- [ ] Run; commit.

### Task 2: Incarnation into provision

- [ ] `provision.Incarnation(account, app, host string, created time.Time) (string, error)` in `internal/provision/incarnation.go`; `provision.ErrIncarnation`.
- [ ] Golden test runs against `provision.Incarnation` too; `hostclaim.Incarnation` delegates and maps errors to `ErrMalformed`.
- [ ] Switch `dbreads/agent.go`, `host/runexec.go`, `console/apidbforward.go`, `console/apiruns.go`, the `runs/runs.go` comment.
- [ ] Run dbreads, runs, host `-run Run`, console `-run 'DBRead|Run'`; commit.

### Task 3: Placement helpers into regionname

- [ ] `regionname.PlacementMatches(home, code, engine string) bool`; `park.PlacementMatches` delegates.
- [ ] Golden table runs against `regionname.*` too.
- [ ] Switch `console/apiinstancemove.go` `homePlacementCode`, `host/movesoffline.go`, `host/movesoffline_seal.go`, `host/movessources.go` `parkRegion`.
- [ ] Run host `-run Offline`, console `-run 'Offline|Region|InstanceCreate'`; commit.

### Task 4: The offline door's checks, console-local; dead sentinels

- [ ] `offlineClaimEvidence` reads `apps/<acct>/<app>/admission.json` and `control/hosts-backfill.json` itself (`offlineAdmissionKey`, `offlineBackfillKey`, `offlineBackfillPlan` mirroring `hostops.BackfillPlan`). The host claim `control/hosts/<host>.json` stays on `hostclaim.Read` (see the goal).
- [ ] Tests: keys equal hostops'; a signed `hostops.BackfillPlan` reads locally; a malformed host claim gives 502, as on main; an unreadable object gives 502.
- [ ] ~~Delete the `hostops.ErrPending`/`ErrContract` comparisons at `domainattach.go`, `apidomains.go`, `apisystem.go`, `scandeliver.go`.~~ Not done: each never matches claims off (the sources are `domains`/`provision`/`objstore`/`appconfig` on an ungated store), but each does match claims on, and `TestClaimScanCallbackContentionAndSettlement` and `TestClaimScanMasterRotationSkipsBusyApp` pin two of them. Deleting them changes claims-on behaviour, so they go with R6, when their sources do.
- [ ] Run console `-run 'Offline|Domain|Scan|System'`; commit.

### Task 5: RequestLimit, GroupBoxReference, the unit control group

- [ ] `host.claimsShutdownLimit = 120 * time.Second` replaces `hostbox.RequestLimit` in `agent.go`; `host.groupBoxReference` replaces `hostactors.GroupBoxReference` in `boxreference.go`; golden tests pin both against the claim twins.
- [ ] `instancectl.RunUnitControlGroup` in `names.go`; the offline round calls it; `ClaimUnitControlGroup` stays as a delegate for its ~25 claim callers (renaming them all would edit census authority units for no live gain). Golden test pins the path.
- [ ] Run host `-run 'BoxReference|Joining|Group'`, instancectl, activator `-run RoleLaunch`; commit.

### Task 6: Census, builds, push

- [ ] `make census-card`; CLAIMS; `make census-propose NAME=claims-cleanup-r1 CLAIMS=<file>`; `TestPlan14RootReadCensus`, `TestPlan14RootInputInventoryCoverage`.
- [ ] `go build ./...`, darwin, windows; `go vet` touched packages; `gofmt -l`.
- [ ] Commit, push, `amadan ci status carlos/platform -branch claims-cleanup-r1`.
