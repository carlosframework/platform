Reviewed `d532ad9b..47eefded7a1a89803327365c7124e35f1e75bb6e`, branch round 2 of 3.

- **Round-1 P1: partly resolved.** Exact-path waiter cleanup is safe, but concurrent writers can still erase the newest attempt.
- **Round-1 P2: resolved.** Credential load/save failures after approval now return `terminalLoginError`, preserve the underlying error, explain that another login is needed, and trigger pending-file cleanup.

**P1 — Concurrent `--no-wait` processes can delete both pending attempts.**

Verified by source inspection at [authpending.go:75](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/authpending.go:75). Each writer publishes its file, lists the directory, then unconditionally removes every other `.json` file.

A valid interleaving is:

1. A publishes its file.
2. Newer B publishes its file.
3. A and B each list both files.
4. A deletes B; B deletes A.
5. Both return success. A subsequent `--wait` reports no pending login.

The new test runs saves sequentially, so it cannot catch this. An in-memory model of the publication, directory snapshot and removal steps confirmed the failing interleaving; this was not execution of the Go implementation.

**Invariant / fault family:** Completing an older attempt must never erase its replacement; newest-wins must survive concurrent writers.

**Fix direction:** Enforce publication and retirement through one cross-process ownership protocol, with a deterministic test forcing this interleaving. This is the second consecutive round in the same fault family, so stopping rule 2 applies before another fix. The choices are to refuse concurrent starts before creating an attempt, cut replacement support, or enforce the invariant centrally with a guard test. I recommend the third.

No additional P2 or P3 findings in the scoped fixes.

The census verdicts below concern root authority and do not waive the P1:

| Census item | Verdict | Evidence and reason |
|---|---|---|
| `loadPendingLogin` | **Approve** | [authpending.go:94](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/authpending.go:94): `ReadDir` and `ReadFile` remain within operator-selected CLI authentication state. `accepted-legacy` fits these reads. |
| `savePendingLogin` | **Approve** | [authpending.go:45](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/authpending.go:45): temporary-file creation and directory enumeration remain beside the credential store; no new root-service input or execution authority. |
| Module-root envelope `.` | **Approve** | Reviewed the changed pending-file functions and [approval handling](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/auth.go:762), including their callers. No expanded root authority or weakened root validation in this fix range. |

Round-1 deferred-minors triage otherwise remains unchanged; its approved-then-storage-failure item is resolved.

Targeted Go tests and Darwin/Windows build attempts all stopped before compilation because the sandbox denied creation of Go’s build directory. Cross-platform build and runtime behavior therefore remain unverified. Changed Go files pass formatting and whitespace checks; the full diff reports trailing whitespace in the recorded round-1 findings. No files were edited.

**NOT READY**