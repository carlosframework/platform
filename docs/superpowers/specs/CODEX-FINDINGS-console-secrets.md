Reviewed round 1 of 3 at `4a75816688f8c1a2dd1b34b42f83a243aa4afb8e`. The implementation files cited by the brief match `origin/main`. No files changed, subagents used, or tests run.

1. **P1 — The default bundle cannot use the proposed restart scope.**
   Builder call 2 requires `RestartScopeEnvironment`, while call 8 exposes the unnamed bundle. With an empty environment, `resolveRestartScope` returns an app scope, which `writeRestartScope` refuses. Constructing an environment scope with an empty value also fails validation. Consequently, saving default config for a route that needs an explicit restart cannot complete the promised operation. Define a separate default-bundle restart path and its treatment of inheriting environments.
   Evidence: [scope resolution](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-console-secrets/internal/console/apirestartscope.go:317), [scope validation](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-console-secrets/internal/release/restartscope.go:200).
   **Fault family:** restart scope must cover the saved bundle’s consumers.

2. **P1 — Shared server validation cannot enforce the CLI’s secret-value rules.**
   Builder call 6 relies on extracted `handleAPIConfigPut` validation, but that handler checks `ValidVarValue` only for ordinary settings. The CLI checks secret plaintext **before sealing**. A browser-entered password containing an apostrophe, backslash, quote, newline, or NUL can therefore produce a valid envelope that the server accepts but the host cannot render, blocking config delivery. Require equivalent browser validation before encryption, with parity tests against Go’s predicate.
   Evidence: [CLI plaintext validation](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-console-secrets/appconfig_cli.go:975), [server validation](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-console-secrets/internal/console/apiconfig.go:410), [render-time refusal](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-console-secrets/internal/appconfig/materialize.go:62).
   **Fault family:** every accepted secret must be renderable.

3. **P1 — One save can cause two restarts.**
   The proposed config write followed by an environment restart does not satisfy “one restart per save” for routes already restarted by config delivery. Stamped units restart during `SyncUnits`; the root pass subsequently processes explicit restart requests. Its duplicate suppression tracks only explicit restarts, not config-delivery restarts. The same save can therefore cycle a unit twice. Specify how automatic config delivery and explicit restart requests are coordinated, including the retry path.
   Evidence: [config-triggered unit restart](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-console-secrets/internal/appconfig/unitsync.go:459), [pass ordering](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-console-secrets/internal/host/agent.go:5817), [restart deduplication](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-console-secrets/internal/host/restart.go:728).
   **Fault family:** one save must not independently schedule duplicate process cycles.

4. **P2 — The trusted-page boundary is missing from the confidentiality claim.**
   Browser sealing protects plaintext only while the delivered HTML and JavaScript are trusted. An attacker able to alter that page can substitute `data-pubkey` or capture input before encryption. `sealed_to` does not authenticate the page or prove which key encrypted an envelope: it is client-supplied metadata checked separately from structural envelope validation. Rejection after submission cannot undo disclosure. State this limitation explicitly and identify the trusted code/key-delivery boundary; if active page tampering must be resisted, an independently trusted client or verification mechanism is required.
   Evidence: spec lines 49–63 and 114–122; [fingerprint checks](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-console-secrets/internal/console/apiconfig.go:669).
   **Fault family:** integrity of the client receiving secret plaintext.

5. **P2 — A local empty route list cannot establish that an environment is unused.**
   Builder call 2 proposes skipping restart and saying nothing running uses the environment. Both reused helpers inspect only the console’s local registry. An environment used exclusively on another box is refused by scoped resolution, and absent from the notice. Preserve the distinction between **unused**, **not visible here**, and **lookup failed**. A remote-only case must remain “saved, restart not requested” unless authoritative resolution establishes otherwise; retrying the same local lookup cannot repair it.
   Evidence: [documented resolution limitation](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-console-secrets/internal/console/apirestartscope.go:45), [notice visibility](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-console-secrets/internal/console/apiconfig.go:737).
   **Fault family:** incomplete visibility must not become a claim of absence.

6. **P2 — Existing CAS does not detect a stale editor.**
   Builder call 7 promises a conflict when someone else saved first. Existing `Apply` reads the current bundle during the POST and conditionally writes against that newly read version. If two people load the page, one saves, and the other submits afterward, the second write can succeed and overwrite the first without conflict. Carry the version displayed to the browser through the save operation and enforce it atomically; submit only staged mutations.
   Evidence: [request fields](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-console-secrets/internal/console/apiconfig.go:346), [read/write CAS interval](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-console-secrets/internal/appconfig/store.go:178).
   **Fault family:** concurrency protection must cover the editing interval.

7. **P2 — Specify the browser wire contract and version signal.**
   Call 4 requires v1/v2 selection, but call 5 always supplies `data-account` and supplies no version flag. The CLI uses the **presence** of `secrets_account` to select v2. Define an explicit browser version signal and pin the encoding: raw P-256 points, HKDF salt/info, nonce/tag sizes, padded base64, and v2’s length-prefixed AAD. Require interoperability vectors for **both** versions; the proposed test names only v2.
   Evidence: [GET version signal](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-console-secrets/internal/console/apiconfig.go:267), [AAD encoding](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-console-secrets/internal/appconfig/crypto.go:78), [key derivation](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-console-secrets/internal/appconfig/crypto.go:363).
   **Fault family:** browser/Go envelope compatibility.

8. **P2 — Empty ordinary settings are valid in the CLI.**
   “Empty values refused” at spec line 45 contradicts the promised parity. Go permits empty ordinary values and deliberately refuses empty secrets. Restrict that sentence and the browser validation to empty **secret** values.
   Evidence: [ordinary-value predicate](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-console-secrets/internal/appconfig/materialize.go:23), [explicit empty-value distinction](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-console-secrets/internal/appconfig/crypto.go:354).
   **Fault family:** validation parity.

9. **P2 — The default card adds a bundle read.**
   Builder call 5 says `envCards` already reads every bundle. It reads only named environments. Showing the unnamed bundle’s current values requires an additional default-bundle read unless an existing read is deliberately reused. Correct the cost assumption and specify the read budget, keeping it confined to the environments section. Key selection itself does use local database/registry reads as claimed.
   Evidence: [current card loader](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-console-secrets/internal/console/appsettings.go:524).
   **Fault family:** page-view storage-read budget.

The any-member permission decision matches the person-token path, and the cited star-handler pattern supplies membership, app ownership, and CSRF checks. I found no role-parity objection.

**NOT READY**