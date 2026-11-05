# Region HA follow-ups branch: P3 follow-up list

From the per-task and branch reviews of branch region-ha-followups (2026-11-03/04). None starts a review round.

- Item 1 r1 P3-1: "unbound" means no row in this box's local identity registry; the fixed-identity config and not-yet-loaded S3 box records are not consulted. State the definition above `departureIdentities.Proof`.
- Item 1 r1 P3-2: no witness drives `AdoptHost` through a successful unbound fallback counting EC2 calls and log lines.
- Item 1 r1 P3-3: the "context error" row of the Proof classification has no test.
- Branch r1 P3-1: a binding made by the identity walk has no observation, so item 1 treats it as bound and refuses the visitor EC2 fallback on a box that never saw the peer alive.
- Item 2 r1 P3-1: every finalizer page carries the reason `termination_unproven`, including lifetime changes and a proven termination whose follow-up failed. Map causes to codes.
- Item 2 r1 P3-2: the page throttle is per box, in memory; each survivor pages hourly per host and a restart resets it.
- Item 2 r1 P3-3: the production witness does not show the second adoption attempt reached the proof check.
- Item 2 r1 P3-4: the `ref == ""` fallback in reportTakeover is unreachable.
- Item 5 r1/r2 P3-4: the P1-1 witness's "B not suspect" checks rely on B's success note landing before A's failure note; comment it.
- Item 5 r2 P3-5: time queued behind a healthy connect still comes out of the handshake budget (pre-existing).
- Census P3-2 / branch P3-6: the retained-edges page subject is now prose, not `ha_departure_edges_retained`; check alert routing filters before the roll.
- Branch r1 P3-3: the identity-map character set is enforced only by `carlos system host-env write`, not when a hand-written host.env is read.
- Branch r1 P3-4: the runbook should quote the exact `publish-record` command and name the departure log line an operator searches for.
- Branch r1 P3-5: the permission notice says "read and delete edges files"; the same fault also comes from opening the bucket and indexing the deletion.
- Branch r1 P1-1 (fixed as docs): Ruling P17 assumed an operator could replace `control/boxes/<ref>.json`; the bucket policy `BoxRecordsAreNeverDeleted` forbids it. The runbook now says a recreated fixed box takes a new reference. If reusing a reference is ever needed, it needs a ruling to lift that policy statement.
- Branch r2 P3-1: records of departed fixed references stay in the bucket for good; boxes that never bound one re-read it on each identity walk (backoff up to 300 s).
- Branch r2 P3-2: the runbook's SSM scope sentence depends on `ssm_parameter_arn`; the role-level copy route does not mention KMS decrypt for a parameter encrypted in another region.

## P1b-3b slice S (B6) follow-ups

- P3-1: Record the required rollout order in the merge/release note: upgrade every box reading the bucket before enabling console HA stamping for sidecars; a pre-B6 box can mint a flat-path row that stays stuck after upgrade (`internal/provision/sidecar_reconcile.go`, `internal/activator/hawake.go`).
- P3-2: Give sidecar adoption refusals sidecar wording and separate placement/unknown-manifest reason codes; the current page says instance and blames the pool (`internal/host/hadepartures_wiring.go`).
- P3-3: Share the sidecar placement predicate or pin its copies against reconcile with a table test (`internal/provision/sidecar_reconcile.go`, `internal/host/hadepartures.go`, `internal/edge/wakeplacement.go`, `internal/console/hacapacity.go`, `internal/sim/regionha/duties_model_test.go`).
- P3-4: Share the pool grammar or test that evidence validation agrees with `provision.ValidPool` (`internal/edgesfile/servedpools.go`, `internal/provision/provision.go`).
- P3-5: Obtain the raw HRW winner from boxchoice or assert the unfiltered production decision instead of copying the hash calculation (`internal/edge/sidecar_ha_test.go`, `internal/boxchoice`).
- P3-6: Retain the tests-first exception in the task ledger: `TestSidecarNeverAdvertisedOrDialled` has mutation RED evidence, not pre-implementation RED (`internal/host/sidecar_ha_test.go`, `.superpowers/sdd/2026-11-03-region-ha-p1b3b-duties/task-B6-report.md`).
- P3-7: Record the visible create-policy change in the merge/release note: HA regions now refuse always-on sidecars with 400 and pooled sidecars with 409 (`internal/console/apisidecars.go`, `internal/console/sidecar_ha_test.go`).
- P3-8: Document the stopped-unit/nosymfollow invariant beside the listener's path-based chmod, and explain that raw inbound evidence distinguishes absence from false (`internal/activator/sidecar_ha.go`, `internal/edge/homemap.go`).
- Census P3-1: `KillHost`/`EmptyHost` pick the nested-sidecar stop proof by row layout; also require `rt.HA && rt.Provisioned && rt.Socket == ""` (`internal/activator/genbackend.go`).
- Census P3-2: create the worker `agent.sock` with permissions set before bind, as the edge does, instead of chmod by path (`internal/activator/sidecar_ha.go`).
- Re-review P3: the claim create path's manifest re-check has no test, and an ambiguous claim-path 202 pending could later write the record outside the app lock while an enable runs; it fails safe (`internal/console/apisidecars.go`).
- Branch P3-1: a failed sidecar manifest read on one reconcile pass overwrites a known placement in the local lifetime index with ""; that box skips the sidecar's due work until the next good pass (`internal/provision/sidecar_reconcile.go`, `internal/provision/lifetimeindex.go`).
- Branch P3-2: a second trigger for the stuck flat-path row: a never-run unstamped sidecar deleted and re-created stamped under the same name within one reconcile interval. Neither trigger alerts; add a page when a stamped record's row is not nested (`internal/provision/sidecar_reconcile.go`).
- Branch P3-3: the console sidecar list type embeds `SidecarRecord`, which now has its own JSON decoder, so decoding the list type would drop two fields; encode-only today (`internal/console/apisidecars.go`).
