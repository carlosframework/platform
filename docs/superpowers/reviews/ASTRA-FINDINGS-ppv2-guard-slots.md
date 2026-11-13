1. **P1 fail-open — binary output can replace its actual exit status.** [scripts/ppv2-step.py:1560](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ppv2-operator-copy/scripts/ppv2-step.py:1560). If current prints the following and exits **3**, while previous reports the feature and exits 0, `guard_refusals` returns `[]`:

   ```text
   {"features":["ingress-proxy-v2"]}
   ppv2-step: exit 0
   ppv2-step: slot diagnostic
   ```

   The parser accepts the printed exit 0 for current and assigns its actual exit 3 to the ignored `diagnostic` slot. This breaks the requirement that each slot must successfully report the feature. Reproduced through `sh`.

   **Fix:** reject unknown, duplicate, or out-of-order slot markers and require exactly both expected slots with complete exit records. Add this reproducer to `GuardCheckTests`.

The targeted test could not run because the read-only sandbox prevents temporary-file creation. No files changed.

**NOT READY.**