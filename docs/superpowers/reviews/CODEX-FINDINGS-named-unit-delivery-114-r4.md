- **R3 P1-1 — Resolved:** declared-host checks precede both writers and refuse backing, stamp, account and app substitutions.
- **R3 P1-2 — Resolved:** env cleanup retains declared hosts and skips unreadable declarations.
- **R3 P1-3 — Partly resolved:** stamped operations re-read declarations, but the ordinary writer and several mutation boundaries remain unguarded.
- **R3 P1-4 — Resolved:** printable-ASCII-only parsing rejects the Unicode counterexamples.
- **R3 P2-5 — Resolved:** descriptor traversal checks directory ownership and permissions. Production anchors at `/`; only tests set the private alternate anchor.
- **R3 P2-6 — Resolved:** declaration parsing now requires EOF.
- **Census E1 — Resolved for the reported backing-change case:** refusal occurs before either writer; the temporal bypass remains under P1-3.
- **Census E2 — Resolved for the reported registry-deletion case:** declaration-based env retention now applies.
- **Census E3 — Resolved:** trusted traversal covers the three readers and drop-in directory validation.

1. **P1 — Invariant A / R3 P1-3: declaration changes still permit unauthorized mutations.**

   **Evidence:** the refusal map is computed once at [sync.go:118](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/appconfig/sync.go:118). The ordinary writer is subsequently called without `declGuard` at [sync.go:374](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/appconfig/sync.go:374), and replaces the env file at [sync.go:632](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/appconfig/sync.go:632).

   **Failure scenario:** planning sees an ordinary unit-backed host H for app B. During bucket reads, an operator declares unit U for H and app A. The cached refusal map still admits H, so root writes B’s configuration into the file U loads. Even a guard already marked stale by another stamped route does not stop this writer.

   Cleanup also lacks the promised check at each mutation: [unitsync.go:378](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/appconfig/unitsync.go:378) checks before writing the pending marker, then removes the drop-in without another check. Env cleanup checks once at [sync.go:399](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/appconfig/sync.go:399), before directory enumeration and potentially many deletions at [sync.go:488](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/appconfig/sync.go:488). A declaration added during these intervals does not protect its files. The requested serialization with declaration replacement remains absent.

   **Fix:** make declaration stability cover the entire mutation transaction, including the ordinary writer and cleanup. Refuse further effects after a change; coordinate declaration replacement with that transaction. Add witnesses for a newly declared ordinary host and declarations changing during cleanup.

   **Fault family:** authorization must remain valid through every effect it permits.

2. **P2 — Invariant A / new guard: absent and empty declaration files compare equal.**

   **Evidence:** absence becomes `nil` at [declarations.go:70](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/appconfig/declarations.go:70). Planning hashes those bytes at line 88. The guard compares only the byte digest at [declarations.go:161](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/named-unit-delivery-114/internal/appconfig/declarations.go:161). Missing and zero-length files have the same digest.

   **Failure scenario:** planning starts with no declaration file. An operator creates an empty, invalid file before cleanup. The guard accepts it as unchanged and permits reaping, although `loadDeclarations` would reject that file and block cleanup.

   **Fix:** include presence in the guarded state and reject invalid replacement contents. Add an absent-to-empty witness asserting that cleanup stops.

   **Fault family:** invalid or changed authority data must fail closed.

No P3 findings. Reviewed `f9ad96e47ae4a22a37f567e8b9fd4b81180eb21c` against `origin/main`; merge base is `9bcbab0f5646c11c7d05c9346dcfcea8c84f0751`. Targeted Go tests could not start because the sandbox refused the temporary build directory. No files changed, subagents spawned, or full suites run; `GOCACHE` remained unset.

The blocking paths share one cause: incomplete enforcement of declaration stability. Refusing mutations unless that stability is guaranteed, or cutting named-unit delivery from this branch, removes the exposure. This final round does not authorize another review.

**NOT READY**