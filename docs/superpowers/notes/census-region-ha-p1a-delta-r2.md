# Census delta since 48a6412a (region HA P1a, round 2)

Source: `make census-card` run against the chain that already holds the approved round-1 overlay (`census-card-r2.txt` beside this file). It covers the final fix wave: 9c7b537a (F1), 2ea08e52 (F2), a55b70fd (F3), c0d7ddfa (F5). Only these rows changed. Every other row of `docs/superpowers/notes/census-proposal-region-ha-p1a.md` is what Astra approved in round 1. The claim for each row below is in `docs/superpowers/notes/census-region-ha-p1a-claims.md`.

## Root-read census (21 units, 3 envelopes)

body (3):
- `internal/activator/admintoken.go` `ensureAdminToken`: takes a mint guard, asked only in its missing-token branch.
- `internal/activator/instancekey.go` `ensureInstanceKey`: the same, for the key.
- `internal/activator/harelease.go` `Service.releaseHAClean`: its slice check moved into `haHostEmpty`.

sites (10):
- `internal/activator/activator.go` `Service.doWake`: +whole:Route x2, the two `giveBackAfterStart` calls.
- `internal/activator/backend_exec.go` `ExecBackend.seedChild`: -whole:Route.
- `internal/activator/backend_exec.go` `ExecBackend.spawnChildFrom`: -whole:Route.
- `internal/activator/claim_snapshot.go` `ExecBackend.EnsureClaimAdminToken`: -registry:Host.
- `internal/activator/hasecrets.go` `ExecBackend.haSecretsReady`: -whole:Route. It takes the captured env bytes and no longer classifies the host.
- `internal/activator/instancekey.go` `ExecBackend.BackfillInstanceKey`: -whole:Route. Back to main's body.
- `internal/activator/instancekey.go` `ExecBackend.ensureInstanceKeyAt`: +whole:Route, `haMintGuard`.
- `internal/activator/maintenance.go` `Service.cleanupFailedWake`: +registry:Host, +whole:Route x3, the HA host-slice proof.
- `internal/activator/opset.go` `Service.reapUnprovenWake`: +whole:Route, the HA host-slice proof.
- `internal/activator/prepare.go` `ExecBackend.prepareKeyedAt`: -registry:Host x3, -whole:Route.

new (7), each written legacy, accepted-legacy:
- `internal/activator/harelease.go` `Service.haHostEmpty`
- `internal/activator/hasecrets.go` `ExecBackend.captureLaunchEnv`: +file:ReadFile on the flat arm only.
- `internal/activator/hasecrets.go` `ExecBackend.ensureAdminTokenFor`
- `internal/activator/hasecrets.go` `ExecBackend.haMintGuard`
- `internal/activator/hasecrets.go` `ExecBackend.launchEnvLayer`
- `internal/activator/maintenance.go` `Service.giveBackAfterStart`
- `internal/activator/maintenance.go` `Service.retainUnprovenWake`

removed (1):
- `internal/activator/hasecrets.go` `ExecBackend.haMintGate`: replaced by `haMintGuard`. It was new on this branch, so it does not appear on the full card against main.

Envelopes re-pinned:
- `internal/activator`: also covers `haHeld` and the `unprovenWake.sliceOnly` field, which are not units.
- `internal/lease`: `ProcessStateForTest`, a test helper that production never calls.
- `internal/provision`: `SetRecordRegion` and `HAMoveError`.

## Record-write census (8 re-pins, new layer `internal/provision/region_ha_p1a_census_test.go`)

Class and kinds are unchanged for all eight; only the digests move. Six of these were already failing before the fix wave.
- `internal/console/apiinstanceimport.go` `Server.handleAPIImportStopped`: record-writer.
- `internal/console/apiinstancemove.go` `Server.handleAPIInstanceMoveRequest`: record-writer.
- `internal/console/domainattach.go` `Server.attachDomainAs`: record-writer.
- `internal/console/fleets.go` `Server.placeAppTarget`: record-writer. F3 adds the `haMoveConflict` answer.
- `internal/host/bootstrap.go` `bootstrapWith`: key-site.
- `internal/hostfiles/publisher.go` `Publisher.Commit`: nonrecord.
- `internal/provision/provision.go` `SetRecordRegion`: record-writer. F3 adds the `HAMoveError` refusal under the CAS.
- `internal/provision/reconcile.go` `Reconcile`: key-site.
