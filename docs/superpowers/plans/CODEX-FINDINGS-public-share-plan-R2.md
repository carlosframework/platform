- **R1-1 (P1): resolved.** Exact closed-door entries, updated counts and an ungated operator door address the registration failures.
- **R1-2 (P2): resolved.** Task 5 names `apiSystemRoller` and tests both authorized actor types without demo configuration.
- **R1-3 (P2): resolved.** Account-resolution errors now propagate; the replacement helper has a separate stdout issue below.
- **R1-4 (P2): partly resolved.** Task 6b adds the integrated scene, but omits owner unlink and expiry while connected.

Reviewed plan commit `2d295212932808479d1fe03995f7943a3501e694` against code at `e210550b1`, excluding later working-tree changes. No files edited, subagents spawned or tests run.

**P1: none.**

1. **P2 — Task 6b: complete the specified termination witnesses.**

   **Fault family:** R1-4 — end-to-end publication and termination coverage.

   **Evidence:** [Plan:247–259](/Users/paulcampbell/github.com/carlosframework/platform-share/docs/superpowers/plans/2026-11-28-public-share-slice1.md:247) exercises Ctrl-C, operator stop and expiry **after the connection has already disappeared**. Spec §11 (`docs/superpowers/specs/2026-11-28-public-share-design.md:558–563`) also requires owner unlink and expiry to end the link. Task 5 checks stored state, but does not carry those live-traffic witnesses. The actual owner path goes through `personUnlink` (`internal/console/accountlinks.go:316–329`).

   **Failure scenario:** Owner authorization or expiry integration can fail to terminate a connected share while the proposed integrated tests pass. Expiring an already-offline share proves route cleanup, not cessation of serving.

   **Fix:** Extend the same integrated scene with owner unlink through the real person door and expiry while `share.Run` is connected. Establish successful traffic first; then verify revocation, channel/route removal after reload, and the run’s status-check exit. This remains P2; it does not justify reopening review.

2. **P2 — Task 7: `defaultAccount` writes before the promised stdout URL.**

   **Fault family:** CLI machine-readable output contract.

   **Evidence:** [Plan:267–283](/Users/paulcampbell/github.com/carlosframework/platform-share/docs/superpowers/plans/2026-11-28-public-share-slice1.md:267) requires the URL as stdout’s first line while prescribing `sess.defaultAccount`. That helper writes account-selection notices to `stdout` for configured defaults (`apimode.go:530`), fallback (`:543`) and a single membership (`:550`); its chooser also uses stdout (`:573`). `mutedf` always writes a line (`color.go:137–138`).

   **Failure scenario:** Ordinary `carlos share 3000` with one account prints `account: …` before the URL. A consumer reading the first line receives account information instead of a usable link. Testing only explicit `--account` misses this.

   **Fix:** Provide account resolution with an explicit diagnostic writer and direct share’s notices and chooser output to stderr. Preserve existing commands’ behavior and the error-returning path. Add first-line assertions for omitted-account resolution, including a configured default and single membership. Accommodate the helper extraction under the `apimode.go` ratchet.

3. **P2 — Task 8: the validation selectors skip the named gates.**

   **Fault family:** Executable verification coverage.

   **Evidence:** [Plan:295–296](/Users/paulcampbell/github.com/carlosframework/platform-share/docs/superpowers/plans/2026-11-28-public-share-slice1.md:295) selects `CLIReg` and runs `internal/docsite` with `-run Parity`. The golden test is `TestCLIGolden` (`clireg_golden_test.go:615`); the projection test is `TestCLIProjection` (`cli_projection_test.go:42`). The documentation gates include `TestCLICommandsAreDocumented` (`internal/docsite/cli_test.go:67`) and `TestInternalLinksResolve` (`internal/docsite/links_test.go:16`). None matches those selectors. Following the devbox naming precedent also leaves `TestShareBuiltCopyIsApproved` and `TestShareBuiltCopyIsApplied` outside `ShareCopy` (`approved_devbox_copy_test.go:71–76`).

   **Failure scenario:** The listed commands return success without checking golden output, command projection, documentation or both built-copy assertions. CI may catch these later, but the claimed targeted validation has not happened.

   **Fix:** Name the actual tests: include `CLIGolden`, `CLIProjection` and `Share.*Copy` in the root selector, and explicitly select the documentation command, example and link checks in `internal/docsite`. Keep console parity validation separate.

**P3: none.**

Task 4’s one-publication argument is sound. `apps` has a non-partial primary key on `(account_id, app)`, including trashed rows (`internal/console/store.go:860–881`). `CreateLinkedApp` preserves that uniqueness (`links_store.go:383–390`), and the retry path reuses the same link/name row (`apilinks.go:234–246`). Checking immutable `share_name` before that path prevents a second publication name; the extra SQL clause is redundant.

The proposed `internal/share.Console` split is viable: keeping that package dependent only on the standard library and `tunnelclient` permits both root CLI use and console integration tests without importing the root executable. Existing console tests already wire `edge` directly. The root changes and new `internal/share` package remain census-scoped regardless of their intended member-side execution. No dependency on unmerged work or additional credential-authority expansion was identified.

**READY AFTER FIXES**