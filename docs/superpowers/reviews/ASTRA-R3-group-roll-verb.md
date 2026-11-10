codex
- **R2-1 — Resolved by cut:** shared ownership and forced recovery are removed.
- **R2-2 — Resolved by cut:** divergence stays in the script’s local state model. Finding 1 concerns switching tools.
- **R2-3 — Resolved:** `cancel-drain` again accepts the closed failed-drain journal.
- **R2-4 — Resolved:** unstable credential sources and unnamed assume-role sessions are explicitly refused.
- **R2-5 — Resolved:** session credentials move out of argv, with exclusion tests.
- **R2-6 — Resolved:** the `Box` signatures now match and have an interface assertion.
- **R2-7 — Partly resolved:** file selection and chain validation are specified, but the prescribed loader options have incompatible types.
- **R2-8 — Partly resolved:** CLI documentation is included; copy review still follows writing the copy.
- **R2-9 — Resolved:** the state path is resolved before environment isolation.
- **R2-10 — Resolved:** the small-file cap is distinguished from journal rows, with a large-row test.

Reviewed commit `d9347bffa2f6dde315946dfdf88e575246e652a2`.

1. **P1 — Spec §11.5 / plan rollout: `status` cannot establish that switching tools is safe.**

   **Evidence:** [spec:496](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/docs/superpowers/specs/2026-11-09-group-roll-verb-design.md:496) requires checking the outgoing tool’s `status` for no open transaction and no divergence flag. But [saved_status:1372](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/scripts/region-group-roll.py:1372) reads only the selected journal: it checks neither the active marker nor the divergence file. [The existing test:514](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/scripts/region_group_roll_test.py:514) explicitly preserves the divergence flag after `close-lost`, while subsequent `status` reports a completed transaction.

   **Failure scenario:** the Python transaction observes divergence and is later closed as member-lost. Once the group is restored, its journal reports `done`, but the blocking flag remains. Switching to Go’s separate state directory loses that block. An in-memory reproduction confirmed that `saved_status` never accesses either state marker.

   **Fix:** require explicit inspection of the outgoing group’s active state and divergence flag under its lock before switching. Alternatively, cut switching during overlap and require one verified migration before enabling Go writes. Add the divergence → close-lost → attempted-switch case.

   **Fault family:** preservation of recovery interlocks across tool transitions. This does not require restoring the shared claim.

2. **P1 — Plan Task 3: the specified shared-config loader call does not compile.**

   **Evidence:** [plan:81](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/docs/superpowers/plans/2026-11-09-group-roll-verb.md:81) directs passing `WithSharedConfigFiles` and `WithSharedCredentialsFiles` to both loaders. These return `LoadOptionsFunc`, whose signature is `func(*LoadOptions) error` ([SDK:21](/home/paulca/go/pkg/mod/github.com/aws/aws-sdk-go-v2/config@v1.32.6/load_options.go:21)). `LoadSharedConfigProfile` instead accepts `func(*LoadSharedConfigOptions)` ([SDK:655](/home/paulca/go/pkg/mod/github.com/aws/aws-sdk-go-v2/config@v1.32.6/shared_config.go:655)).

   **Failure scenario:** implementing Step 3 literally produces incompatible-argument compiler errors, blocking Task 3 and Merge A.

   **Fix:** pass a `func(o *awsconfig.LoadSharedConfigOptions)` setting `ConfigFiles` and `CredentialsFiles` to the validation loader. Use the existing `WithShared…Files` functions only with `LoadDefaultConfig`, retaining identical resolved lists.

   **Fault family:** SDK API compatibility in credential configuration.

3. **P2 — Plan Tasks 1, 5 and 13: copy review remains ordered too late.**

   **Evidence:** [Task 1:47](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/docs/superpowers/plans/2026-11-09-group-roll-verb.md:47) writes `TEXT` verbatim. Task 5 implements and commits strings before its [Step 6 review:117](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/docs/superpowers/plans/2026-11-09-group-roll-verb.md:117). [Task 13:214](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/docs/superpowers/plans/2026-11-09-group-roll-verb.md:214) still permits script strings as implementation placeholders. The [copy-review skill:13](/home/paulca/.agents/skills/copy-review/SKILL.md:13) requires drafting into the string index before implementation files.

   **Failure scenario:** following the plan writes unreviewed operator copy despite the stated review requirement.

   **Fix:** move each slice’s review before its first string or documentation write; remove the placeholder exception.

   **Fault family:** command-tree and published-contract consistency; remaining R2-8 P2.

4. **P2 — Spec §3 / Task 10: probe recovery commands lack an explicit CLI mapping.**

   **Evidence:** [spec:87](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/docs/superpowers/specs/2026-11-09-group-roll-verb-design.md:87) names probe initiation and resume. [Task 10:189](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/docs/superpowers/plans/2026-11-09-group-roll-verb.md:189) adds only the `probe` leaf and declares `Probe`/`ProbeResume`. The original [probe CLI:155](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/scripts/region-group-probe.py:155) also exposes `status`, `abandon` and `close-lost`. Ordinary roll recovery rejects probe journals, explicitly tested at [probe test:471](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/scripts/region_group_probe_test.py:471).

   **Failure scenario:** the named command surface omits how an operator abandons or closes a lost probe transaction while preserving journal-kind isolation.

   **Fix:** specify the probe recovery subcommands and their registry, parity and documentation entries, or explicitly define safe journal-kind dispatch through shared commands.

   **Fault family:** recovery-contract completeness.

5. **P3 — Rev 3 leaves contradictory statements from the removed design.**

   [Spec:167](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/docs/superpowers/specs/2026-11-09-group-roll-verb-design.md:167) says `credential_process` works immediately after refusing it. [Plan:223](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-group-roll-verb/docs/superpowers/plans/2026-11-09-group-roll-verb.md:223) still schedules “the claim statement’s apply,” although the claim and infrastructure change are cut.

   These could mislead the implementer or operator. Delete the obsolete statements. **Fault family:** consistency of the declared cuts.

The two P1s have different causes. Refusing tool switching until a verified migration removes finding 1; finding 2 requires correcting the SDK call. Neither requires another shared-claim design or a fourth review round.

Seven targeted terminate-decision and remote-command tests passed. No full suites or live AWS calls ran. No files were changed; the checkout remains clean.

**Spec verdict: NOT READY — P1 finding 1.**

**Plan verdict: NOT READY — P1 findings 1 and 2.**
