No P1 findings.

**P2 — Task 3: temporary-site exemption witness never creates a record.** At [hostsused_writers_test.go:400](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-a-review/internal/console/hostsused_writers_test.go:400), the subtest calls `createTemporary` and immediately checks `noMarks`. That helper only registers the temporary app; it does not create its static instance record.

A regression that marks temporary-site records would therefore escape this subtest. Extend it to create the temporary app’s static platform-host record through the real instance door, assert that the record exists, then assert no marks—with lifetimes both off and on.

Fault family: exemption witness coverage (brief checks 5 and 8).

Targeted tests could not start because the read-only sandbox prevented Go from creating its build directory under `$TMPDIR`. `git diff --check` passed. No files changed; GOCACHE remained unset.

**READY AFTER FIXES**

