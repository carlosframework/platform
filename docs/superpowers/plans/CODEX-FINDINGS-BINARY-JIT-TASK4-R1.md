Reviewed `4c9ead0b5..a6114a4c2` on `binary-jit-405`.

## P1

**1. A seed retry can bypass the post-start check and termination proof.**

- **Evidence** — `internal/instancectl/server.go:1313,1327–1335,1341–1349`. The retry uses a 30-second detached context. An empty or unchanged invocation ID takes an early return through `stopUnit`, bypassing the final MDWE check, reload accounting and empty-cgroup wait.
- **Failure scenario** — A stale invocation triggers a retry that runs for 31 seconds, within the unit’s permitted 120 seconds (`internal/host/units/carlos-instance-seed@.service:30`). The context expires, the invocation query fails, and the cleanup stop receives the already-expired context. The handler returns 502 while the seed may still be running.
- **Fix** — Give the retry sufficient execution time and route an unreadable or unchanged retry invocation through `refuseSeed(..., true)` with fresh detached cleanup. Add a regression test covering that exit.
- **Fault family** — Every submitted seed must have its effective protection verified or receive bounded termination cleanup before refusal.

## P2

**2. A failed initial invocation lookup can suppress required seed cleanup.**

- **Evidence** — `internal/instancectl/server.go:1303–1306,1393–1398`. `showValue` collapses a failed invocation lookup and an absent invocation into the same empty string.
- **Failure scenario** — A retained seed exists, its invocation query fails, and the MDWE query disagrees. `refuseSeed` receives `stop=false`, leaving the existing invocation untouched.
- **Fix** — Preserve the invocation lookup error and perform detached cleanup when an invocation exists or its absence cannot be established. Test both outcomes.
- **Fault family** — Seed cleanup must distinguish proven absence from unknown state.

**3. Successful seed starts omit the required JIT log line.**

- **Evidence** — `internal/instancectl/server.go:1277,1355–1359` discards the version and returns success without logging the start. `binaryjit_linux_test.go:1809–1811` excludes seed from the logging test. The design requires logging at every start (`docs/superpowers/specs/2026-12-15-binary-jit-design.md:28–36`).
- **Failure scenario** — A repeated JIT seed with an unchanged drop-in can run without any start log identifying its version or JIT grant.
- **Fix** — Retain the resolved version, log the verified seed invocation using `fromVersion` and `jitNote`, and include seed in the logging test.
- **Fault family** — Every binary JIT grant must be observable at start.

**4. The generation retry test does not isolate reload debt.**

- **Evidence** — `binaryjit_linux_test.go:1724–1756` claims the retry changes no file. `gen.go:459–461,488–491,216–219` removes generation files after a failed reload. The retry therefore rewrites the drop-in and independently requires a reload.
- **Failure scenario** — Generation reload-debt handling could regress while this subtest continues passing because the rewritten file forces the reload.
- **Fix** — Separate generation cleanup coverage from the unchanged-file retry test. Exercise outstanding debt with an already matching generation drop-in and loaded view, and assert reload precedes submission.
- **Fault family** — Reload tests must isolate the condition they claim to verify.

## P3

**5. Preserve the seed start diagnostic when the final MDWE check also fails.**

- **Evidence** — `internal/instancectl/server.go:1347–1357`.
- **Failure scenario** — A unit-load failure followed by a default MDWE reading can obscure the original start error.
- **Fix** — Include the original start failure alongside the MDWE refusal when available. Keep the final check and cleanup.
- **Fault family** — Operator diagnostics should preserve the initiating failure.

## Other checks

- Stopping an ordinary non-JIT run after a failed post-start show is intentional fail-closed behaviour under the brief. The stronger cmd/tty cleanup is appropriate for the same reason.
- Generation abandonment correctly distinguishes proven and unproven termination. Standing units retain their drop-ins.
- Owner registrations cover the new checks and cleanup. The guard is unchanged.
- Omitting `from <version>` when no version was accepted is reasonable.
- The fixture changes preserve the original assertions. The skipped socket-path test concerns unchanged code.

`git diff --check` and formatting checks passed. I could not independently execute the focused Go tests because the filesystem was read-only and the escalation request failed. `GOCACHE` remained unset. No files were edited.

**NOT READY**