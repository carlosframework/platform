## Round 1 findings

Reviewed `706a13f59..e37177156c458149b8425046041150dc84ef47a0`.

### P1

None found.

### P2

**1. An in-flight refresh can erase a reload’s request to recheck.**

- **Evidence** — `internal/edge/edge.go:1057–1060`, `internal/edge/static_refresh.go:110–114,162–176`.
- **Failure scenario** — A refresh reads v2 and starts downloading. A deploy promotes v3 and triggers a reload. `recheckNow` clears `checkedAt`, but the v2 refresh completes and overwrites it with its start time. Without a change watch, subsequent visitors can receive v2 for nearly another minute. Previously, the rebuilt handler would have resolved v3.
- **Fix** — Record a reload generation when starting each refresh. If it changes before completion, leave the next check due. Add a test promoting v3 while v2 is blocked, then reloading and releasing v2.
- **Invariant** — A reload must preserve a newer request for freshness.

**2. `PollIfOlder` can duplicate an agent’s in-flight index read.**

- **Evidence** — `internal/release/changewatch.go:76–95,125–133`, `internal/edge/static_refresh.go:345–349`.
- **Failure scenario** — The last good observation is four seconds old. The agent already has a poll running. The follower sees the old timestamp, waits for `pollSem`, then performs another GET immediately after the agent succeeds. A failure of that redundant GET also marks the shared watch unusable.
- **Fix** — Recheck freshness after acquiring the poll semaphore, before issuing the GET. Preserve unconditional `Poll` semantics. Test concurrent callers using the existing `blockingCond` seam at `internal/release/changewatch_test.go:452–475`.
- **Invariant** — A successful shared poll satisfies overlapping freshness requests without another index read.

**3. A failed release delays a subsequent healthy promotion.**

- **Evidence** — `internal/edge/static_refresh.go:167–176,305–318`.
- **Failure scenario** — A handler serving v1 repeatedly fails to stage v2 and reaches the 60-second retry interval. The operator promotes a working v3. The follower sees the new generation but skips it until v2’s retry interval expires. Ordinary requests also honor that interval.
- **Fix** — Remember the generation attempted on failure. Allow one immediate attempt when a newer generation appears, retaining backoff for repeated failures against the same generation. Test a corrective promotion during maximum backoff.
- **Invariant** — A fresh promotion must be able to recover a site within seconds.

**4. Failure logging holds the handler lock across I/O.**

- **Evidence** — `internal/edge/static_refresh.go:165–180`.
- **Failure scenario** — A blocked log writer during a failed refresh prevents requests from acquiring `mu`, even when a verified tree is available. It also delays closing `rf.done`. The patience timer cannot bound a request waiting to reacquire the mutex.
- **Fix** — Capture the version and error, publish the refresh outcome, close `done` and unlock before logging.
- **Invariant** — Cached responses must remain available independently of refresh I/O.

**5. A handler that has never served bypasses retry backoff.**

- **Evidence** — `internal/edge/static_refresh.go:81–90,167–172,312–316`; `internal/edge/static_refresh_test.go:171–201`.
- **Failure scenario** — With a missing pointer or unavailable bucket, each successive request to an unresolved site starts another refresh immediately. The calculated retry interval is ignored. The retry test starts from an already-serving site and calls `refreshLocked` directly, so it cannot detect this behavior.
- **Fix** — Retain the last failure and return it during the retry window when there is no verified tree. Preserve the explicit zero-recheck behavior and allow a newer generation to trigger recovery. Exercise the request path with a counting store.
- **Invariant** — Retry backoff must bound repeated store failures regardless of whether a site has served before.

### P3

**1. The follower startup test does not exercise startup wiring.**

`internal/edge/static_refresh_test.go:349–357` starts `followStaticMoves` directly. Removing the registration at `internal/edge/edge.go:836` would leave the test green. Exercise the `OnServing` registration through a cancellable test seam, or narrow the test’s claim. The invariant is that production startup actually starts the follower.

**2. The responsiveness test depends on wall-clock scheduling.**

`internal/edge/static_refresh_test.go:140–148` fails after one second of elapsed request time, even if the request spent that time descheduled. Use controlled timing or prove that the request completes while the download gate remains closed, with a generous watchdog. The invariant is that machine load alone cannot fail the test.

## Census verdicts

| Unit or envelope | Verdict | Reason |
|---|---|---|
| `Edge.staticHandlerFor` | **APPROVE** | `edge.go:819–824,1031,1041–1074` preserves the route reads and local bypass. Reuse matches effective account, app and channel. Store and key setup clears reuse. |
| `newStaticHandler` | **APPROVE** | `static.go:188–202` adds a constant duration without changing route inputs. |
| `staticSite.extractRelease` | **APPROVE** | `static.go:379–480` retains the existing cache paths, temporary file, two stat calls, digest, length, SHA-256 and extraction checks. |
| `guardedReader.Read` | **APPROVE** | `static_refresh.go:276–281`, `static.go:446` reads the existing response body within the existing size bound and resets a timer. |
| `staticSite.ensureExtracted` | **APPROVE** | `static.go:366–374` is now a quiet wrapper. Its direct file reads moved to `extractRelease`. |
| `internal/edge` | **APPROVE** | `static_refresh.go:127–129,187–247,286–374` preserves verification before publication. The index schedules work without granting authority. The app remains protected through publication, and responses retain their tree pins. |
| `internal/release` | **APPROVE** | `changewatch.go:76–159` queries the existing fixed index key. No new input selects a path or bypasses validation. |

## Verification and integration

- `git diff --check` and formatting checks passed. Both envelope hashes and every branch census chain seal independently matched.
- Locally tracked amadan `main` is at `99b4211d5`. Both branches append different entries at `internal/provision/testdata/plan14-root-reads-chain.tsv:398`. A three-way merge check confirmed the conflict. Regenerate the census proposal against the updated chain before landing.
- The sandbox blocked targeted race tests and live amadan access. Automatic approval requests failed, so I could neither execute those tests nor record the census decisions on #280. No full suites ran and no files changed.

The first round has no P1. Apply the P2 fixes within the existing review budget and carry the P3s as follow-ups.

**READY AFTER FIXES**