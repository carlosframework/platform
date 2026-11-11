| Round 1 finding | Disposition | Assessment of revision 2 |
|---|---|---|
| R1-1 — Export immutability | **PARTLY — P2 remains** | Required conditional creation and unique attempts fix accidental replacement. Refusal 1 still calls **versioning alone** “tamper-proof.” Versions remain deletable with sufficient permissions; the repository implements that explicitly in [versioned.go:261](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/internal/lease/versioned.go:261). **Fix:** remove that guarantee; describe protection as conditional on owner-enforced retention and permissions the uploader cannot bypass. |
| R1-2 — Credential purpose | **FIXED** | §5 requires a distinct envelope, authenticated destination fields, rejection across envelope purposes, and an explicit console trust model. |
| R1-3 — Internal destination access | **FIXED** | §5 specifies a separate client, owner credentials, HTTPS, connection-time address checks, and refusal of redirects and proxies. |
| R1-4 — Files evidence | **FIXED** | Refusal 8 removes the unsupported owner-facing claim until per-instance evidence exists. |
| R1-5 — Verdict invalidation | **PARTLY — P2 remains** | §3 compares verdict **completion time** with `copy_since`, but does not bind the verdict to the value observed before reading. A drill can read the old copy, finish after a move or restore, and pass this comparison. The listed replica prefix is also absent from the acceptance checks. Existing readers check instance identity before and after reading: [agent.go:209](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/internal/dbreads/agent.go:209), [read.go:249](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/internal/dbreads/read.go:249). **Fix:** capture the copy identity before reading, require it unchanged afterward, and accept verdicts only for that exact identity. |
| R1-6 — Freshness on the wrong box | **FIXED** | §3 separates integrity from freshness and requires proof of live ownership before comparing counters. Otherwise freshness is unknown. |
| R1-7 — History boundary | **FIXED** | §1 requires shared restore boundary rules, including next-second rounding, transaction-1 files and an absent boundary when undecidable. |
| R1-8 — Export starvation | **FIXED** | Drills receive their own earlier budget; exports have deadlines, bounded retries and total nightly capacity. Periodic publication is required. |
| R1-9 — Disk reservation | **FIXED** | §5 pins the transaction, reserves input and output space with a floor, and requires execution-time byte limits. |
| R1-10 — Partial-upload retries | **FIXED** | Each attempt has unique keys; its manifest follows successful object uploads. Ambiguous completion starts another attempt. |
| R1-11 — Metadata forwarding | **FIXED** | Refusal 7 defers metadata forwarding and preserves the person-only contents boundary. |
| R1-12 — Change discovery | **PARTLY — P2 remains** | Per-box scopes solve identification. A six-hour **LIST alone** cannot recover a failed bump for an overwritten existing key: [Store.List returns names only](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/internal/release/store.go:50). §3 still permits reads only when the generation changes. **Fix:** the backstop must conditionally GET existing records regardless of generation, reconcile missing keys, and budget those requests. [ReadGate already supports forced reads by age](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/internal/release/changewatch.go:216). |
| R1-13 — Planner cost | **FIXED** | §1 budgets all ten levels and pagination, with a deadline, file cap and coalesced concurrent requests. |
| R1-14 — Regional coverage claim | **FIXED** | Refusal 8 removes instance-level offsite coverage; §4 labels the remaining evidence as regional progress. |

1. **R2-1 — P1 — The export’s account/app check does not protect the complete replica read.**  
   **Section:** §5, lines 279–280 and 306–323. **Fault family:** source identity across an asynchronous read.

   The box checks the envelope against the host’s record, then plans, restores and uploads. No second identity check is required. If the instance is deleted and its hostname reused after the initial check, the export can read the replacement’s replica and upload it using the previous account’s destination. Pinning a TXID does not identify an instance incarnation.

   **Code evidence:** [agent.go:217](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/internal/dbreads/agent.go:217) validates incarnation, account, app, region and movement state. [read.go:141](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/internal/dbreads/read.go:141) requires checks before reading and after the last replica byte, before releasing output. [agent_test.go:31](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/internal/dbreads/agent_test.go:31) covers recreation in the same and another account.

   **Concrete fix:** require the same identity checks around export reads. Refuse moving or changed instances, discard the restored file, and send no destination bytes until the second check succeeds. Test deletion, recreation and movement during planning and download. This is distinct from the corrected envelope-purpose issue.

2. **R2-2 — P2 — Sharing the region refusal with `db pull` would remove existing functionality.**  
   **Section:** §1, lines 159–162; §12’s shared-classification test. **Fault family:** preserving existing read capabilities.

   Revision 2 requires the door, pull and export to share a classification including the region check “so the three never disagree.” But a remote-region instance can legitimately be unavailable to the new metadata door while remaining readable through `db pull`.

   **Code evidence:** [apidb.go:144](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/internal/console/apidb.go:144) routes residency failures through forwarding; [apidbforward.go:145](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/internal/console/apidbforward.go:145) advertises both query and pull.

   **Concrete fix:** share intrinsic instance classification only. Keep operation-specific region availability separate, preserve existing pull forwarding, and test that the metadata refusal does not disable it.

3. **R2-3 — P2 — Drills-first scheduling contradicts the promised single restore.**  
   **Section:** §3, lines 216–219; §5, lines 301–314; §9, lines 400–403. **Fault family:** bounded restore scheduling and resource accounting.

   Drills now run first, followed by exports that perform another restore. Nothing excludes exporting hosts from the first phase or retains their restored files. Consequently, “one restore serves both” and the unchanged restore-cost budget do not follow from the specified execution.

   **Code evidence:** [hibernate_verify.go:85](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/internal/ops/hibernate_verify.go:85) drills each selected host; [check.go:97](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/internal/lease/check.go:97) deletes its restored file before returning.

   **Concrete fix:** the smallest correction is to retain drills-first scheduling, remove the single-restore promise, and budget both restores. Reuse would require an explicit scheduling and scratch-retention contract.

R1-5 and R1-12 remain findings in the same fault families for a second round. Under stopping rule 2, they need an explicit choice before another fix cycle; I recommend one enforced identity invariant for R1-5 and the existing age-based read gate for R1-12, each with a guard test.

Reviewed `016391be3864be2f02de9b975d6938076f7f7e7f`. No files changed; no test suites run.

NOT READY