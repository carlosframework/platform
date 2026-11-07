Round 1 P1: **resolved in source**—both probes check `303 → /`, verify the session, follow the landing GET, and appear in `claimSessionEnd`.

Reviewed `origin/main...440f6d18994817bf2c7f86bccdfcc1a85b3517eb`.

- **P1:** None.
- **P2:** None.
- **P3:** None.

No remaining stale sign-in Location expectations found. Account destinations in the existing tests are reached through the updated landing helpers. The redirect paths, landing lock, concurrent manifest reads, and form changes revealed no additional findings.

Targeted console tests could not start: the read-only sandbox prevented Go from creating its build directory. `git diff --check` passed. No files were changed.

**Census: APPROVED, carried forward from round 1.** `internal/domains` is unchanged since the approved review at `71c3c5532a2a6c7653e95b64712ff1b1d364990c`; the brief requires no new census verdict.

**READY**