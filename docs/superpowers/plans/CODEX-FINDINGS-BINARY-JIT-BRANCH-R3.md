## Earlier findings

Reviewed `origin/main..581eddbbcad4276cbaa6ba4eb23a4d4a87df5d1e`, round 3 of 3. The merge base is `f8855891d48281065a0cccdcc2cbbd6f2374663c`.

File references without a directory below are relative to `internal/instancectl/`.

| Finding | Status at the tip | Evidence |
|---|---|---|
| Task 3 R2 P1-1 — Unnamed slice registration | **Resolved** | `binaryjit.go:129–170,211–221,473–499` and `binaryjit_linux_test.go:1371–1465` cover both interleavings. |
| Task 3 R2 P1-2 — Fresh controller reload debt | **Resolved** | `binaryjit.go:492–498`, `rootfs.go:557–575`, `binaryjit_linux_test.go:954–1034`. A separate concurrent removal problem remains below. |
| Task 3 R2 P1-3 — Registry app path confinement | **Resolved** | `binaryjit.go:242–268` validates the app before constructing either manifest lookup. |
| Task 3 R2 P2-4 — Unclassified verbs | **Resolved** | `jit_owner_guard_test.go:278–290,677–702` rejects the reported nonliteral verb and registers its fixture at line 177. |
| Task 3 R2 P2-5 — Stale tier fixture | **Resolved** | `server_gen_test.go:143–154` supplies matching MDWE independently of the incorrect tier. |
| Task 3 R2 P2-6 — Dangling drop-in | **Resolved** | `binaryjit.go:398–405,438–445`, `binaryjit_linux_test.go:846–864`. |
| Task 3 R2 P2-8 — Registration lifetime guard | **Partly resolved** | `jit_owner_guard_test.go:366–407,452–499` catches the reported early release and second restart. The generation delegation remains unchecked. |
| Task 4 R1 P1-1 — Retry cleanup | **Resolved** | `server.go:1339–1356,1396–1429` gives the retry its own execution budget and renews cleanup. |
| Task 4 R1 P2-2 — Unknown initial invocation | **Resolved** | `server.go:1311–1314,1435–1442`, `binaryjit_linux_test.go:2077–2109`. |
| Task 4 R1 P2-3 — Seed logging | **Resolved** | `server.go:1282,1388`, `binaryjit_linux_test.go:1830–1865`. |
| Task 4 R1 P2-4 — Generation debt test | **Resolved** | `binaryjit_linux_test.go:1870–1938` separates cleanup and unchanged-file debt coverage. |
| Task 4 re-review P1-6 — Code-health sleep | **Resolved** | `binaryjit_linux_test.go:1965–1989` waits on the preceding context's completion. The added sleep is gone. |
| Task 4 re-review P2-7 — Retry deadline specificity | **Resolved** | `binaryjit_linux_test.go:2009–2029` independently checks the execution deadline, context lifetime and subsequent cleanup budget. |

## P1 — Blocking

### 1. Task 3 — Egress can restart on a removed grant before its reload debt is recorded

**Fault family — Fail-closed reload accounting across app reassignment.**

`binaryjit.go:438–445` removes the file and subsequently calls `markJITReloadOwed`. The latter acquires `s.mu` at `rootfs.go:547–550`. These operations are separate.

`restartGate` takes its absent-file shortcut at `binaryjit.go:492–494`. Same-owner registrations are concurrent by design (`binaryjit.go:145–161`).

**Failure scenario.** A's JIT sidecar survives reassignment to B. B's non-JIT sidecar start lays out B's executable at `server.go:1127`, then removes A's stamp. Before it records the debt, a revoke for B sees an absent file and no outstanding reload. It can submit `try-restart` at `egress.go:852–854` with A's relaxed setting still loaded.

Both operations registered B. The ownership registry therefore permits the overlap. The sidecar binds the shared executable source specified at `internal/host/units/carlos-instance-sidecar@.service:84`.

This crosses apps. The existing fresh-controller regression test covers a completed removal followed by a failed reload, which is a different ordering.

**Fix.** Make removal and publication of its reload obligation indivisible to every decision that can skip reloading. Apply the same invariant to generation retirement. Add a deterministic test suspending removal at the publication boundary while a revoke attempts to restart the unit.

### 2. Task 3 — The owner registration does not fence changes to the live executable

**Fault family — App ownership through executable selection and binding.**

`binaryjit.go:254–268` verifies the live target and reads its manifest. The executable layout still points at the mutable live link (`stagedexe.go:130–134,157–161,180–184`, `hardening.go:128–130`).

The registration coordinates instance-control starts and egress restarts. It does not participate in `internal/release/adopt.go:1909–1934`, where adoption calls `PointLive`, or the atomic link replacement at `internal/release/versions.go:366–375`.

**Failure scenario.** A live-link start resolves A's JIT release. The host is reassigned and adoption publishes B's non-JIT build before the unit binds its executable. A's registration remains valid throughout because adoption takes no registration. The grant belongs to A while the executable now belongs to B. The post-start check verifies MDWE alone.

The reassignment is supported by `internal/provision/reconcile_lifetime_test.go:412–440`. Retirement without a stop is established by `internal/provision/reconcile.go:2831–2837` and `internal/provision/claimassembly.go:40–43`.

The new overlap tests use explicit staged executables (`binaryjit_linux_test.go:1107–1128`). They do not move the live link independently of a second start.

**Fix.** Refuse JIT on mutable live sources until ownership is protected through binding, including subsequent egress restarts. An alternative is to route every source-changing operation through one ownership invariant. Test reassignment by moving the live link while the first start is paused.

This is the previously reported app-boundary family with new evidence against the implemented registration scheme.

### 3. Task 3 — The owner stamp is ambiguous for malformed registry values

**Fault family — Unambiguous owner identity at the registry boundary.**

`binaryjit.go:61–70` accepts nonempty app names without line breaks or NUL and concatenates the raw account and app with `/`. The grant resolver additionally requires `release.ValidApp` at line 243. The egress retention decision at lines 378–398 does not.

`internal/host/claimstop_run.go:195–215` returns the raw registry values. `internal/registry/registry.go:1197–1222` scans them without validating their shape. The legacy account mapping accepts noncanonical account names (`internal/release/adopt.go:1421–1432`).

**Failure scenario.** Two different registry tuples can produce identical owner bytes when a legacy account contains the separator and the subsequent malformed app contains it instead. Egress can retain an earlier owner's grant even though the new tuple would never qualify for a grant through `resolveBinaryJIT`.

**Fix.** Require a valid app in the common stamp eligibility check, including `wantKeep`. Alternatively, encode both fields unambiguously. Add an egress regression test covering differing tuples with identical concatenated text and preserve the legitimate legacy account mapping.

### 4. Task 3 — The activator's rootfs removal invariant rejects the branch

**Fault family — Termination guard completeness and CI compatibility.**

`rootfs_removal_guard_test.go:97–104` adds `clearBinaryJITDropIn` to `rawRemovalOwners`.

`internal/activator/rootfs_invariants_test.go:916–930` independently pins that list. `TestRootfsRemovalOwnersUnchanged` at lines 962–965 checks the actual guard, and lines 1014–1023 reject every addition. The allowance ceiling at lines 1484–1500 and 1582–1587 also prevents simply expanding the first table alone.

I independently compared the two lists. **`clearBinaryJITDropIn` is the sole extra allowance.**

**Failure scenario.** The activator test reports an unpinned removal owner. The targeted instance-control guard tests can all pass while the repository gate fails.

**Fix.** Reconcile the binary-only removal authority with both activator invariant tables, preserving the rootfs proof and the distinction between strict binary removal and rootfs removal. Run both activator invariant tests alongside the instance-control removal fixtures.

### 5. Task 6 — The final commit invalidates the census

**Fault family — Exact source coverage and census integrity.**

`581eddbbc` also changes the production comment inside `server.go:55–57`. The census covers those bytes.

I recomputed the declaration and package hashes against both the parent and the requested tip.

| Census item | Recorded and parent | Requested tip |
|---|---|---|
| `type Server` digest | `a3e33b187b64…` | `df53c373df9b…` |
| `Statfs` offset | `7925` | `7983` |
| `internal/instancectl` envelope | `d97341ebf738…` | `a1ecb6f6e28e…` |

The stale entries are in `internal/provision/testdata/plan14-root-reads-binary-jit-405.tsv:5,10,17`. The claim at `docs/superpowers/notes/census-binary-jit-405-claims.tsv:2` also still says the comment describes per-host registration.

`internal/provision/plan14_root_reads_test.go:668–680` rejects both discrepancies.

**Failure scenario.** `TestPlan14RootReadCensus` fails on the requested tip even though the chain's stored seals are internally consistent.

**Fix.** Correct the claim and regenerate the existing proposal against the final production source. Verify the declaration, envelope, chain and card together.

## P2 — Fix without reopening

### 6. Task 3 R2 P2-8 — The guard trusts generation registration without checking its caller

**Fault family — Structural enforcement of registration lifetime.**

`jit_owner_guard_test.go:113–116,319–321` exempts `startGen` from the registration check because `handleStart` holds the claim. The guard checks direct systemctl submissions, with no corresponding check of calls to `startGen`.

The current production ordering at `server.go:1079–1091` is correct.

**Failure scenario.** Moving the generation dispatch ahead of the deferred release, or introducing another caller that supplies an unregistered owner, leaves the generation's own gate intact and passes the structural exemption. The guard loses the guarantee its exemption describes.

**Fix.** Scan calls and references to `startGen`, require its sole caller to be `handleStart`, and apply claim and deferred-release dominance to that dispatch. Add negative fixtures for both changes.

### 7. Tasks 3 and 6 — The census understates which inputs select root's manifest reads

**Fault family — Accurate description of root input authority.**

The `LiveTarget` claim at `docs/superpowers/notes/census-binary-jit-405-claims.tsv:5` says no agent can name a path root opens.

The agent supplies `exe` and `version` at `server.go:937–951`. For run, sidecar and generation starts, the manifest lookup at `server.go:1085` precedes executable digest validation at `server.go:1118` or `gen.go:446`. The lookup uses that version at `binaryjit.go:248–252,268`.

The path is confined to the validated owner's namespace. The request still selects a version within it.

**Failure scenario.** A request with the correct canonical path and an invalid digest can cause a manifest read before the executable is refused. The census explanation omits this new request-selected read.

**Fix.** Validate the staged executable against the claimed owner before reading its manifest, keeping the demo refusal before layout and gVisor preparation. Describe the request-selected version and the agent-written registry accurately in the claims.

### 8. Task 6 — Rollback needs an explicit compatibility condition

**Fault family — Protection across controller version skew.**

The forward rollout order at `docs/superpowers/plans/2026-12-15-binary-jit.md:342` is appropriate. The old validator refuses binary JIT (`origin/main:internal/release/rootfs.go:206–210`), and a fresh stage requires the validated manifest (`internal/release/adopt.go:2451–2462,2673–2682`).

There is an additional ordering dependency. Standing binary units retain their runtime drop-ins, as tested at `binaryjit_linux_test.go:1785–1825`. The old controller submits starts and egress restarts without the binary gate (`origin/main:internal/instancectl/server.go:1093–1096,1141–1144`, `origin/main:internal/instancectl/egress.go:829–830`).

**Failure scenario.** A controller downgrade on the same boot leaves a binary grant available to an older controller that has no removal logic. A subsequent ordinary start can inherit it.

**Fix.** Document and enforce a downgrade prerequisite that clears binary grants and establishes a successful reload before the older controller can submit starts. Include direct-bucket shipping in the forward rollout restriction.

## P3 — Deferred findings triage

| Deferred item | Disposition and evidence |
|---|---|
| CLI JIT echo check | **P3.** `apimode.go:5159–5182` and `ship_from_release.go:365–369` omit it. A console that silently drops the setting leaves the default protection enabled. Add echo checking for clearer compatibility diagnostics. |
| Loose CLI multipart assertion | **P3.** `ship_jit_test.go:60–70` searches the entire request body. Decode the meta part to isolate the field. |
| Unconditional fake JIT echo | **P3.** `ship_jit_test.go:23–27` returns true for both submissions. Make the fake reflect received metadata. |
| Code-health record not lowered, Tasks 2 and 5 | **P3.** `.amadan/code-health.tsv:2169,2206` retains the previous ceilings. The record check prevents increases. Lower the allowances after the changes settle. |
| Short socket scratch path | **P3.** The unchanged test at `demo_build_transfer_test.go:163–168` uses a Unix socket. Use a short disk-backed scratch directory. |
| Unnamed-slice revoke removes the grant | **P3.** `binaryjit.go:482–495` and `binaryjit_linux_test.go:1416–1465` demonstrate the fail-closed behavior required by the unknown-owner ruling. Document the temporary loss of JIT. |
| Concurrent `app.tmp` layout | **P3** for the pre-existing same-app race at `hardening.go:111–124`. The independently movable cross-app source is covered by P1-2. |
| CLI documentation placement | **P3.** `docs/site/cli.md:327–344` places flag guidance before the general description. Reorder for readability. |
| Console Kind column | **P3.** `internal/console/templates/app_releases.html:87–90` shows the JIT chip independently of the optional Kind column. No information is missing. |
| Chip density and dark-mode border | **P3.** The version row wraps chips and uses the existing theme tokens at `internal/console/templates/console_chrome.html:74–75,472`. Retain for visual follow-up. |

The earlier Task 4 diagnostic finding is resolved at `server.go:1369–1377`.

## Census verdict

The following decisions cover the requested tip. The overlay's legacy fingerprints and the complete sequence of 408 stored seals recompute correctly. The source mismatch in P1-5 remains.

| Unit or envelope | Verdict | Evidence and basis |
|---|---|---|
| `cli.go:runShip` | **Approve** | `cli.go:2565–2819`, particularly 2589–2591, 2641–2645, 2717 and 2786–2788. The two file reads remain CLI inputs. The declaration digest matches. |
| `internal/instancectl/server.go:type Server` | **Reject** | `server.go:47–347`, particularly 49–59, 206 and 256–259. The fields introduce no direct authority, but the frozen declaration and read offset are stale. |
| `Server.jitOwnerGate` | **Reject** | `binaryjit.go:368–423,431–445`. The read is confined to a root-written drop-in. The retention and reload guarantees fail in P1-1 and P1-3. |
| `Server.restartGate` | **Reject** | `binaryjit.go:473–500`, `egress.go:815–884`. The named and unnamed registration keys agree, but the absent-file shortcut can allow a stale loaded grant. |
| `release.LiveTarget` | **Approve** | `internal/release/versions.go:385–400`. The existing readlink operation moved intact. Its caller and the claim require the corrections above. |
| `release.LiveVersion` | **Approve** | `internal/release/versions.go:378–383,402–426`. Quiet disposition is correct. The delegated parser now intentionally recognizes valid `..v2` versions. |
| `.` | **Approve** | `apimode.go:95–101,5127–5184`, `cli.go:2586–2788,3414–3548`, `ship_meta.go:10–60`, `ship_from_release.go:261–285`, `ship_rootfs.go:83–86`, `releases_api.go:10–43`. The envelope matches. |
| `internal/instancectl` | **Reject** | `binaryjit.go:54–571`, `server.go:1026–1219,1260–1453`, `gen.go:204–221,346–365,427–541`, `cmd.go:68–169`, `stagedexe.go:48–121`, `egress.go:322–383,567–695,711–731,794–898`, `edgefence.go:231–254`, `rootfs.go:81–88,517–576,937–945`. P1-1 through P1-3, P1-5 and P2-7 prevent approval. |
| `internal/release` | **Approve** | `release.go:132–143,442–469`, `rootfs.go:58–64,208–215`, `stateless.go:22–34`, `versions.go:378–426`. The only intended manifest relaxation is binary JIT. Static JIT remains refused. The envelope matches. |

The rootfs comment change is safe across version skew. `rootfs.go:517–521` and `gen.go:117–121` rewrite differing bytes. The MDWE refusal text is preserved by `binaryjit.go:521–526`.

The native demo refusal precedes layout and gVisor preparation. Demo one-shot routes are independently refused at `demo_policy.go:23–26`. The binary, rootfs and gVisor probe names remain outside the binary grant family. The seed retry now has a 150-second execution budget against the unit's 120-second timeout, with fresh detached cleanup.

**Verification limits.** `git diff --check` and `gofmt -l .` passed. I reviewed all 87 changed files individually and independently recomputed the census hashes and removal allowance comparison. The read-only sandbox prevented focused Go tests from creating their work directory. Automatic approval review rejected the escalation requests for those tests and the read-only amadan lookups, reporting `approval request failed`. I could not execute the Go gates or record the verdict on #280 or the branch discussion. No files were edited. `GOCACHE` remained unset.

## Round 3 decision

The five P1s do not share one cause. Three concern ownership and effective protection. Two are independently reproducible repository gate failures.

The app-boundary family has recurred. My recommended cut is to refuse binary JIT where executable ownership cannot remain established through binding and restart, with an operator-visible reason. Removing live-link JIT alone would address P1-2 while leaving the concurrent reload and stamp problems. Cutting binary JIT entirely removes the new runtime exposure. The census and removal guard still need to agree with whichever change remains.

This exhausts the three-round budget. A fourth round requires Paul's go.

**NOT READY**