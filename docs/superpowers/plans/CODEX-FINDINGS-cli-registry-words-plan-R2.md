- **R1-1: Resolved** — `__drain-call` is included with its original exit behavior.
- **R1-2: Resolved** — the corpus isolates `CARLOS_DATA_DIR` and requires auditing absorbing defaults.
- **R1-3: Resolved** — documentation coverage uses deduplicated first words.
- **R1-4: Resolved** — random-output nodes receive explicit skips; recording checks repeatability.
- **R1-5: Resolved** — projection and scanner consumers migrate together in Task 2.
- **R1-6: Partly resolved** — signatures are preserved, but the `configDestinations` adapter remains underspecified.
- **R1-7: Resolved** — each conversion requires branch replay.
- **R1-8: Resolved** — internal parity members must resolve to registered entries.
- **R1-9: Partly resolved** — global scratch guidance is corrected; Task 7 still prescribes `/tmp/g`.

No P1 findings.

1. **P2 — Tasks 4–7: finish the signature-preserving adapter rule (R1-6).**

   **Problem and evidence:** [Plan:159](docs/superpowers/plans/2026-11-09-cli-registry-words.md:159) says registry leaves call the unchanged `configDestinations` dispatcher. However, the walk has consumed the selected word. [config_cli.go:79](config_cli.go:79) still requires that word and defaults to `list` when its first argument is a flag. The explicit word-restoration rule covers only `billing`, `move`, and `devbox`.

   **Failure scenario:** Passing `inv.Raw` from `config destinations add -h` to the retained dispatcher prints **list** help. Restoring the word would fix that invocation but retain another production word switch outside the specified whole-function exceptions.

   **Fix:** Bind registry leaves directly to `destinationsList`, `destinationsAdd`, and their siblings. Preserve `configDestinations(out, args) error` through the same subtree with an injected writer and non-exiting error capture. Keep its existing tests unchanged.

   **Fault family:** Existing callable interfaces and error propagation.

2. **P2 — Task 7: remove the remaining RAM-backed scratch override (R1-9).**

   **Problem and evidence:** [Plan:191](docs/superpowers/plans/2026-11-09-cli-registry-words.md:191) still specifies `TMPDIR=/tmp/g`, contradicting the corrected global constraint and supplied machine rules.

   **Failure scenario:** Following Task 7 places test scratch under the shared RAM disk. `TestMain` does not necessarily relocate it: [main_test.go:103](main_test.go:103) relocates temporary roots when an ancestor contains `.carlos/config`, not merely because they are under `/tmp`.

   **Fix:** Remove that override and use the existing on-disk `$TMPDIR`; use a task-owned short directory under `/var/tmp` only where socket-path length requires it, then remove it.

   **Fault family:** Shared-machine resource isolation.

Reviewed `8c03ace19bcc9796e8396dfaad2f43dfefaa6b1f`, round 2. No files changed, subagents spawned, or tests run. These P2s require no further review round.

**READY AFTER FIXES**