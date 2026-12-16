| R3 finding | Verdict | Evidence at `3459431e5` |
|---|---|---|
| P1-1 — Removal and reload accounting | **FIXED** | `rootfs.go:531–546,567–612`, `binaryjit.go:400–407,431–442,490–496`, `gen.go:220–227`. Pending removals count as owed, and reload snapshots exclude unfinished removals. |
| P1-2 — Live-link JIT | **FIXED** | `binaryjit.go:264–284`, `server.go:1101–1110,1293–1297`, `cmd.go:102–106`. All six roles use the staged-only resolver. |
| P1-3 — Ambiguous owner stamp | **FIXED** | `binaryjit.go:70–91,370–390`, `launchctx/controlname/names.go:9–16`. Both components exclude the separator. Empty and legacy accounts retain distinct stamp bytes. |
| P1-4 — Activator removal pins | **FIXED** | `internal/activator/rootfs_invariants_test.go:921–938,1499–1512`, `rootfs_removal_guard_test.go:97–104`. Independently compared all 18 entries in each table. |
| P1-5 — Stale census | **FIXED** | Overlay lines 4–14 and chain lines 408–409. All four declaration digests, read offsets, three envelopes and the complete seal chain recompute correctly. |
| P2-6 — Generation delegation guard | **PARTLY FIXED** | `jit_owner_guard_test.go:282–290,391–429`. The five reported fixture shapes are covered. The new check still relies on identifier spelling and lexical ordering. |
| P2-7 — Validation before manifest lookup | **PARTLY FIXED** | The runtime ordering is corrected at `server.go:1085–1110,1287–1300`, `cmd.go:82–113`, `stagedexe.go:65–96`. The revised census claim overstates which path construction is conditional on eligibility. |
| P2-8 — Downgrade prerequisite | **PARTLY FIXED** | `docs/superpowers/plans/2026-12-15-binary-jit.md:342–344` covers forward rollout, removal and successful reload. The same-boot procedure needs an explicit quiescence step. |

File references without a directory are relative to `internal/instancectl/`.

## Findings

### P2 — Generation guard does not establish registration lifetime completely

**Invariant — Structural enforcement of registration lifetime.**

`jit_owner_guard_test.go:391–429` checks that the call appears in the holder, that an argument has a recorded owner variable's name, and that the claim and deferred release precede it. `deferDominates` and `dominatedBy` at lines 507–533 and 703–727 establish lexical ordering.

That leaves asynchronous delegation and owner-variable identity insufficiently checked. A future refactor could pass the guard without preserving the registration lifetime its exemption promises.

Require synchronous delegation and verify that the owner argument denotes the original claim binding. Extend the negative fixtures accordingly. The actual production dispatch at `server.go:1110` is synchronous and correctly ordered.

### P2 — The census claim describes eligibility too broadly

**Invariant — Accurate description of root input authority.**

`docs/superpowers/notes/census-binary-jit-405-claims.tsv:2` says root builds no path from registry values until `eligible` holds.

`stagedexe.go:69–84` constructs and checks the executable path before `resolveBinaryJIT` applies eligibility at `binaryjit.go:264–269`. The newly ordered validation at `server.go:1101–1105` makes that distinction explicit.

A reviewer relying on the claim would misunderstand the executable validation and manifest lookup as sharing the same eligibility prerequisite.

Correct the claim to distinguish executable-path validation from JIT manifest-path eligibility. Also distinguish the validated request-derived unit names from registry-derived stamp content in claim 3, consistent with `server.go:782–788,1074–1079` and `names.go:156–161,222–224`. Regenerate the proposal under the existing name.

### P2 — Downgrade instructions need an explicit quiescence step

**Invariant — Protection across controller version skew.**

The plan at line 343 requires removal and successful reload before the older controller starts. The service is socket-activated and configured for automatic restart, as documented in `internal/host/units/carlos-instance-control.service:1–3,28,38–43` and `carlos-instance-control.socket:10–18`.

The procedure does not explicitly establish a maintenance interval during which the current controller cannot initiate more work. Consequently, an operator following the documented cleanup sequence lacks a guarantee that the cleaned state remains stable until the downgrade completes.

Require quiescing controller activity and preventing reactivation throughout cleanup, reload verification and replacement. Retain the reboot alternative.

## Census verdict

The following decisions cover source consistency and the accuracy of the recorded claims. They do not constitute independent security certification or an open-ended search for new sandbox vulnerabilities.

| Unit or envelope | Verdict | Evidence |
|---|---|---|
| `cli.go:runShip` | **Approve** | `cli.go:2589–2591,2637–2645,2717,2752–2760,2787–2788`. Both existing read offsets and the declaration digest match. |
| `server.go:type Server` | **Reject** | `server.go:47–64,211,261–264,336–346`. Digest and `Statfs@8278` match. Claim 2 requires the correction above. |
| `Server.jitOwnerGate` | **Reject** | `binaryjit.go:360–415`. `ReadFile@1070` and the digest match. Claim 3 needs the input-provenance correction above. |
| `Server.restartGate` | **Approve** | `binaryjit.go:471–498`, `egress.go:823–854`, `edgefence.go:231–243`. `Lstat@624` and the digest match. |
| `.` | **Approve** | `cli.go:2565–2819`, `ship_meta.go:26–59`. All 184 envelope inputs reproduce `3b9483089b59…`. |
| `internal/instancectl` | **Reject** | `binaryjit.go:70–91,264–284,360–498`, `server.go:1085–1149`, `stagedexe.go:65–96`, `rootfs.go:531–612`, `gen.go:220–227`. All 61 inputs reproduce `adeabe3adc8c…`. The claim corrections remain outstanding. |
| `internal/release` | **Approve** | `versions.go:264–282,378–414`, `stateless.go:22–34`. All 116 inputs reproduce `dec7409819e9…`. The restored `LiveVersion` owns its original read. |

**Seal verification.** The base and all 407 overlays recompute from 5,447 frozen fingerprints. The final seal matches both the card and chain.

`8255836249143ff51dbb1d8f45aadbf94cff867b48a593ef1985eb3fb1c03fe5`

**Verification limits.** I reviewed all 21 changed files individually. `git diff --check` and formatting checks passed. The read-only sandbox prevented Go from creating its work directory. Automatic approval review rejected the focused test escalation with `approval request failed`. I could not independently execute those tests. No files were edited, no subagents were spawned, and `GOCACHE` remained unset.

No P1 was established within the completed review. Apply the three P2 corrections without reopening the round, subject to the required census checks.

**READY AFTER FIXES**