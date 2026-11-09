Reviewed `bd90fc84daf0e268ade4bedd02848a1b7f31d9d9`, round 1. No files changed, subagents spawned, or tests run.

1. **P1 — Task 2 omits `__drain-call`.**

   The [plan’s inventory](docs/superpowers/plans/2026-11-09-cli-registry-words.md:118) counts four pre-switch words, and its implementation list omits the fifth: [main.go:53](main.go:53). This entry point is already used by [drainCallExec](internal/host/hadrain_call_linux.go:31).

   **Failure:** Replacing the if-chains as written makes drain children print top-level usage and exit 2 instead of returning their JSON response.

   **Fix:** Include `__drain-call` in the literal inventory and registry, preserving `os.Exit(host.RunDrainCall(args, os.Stdout))`, its internal classification, and appropriate corpus exclusion. Refresh the inventory against the requested tip.

   **Fault family:** Complete command enumeration and preservation of production plumbing.

2. **P1 — Task 3’s `instances` cases can open the machine’s real registry.**

   The [generator and environment](docs/superpowers/plans/2026-11-09-cli-registry-words.md:140) do not isolate `CARLOS_DATA_DIR`; Task 5 explicitly adds `instances foo`. The default registry is `/data/registry.db` at [cli.go:51](cli.go:51). Unknown words reach [registry.Open](cli.go:626), which applies database settings and runs migrations at [registry.go:646](internal/registry/registry.go:646).

   **Failure:** On a machine with an accessible registry, recording or replaying can modify that database and capture machine-specific routes. Empty `HOME`, scratch cwd, and a closed HTTP proxy do not prevent this.

   **Fix:** Give these cases a fresh, isolated data directory through explicit case variables, with symbolic paths resolved and normalized consistently. Audit all absorbing-default cases for equivalent filesystem access; `SkipBare` alone does not cover unknown-word cases.

   **Fault family:** Test isolation from real host storage.

3. **P1 — Task 8’s top-level projection drops branch commands.**

   [Task 8 Step 5](docs/superpowers/plans/2026-11-09-cli-registry-words.md:202) defines top-level names as projected IDs without spaces. However, `Runnable` projects leaves and unnamed defaults only. After conversion, `apps`, `domains`, and `fleets` have descendant IDs but no standalone runnable ID; their dispatchers are visible at [apps.go:151](apps.go:151), [domains_cli.go:95](domains_cli.go:95), and [fleets.go:131](fleets.go:131).

   **Failure:** The planned equality check and required-name fixtures fail. Removing those assertions would also remove heading coverage for these commands and reject valid fenced examples.

   **Fix:** Derive and deduplicate the first word of every non-internal projected ID. Preserve the existing heading and fence checks.

   **Fault family:** Documentation coverage preserved through the registry migration.

4. **P1 — Task 3 cannot replay `secrets genkey` deterministically.**

   The [case generator](docs/superpowers/plans/2026-11-09-cli-registry-words.md:140) generates `-h` and unknown-flag cases for every leaf. [runSecretsGenkey](appconfig_cli.go:1316) ignores its arguments and prints newly generated keys. The prescribed normalization removes only timestamps and temporary paths.

   **Failure:** After Task 4, unchanged base and branch binaries produce different stdout for both cases, so replay fails.

   **Fix:** Explicitly mark this node skipped with the random-output reason, and check other argument-ignoring handlers before recording. Do not normalize away arbitrary output differences.

   **Fault family:** Deterministic compatibility evidence.

5. **P1 — Task 2 removes the scanner’s input six tasks before migrating its consumers.**

   [Task 2 Step 6](docs/superpowers/plans/2026-11-09-cli-registry-words.md:123) removes `switch cmd`. The existing scanner recognizes precisely that switch at [cliscan.go:41](internal/docsite/cliscan.go:41). Its consumers remain until Task 8.

   **Failure:** From Task 2 onward, [TestTopLevelCommandsReadsTheDispatch](internal/docsite/cli_test.go:14) and [TestParityCLITopLevel](internal/parity/repo_test.go:57) fail. The targeted Task 2 command simply omits them.

   **Fix:** Introduce the projection and migrate existing top-level consumers in the same task that removes the switch. Keep full descendant coverage enforcement for Task 8, and regenerate the projection as subtrees migrate.

   **Fault family:** Passing checks at each migration boundary.

6. **P2 — Tasks 4–7 need signature-preserving adapters beyond the blanket one-line wrapper.**

   The [wrapper rule](docs/superpowers/plans/2026-11-09-cli-registry-words.md:153) does not cover dispatchers that accept injected writers or return results. For example, [configDestinations](config_cli.go:79) accepts an `io.Writer` and returns `error`; [its tests](config_cli_test.go:27) require both. Review Focus also names `moveMain` for conversion, although [moveMain](move.go:223) accepts dependencies and returns an exit code, and the whole-function exception says to retain it.

   **Failure:** Literal wrappers lose output injection and return values, or conflict with the retained whole-function implementation.

   **Fix:** Restrict the one-line rule to compatible entry points. Specify adapters preserving writer, error, and exit-code contracts; explicitly retain `moveMain` and the other approved whole-function bodies.

   **Fault family:** Existing callable interfaces and error propagation.

7. **P2 — Tasks 4–6 re-record the base without requiring branch replay.**

   The [shared task steps](docs/superpowers/plans/2026-11-09-cli-registry-words.md:155) require re-recording from `BASE` and checking unchanged existing lines, then run dispatcher tests and tree validation. They do not require replay. Task 7 eventually does.

   **Failure:** A changed branch exit code, stream, or message can survive several completed tasks: comparing recordings from the same base never executes the changed binary.

   **Fix:** Require `TestCLIGolden` replay after every conversion task, following recording and review of added cases.

   **Fault family:** Compatibility evidence must exercise the implementation under review.

8. **P2 — Task 8 permits invented internal command paths.**

   [Task 8 Step 3](docs/superpowers/plans/2026-11-09-cli-registry-words.md:200) accepts any CLI member that is “a `__` word.” Spec D2 permits an actual internal early word, not every spelling with that prefix.

   **Failure:** A row naming `__does-not-exist` passes the proposed exception despite having no dispatcher.

   **Fix:** Resolve internal members against the enumerated internal entries too, or an exact registered early-word inventory. Add an invented internal word as a negative fixture.

   **Fault family:** Parity members must name real dispatched paths.

9. **P2 — The prescribed scratch directory violates the shared-machine rules.**

   [Global Constraints](docs/superpowers/plans/2026-11-09-cli-registry-words.md:21) and [Task 7](docs/superpowers/plans/2026-11-09-cli-registry-words.md:185) prescribe `/tmp/g` for both temporary roots. The supplied machine instructions prohibit putting these builds and scratch files under the shared RAM-backed `/tmp`.

   **Failure:** Following the plan puts extracted repositories, binaries, and test scratch on that shared RAM disk.

   **Fix:** Use the existing on-disk `$TMPDIR`, retain the default Go cache, and remove task-created scratch afterward.

   **Fault family:** Shared-machine resource isolation.

**NOT READY**