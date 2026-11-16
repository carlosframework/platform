Reviewed `13b3a187e83d10fd1ab085f3972b336566fc4f2f`, branch review round 2.

| Round-one item | Disposition |
|---|---|
| P1-1: supplied precondition disappears | **Partly resolved.** Empty strings and headers are refused; JSON `null` still becomes an unconditional write. |
| P1-2: team GET ownership race | **Resolved.** Ownership is checked on the response snapshot at `apiconfig.go:221`; release and transfer witnesses are present. |
| P2-3: intermediate receipt version | **Resolved under the fixed rulings.** Combined writes and team creation reread the completed request’s version; failed or unauthorized rereads omit the receipt. |
| P2-4: failed default observations disappear | **Resolved.** `others.default.unavailable` preserves successful observations, and the CLI prints a warning. |
| P2-5: retry combines different snapshots | **Resolved.** `env list --json` includes both kinds from one bundle read; retries retain the original baseline digests. |
| P2-6: documentation overclaims | **Partly resolved.** Typed JSON and receipt exceptions are documented, but the no-intervening-writer guarantee remains. |
| P2-7: missing negative coverage | **Resolved by inspection.** All five requested door witnesses are present in `apiconfig_witness_test.go`. |
| P2 triage: wildcard/weak `If-Match` | **Resolved.** Unsupported forms return 400 before applying changes. |

1. **P1 — JSON `null` still removes a supplied precondition.**

   **Evidence:** [apiconfig.go:391](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/config-receipts-1/internal/console/apiconfig.go:391) decodes `if_version` into `*string`. Go decodes JSON `null` as a nil pointer. [configIfVersion:1032](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/config-receipts-1/internal/console/apiconfig.go:1032) treats that pointer as absence and returns `""`; the handler skips its conditional checks and passes an unconditional version to `ApplyIf`.

   **Failure scenario:** `{"if_version":null,"set":{"A":{"kind":"env","value":"old"}}}` can overwrite another writer’s value instead of refusing the unusable precondition. The pointer change also introduces a regression for duplicate members: `"if_version":"cv1:stale","if_version":null` now clears the supplied stale version. Previously, decoding null into the string left that stale version intact.

   **Fix:** distinguish field presence from its value and reject present null or otherwise unusable preconditions. Add door witnesses asserting 400, unchanged bytes, and no generation bump for null and a version followed by null.

   **Fault family:** a supplied precondition must never disappear during parsing; recurrence of R1 P1-1.

2. **P2 — The conditional-write documentation still promises no intervening writer.**

   **Evidence:** [cli.md:1064](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/config-receipts-1/docs/site/cli.md:1064) still says callers can “be sure nobody wrote in between.” The added explanation at line 1000 correctly states the opposite.

   **Failure scenario:** another writer changes A → B → A. The original version matches and the conditional write succeeds, despite intervening writes.

   **Fix:** describe equality with the observed stored bytes, without promising that no writer intervened.

   **Fault family:** documented guarantees must match observable behavior; recurrence of R1 P2-6.

No new P3 findings. Previously deferred P3 items remain deferred.

The precondition fault has now appeared in two consecutive rounds. Stopping rule 2 applies before another fix: choose upfront refusal of the unsupported cases, remove conditional writes, or enforce the presence invariant in one place with a guard test. I recommend the third option.

Census decisions below apply to this tip, against the amadan merge base `5394c7f958e4c10f93c94f923211c0814680ff4d`.

| Unit or envelope | Verdict and evidence |
|---|---|
| `appconfig_cli.go:const envUsage` | **APPROVE.** [Line 176](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/config-receipts-1/appconfig_cli.go:176): printed help only; no added read or authority. Existing `legacy / accepted-legacy` remains appropriate. |
| `appconfig_cli.go:envDigest` | **APPROVE.** [Line 1745](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/config-receipts-1/appconfig_cli.go:1745): reads the explicitly supplied envelope file through the local CLI command. No new tenant-selected automated root read. The proposed `legacy / accepted-legacy` disposition is appropriate. |
| Envelope `.` | **APPROVE.** Reviewed CLI dispatch, listing, precondition handling, receipt printing, effective view, and digest command (`appconfig_cli.go:264,329,381,517,648,1174,1381,1644,1745`), plus API handling (`apimode.go:2915,3008,3173`). Existing path validation and explicit operator invocation remain intact. |
| Envelope `internal/appconfig` | **APPROVE.** Reviewed versioned reads and writes (`store.go:106,183,242`), owned writes (`owned.go:120`), mutation wrappers (`generation.go:142`; `instances.go:135`), and shared merge/observation (`environments.go:240`; `observe.go:91,166,236`). Ownership, schema refusal, key validation, CAS protection, and owned-environment isolation remain intact. |
| Envelope `internal/release` | **APPROVE.** [Line 133](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/config-receipts-1/internal/release/store.go:133) forwards capability discovery through prefix stores; line 1002 marks S3. Conditional headers remain enforced at lines 1019–1023. No expanded root authority or weakened storage check. |

Changed Go files pass `gofmt`. Focused tests could not start because the read-only sandbox prevented creation of Go’s work directory; the executable census gate was not verified. No files were edited.

**NOT READY**