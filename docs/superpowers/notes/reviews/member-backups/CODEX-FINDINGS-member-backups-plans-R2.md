| R1 finding | Disposition | Evidence in rev 2 |
|---|---|---|
| 1 — Function signatures | **FIXED** | Slice 1:58 supplies the logger; :153 separates the CLI adapter from the testable runner. |
| 2 — Authorization expectations | **FIXED** | Slice 1:116 distinguishes middleware 403s from scope-related 404s. |
| 3 — Parity and CLI documentation | **FIXED** | Slice 1:149 adds the handwritten parity row and CLI documentation before regeneration. |
| 4 — API path | **FIXED** | Slice 1:155–157 adds the leading slash and an exact-path test. |
| 5 — Shared restore boundary | **FIXED** | Slice 1:53–69 includes CLI restore and shares both boundary rules across all three callers. |
| 6 — Shared intrinsic classification | **FIXED** | Slice 1:81–93 explicitly refactors both existing callers and tests their preserved behavior. |
| 7 — Duplicate replica listing | **FIXED** | Slice 1:58–69 specifies one cached listing snapshot, listing-count tests and both file-cap boundaries. |
| 8 — Census claims input | **FIXED** | Slice 1:163 creates the CLAIMS file and supplies it to `census-propose`. |
| 9 — Group-box assignment | **PARTLY** | HRW selection and tests are added, but the proposed roster source is host-specific and demand-driven. Details below. |
| 10 — Active-drill deadline | **FIXED** | Slice 2a:22, :85 and :127–136 propagate cancellation, use `CheckDBContext`, and test cleanup and separately bounded publication. |
| 11 — Closing identity check | **FIXED** | Slice 2a:21 and :127–133 require confirmation for replica-derived failures and test identity changes during planning and download. |
| 12 — Last-decided age | **FIXED** | Slice 2a:100–107 adds `LastDecidedAt`, preserves it through unverified attempts and resets it on identity changes. |
| 13 — Empty contribution | **FIXED** | Slice 2a:129 and :138 explicitly clear the prior bucket record and local alert copy. |
| 14 — Live lease proof | **FIXED** | Slice 2a:19 and :127–134 require a successful, held, parseable self-owned lock and test the refusal cases. |

Reviewed `fe0e10645f81372f1e9081a5def330eaa95e3751` on `design-member-backups`. Static review only; no tests run or files changed. The existing `go.mod` modification was excluded.

For **R1-9**, [Task 2](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/docs/superpowers/plans/2026-11-11-member-backups-slice2a.md:69) calls `haduties.go:233–242` a roster refresh. It is inside [`dutyInput`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/internal/activator/haduties.go:199), which returns before that lookup for non-HA routes. The resulting [`DutySnapshot`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/internal/edge/wakeplacement.go:201) is explicitly per-host: serving candidates are filtered by pool, host advertisement, account and app at lines 177–191. Writing whichever lookup ran last into one `Self.Serving` does not establish `serving(region)`. Quiet boxes can also lack a recent timestamp despite healthy membership. The test at slice 2a:137 supplies a shared roster directly, bypassing this production wiring.

**Repeated family: complete, deterministic group assignment.** Before another fix attempt, choose the repository’s prescribed cut: refuse unsupported group cases with an operator report; defer group drilling; or establish one authoritative assignment source and test it through the producer and drill. I recommend the third option using existing roster evidence, including quiet boxes and differing host advertisements.

15. **P1 — Slice 2a, Task 2: moving `dutyHRW` leaves test references unresolved.**  
    **Invariant:** the HRW extraction must preserve buildable callers.  
    [Task 2](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/docs/superpowers/plans/2026-11-11-member-backups-slice2a.md:69) moves the function to `boxchoice` without covering two existing consumers. [`haduties_test.go:122`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/internal/activator/haduties_test.go:122) calls the private function directly. More subtly, [`hadrain_twobox_minio_linux_test.go:85`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/internal/host/hadrain_twobox_minio_linux_test.go:85) uses `go:linkname` to that exact activator symbol, called at line 518. Removing it breaks test compilation/linking, including the host package checked by Task 2.  
    **Fix:** retain `dutyHRW` as a thin wrapper around `boxchoice.HRW`, or explicitly migrate both test consumers to the exported function and remove the obsolete linkname declaration.

16. **P2 — Slice 2a, Tasks 4–5: repeated publication needs a once-per-run streak contract.**  
    **Invariant:** three unverified runs means three runs, regardless of publication count.  
    [`Merge`’s contract](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/docs/superpowers/plans/2026-11-11-member-backups-slice2a.md:102) increments `UnverifiedRuns` from the supplied prior record. [Task 5](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/docs/superpowers/plans/2026-11-11-member-backups-slice2a.md:139) repeatedly publishes cumulative results, but does not specify whether each merge uses the run-start record or the last publication. The latter counts the same attempt repeatedly and can trigger the three-night alert during one night. Separate merge and callback-count tests do not catch that integration error.  
    **Fix:** require every cumulative merge within a run to use the immutable run-start baseline. Test one unverified host across several periodic publications and the final publication: its streak advances exactly once.

17. **P2 — Slice 1, Tasks 2–3: the exact-key test contradicts the response schema.**  
    **Invariant:** the contents-free response has one explicit, testable schema.  
    [Task 2](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/docs/superpowers/plans/2026-11-11-member-backups-slice1.md:86) requires the `files` field. [Task 3’s member test](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/docs/superpowers/plans/2026-11-11-member-backups-slice1.md:115) names only `class`, `copied_to` and `history_from`, then requires no other keys. A conforming replicated response therefore fails the stated test.  
    **Fix:** enumerate the complete allowed key set per response class, including `files`, with explicit omission rules for optional fields. Keep the exact-key assertion.

Slice 1 — **READY AFTER FIXES**  
Slice 2a — **NOT READY**