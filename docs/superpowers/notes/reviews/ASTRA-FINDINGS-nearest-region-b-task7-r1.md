1. **P1 — Failed invalidation permits creates to resume.** Task 7, spec §4, brief check 5.  
   In [hostsused.go:190](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/hostsused.go:190), a failed invalidation write returns before paging. The transition clears cached state at [hostsused.go:260](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/hostsused.go:260). If that PUT did not land, the next admission reloads `active` and permits creates.

   **Failure scenario:** recovery detects an unmarked allocation; writing `invalidated` fails; subsequent reads and mark writes succeed. The allocation stays pending, but new creates proceed despite the known breach, without an incident page.  
   **Fix:** latch invalidation in process despite persistence failures, retry persistence, and page independently of write success. Add a failure-injection test through recovery followed by a real create request.  
   **Fault family:** a detected history breach must keep data-kind creates refused until re-inventory.

2. **P2 — Required door-level witnesses are incomplete.** Task 7, brief check 6.  
   [hostsused_active_test.go:197](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/hostsused_active_test.go:197) uses an already stored region rather than testing automatic assignment. The fleet instance assertions at [hostsused_active_test.go:253](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/hostsused_active_test.go:253) call `hostsTargetRefusal` directly. The region and fleet witnesses do not run with lifetimes both off and on; there are no S4 door witnesses for sidecars, seeds or imports.

   **Failure scenario:** removing the sidecar S4 call would escape these witnesses; the helper assertions cannot detect a missing fleet instance call.  
   **Fix:** exercise the actual create doors with unexamined and closed targets, both lifetime settings, and assert refusal without publication. Add new-app requests proving automatic assignment stays home before activation and selects an examined region afterward.  
   **Fault family:** enforcement must be witnessed at the publishing doors.

No files changed. Targeted tests were attempted with `GOCACHE` unset, but the read-only sandbox prevented Go from creating its build directory; no tests ran.

**NOT READY**