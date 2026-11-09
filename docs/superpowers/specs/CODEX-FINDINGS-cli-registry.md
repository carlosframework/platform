- **R3-1: Resolved** — the walk preserves arguments; `Invocation` and the parse strategies cover the three required examples.
- **R3-2: Resolved** — runnable leaves and explicit leaf coverage replace the contradictory legacy-terminal model.
- **R3-3: Partly resolved** — ordinary nodes bind paths to dispatch, but raw dispatchers and unchecked temporary exceptions leave gaps.

Reviewed `a28fcfa68ca060884c59a3dbab2e4eb42163ac9e`, round 1.

1. **P1 — B6/D2/F: Raw leaves contradict complete verb-path coverage.**

   [B6](docs/superpowers/specs/2026-11-09-cli-registry-design.md:322) declares `system demos` a raw leaf whose handler remains unchanged. That handler dispatches `reports`, then other verbs, and its reports handler dispatches `resolve`: [system_demos.go:29](system_demos.go:29), [system_demos.go:69](system_demos.go:69), [system_demos.go:164](system_demos.go:164).

   **Failure:** Following B6 projects only `system demos`. D2 then rejects the existing descendant members in [parity.tsv:213](parity/parity.tsv:213). Collapsing that row would instead abandon the promised subcommand coverage. A node cannot also retain those children under A1’s branch-or-leaf rule.

   **Fix:** Separate raw argument parsing from word dispatch. Declare every word-first descendant, including the unnamed default under `reports`, and specify wrappers or shared handlers that preserve the original parsing and error order.

   **Fault family:** Complete CLI enumeration and declaration-to-dispatch agreement.

2. **P1 — E3: The lint misses real dispatch and rejects preserved manual parsing.**

   [E3](docs/superpowers/specs/2026-11-09-cli-registry-design.md:433) detects comparisons of indexed arguments or `Arg()` calls against at least two literals. Existing dispatch uses both a single comparison (`reports`, [system_demos.go:29](system_demos.go:29)) and a local variable copied from arguments (`verb`, [internal/ops/ops.go:33](internal/ops/ops.go:33)). Neither form meets that rule.

   Conversely, the manual flag switch at [system_demos.go:50](system_demos.go:50) matches it. Its literals are flag spellings, not positional enum values, so neither final allowance applies.

   **Failure:** A new subcommand using either missed form can land without a node or parity row. Preserving the manual parser as B6 requires makes the lint fail when `pending` is prohibited. During migration, an unpinned `pending` marker also permits additional cases without checking the registry.

   **Fix:** Specify and test rejection of single-word dispatch, argument-derived locals and dispatch tables. Add a narrowly checked allowance for raw flag parsing. Pin temporary exceptions to their existing cases and bindings so extending one requires registry coverage.

   **Fault family:** Enforcement of the registry as the sole command inventory.

3. **P2 — E1/E2: The corpus omits important paths and is not fully deterministic.**

   [E1](docs/superpowers/specs/2026-11-09-cli-registry-design.md:405) clears every `CARLOS_*` variable, specifies no alias or conditional-node matrix, and converts timeouts into skips.

   **Failure:** `ops host` is never exercised while enabled; its real condition is at [hostclaim_cli.go:35](hostclaim_cli.go:35). Alias and transparent-path regressions can also escape the prescribed cases. A hang can become a skip. Additionally, inherited AWS settings can change stderr before parsing: root emits an alert when scrubbing them at [environment.go:59](internal/rootaws/environment.go:59). Timestamp and path normalization do not remove that difference.

   **Fix:** Require alias and transparent-path cases, both outcomes of every `When`, and an explicit controlled environment for each case. Fail unexpected timeouts; permit only reviewed, predetermined skips.

   **Fault family:** Deterministic and sufficiently complete compatibility evidence.

4. **P2 — C3/C4: The specified checks do not enforce the secret-taking exclusions.**

   [C3/C4](docs/superpowers/specs/2026-11-09-cli-registry-design.md:350) forbid known secret-taking leaves, but validation rejects only required secret flags; the backstop checks flag names and annotations.

   **Failure:** An accidental `eligible` classification for `gate set` passes those checks when its optional `password` flag is correctly annotated and omitted from the schema. The handler still reads a password from stdin: [gate_cli.go:119](gate_cli.go:119), [gate_cli.go:145](gate_cli.go:145). Credential-producing commands can have no suspicious input flag at all; service creation prints its token at [services.go:284](services.go:284).

   **Fix:** Represent sensitive positional/stdin input and credential output at leaf level, make either incompatible with eligibility, and add regression assertions for the explicitly forbidden leaves. Keep the flag-name scan as the supplementary check described.

   **Fault family:** Secrets excluded from connector tools.

5. **P2 — B4: Repeatable flags lose their argument shape.**

   [B4](docs/superpowers/specs/2026-11-09-cli-registry-design.md:307) maps custom values without `Getter` to strings and provides no repeatability annotation.

   `logs --field` uses `multiFlag`, which has only `String` and `Set`: [logs.go:48](logs.go:48), [logs.go:150](logs.go:150).

   **Failure:** A generated schema represents one string and cannot express two independent field filters without an additional handwritten convention, contrary to the schema-generation goal.

   **Fix:** Add checked repeatability metadata or a supported value interface exposing collection shape. Verify that multiple schema values become repeated occurrences while preserving omission and explicit values.

   **Fault family:** Faithful argument-schema projection.

The specified early-phase ordering and `shimHooked` behavior match the current code. Census approval must still assess the implementation; this design review does not establish the blanket “no root-read unit added” claim.

No files changed, subagents spawned, or tests run. Findings 1 and 2 block readiness.

NOT READY