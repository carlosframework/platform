Reviewed `432135ae..d532ad9b`, branch review round 1. Two findings: one P1 and one P2. Evidence below is verified by source inspection. Targeted tests could not start because the read-only sandbox prevented Go from creating its build directory. Formatting and `git diff --check` passed.

1. **P1 — An older wait can delete a newer pending login.**
   Evidence: [authpending.go:82](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/authpending.go:82), together with replacement at line 58.

   `clearPendingLoginIf(A)` reads A, another process saves B through `os.Rename`, then A’s cleanup removes the path now holding B. B’s device code is lost, so its subsequent `--wait` cannot complete. The “two syscalls wide” comment acknowledges the window but does not protect it. The existing test replaces A before cleanup starts, so it misses this interleaving.

   **Fix:** Serialize replacement and compare/remove under the same cross-process lock, with Darwin and Windows support, or use an equivalent safe ownership protocol. Add a test that forces replacement between the comparison and deletion.

   **Invariant / fault family:** Completing an older attempt must never erase its replacement.

2. **P2 — Approval followed by a credential-storage failure leaves an uncollectable pending attempt.**
   Evidence: [auth.go:773](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/auth.go:773) and [auth.go:842](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/auth.go:842). The server consumes the attempt when returning the token: [authstore.go:593](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/internal/console/authstore.go:593).

   If approval succeeds but loading or saving credentials fails, `pollLogin` returns an ordinary error. Cleanup consequently retains the pending file, although the server has already consumed the attempt. Retrying cannot recover that token; it receives `unknown`.

   **Fix:** Track the terminal server outcome independently of credential-storage success. Clear only the matching pending attempt after an approved response, preserve the storage error, and explain that a new login is needed. Cover the storage-failure case.

   **Invariant / fault family:** Approved attempts end the pending-file lifecycle; only retryable attempts remain.

No additional P3 findings.

The census verdicts apply to the pinned commit and the card’s root-authority criteria; they do not waive the lifecycle findings.

| Census item | Verdict | Evidence and reason |
|---|---|---|
| `authpending.go:loadPendingLogin` | **Approve** | [Line 62](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/authpending.go:62): reads the operator’s pending file beside the existing credential store. Calls originate from explicit CLI login operations. The recorded `accepted-legacy` disposition fits this read. |
| `authpending.go:savePendingLogin` | **Approve** | [Line 31](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/authpending.go:31): uses the existing credential-store pattern—same-directory temporary file, mode 0600 before writing, close, rename. No new root-service input or execution authority. |
| Module-root envelope `.` | **Approve** | Reviewed the changed functions in `auth.go` and `authpending.go`, their callers, credential persistence, console client, and [auth dispatch](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/main.go:180). Changes remain within user-invoked authentication; no root, termination, or production-storage behavior changes. |

Deferred-minors triage:

- **Must fix before merge:** Task 4’s approved-then-store-failure item, covered by P2 above.
- **Already addressed:** The lede explicitly calls the label self-reported. Template em dashes were removed.
- **May remain deferred:** Budget-ordering and POST refusal-body test gaps; expired-GET and hostile-label test gaps; attribution layout and `noreferrer`; duplicated 429 copy; stale copy comments/key; misplaced test comment; unused receiver, deny-label lookup, and decided-page `Days`; test-only mutable wait cap; sleep overshoot.
- **No change required:** The accepted shared-NAT budget trade-off, decided-page simplification, settings-link placement, and `emptyOrDash` ruling. `loginDeadline` remains used when starting an attempt.

**NOT READY**