## Round 1 dispositions

| Finding | Status | Round 2 assessment |
|---|---|---|
| P1-1 — Stale staged manifest | Resolved | Same-app restaging is accepted under rev 2. The binary-kind check covers the remaining manifest distinction. |
| P1-2 — Executable pinning | Resolved | Pinning was removed. Same-app replacement is accepted. |
| P1-3 — Bind and egress races | Partly resolved | Same-app races are accepted. Retirement does not establish the assumed cross-app boundary. |
| P1-4 — Generation reuse | Partly resolved | Sequential reuse is addressed. An old generation start can remain in flight across reassignment. |
| P1-5 — Failed tightening | Resolved | Strict removal and refusal on errors other than `ENOENT` are specified. |
| P1-6 — Sweep teardown | Resolved | The revised lifecycle removes the teardown obligation for standing units. |
| P1-7 — Existing fixtures | Partly resolved | Several additional fixtures fail, and the verification expressions miss affected tests. |
| P1-8 — Rootfs removal guard | Resolved | The separate binary removal entry point and raw-owner allowance satisfy the structural guard. The new rejection fixture still needs registering. |
| P2-9 — Admission order | Resolved | Generation configuration follows disk admission. |
| P2-10 — Loaded-state testing | Partly resolved | The loaded-state model is appropriate. Several proposed tests still cannot distinguish the intended fixes. |
| P2-11 — Seed retry and cleanup | Resolved | Both submissions are checked and final-show failures receive detached cleanup. |
| P2-12 — Release visibility | Resolved | The API row conversion and binary ship documentation are covered. |
| P2-13 — Code health and census | Resolved | The extractions, existing fatal site, ratchet runs, chain manifest and review history are covered. |

Reviewed the plan at `1562cb734ecf39c4203e4794f32af7ec81980b19`, with the round 2 brief at `4ce7406c46ad8d6217a0f4843dc7fc4c20fc4078`, against spec rev 2 and the merged code at `f8855891d`. The intervening commit adds only the brief.

## P1 — Blocking

### 1. Decisions 1, 2 and 6, Task 3 — Retirement does not fence cross-app reuse

**Fault family — App ownership across host reassignment.** Carries forward P1-3 and P1-4.

The premise at plan lines 33–34 and 170–174 is false.

- `internal/provision/reconcile.go:2831–2837` retires an ordinary row through `claimRetire`. With claims disabled, `internal/provision/claimassembly.go:40–43` calls `reg.Delete`, which executes a SQL deletion at `internal/registry/registry.go:1344–1357`. There is no unit stop or termination proof.
- `internal/provision/reconcile_lifetime_test.go:412–440` explicitly exercises a hostname moving from `shop` to `cart` in two passes.
- Edge reconciliation happens after publishing the route map (`internal/edge/edge.go:1807–1821`). `RetireExcept` keeps a managed hostname without comparing its app, skips workers, and begins asynchronous stops (`internal/activator/activator.go:6498–6526,6543–6555`).
- The legacy stop fence covers generation-zero run starts only (`internal/instancectl/legacystart.go:19–36`). Generation registration counts attempts without excluding them (`internal/instancectl/gen.go:607–620`).
- Egress can restart running services after a revoke (`internal/instancectl/egress.go:698–718,819–848`). The restart does not resolve a JIT manifest.

**Failure scenario.** App A has a running JIT sidecar. Its registry row is retired and the host is minted for non-JIT app B. B's run start repoints the shared executable source and tightens its own unit. A revoke can restart the surviving sidecar against B's source with A's JIT drop-in. Both templates bind that source (`internal/host/units/carlos-instance@.service:84` and `carlos-instance-sidecar@.service:84`).

There is also a start already in progress to consider. `validateStagedExe` reads the row at `internal/instancectl/stagedexe.go:53–60`. The proposed resolver subsequently needs the account and app again. A reassignment between those reads can pair one app's validated executable with another app's same-version manifest. A reassignment after resolution can leave an old start free to submit against the new ownership.

**Fix.** Establish one host-ownership invariant covering every binary role, generation starts in flight and egress restarts. Refuse reassignment until the previous owner's starts are fenced and its units proven stopped, or refuse starts and restarts whose ownership cannot be established. Carry the validated account and app through manifest resolution. Add deterministic tests that pause a start across reassignment and exercise an egress revoke while an old sibling survives.

This is a repeated fault family under the stopping rules. My recommendation is the up-front refusal until ownership and termination can be proved. The other available cuts are removing the affected feature or enforcing the invariant centrally with a guard test.

### 2. Task 3 — Generation transcripts and first-reload fixtures still fail

**Fault family — Executable regression coverage.** Carries forward P1-7.

Plan line 125 accounts for prefix matching, but several assertions compare complete commands.

| Verified evidence | Failure |
|---|---|
| `internal/instancectl/server_gen_test.go:24,85,123–128` | `genShow` still expects the old complete property list. |
| `internal/instancectl/server_gen_test.go:31,97–103,872,893` | Reload and tier-specific answers overwrite `genCtl`'s answer without MDWE. |
| `internal/instancectl/size_identical_test.go:89,133–157` | Both generation transcripts and their unit-property block need changing in Task 3. |
| `internal/instancectl/legacy_claim_cleanup_rev3_test.go:260–269` | A directly constructed fresh `Server` explicitly rejects `daemon-reload`. Changing `serveOnSocket` does not reach it. |

**Failure scenario.** A correct implementation fails the existing exact transcript tests. A stale generation that reloads successfully still appears unapplied because its replacement answer lacks MDWE.

**Fix.** Update both complete command constants, the shared generation property block and every replacement answer. Give the artifact-free legacy test an explicitly warmed server, preserving its check that claim cleanup adds no calls. Run `TestNoSizeColumnIsByteIdenticalToMain` and `TestRev3LegacyStartWithoutClaimArtifactsKeepsOldPath` in Task 3. `TestSizeIdentical` matches neither.

### 3. Task 4 — Additional post-start fixtures return no usable MDWE

**Fault family — Executable regression coverage.** Carries forward P1-7.

The fallback at plan line 189 answers only the single-property query. It cannot supply the combined run and sidecar responses or the seed result property.

| Verified evidence under `internal/instancectl/` | Missing change |
|---|---|
| `client_test.go:25–46` | Combined run response and seed result. |
| `server_test.go:227–235,306,342–374,386–445` | Every-size start, populated-cgroup seed, cancelled-client seed and independent stale-invocation controller. |
| `hardening_test.go:52–59` | Successful run with an empty controller. |
| `fleetsize_test.go:54–64` | Successful fleet-size start with the old invocation query. |
| `legacystart_live_test.go:37–54,65–90,121–134,180–193` | Successful starts around legacy stop fences. |
| `egress_startpaths_test.go:112–126,194–205,336–363,465–471` and `egress_startpaths_linux_test.go:35–53` | Run, sidecar and seed answers shared by egress tests and ordinary-root demo tests. |
| `stagedexe_linux_test.go:103–116,185–193,214–220` | Successful sidecar and run starts need combined answers too. |
| `claimunit_test.go:53–82` and `legacy_claim_cleanup_rev3_test.go:135–147,260–269` | `unitCtl` has no MDWE property case. The artifact-free test returns a bare invocation. |
| `cmd_stagedexe_linux_test.go:116–140,148–187` | `bindRecorder` needs the combined sidecar answer as well as the command's single-property answer. |

**Failure scenario.** Successful starts receive an empty property, a bare invocation or a seed result without MDWE. The new check abandons them and returns an error. The stale-seed controller returns an entire result block to the pre-start MDWE query.

**Fix.** Update these fixtures in Task 4. Preserve explicit missing-property and failed-show tests. Extend verification to cover `TestClientStart`, `TestClientSeed`, `TestFleetSizeRootValidator`, `TestAKeepAlive`, `TestTheFence`, `TestAStuckJoin`, `TestOtherVerbs`, `TestEgress`, `TestDemoOrdinary`, `TestRev3`, `TestConcurrentCmdAndSidecar`, `TestTTY` and `TestNoSizeColumnIsByteIdenticalToMain`, alongside the existing selections.

### 4. Task 3 — A valid version beginning with two dots loses JIT

**Fault family — Consistent release resolution across start paths.**

`internal/release/versions.go:71–75` accepts `..v2`. The ship door accepts it at `internal/console/apicli.go:2415–2417`, and staging uses the same validator at `internal/release/versions.go:148–158,201–209`.

The proposed `LiveTarget` uses `versionOfTarget`. Its implementation at `internal/release/versions.go:398–413` rejects every relative path beginning with `..`, including `..v2/blog`.

**Failure scenario.** A valid JIT-enabled `..v2` release works through a validated `exe` start but silently retains MDWE on a live-link start. No race or foreign manifest is involved.

**Fix.** Distinguish the parent-directory component `..` and the `../` prefix from valid version names beginning with dots. Retain the exact raw-target comparison. Test `..v2` through both paths and retain traversal rejection tests.

## P2 — Fix without a separate review round

### 5. Task 3 — The dangling-target decision lacks an existence check

**Fault family — Live-target eligibility.**

Plan lines 18, 128 and 152–155 promise the default for dangling targets. `os.Readlink` and `versionOfTarget` establish only the target's spelling. `ReadStagedManifest` reads the sibling independently (`internal/release/versions.go:181–182,264–282`).

**Failure scenario.** The executable is absent but its valid JIT sibling remains. Exact path equality and manifest validation both succeed.

**Fix.** Verify that the exact target is an existing regular staged file before granting JIT. Test a dangling target with a valid JIT sibling present. Include an invalid legacy account resolving to ops and an ordinary account with the same app and version. The ops mapping is intentional (`internal/registry/registry.go:1537–1545`).

### 6. Tasks 3 and 4 — Several tests cannot prove the changes they name

**Fault family — Independent evidence for reload debt and authorization.** Carries forward P2-10.

- **Generation reload mutation.** Plan lines 157–159 and 181 plant a drop-in before testing whether MDWE forces reload. Removing the file already forces reload. Use a warmed server, no file, no debt, matching tier and slice, and stale loaded MDWE as the sole reason to reload.
- **Removal debt.** Plan line 162 needs an initially debt-free server. A fresh server already owes a reload (`internal/instancectl/rootfs.go:555–559`).
- **Failed reload retry.** Plan lines 212–213 need the same warmed initial state. Otherwise the first-reload condition masks a missing debt mark.
- **Loaded-state model.** The referenced model iterates existing drop-in directories (`internal/instancectl/rootfs_test.go:203–213`). It leaves a previous loaded value behind when the whole directory is absent. Rebuild the loaded map on each successful reload, including previously loaded units whose files disappeared.
- **Already-passing tests.** `TestBinaryManifestJITAbsentMeansNo` exercises the existing `omitempty` field (`internal/release/release.go:140–142`). The query-only and probe-only negative cases at plan lines 156 and 164 also pass before binary JIT exists. Pair them with positive controls or classify them as compatibility tests. The probe test must establish that the probe actually started, since `RunProbe` has earlier exits (`internal/instancectl/server.go:1741–1816`).
- **Foreign live link.** To exercise the equality mutation at plan line 178, stage a JIT manifest for the host's own app at the foreign target's version too. Otherwise the own-app lookup can independently return no JIT.

### 7. Task 4 — The generation mismatch test contradicts its cleanup path

**Fault family — Termination and generation-file lifecycle.**

Plan lines 196 and 204–206 require `abandonGen` and a retained JIT drop-in after mismatch. `abandonGen` calls `removeGenFiles` after a proven kill (`internal/instancectl/gen.go:527–529,539–552`). Task 3 explicitly adds JIT removal there.

**Failure scenario.** A JIT generation passes its pre-start view, then the post-start read reports `yes`. Successful abandonment removes the file. The proposed assertion requires it to remain.

**Fix.** Inject the disagreement only after submission so it reaches the post-start check. Assert removal and reload debt after proven generation termination, retention after unproven termination, and retention for standing binary units. Keep the existing distinction at `server_gen_test.go:420–450`.

### 8. Tasks 2–4 — Verification omits the guard fixture and an existing manifest test

**Fault family — Test discovery and gate completeness.**

`TestRootfsRemovalGuardFixtures` enumerates fixtures explicitly at `internal/instancectl/rootfs_removal_guard_test.go:143–166`. Adding the file alone never exercises it. The binary entry point itself can pass the raw-removal guard as proposed, under the checks at lines 95–111 and 258–280.

Task 2 also changes `TestValidateManifestRootfsRules` at `internal/release/rootfs_test.go:171,200–210` without selecting it in either verification command.

**Failure scenario.** The targeted checks can pass while the new rejection fixture is unused and the updated existing manifest assertions are untested.

**Fix.** Register `binaryjit.go` with the expected `removeJITDropIn outside the removal owners` diagnostic. Run both guard tests in Tasks 3 and 4. Add `TestValidateManifestRootfsRules` to Task 2 and exercise `validateManifest` directly for static JIT, ensuring `ValidateJIT` is wired into the shared validation path.

### 9. Task 3 — Demo coverage needs distinct native and gVisor cases

**Fault family — Demo and probe isolation.**

Plan line 163 expects an empty controller transcript. The gVisor path performs readiness, idle proof and previous-run cleanup before the existing staged-executable hook (`internal/instancectl/server.go:1065–1085`, `gvisordrain.go:200–223`). Demo policy already refuses seed, cmd and tty before dispatch (`demo_policy.go:21–27`).

**Failure scenario.** A native-only demo test passes while a missing gVisor refusal goes undetected. Applying the empty-transcript assertion to the existing gVisor ordering fails even when the start is refused.

**Fix.** Cover native run, native generation and gVisor run explicitly. Put the refusal before gVisor preparation if the empty-transcript requirement stands. Otherwise assert no workload submission and no JIT file. Retain the existing unsupported-role refusals and exercise the separate probe identities.

## P3 — Follow-up

### 10. Decision 6 — Clarify generation reuse and scratch instructions

**Fault family — Operational clarity.**

Plan line 22 still describes generation names as never reused, although the plan explicitly tests reuse and `internal/instancectl/server.go:896–909` accepts a caller-supplied generation number. Describe generation retirement as removing per-generation files regardless of possible reuse.

Plan line 54 also suggests `/tmp/g`, contrary to the supplied shared-machine scratch instructions. Use an on-disk short scratch directory when necessary.

---

The code-health allowances at `.amadan/code-health.tsv:409,2169,2206` and the census chain update at `internal/provision/census_propose_test.go:816–846` are accounted for. The claims effective-property check requires MDWE `yes` (`internal/host/claimunit_effective.go:82`), and the probe unit names are separate from binary workload names. I found no additional blocking issue in those checks.

This was a read-only review. No files changed, no test suites ran, and `GOCACHE` remained unset.

**NOT READY**