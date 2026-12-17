**Verdict: READY.** No P1 or P2. Each round 1 fix holds, and the tests I mutated go red without their fix.

## What I checked

- **Seed (`internal/hostenv/hostenv.go:643`)**: an empty apps domain writes no parameter and the regional keys land. Empty over an existing different value is still `ErrConflict`. With the skip removed, `TestSeedEmptyAppsDomainWritesNoParameter` fails with "ValidationException: plaintext is empty".
- **Numeric top-level label (`hostenv.go:413`)**: with the check removed, four rows of `TestAppsDomainRefusedEveryDoor` fail, plus the `192.0.2.1` rows at agent start and maintenance.
- **Member route rows unmarked (`internal/host/edgesfile.go:750`)**: with the member arm removed, `TestMemberEdgesFileLeavesCustomNamesUnmarked/member` fails with "dns_pointing = false". The fixed-box arm still expects false, so it is a real control.
- **Pending arm (`internal/edge/pending.go:200`)**: with `staticParents` dropped from `armPendingFromEnv`, the member static-parent rows fail.
- **TLS test (`wildcard_hapool_tls_test.go`)**: passes, and its no-apps-domain control keeps a manager through the static parent, so the two cases differ only in the apps domain. I did not mutate this one.
- **Readers of a member's `dns_pointing`**:
  - The readers are the home-map fold (`homemap.go:1154`), `servedInput`/`ServedHosts`, `ownServedHosts` (`homemap.go:798`) and `AliasNotPointing`.
  - Nothing in the console reads the mark; `Host.Pointing()` has no non-test caller.
  - A member's route rows are unmarked both before and after it carries the apps domain, so every reader sees what it sees on main and there is no one-off rewrite.
  - Alias rows still use the real apps domain. A pointing custom alias goes from no mark to `true`, which reads the same.
- **Fixed boxes and hub**: unchanged, because `roleSourceGroupMember` is false for a nil source and for a non-group admission.
- **The two member predicates agree for any running agent**:
  - A group-referenced agent exits unless the marker exists and `CARLOS_GROUP_ADMISSION=1` (`group_boot.go:29`, `:52`), so its role source is always a `fixedAdmission` with `group` true.
  - A managed box is a non-member under both predicates: `groupReferenced` is false and its admission is nil.
  - So no box has the stamper off while still marking rows, or the reverse.

## Findings

**P3-1. Plan sentence is now wrong** (`docs/superpowers/plans/2026-12-11-ha-pool-apps-domain-1091.md:79`). It still says a route host outside the apps domain carries `dns_pointing: false` and that a member's routes are all under it. The fix does the opposite on a member; the round 1 history on line 27 is right. A reader of the "other switches" section would expect the old behaviour.

**P3-2. The empty-value skip covers one key only** (`hostenv.go:646`, `:661`). A present-empty `CARLOS_HOST_CLAIM_ORIGINS` or any empty regional key still reaches `SetNew`/`Set` with an empty string, with the same half-finished seed. This is the same on main, not something the branch added, and I did not test it against real SSM.

**P3-3. The production call is still pinned only through the helper** (`internal/edge/edge.go:5737`). The test calls `armPendingFromEnv` itself, so swapping the production line back to `setPlatformDomains` leaves it green. The single call makes that slip unlikely; nothing through the constructor catches it.

## Not checked

- Census: skipped, Astra only per the brief.
- `haingress_pool_test.go` was not rerun; this round's diff does not touch it.
- The mutation runs for `internal/host` and `internal/edge` needed the sandbox off because the Go build cache is read-only inside it. They used a build overlay from scratch space, since removed; nothing in the worktree changed.
