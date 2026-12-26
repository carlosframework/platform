# HA readiness #2161 — round 1 of 3

Reviewed `e3aaa348b..78f9b569b` and the specified working-tree changes against the approved design and plan.

**Two P1 findings and seven P2 findings.** The root-read census is rejected.

## P1 — blocks merge

### 1. A root-run agent walks tenant-controlled files

**Fault family — root must take no new input from tenant-writable paths.**

`internal/host/agent.go:1164–1169` starts the survey whenever `CARLOS_FLEET` is empty. There is no effective-UID check.

A root-run agent is an explicitly supported execution path. `internal/host/agententry.go:64–70` skips the restore drill's records in that case and still calls `run()`. Lines 100–107 explain the census rule behind that exclusion.

The new pass reaches:

- `internal/host/hareadiness.go:194–215` — opens and enumerates the instance directory.
- `internal/host/hareadiness.go:219–232` — opens the app's files directory.
- `internal/hostfiles/survey_unix.go:103–115` — opens individual app-named files.

**Failure scenario.** A root-run agent with an armed activator and an ordinary nested instance starts opening tenant-controlled files ten minutes after startup. The descriptor protections prevent symlink traversal, but these are still new root opens. Root's permission to read files also makes the unreadability assessment unreliable for the normal agent user.

**Fix.** Disarm the entire pass for effective UID zero, following the existing `drillRecordsArmed(agentEuid())` precedent. Add a startup test proving that neither a root-run agent nor a fleet agent reaches the survey.

### 2. The code-health gate rejects `runAgent`

**Fault family — the code-health ratchet.**

`internal/host/agent.go:1167–1169` adds three code lines to `runAgent`. I counted 676 code lines at the base and 679 at the reviewed tip. `.amadan/code-health.tsv:2187` allows 676.

`internal/codehealth/scan_test.go:405–436,570–592` defines the line count. `internal/codehealth/codehealth_test.go:117–131` fails an increase.

**Failure scenario.** The branch fails `make code-health` even after the pending command wording and census overlay are supplied.

**Fix.** Extract the readiness startup and an existing related startup responsibility into a named helper, bringing `runAgent` back within its allowance. Put the UID and fleet checks from finding 1 in that helper.

## P2 — fix without a separate review round

### 3. A previous copy's survey can make a new copy ready

**Fault family — evidence must belong to the current instance and copy.**

`internal/host/hareadiness.go:111–132` retains results by hostname alone. `internal/status/hareadiness.go:26–33` carries no lifetime or move identity. `internal/console/apisystemhareadiness.go:264–271,330–337` joins on region and hostname alone.

The existing registry already distinguishes these cases with `Incarnation` and `ServingSeq` (`internal/registry/registry.go:84–97`). `internal/provision/copysince.go:5–21` identifies the beginning of the current copy, including placement changes outside guarded moves.

**Failure scenario.** An instance is surveyed clean, moves away and returns within the evidence window, or is recreated under the same hostname. A current heartbeat can carry the previous copy's clean survey alongside the new copy's nested layout. The console reports `ready` before the new copy has been checked.

**Fix.** Bind cached results to the route's account, app and lifetime pair. Invalidate them when that identity changes. Reject evidence predating the record's creation or `provision.CopySince(rec)`. Add move-away-and-back and hostname-reuse tests.

### 4. Incomplete box evidence can still produce `ready`

**Fault family — readiness requires complete evidence from the serving boxes.**

`internal/console/apisystemhareadiness.go:254–264` uses `boxesComplete` only for the report-wide `Complete` flag. Lines 322–338 discard boxes without usable placement, metrics or layout. Lines 146–161 then accept any nonempty collection of surviving clean evidence.

`internal/status/fleet.go:280–309` explicitly skips unreadable, corrupt and oversized reports while setting completeness false.

**Failure scenario.** Two platform boxes hold the same host. One reports a clean tree. The other report cannot be read. The answer says `complete:false` but counts that host as `ready`, although the second copy was never checked by the join.

**Fix.** Preserve uncertainty about potentially serving platform boxes separately from the evidence that supplies reasons. Require complete platform coverage before returning `ready`, using placement and serving information to narrow the affected hosts where possible. Keep customer-fleet failures separate. Test a clean box alongside an unreadable second report.

### 5. The survey misses files that HA's separate secrets publisher refuses

**Fault family — a clean survey must agree with the complete HA publication path.**

`internal/host/hareadiness.go:232–240` skips the publisher's excluded paths and exempts platform names beside the files directory. `internal/layout/pubclass/pubclass.go:137–141,175–181` excludes `instance.key` and `report.token` from ordinary publication.

HA publishes those separately, along with `<host>.env`. `internal/activator/hafiles.go:46–47,572–580` requires each present item to be readable as a regular file within 1 MiB. `internal/instancefs/instancefs.go:136–155` enforces that limit.

**Failure scenario.** A nested instance has ordinary files and a `report.token` that is a directory, symlink or regular file larger than 1 MiB. The survey skips it and reports a clean tree. HA publication fails.

**Fix.** Add a metadata-only check for the three sealed paths using the same classification and size limit. Allow absence, report unsupported types, unreadability and excessive size, and never read their contents. Cover all three paths in the instance survey tests.

### 6. The two-minute limit does not cover the whole walk

**Fault family — bounded per-instance work and memory.**

`internal/host/hareadiness.go:73–76` creates the timeout, but lines 215–242 read and sort every sibling name and classify every sibling without checking the context.

`internal/hostfiles/survey_unix.go:25–30,89–98` also obtains entire directory listings before checking cancellation. `internal/hostfiles/dir_unix.go:70–79` implements those listings with `Readdirnames(-1)` and a full sort.

**Failure scenario.** A million-entry directory consumes memory proportional to its entire listing. An instance with a missing files directory and a very large sibling listing can finish after its deadline and still return a successful survey. A stalled listing holds up every subsequent survey.

The independent status goroutine is a good separation. The survey does not hold its mutex during filesystem I/O.

**Fix.** Enumerate in bounded batches, check the context between batches and sibling entries, and check it before returning success. Keep only the bounded examples needed for reporting. Add cancellation tests covering the sibling-only and missing-files-directory paths.

### 7. Failed record GETs are missing from `unreadable`

**Fault family — incomplete inventory must account for skipped records.**

`internal/console/apisystemhareadiness.go:249–259` sets `Unreadable` to the size of the record walk's unreadable map.

The tolerant walk handles GET failures differently from malformed records. `internal/provision/reconcile.go:3517–3535` sets `complete=false` on a GET failure and adds only malformed or mismatched records to the map. The judged equivalent at `internal/provision/lifetime_judge.go:370–386` has the same distinction.

**Failure scenario.** One listed instance record cannot be fetched. Its peers appear, `complete` is false, and `unreadable` is zero.

**Fix.** Expose failed record reads from the tolerant walk, separately if necessary to preserve existing callers' contracts. Count them in the readiness response. Test a failed GET as well as malformed JSON, with and without the lifetime judge.

### 8. `HABlockers` accepts an empty channel

**Fault family — record eligibility must agree with HA routing and provisioning.**

`internal/provision/hablockers.go:54–72` relies on `ValidateShape` for invalid records. `internal/provision/reconcile.go:1484–1495` explicitly documents that `ValidateShape` does not inspect `Channel` and separately refuses an empty channel. The HA ingress projection refuses one too (`internal/provision/haingress.go:46–49`).

**Failure scenario.** An existing nested route retains a recent clean survey while its record has an empty channel. The report can call it `ready`, although the HA ingress projection would refuse it.

**Fix.** Include an empty channel and invalid HA identity in the shared invalid-record decision. Add a table test against the actual ingress prerequisites. Correct the harmless-field explanation at `internal/provision/hablockers_test.go:109–112`.

### 9. The CLI cannot read a sufficiently large valid report

**Fault family — the command must deliver the complete deployment-wide answer.**

`system_hareadiness.go:100` uses `sess.getJSON`. `apimode.go:802–810` applies the default response limit, which is 1 MiB (`apimode_limit.go:15–25,70–76`).

The file-name budget is per box, while the console combines every box's results into one response.

**Failure scenario.** I constructed an in-memory response with 20 boxes contributing 100 instances each, three 200-byte examples per instance. Each box contributes 60,000 example bytes, within its 64 KiB budget. The combined compact JSON is **1,654,157 bytes**. The CLI rejects the entire answer before either output mode can print it.

**Fix.** Use `getJSONLimit` with an explicit readiness response budget, following the other large operator commands. Add an HTTP-backed test above 1 MiB and another at the chosen upper bound.

## P3 — follow-up

### 10. A bucketless console can panic instead of returning an error

**Fault family — predictable operator API failures.**

`internal/console/apisystemhareadiness.go:202–207,249–250` proceeds directly to the record walk. `internal/console/recordview.go:36–40` returns the nil live store when no bucket is configured, and `internal/provision/reconcile.go:3304–3308` calls `List` on it.

The existing system-status handler guards this supported configuration at `internal/console/apisystemupdate.go:199–209,1295–1301`.

**Failure scenario.** An authorized operator asks a console without a deployment bucket for readiness and receives a failed request instead of a diagnosis.

**Fix.** Call `s.systemBucket(w)` immediately after authorization. Add a bucketless handler test.

## Other review checks

- **Heartbeat compatibility.** `internal/status/snapshot.go:1647–1663,1731–1742` preserves the old tier sequence when readiness is absent. With readiness present, the original sequence is reached after dropping examples and then the block. The copy helpers at `internal/status/hareadiness.go:35–58` preserve the caller's data.
- **Public status.** `internal/status/fleet.go:171–184` constructs the public box explicitly and excludes private metrics. The new dry-run checks cover both the required private presence and forbidden public presence.
- **Untrusted names.** `internal/hostfiles/survey.go:56–63` quotes examples to ASCII. `internal/console/apisystemhareadiness.go:79–98,188–193` puts names beneath `untrusted`. `system_hareadiness.go:176–207` and `system_incidents.go:99–116` protect terminal output.
- **Console cost.** On a live bucket walk, expect one GET per account manifest, one per instance record, normally one additional slot GET per judged record, one per sidecar record, and one per selected heartbeat. The listings cover accounts, app directories, instance prefixes, sidecar prefixes and platform/fleet heartbeat prefixes. The S3 path avoids listing entire app contents (`internal/provision/reconcile.go:3581–3637`, `internal/provision/sidecar.go:416–441`). A complete record-view snapshot can serve the record walk from memory. Sidecars and heartbeat reads remain live. Region filtering happens after the full walk.

## Census verdicts

The following decisions cover the eleven claims in `census-ha-readiness-2161-claims.tsv`. Rejections involving the survey share finding 1's root-input boundary.

| Unit | Verdict | Evidence and basis |
|---|---|---|
| `internal/host/agent.go:runAgent` | **Reject** | `agent.go:1164–1169`, `agententry.go:67–70`. Starts the new walk under a supported root-run configuration. |
| `internal/host/agent.go:statusLoop` | **Approve** | `agent.go:4939–4945`, `hareadiness.go:144–174`. Copies in-memory results into private probes. |
| `internal/status/dryrun.go:DryRun` | **Approve** | `dryrun.go:506–511,609–619,720–722`. Checks existing dry-run output and strengthens publication checks. |
| `internal/status/dryrun.go:dryRunFixtures` | **Approve** | `dryrun.go:235,315–318`. Adds synthetic in-memory evidence. |
| `internal/status/snapshot.go:CollectBox` | **Approve** | `snapshot.go:993–1000,1596–1604`. Copies the supplied map into private metrics. |
| `internal/host/hareadiness.go:haReadinessPass.start` | **Reject** | `hareadiness.go:57–77`. Lists registry routes and dispatches filesystem surveys without excluding root execution. |
| `internal/host/hareadiness.go:haReadinessPass.sweep` | **Reject** | `hareadiness.go:102–134`. Dispatches the root-reachable survey on registry-selected routes. |
| `internal/host/hareadiness.go:haReadinessRows` | **Approve** | `hareadiness.go:180–187`. Filters supplied route values. No additional filesystem operation in this unit. |
| `internal/host/hareadiness.go:surveyInstance` | **Reject** | `hareadiness.go:194–205`, `layout/plan.go:109–111`. Constructs the instance path for the root-reachable walk. |
| `internal/host/hareadiness.go:surveyInstanceFiles` | **Reject** | `hareadiness.go:208–242`, `instancefs/instancefs_linux.go:95–97,165–211`. Opens and enumerates tenant-writable directories. Descriptor confinement does not settle the root-input objection. |
| `internal/hostfiles/survey_unix.go:Survey.file` | **Reject** | `survey_unix.go:103–115`. Opens app-named files on the root-reachable path. The proposed frozen legacy disposition cannot cover this new root read. |

### Re-pinned envelopes

| Envelope | Verdict | Evidence and basis |
|---|---|---|
| `internal/host` | **Reject** | `agent.go:1164–1169`, `hareadiness.go:57–77,194–242`. New root-reachable directory walk. |
| `internal/hostfiles` | **Reject** | `survey_unix.go:20–32,37–73,78–115`. New root-reachable metadata queries and file opens. |
| `internal/provision` | **Approve** | `hablockers.go:47–75`. Pure assessment of a supplied record. Finding 8 concerns eligibility correctness. |
| `internal/status` | **Approve** | `hareadiness.go:12–58`, `snapshot.go:1602–1604,1647–1663`, `dryrun.go:609–619`. Additive private data and publication checks. |

## Verification

`git diff --check` and formatting checks passed. I made no edits and ran no full suites. The focused Go tests could not start because the sandbox denied creation of Go's work directory, and the escalation request failed. The code-health finding is based on the verified source count and gate implementation.

## Verdict

**NOT READY**