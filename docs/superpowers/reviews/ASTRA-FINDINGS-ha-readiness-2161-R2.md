# HA readiness #2161 — round 2 of 3

Reviewed `e3aaa348b..eb0d9c933` and the specified working-tree changes against the approved design and plan.

**No P1 findings. Eight P2 findings. Root-read census approved.**

## Round 1 findings

| # | Severity | Finding | Resolution |
|---|---|---|---|
| 1 | P1 | Root-run agent walks tenant files | **Resolved.** `internal/host/hareadiness.go:54,88–91` excludes root and fleet agents before installing the survey. |
| 2 | P1 | Code-health gate rejects `runAgent` | **Resolved.** The function is back to 676 code lines, matching `.amadan/code-health.tsv:2187`. |
| 3 | P2 | Previous copy's survey accepted | **Partly resolved.** The cache checks identity at sweep start, but the result can outlive that identity. |
| 4 | P2 | Incomplete box evidence produces `ready` | **Partly resolved.** Failed reads now prevent readiness. Reports without layout and reports omitted by the listing horizon still disappear. |
| 5 | P2 | Sealed files escape the survey | **Partly resolved.** All three paths are normally checked. A broken files directory suppresses the independent environment-file check. |
| 6 | P2 | Two-minute limit misses parts of the walk | **Partly resolved.** Listings are bounded and cancellation is checked between entries. A blocked syscall and the final EOF still escape the deadline. |
| 7 | P2 | Failed record GETs missing from `unreadable` | **Resolved.** Both walks count failed reads through `Coverage.Unread`. |
| 8 | P2 | Invalid HA record identity accepted | **Partly resolved.** Empty channels and invalid hosts are rejected. The complete HA lifetime identity remains unchecked. |
| 9 | P2 | CLI rejects large valid reports | **Resolved.** `system_hareadiness.go:23–25,104–106` uses 32 MiB, with HTTP boundary tests at `system_hareadiness_test.go:146–172`. |

Round 1's P3 is also resolved. `internal/console/apisystemhareadiness.go:225–227` calls `systemBucket` before the walk.

## P1

None found.

## P2

### 1. A survey spanning a copy change can still certify the replacement

**Fault family — evidence belongs to the current instance and copy.** Carries forward R1 #3.

`internal/host/hareadiness.go:137–167` takes one registry snapshot, builds the entire due list, surveys each route later, and stamps `CheckedAt` **after** the survey. It stores the identity from the original snapshot without rechecking it.

`internal/host/hareadiness.go:179–208` subsequently publishes by hostname alone. The wire row at `internal/status/hareadiness.go:26–33` carries no identity. The console's protection at `internal/console/apisystemhareadiness.go:155–165,197–200` compares timestamps.

**Failure scenario.** A survey opens the old copy's directory. The instance is replaced or a move finishes before the survey returns. Its completion timestamp passes the new record's time boundary. A heartbeat containing the replacement's nested layout and the previous copy's clean result can produce `ready`.

The vulnerability to stale evidence lasts until another sweep, which may be substantially later on a busy box.

**Fix.** Bind the check to its start time and copy identity, then compare that identity with the routes used for the heartbeat. Discard mismatches. Add a test that changes the copy while the survey is blocked, before it publishes its answer.

### 2. A second platform box can disappear from the readiness decision

**Fault family — complete evidence from potentially serving boxes.** Carries forward R1 #4.

`internal/console/apisystemhareadiness.go:277,294–296,349–360` skips a box entirely when metrics or layout is absent. This includes a report whose `RouteServing` explicitly names the instance. That field records the build the box started for a route (`internal/status/snapshot.go:928–933,1409–1414`).

There is a second omission. `internal/console/reqmemo.go:203–211` uses the ordinary aged loader. `internal/status/fleet.go:258–277,280–289` drops reports last modified more than 24 hours ago before determining completeness.

**Failure scenario.** Two boxes hold the host. One reports a clean survey. The other names the host in its serving metrics but has no layout, or has stopped reporting long enough to disappear from the listing. The console sees one clean check and can return `ready`.

The pure join's missing-layout test at `internal/console/apisystemhareadiness_test.go:64` cannot exercise the first case because the production evidence builder discards the box before the join.

**Fix.** Preserve uncertainty from other host-bearing metrics when layout is missing. Establish coverage against the platform's expected serving boxes, distinguishing retired boxes from silent ones. The existing bounded `loadBoxesUnaged` at `internal/console/hotreads.go:394–404` is available for investigating older reports. Add both cases through the real handler.

### 3. A broken files directory hides a separate environment-file loss

**Fault family — the survey covers every sealed publication path.** Carries forward R1 #5.

`internal/host/hareadiness.go:250–273` suppresses the entire `UnsealableSecrets` call when the files directory is a link, a file or inaccessible.

`internal/layout/pubclass/pubclass.go:219–229` lists `<host>.env` beside that directory and the other two sealed paths beneath it. `internal/activator/hafiles.go:597–604` independently reads each one.

**Failure scenario.** The files directory is a symlink and `<host>.env` exceeds the sealed-file size limit. Readiness reports only the link. Fixing the link exposes another blocker that was already present.

The approved ruling excludes the two subordinate key files. The environment file is independent.

**Fix.** Always check the environment file. Suppress only the two paths beneath a lost files directory. Test the combined case.

### 4. A stalled listing can exceed its deadline and return success

**Fault family — bounded per-instance work.** Carries forward R1 #6.

`internal/host/hareadiness.go:107–110` creates the two-minute context. `internal/hostfiles/survey.go:68–88` checks it before `Readdirnames` and between entries, but returns success immediately on EOF.

The open and stat calls in `internal/host/hareadiness.go:243–274` and `internal/activator/hafiles.go:560–577` are synchronous. The sweep waits for the survey at `internal/host/hareadiness.go:159–169`.

**Failure scenario.** The final sibling-directory read stalls past the deadline and then returns EOF. The survey can publish a successful check. If a filesystem operation remains stalled, subsequent instances never receive their checks.

The independent heartbeat remains responsive, and the million-entry listing memory problem is fixed.

**Fix.** Check the context after filesystem operations and before accepting success. Give the scheduler a bounded way to abandon a stalled check without accumulating abandoned walkers. Test cancellation during the final listing operation.

### 5. The record rules still accept an identity HA refuses

**Fault family — record eligibility agrees with HA wake and publication.** Carries forward R1 #8.

`internal/provision/hablockers.go:72–74` checks shape, hostname and channel. It does not check whether the record can become an HA lifetime entry.

`internal/provision/lifetimeindex.go:22–27` calls `Incarnation`, which checks account, app and host for legacy records (`internal/provision/incarnation.go:23–31`). The corresponding nonlegacy checks are in `internal/maintenanceguard/types.go:62–69`.

The publisher independently refuses invalid account and app names at `internal/hostfiles/sealed.go:73–83`.

The inventory accepts a nonempty app path segment without enforcing `ValidApp` (`internal/provision/provision.go:486–489`).

**Failure scenario.** An older record and matching object path contain an invalid app identifier. With a valid hostname, channel and recent clean survey, the report can call it `ready`. HA cannot construct its lifetime or publisher.

**Fix.** Use `LifetimeEntryOf(rec)` as part of the shared invalid-record decision. Cover malformed app and account identifiers with and without `CreatedAt`.

### 6. Duplicate live records can borrow the same clean check

**Fault family — one unambiguous record owns the evidence.**

`internal/console/apisystemhareadiness.go:284–298` judges records individually and looks up evidence by region and hostname. It never counts competing records.

`internal/provision/haingress.go:33–37,46–49` counts hosts across records and refuses forwarding unless the count is exactly one.

**Failure scenario.** Two legacy records under different apps name the same host and region. Both predate the latest clean check. The report can count both as ready even though the HA ingress projection refuses the ambiguous host. Legacy records without a lifetime slot can both survive lifetime judging (`internal/provision/lifetime.go:125–130`).

**Fix.** Count competing host records before filtering the answer by region. Mark ambiguous ordinary instances `invalid` and withhold shared evidence. Add a two-app duplicate-host test.

### 7. A failed file survey hides a known replication blocker

**Fault family — every known conversion blocker is reported.**

`internal/host/hareadiness.go:229–240` preserves the route's replication class even on a timeout or failed survey. `internal/console/apisystemhareadiness.go:197–205` returns before examining replication whenever `Error` is set.

**Failure scenario.** A daily-replicated instance times out while walking its files. The current box report says `daily`, yet the operator sees `unknown` without the replication blocker.

**Fix.** Check the freshness and copy boundary first. Apply the known replication class independently of file-survey success. A failed survey must still prevent `ready`. Add timeout and failure cases with batched and daily replication.

### 8. Hard-linked files are reported clean although restore separates them

**Fault family — a clean survey agrees with restore.**

`internal/hostfiles/survey_unix.go:71–84,115–127` treats readable regular files within the size cap as clean without inspecting their link count.

The manifest represents each path independently (`internal/hostfiles/manifest.go:33–49`). Restore writes each through a fresh temporary file and rename (`internal/hostfiles/restore.go:207–228,463–493`).

The randomized comparison at `internal/hostfiles/survey_unix_test.go:208–233` compares names, permissions and contents, so it cannot detect this difference.

**Failure scenario.** An app maintains two hard-linked names for one file. Both survive a restore with identical initial contents, but writing through one no longer updates the other. The running app has lost filesystem behaviour despite a clean report.

**Fix.** Report multiply linked regular files as a loss until publication preserves their relationship. Add a publish-and-restore test that checks file identity as well as contents.

## P3

None outstanding.

## Other review checks

- **Heartbeat compatibility.** `internal/status/snapshot.go:1647–1663,1731–1742` retains the existing fallback sequence when readiness is absent. When present, it drops examples and then the block before reaching that sequence.
- **Public status.** `internal/status/fleet.go:170–184` constructs the public box explicitly and excludes private metrics. The new dry-run checks exercise both private presence and public absence.
- **Untrusted names.** Examples are ASCII-quoted at `internal/hostfiles/survey.go:91–98`. The API places them under `untrusted` at `internal/console/apisystemhareadiness.go:206–211`. Terminal and JSON output apply the existing protections at `system_hareadiness.go:110–112,174–214` and `system_incidents.go:99–116`.
- **Console cost.** A live walk normally reads one object per account manifest, instance record, judged lifetime slot, sidecar record and selected platform heartbeat. Lifetime retries can repeat the record and slot reads. Region filtering occurs after the walk. The S3 path lists account and app directories, then instance and sidecar subtrees (`internal/provision/reconcile.go:3304–3319,3583–3639`, `internal/provision/sidecar.go:416–441`). A complete record-view snapshot can serve the record walk from memory. Customer-fleet heartbeat prefixes are excluded.

## Census verdicts

The census approval applies to the reviewed tip. The eight new frozen `legacy` / `accepted-legacy` dispositions are appropriate. The effective-UID gate at `internal/host/hareadiness.go:54,88–91` and `internal/host/agententry.go:98` prevents the new filesystem operations from running as root.

| Unit | Verdict | Evidence and basis |
|---|---|---|
| `internal/host/agent.go:runAgent` | Approve | `agent.go:1162–1164`, `hareadiness.go:45–48,88–91`. Existing snapshot startup preserved. Root excluded from the new pass. B/C/D/F authority retained. |
| `internal/host/agent.go:statusLoop` | Approve | `agent.go:4933–4938`, `hareadiness.go:179–208`. Copies in-memory results into private probes. |
| `internal/status/dryrun.go:DryRun` | Approve | `dryrun.go:506–511,609–619,717–722`. Strengthens checks over existing dry-run output. |
| `internal/status/dryrun.go:dryRunFixtures` | Approve | `dryrun.go:154–164,314–318`. Synthetic readiness evidence only. |
| `internal/status/snapshot.go:CollectBox` | Approve | `snapshot.go:993–1000,1600–1604`. Copies supplied data into private metrics. |
| `internal/host/hareadiness.go:haReadinessPass.start` | Approve | `hareadiness.go:88–122`. UID and fleet checks precede registry enumeration and survey setup. |
| `internal/host/hareadiness.go:haReadinessPass.sweep` | Approve | `hareadiness.go:125–173`. Dispatches surveys only through the gated start path. |
| `internal/host/hareadiness.go:haCopyOf` | Approve | `hareadiness.go:75–84`. In-memory route identity projection. |
| `internal/host/hareadiness.go:haReadinessRows` | Approve | `hareadiness.go:211–223`. Filters supplied registry rows under the gated pass. |
| `internal/host/hareadiness.go:surveyInstance` | Approve | `hareadiness.go:229–280`. Filesystem access is confined to the non-root pass. |
| `internal/hostfiles/survey.go:EachName` | Approve | `survey.go:68–89`. Enumerates a supplied directory descriptor. Both production callers are on the gated path. |
| `internal/hostfiles/survey_unix.go:Survey.file` | Approve | `survey_unix.go:115–127`. Non-root descriptor-relative open and close, without reading contents. |
| `internal/activator/hafiles.go:UnsealableSecrets` | Approve | `hafiles.go:560–577`, `instancefs_linux.go:138–157,182–211`. Non-root inspection through the existing confined opener. |

### Re-pinned envelopes

| Envelope | Verdict | Evidence and basis |
|---|---|---|
| `internal/activator` | Approve | `hafiles.go:556–578`. New metadata helper reached only from the non-root survey. Existing publication path unchanged. |
| `internal/host` | Approve | `agent.go:1163,4936`, `hareadiness.go:45–54,88–122,136–208,229–280`. No new root filesystem operation or authority. |
| `internal/hostfiles` | Approve | `survey.go:52–109`, `survey_unix.go:22–128`, `survey_other.go:10–13`. Gated metadata walk with unsupported-platform refusal. |
| `internal/provision` | Approve | `hablockers.go:47–75`, `judgeselect.go:37–54,149–158`, `lifetime_judge.go:370–415,442–464`, `reconcile.go:3481–3543`. Pure eligibility assessment and read-failure accounting. Existing read and refusal paths preserved. |
| `internal/status` | Approve | `hareadiness.go:12–58`, `snapshot.go:1600–1604,1647–1663`, `dryrun.go:609–619`. Additive private data, bounded fallback and publication checks. |

## Verification and stopping rule

`git diff --check` and formatting checks passed. The checked-out `origin/main` matches the specified base. I independently counted 676 code lines in `runAgent`.

The focused Go tests could not start because the sandbox denied creation of Go's working directory and the escalation request failed. I made no edits and ran no full suites.

This is the first round without a P1. The repeated evidence, publication and deadline findings also engage the two-round stopping rule. My recommendation is to enforce copy identity and evidence completeness in one place, with regression tests covering changes during a survey and incomplete multi-box reports. The P2 changes remain subject to the census and any newly changed production-sensitive behaviour checks, without another whole-branch review.

## Verdict

**READY AFTER FIXES**