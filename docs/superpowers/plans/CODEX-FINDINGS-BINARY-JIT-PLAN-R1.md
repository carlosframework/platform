Reviewed `2026-12-15-binary-jit.md` at `ae12d68fcc1a5906746b53848896633d214db3e2`, round 1 of 3. The only change since the commit named inside the brief is the brief itself.

## P1 — Blocking

### 1. Decisions 1 and 4, Task 3 — A stale manifest can grant JIT to a replacement binary

**Fault family — Release identity and root authority.**

`internal/release/adopt.go:2425–2435` explicitly permits reuse of a version name after retention. At `2614–2637`, staging replaces the executable before writing its manifest sibling. A failed sibling write is nonfatal for binaries. The reuse path at `2518–2522` and `2690–2697` also treats sibling replacement as best-effort.

`internal/release/versions.go:264–282` checks manifest validity, app and version. It does not compare the artifact digest with the executable. `internal/instancectl/stagedexe.go:71–78` compares the executable against the agent-supplied digest.

**Failure:** An old JIT-enabled `v2` is restaged with a new non-JIT binary. The sibling write fails, leaving the old, valid JIT manifest. Both proposed start paths can grant the replacement binary JIT.

**Fix:** Require binary-kind and platform-artifact verification against the actual executable before granting JIT, following `internal/instancectl/rootfs.go:205–219,232–243`. Make staging preserve the authorized manifest identity, including same-byte releases with different JIT declarations. Test failed sibling replacement and interrupted restaging.

### 2. Decisions 1 and 2 — Pinning a pathname does not pin the executable

**Fault family — Release identity through bind and restart.**

`internal/release/adopt.go:2561–2587` permits overwriting an unreferenced staged path. `internal/release/pins.go:106–141` accounts for live links and registry references. The proposed executable source under `ExeRoot` adds no corresponding reference. `internal/instancectl/hardening.go:88–91` creates a symlink.

**Failure:** Root resolves an eligible JIT build. Adoption moves the live link and a subsequently unreferenced version is replaced under the same name. The retained source still names that pathname. A delayed bind or egress restart can execute the replacement with the old JIT setting.

The agent can also request a validated staged build that is already outside the ordinary reference set.

**Fix:** Protect the verified executable identity for the lifetime of every source that can be rebound. Use an immutable root-owned snapshot or coordinate source references with staging, replacement and removal. Cover replacement after resolution and before a later restart.

### 3. Decision 2, Task 3 — The lock does not cover the actual bind

**Fault family — Atomicity of executable selection and effective MDWE.**

The run and sidecar templates use `Type=simple` (`internal/host/units/carlos-instance@.service:24,84` and `carlos-instance-sidecar@.service:24,84`). The repository already recognizes the early-success semantics at `internal/host/unitsettle.go:4–9`.

Egress separately issues `try-restart` at `internal/instancectl/egress.go:819–848`. Its lock is acquired by `assert` at `290–298`, independently of the proposed host-source lock. Successful restarts receive no MDWE check.

**Failure:** A JIT start has forked and inherited its execution settings, but its namespace bind has not completed. A sibling start changes the shared source to a non-JIT build. The first process can bind that build with the earlier relaxed setting. An egress restart has the same exposure. Every proposed filesystem snapshot can pass.

**Fix:** Establish a completion barrier proving the executable has actually been bound before allowing a source change. Coordinate egress restarts with that same invariant and verify their effective setting. Preserve a consistent lock order because starts already call `AssertStart`. Add a test that delays the bind beyond successful `systemctl start`.

### 4. Decisions 2 and 6 — Generation uniqueness is unenforced at root

**Fault family — Exclusive ownership of generation sources.**

`internal/instancectl/server.go:896–909` accepts any canonical positive generation number. `internal/instancectl/gen.go:424–425,607–620` counts simultaneous starts without excluding them. `stopGen` removes files independently at `590–604`.

**Failure:** Two requests name generation 7 with different validated releases. The JIT request lays out A, the non-JIT request tightens and lays out B, then the first request installs its JIT drop-in. Generation 7 now names B with JIT enabled.

Sequential reuse also invalidates the justification for skipping reload accounting. `genView` checks tier and slice at `gen.go:330–351`, without checking MDWE.

**Fix:** Enforce generation ownership at root across start, stop and sweep. Reject duplicate starts or serialize them and account for reuse. Include MDWE in the loaded-view proof or mark removal owed. Test simultaneous requests and reuse after cleanup.

### 5. Decision 2, Task 3 — Failed tightening is reported as success

**Fault family — Fail-closed configuration changes.**

`internal/instancectl/rootfs.go:515–519,529–540` returns `(false, nil)` for a failed removal. An unexpected filesystem error is merely logged.

**Failure:** Removing a sibling’s JIT drop-in fails. `applyJIT` proceeds to move the shared source to B. The sibling retains its relaxed configuration and can subsequently restart on B. The initiating unit’s post-start check cannot detect that sibling’s mismatch.

**Fix:** Separate strict configuration removal from best-effort teardown. Propagate every removal error except absence, refuse the source move, and preserve reload debt after partial changes or failed reloads. Inject a removal failure for each sibling.

### 6. Task 4 — The proposed sweep cannot satisfy its teardown test

**Fault family — Complete, synchronized source cleanup.**

`internal/instancectl/server.go:1428–1459` collects non-inactive units and outstanding jobs. Its cleanup runs per target at `1516–1539`. `internal/instancectl/gen.go:644–683` discovers leftover generations and workers only.

**Failure:** A JIT run start installs three drop-ins. Seed and sidecar have never started. Sweeping the running unit leaves both inactive siblings’ files behind, contradicting the test at plan lines 227–230. A fully stopped host may have no sweep target at all.

The sweep also lacks the proposed host-source lock. Reporting concurrent starts afterward does not protect their files.

**Fix:** Discover retained binary drop-ins, group them by source, acquire the source’s lock, and prove each affected unit inactive and empty before cleanup. Cover idle siblings, fully stopped hosts, and concurrent starts.

### 7. Tasks 2 and 4 — Existing tests explicitly reject the planned behavior

**Fault family — Regression coverage and executable verification.**

The plan omits necessary changes to these existing tests.

| Evidence | Failure |
|---|---|
| `ship_rootfs_test.go:116,147–149` | Requires binary `--jit` refusal and the old help text. |
| `internal/console/apiship_rootfs_test.go:649–661` | Requires binary JIT to return 400. |
| `internal/instancectl/server_test.go:199–215,275–295` | Asserts the old invocation and seed show commands. |
| `internal/instancectl/server_gen_test.go:70–92,420–430` | Asserts the old generation show command. |
| `internal/instancectl/size_identical_test.go:111–157` | Requires the old transcripts exactly. |
| `internal/instancectl/cmd_test.go:32–45,273–299` | Supplies invocation IDs only for the old query. |
| `internal/instancectl/demo_policy_test.go:125–140` | Returns a bare invocation ID without MDWE. |
| `internal/instancectl/cmd_stagedexe_linux_test.go:116–140` | Its independent controller recognizes only the old query. |

**Failure:** The targeted commands miss several failures. The full gate will catch them. The proposed fake’s fallback MDWE alone cannot supply the missing invocation IDs.

**Fix:** Include these fixtures and assertions in the implementation tasks, preserving their original behavioral checks. Run the affected tests explicitly.

### 8. Task 4 — The rootfs removal guard rejects the new callers

**Fault family — Termination proof enforcement.**

`internal/instancectl/rootfs_removal_guard_test.go:58–78` classifies `removeJITDropIn` as a protected remover. Its only named exception is `writeJITDropIn`. The scanner at `268–270,315–325` rejects calls outside the approved proof structure.

**Failure:** The proposed binary mismatch callbacks and direct sweep removal fail `TestRootfsFilesAreRemovedOnlyBehindTheProof`.

**Fix:** Introduce a binary-specific cleanup entry point that enforces binary unit identity and the appropriate termination proof. Preserve the rootfs guard and add rejection fixtures for crossing that boundary. Include the guard test in Task 4.

## P2 — Fix without a separate review round

### 9. Task 3 — Generation layout precedes disk admission

**Fault family — Admission before mutation.**

The wiring table at plan line 148 writes the generation drop-in before `refuseStart`. Today `internal/instancectl/gen.go:428–444` performs admission first, and `hardening.go:583–599` checks disk space before invoking the layout callback.

A disk refusal would leave newly written generation configuration behind.

**Fix:** Put both generation writes behind admission and retain cleanup on preparation failure.

### 10. Task 4 — Reload tests do not distinguish loaded state from disk state

**Fault family — Reload debt across failures and service restarts.**

Plan lines 213 and 233–234 model effective MDWE from current file presence and plant a stale file before the restart test. Removing that file independently requires a reload, so the test passes even if first-start reload accounting is broken.

`internal/instancectl/rootfs_test.go:230–254,1920–1928,2028–2041` already supplies the stronger model.

**Fix:** Model PID 1’s loaded setting separately. Restart instance-control with no file change and stale loaded MDWE. Also test a failed reload followed by an identical JIT retry. The write path at `gen.go:116–121` will report unchanged bytes on that retry.

### 11. Task 4 — Seed verification misses its retry and cleanup obligations

**Fault family — Every seed invocation is checked and cleaned up.**

`internal/instancectl/server.go:1233–1257` can issue a second start after detecting a stale invocation. The final result show at `1260–1266` currently returns on error before stopping the unit.

A single preflight check does not explicitly cover both submissions. A failed or mismatched final show could leave the retained invocation behind.

**Fix:** Apply the pre-start check to both submissions. Mark reload owed on disagreement and complete detached stop and empty-cgroup verification before returning the error. Test the stale-invocation retry.

### 12. Task 5 — API-mode release rows omit the new field

**Fault family — Release visibility across interfaces.**

The plan’s edit ranges omit `cli.go:3508–3510`, where API results are copied into `releaseRow`. Adding fields to both structs leaves that conversion unchanged.

**Fix:** Copy `JIT: r.JIT` there. Include the binary runtime documentation required by the approved spec at lines 111–113, alongside the ship documentation.

### 13. Tasks 2, 5 and 6 — Missing code-health and census work

**Fault family — Repository gate completeness.**

`.amadan/code-health.tsv:409,2169,2206` limits `runShip` fatal calls, `handleAPIShip` code lines and `apimode.go` code lines. `handleAPIShip` already occupies its 367-line allowance. The prescribed inline additions need an extraction. `AGENTS.md:363–367,386–390` requires that work and `make code-health`.

The census proposal also modifies `internal/provision/testdata/plan14-root-reads-chain.tsv`, as confirmed by `internal/provision/census_propose_test.go:816–846` and `plan14_root_reads_test.go:1904`. Task 6 omits it from the file list and says the review history is empty.

**Fix:** Extract bounded helpers, avoid another fatal site, run the ratchet, include the chain manifest and all newly introduced reads in the census, and carry this round’s history into subsequent reviews.

## P3 — Follow-up

### 14. Decisions 5 and 6 — The lifecycle descriptions disagree

**Fault family — Operational clarity.**

The Task 4 commit subject at plan line 247 says JIT is dropped on stop. Decision 6 retains it. The shared drop-in’s own comment at `internal/instancectl/rootfs.go:83–86` promises removal on stop, and `rootfs_test.go:2203–2204` pins that text.

**Fix:** Make the commit subject and drop-in comment accurate for both lifecycles, updating the pinned text assertion.

---

The additive manifest shape, existing `--from-release` conflict gate, proposed console re-ship comparison, old-box rollout ordering, demo refusal and separate probe identity are otherwise consistent with the named code. I found no additional in-scope binary start door beyond the handlers and egress restarts.

This was a read-only review. No files changed, no test suites ran, and `GOCACHE` remained unset.

**NOT READY**