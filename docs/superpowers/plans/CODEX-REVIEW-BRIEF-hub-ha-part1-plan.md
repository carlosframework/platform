# Astra review brief: hub HA Part 1 implementation plan (the one plan review)

Review `docs/superpowers/plans/2026-11-27-hub-ha-part1.md` against the approved spec `docs/superpowers/specs/2026-11-25-hub-ha-design.md` (rev 3.2, §3 and §6) and the code at the commit named in the prompt. The spec is approved; do not re-argue it. The plan records three deviations (D1-D3); judge whether each keeps the spec's guarantees.

Find what would make a task fail, ship a defect, or break the build:
1. Wrong or missing interfaces: signatures, call sites, line numbers that do not match the code; a task that needs a type another task does not produce.
2. Tests that would not prove the behaviour (wrong helper, wrong assertion, a race), or a spec requirement with no test.
3. D2: the retrying RoundTripper beneath backhaulHolderTransport. Is a retry ever possible after bytes were written or a connection obtained? Does the no-op body Close leak or break today's early-answer and replay paths (watchBody, closeAfterEarlyAnswer, finishEarlyAnswer, wholeBody)? Does merging an httptrace onto the context keep backhaulAttempt's connected/connectFailed flags right?
4. D3 and Task 6: the systemd transition on first apply, on a fresh bootstrap, and on applying an older release; Wants/After ordering; arm() starting sockets; the hardening of carlos-edge.service; RestrictAddressFamilies; the rootrunner tests.
5. Task 3: CloseIngress on a hub without Shutdown: HTTP/2 connections (no GOAWAY), the join, the host-side 3-minute self-exit, §25's connDrain users.
6. Task 2: every reader of edges-file host entries and NameClaim that the new fields could change; census/reader-table tests.
7. Anything that breaks region HA's grouproll or boundary tests.

Output: findings with P1 (task would fail or ship a defect), P2 (fix before build), P3 (minor), the plan task, file:line proof, and a concrete fix. End with READY, READY AFTER FIXES, or NOT READY.
