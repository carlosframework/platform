1. **P1 — Raise-floor: a moved older tag can lower the effective floor.**  
   [hostsused_floor.go:153](/home/paulca/amadan.net/carlos/platform-hosts-floor-release/internal/console/hostsused_floor.go:153) checks an older tag’s ancestry, but does not establish that it identifies the published release. If local `v0.28.28` is moved to `50c0cb14`, a newer release console passes both ancestry checks and writes that version as the floor. The published `v0.28.28` then passes [accounts_hostsused.go:65](/home/paulca/amadan.net/carlos/platform-hosts-floor-release/accounts_hostsused.go:65), despite lacking the original floor commit. Read-only Git checks verified that published `v0.28.28` lacks `50c0cb14`, while `v0.34.3` contains it.  
   **Fix:** require authenticated release-to-commit evidence for older releases; otherwise restrict raising to the running console’s own release and exact stamped commit. Add a regression covering an older tag moved to a valid ancestor.  
   **Fault family:** release identity—the release comparison must never admit a build lacking the original floor commit.

2. **P1 — Tests: the new binary test does not compile on Windows.**  
   [hostsused_floor_test.go:51](/home/paulca/amadan.net/carlos/platform-hosts-floor-release/cmd/console/hostsused_floor_test.go:51) calls `buildConsole`, whose same-package definition is in [servelock_test.go:46](/home/paulca/amadan.net/carlos/platform-hosts-floor-release/cmd/console/servelock_test.go:46), behind `//go:build !windows`. The new file has no corresponding constraint. `GOOS=windows go list` confirms that it includes the caller and excludes the helper. The similarly named helper in `main_test.go` belongs to the separate `main_test` package. Windows test compilation therefore encounters an undefined identifier.  
   **Fix:** add the matching build constraint, or move the helper into a portable test file and make the test portable.  
   **Fault family:** platform-specific test dependency closure.

3. **P2 — Activation refusal: the suggested build command does not produce a release stamp.**  
   [hostsused_floor.go:28](/home/paulca/amadan.net/carlos/platform-hosts-floor-release/internal/console/hostsused_floor.go:28) instructs operators to build from a release tag with `make build-console`. However, [Makefile:1](/home/paulca/amadan.net/carlos/platform-hosts-floor-release/Makefile:1) sets `SHA` to the short commit even when HEAD is a release tag. Following that instruction produces another build that activation refuses.  
   **Fix:** specify `make build-console SHA=vX.Y.Z` from the corresponding tag, matching the README’s release recipe.  
   **Fault family:** actionable refusal—the prescribed recovery must satisfy the failed check.

Targeted Go tests could not start because the read-only sandbox prevented creation of Go’s temporary work directory. Formatting and diff checks passed. The 31-release ancestry claim was verified.

**Census envelope `.`: APPROVE.** I read [accounts_hostsused.go:33](/home/paulca/amadan.net/carlos/platform-hosts-floor-release/accounts_hostsused.go:33) through line 70 and [hostsused.go:205](/home/paulca/amadan.net/carlos/platform-hosts-floor-release/internal/provision/hostsused.go:205) through line 218. The root-package change preserves the acceptance predicate and existing read; it changes refusal text only. It introduces no new root access or weakened check. Independently recomputing the envelope matched [the proposed fingerprint](/home/paulca/amadan.net/carlos/platform-hosts-floor-release/internal/provision/testdata/plan14-root-reads-hosts-floor-release.tsv:3).

**NOT READY**