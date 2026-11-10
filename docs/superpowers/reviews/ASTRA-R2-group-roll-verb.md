codex
- **R1-1 — Partly resolved; P1 remains:** automatic force-release is removed, but manual recovery still relies on an insufficient at-rest check.
- **R1-2 — Partly resolved; P1 remains:** shared divergence is preserved after successful writes, but not after a failed divergence PUT followed by closure.
- **R1-3 — Resolved:** create-only acquisition and exact-key listing address missing-object authorization failures.
- **R1-4 — Partly resolved; remaining P2:** environment isolation addresses endpoints; profile validation must use the same files and source-profile chain as credential loading.
- **R1-5 — Partly resolved; P1 remains:** profile and endpoint arguments are corrected, but the same profile does not guarantee the same assumed-role session identity.
- **R1-6 — Partly resolved; remaining P2:** parity artifacts are included; CLI documentation and copy review still come too late.
- **R1-7 — Resolved:** retirement now migrates retained imports and freezes the Python test inventory.
- **R1-8 — Partly resolved:** membership reads are added; the revised `Box` interface and adapter method now have incompatible signatures, a concrete P1.
- **R1-9 — Resolved:** separate directories, filenames and explicit Go format validation provide the stated isolation.
- **R1-10 — Resolved:** the previously omitted recovery rules are stated. Finding 3 below concerns their interaction with the new claim.
- **R1-11 — Resolved:** the repeated `-run` flags are replaced by combined expressions.

Reviewed commit `ab886832199c407fa8f30533e65b32e888fffc23`.

1. **P1 — Spec §8 / Task 11: recovery still does not fence the previous executor.**

   **Evidence:** [spec:370](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/docs/superpowers/specs/2026-11-09-group-roll-verb-design.md:370) checks ownership at verb entry and detects changes only at the next claim write. Lines 376–379 permit a controller hand edit after proving the member set at rest. [Task 11:207](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/docs/superpowers/plans/2026-11-09-group-roll-verb.md:207) tests that same delayed detection.

   **Failure:** A pauses after acquiring the claim, before its first group write. The group is at rest. The controller closes the claim, B acquires it, and A resumes. A can perform provider writes before its next claim write detects the change. Moving release outside the CLI does not remove this race. Separately, copying the journal and owner file to another `--state-dir` on the **same machine** preserves every ownership field while creating an independent local lock.

   **Fix:** refuse recovery unless the previous executor and dispatched operations are proven unable to continue; at-rest group shape alone must not authorize release. Establish one execution lock independent of selectable state directories, or explicitly refuse copied-state recovery.

   **Fault family:** exclusive transaction ownership across machines — **second round, R1-1**.

2. **P1 — Spec §8 / Task 11: a failed divergence PUT can still lose the group-wide block.**

   **Evidence:** [spec:380](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/docs/superpowers/specs/2026-11-09-group-roll-verb-design.md:380) requires the shared PUT before the local flag. Task 11 follows that ordering. The existing [return path:1753](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/scripts/region-group-roll.py:1753) records `return-hook` after writing the flag; [close-lost:1410](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/scripts/region-group-roll.py:1410) closes directly without running the decider’s historical-hook check.

   **Failure:** the tool observes `Pending:Wait`, but the divergence PUT fails without committing. Neither flag is set. After AWS terminates the member, `close-lost` succeeds and closes the claim carrying `divergence:null`. Another machine can then start a roll. Historical group responses survive in the journal, but the specified closure path does not reconcile them.

   **Fix:** make every closure reconcile durable divergence evidence before releasing ownership. An unsuccessful divergence publication must prevent closure until publication succeeds. Test failed PUT, process restart, member loss, `close-lost`, and acquisition from another machine.

   **Fault family:** durable, group-wide divergence interlock — **second round, R1-2**.

3. **P1 — Spec §§6, 8 / Tasks 9 and 11: `cancel-drain` is refused precisely when recovery requires it.**

   **Evidence:** [spec:291](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/docs/superpowers/specs/2026-11-09-group-roll-verb-design.md:291) preserves the finished `drain-failed` transaction and cancellation instruction. Section 8 releases its claim on finish, yet [spec:370](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/docs/superpowers/specs/2026-11-09-group-roll-verb-design.md:370) requires an **open** claim for `cancel-drain`. The script explicitly accepts a closed failed-drain journal at [script:2298](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/scripts/region-group-roll.py:2298), covered by [test:921](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/scripts/region_group_held_test.py:921).

   **Failure:** a failed drain returns the member, finishes the transaction and closes the claim. The instructed `cancel-drain` then fails ownership validation, leaving the member fenced and draining.

   **Fix:** define claim acquisition for cancellation of a finished transaction, with exclusive ownership during cleanup and refusal while another transaction owns the group. Cover both finished and stopped-but-open failed drains, including races with a new transaction.

   **Fault family:** recovery-contract completeness — **second finding in the R1-10 family**.

4. **P1 — Spec §5.3 / Task 4: matching profile names do not ensure `OwnSessions` authorization.**

   **Evidence:** [spec:202](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/docs/superpowers/specs/2026-11-09-group-roll-verb-design.md:202) equates the selected profile with the same caller. [The policy:97](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/infra/modules/region-host/group_operator.tf:97) requires exact `aws:userid` equality, including the role-session name. The installed SDK generates a timestamp-based default session name at [assume_role_provider.go:274](/home/paulca/go/pkg/mod/github.com/aws/aws-sdk-go-v2/credentials@v1.19.6/stscreds/assume_role_provider.go:274). The plugin independently reloads credentials for reconnect and termination. [https://raw.githubusercontent.com/aws/session-manager-plugin/mainline/src/sessionmanagerplugin/session/sessionhandler.go](https://raw.githubusercontent.com/aws/session-manager-plugin/mainline/src/sessionmanagerplugin/session/sessionhandler.go)

   **Failure:** an ordinary assume-role profile without `role_session_name` produces identity A for SDK `StartSession` and identity B when the plugin resolves that profile. Plugin reconnect and cleanup fail the exact identity condition. The proposed argv test cannot detect this.

   **Fix:** establish identity continuity explicitly. The narrow cut is to refuse profile configurations whose caller identity cannot remain stable across these resolutions. Otherwise design a credential handoff that preserves the caller. Test independent resolutions and the actual `OwnSessions` condition.

   **Fault family:** session identity continuity — **second round, R1-5**.

5. **P1 — Task 4: the plugin command exposes the session credential in argv.**

   **Evidence:** [plan:95](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/docs/superpowers/plans/2026-11-09-group-roll-verb.md:95) explicitly passes the response JSON as an argument. That response contains `TokenValue`, the connection credential. Modern AWS CLI instead passes the response through a child environment variable when supported. [https://docs.aws.amazon.com/systems-manager/latest/APIReference/API_StartSession.html](https://docs.aws.amazon.com/systems-manager/latest/APIReference/API_StartSession.html), [https://raw.githubusercontent.com/aws/aws-cli/develop/awscli/customizations/sessionmanager.py](https://raw.githubusercontent.com/aws/aws-cli/develop/awscli/customizations/sessionmanager.py)

   **Failure:** another local user able to inspect process arguments can copy the privileged maintenance session’s connection credential during startup. Private state-directory permissions do not protect argv.

   **Fix:** require a plugin supporting the environment-variable response handoff, pass only that variable’s name in argv, and test that tokens never appear in arguments or diagnostic output.

   **Fault family:** confidentiality of privileged session credentials — **new**.

6. **P1 — Tasks 2 and 4: the adapter cannot implement the declared `Box` interface.**

   **Evidence:** [Task 2:59](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/docs/superpowers/plans/2026-11-09-group-roll-verb.md:59) declares `Run(..., onSession func(id string))`. [Task 4:93](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/docs/superpowers/plans/2026-11-09-group-roll-verb.md:93) declares the implementing method without that parameter.

   **Failure:** implementing the stated signatures makes `*Adapter` fail interface assignment when Task 5 wires the engine. The observer required for session journaling has no argument at the adapter entry point.

   **Fix:** make the signatures identical and add a compile-time interface assertion. Specify how a session-journal write failure propagates through the observer.

   **Fault family:** lossless provider abstraction — **second round, R1-8**. This is now a concrete method-set mismatch, rather than merely an incomplete interface description.

7. **P2 — Task 3: profile validation can inspect different credentials configuration from the SDK.**

   **Evidence:** [plan:81](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/docs/superpowers/plans/2026-11-09-group-roll-verb.md:81) prescribes `LoadSharedConfigProfile` before `LoadDefaultConfig`. Without explicit file options, the former uses default file lists at [shared_config.go:655](/home/paulca/go/pkg/mod/github.com/aws/aws-sdk-go-v2/config@v1.32.6/shared_config.go:655). Credential resolution also follows `SharedConfig.Source` recursively at [resolve_credentials.go:140](/home/paulca/go/pkg/mod/github.com/aws/aws-sdk-go-v2/config@v1.32.6/resolve_credentials.go:140).

   **Failure:** a valid profile present only in the explicitly allowed `AWS_CONFIG_FILE` can fail validation, or validation examines a different profile definition. Checking only the selected profile also misses prohibited sources in its source-profile chain.

   **Fix:** resolve file paths once, pass them consistently to both loaders, and validate the complete source chain. Add alternate-file and chained-profile tests.

   **Fault family:** operator credential and endpoint isolation — **second round, R1-4**.

8. **P2 — Tasks 5 and 13: Merge A still precedes required documentation and copy review.**

   **Evidence:** [plan:117](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/docs/superpowers/plans/2026-11-09-group-roll-verb.md:117) merges runnable commands before Task 13. No task explicitly updates `docs/site/cli.md`, required by [AGENTS.md:423](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/AGENTS.md:423). The [copy-review skill](/home/paulca/.agents/skills/copy-review/SKILL.md) requires review before copy is written into implementation files.

   **Failure:** the first visible slice lands without its required CLI reference additions and with unreviewed strings. A later runbook page does not fulfill the CLI-page requirement.

   **Fix:** move the applicable copy review and CLI-reference updates into each slice before it lands. The parity-generation fix can remain as written.

   **Fault family:** command-tree and published-contract consistency — **second round, R1-6**. This is P2; the remaining omission is not the previously demonstrated projection-test failure.

9. **P2 — Spec §4/V4 / Tasks 1 and 3: isolation discards the advertised state-directory setting.**

   **Evidence:** [spec:137](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/docs/superpowers/specs/2026-11-09-group-roll-verb-design.md:137) rebuilds the environment without `XDG_STATE_HOME`; [V4:329](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/docs/superpowers/specs/2026-11-09-group-roll-verb-design.md:329) requires using it. Task 3 places isolation at CLI entry.

   **Failure:** a configured XDG state location is silently replaced by the HOME fallback, so the tool looks in the wrong directory for transactions and observation records.

   **Fix:** preserve `XDG_STATE_HOME`, or resolve and retain the state path before clearing the environment. Test the CLI initialization order.

   **Fault family:** stable local recovery-state location — **new**.

10. **P2 — Plan global bounds: the 65,536-byte “record cap” needs its correct scope.**

    **Evidence:** [plan:16](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/docs/superpowers/plans/2026-11-09-group-roll-verb.md:16) presents that cap as verbatim parity. It applies to small state-file reads at [script:656](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/scripts/region-group-roll.py:656), not journal rows. [Journal.add:597](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/scripts/region-group-roll.py:597) has no such row cap; drain bodies may reach 1 MiB.

    **Failure:** applying the stated cap to journal records rejects otherwise valid drain evidence. An in-memory reproduction accepted a 73,958-byte drain body and wrote its 74,168-byte journal response row.

    **Fix:** explicitly restrict 65,536 bytes to the small state files and add a journal round-trip fixture exceeding that size.

    **Fault family:** journal payload preservation — **new**.

Stopping rule 2 applies to the repeated families above. The choices are an upfront refusal, a feature cut, or one enforcement point with guard tests. I recommend refusing recovery without proof the old executor cannot continue, and enforcing divergence publication and cleanup ownership through one claim-transition gate.

Seven targeted terminate-decision and remote-command tests passed. The large-record reproduction intercepted all writes in memory. No full suites or live AWS calls ran; no files were changed.

**Spec verdict: NOT READY — P1 findings 1–4.**

**Plan verdict: NOT READY — P1 findings 1–6.**
