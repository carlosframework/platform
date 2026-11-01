**3 P1 findings. Round 1 of at most 3; reviewed commit `a3e2b8e45b85e05cdfbdde8664f326dea7974dbf`.**

1. **P1 — Task 3: a watched burst verdict disables existing hard/probe enforcement.**

   [Plan lines 109–113](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:109) require `burstDecide` to occupy the single verdict slot before `guardDecide`, even when burst enforcement is suppressed for fleet traffic. But [guard.go:126](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/internal/edge/guard.go:126) skips every subsequent decision once that slot is occupied.

   Concrete failure: in dev block mode, a cooling client requests `/.env` through a fleet forward route. Burst records a watch because `fleet=true`; the existing hard rule then cannot block. Entering cool-down has granted access that the same client previously lacked. Static rewrite checks also depend on that slot remaining undecided ([static.go:661](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/internal/edge/static.go:661)).

   **Fix:** resolve enforcement precedence before committing the single verdict. A nonblocking burst match must not suppress an applicable hard/probe block; retain resolved-file hard checks. Add tests for cooling fleet requests to hard paths and for hard-block/burst-watch combinations.

   **Invariant:** a burst watch or fleet exemption must not weaken another protection tier.

2. **P1 — Task 5: record-only never reaches apps served solely through the far asset handler.**

   [Plan lines 175–176](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:175) reuse the telemetry pass’s app map. That pass enumerates only local registry routes ([telemetry_pass.go:90–114](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/internal/host/telemetry_pass.go:90)). However, `serveAssetFar` serves apps without a local route, constructs a synthetic route, and runs its own guard ([assetcatch.go:989](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/internal/edge/assetcatch.go:989), [assetcatch.go:1063–1105](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/internal/edge/assetcatch.go:1063)).

   An owner can enable record-only on the home edge while another edge continues blocking, for example, `/assets/debug.php` under a declared asset prefix. Reading the map from `newGuardState(rt)` cannot help when that app never enters the map.

   **Fix:** include remote asset owners in settings propagation through the existing refresh machinery, and wire the setting into the far guard. Alternatively, forward protection decisions to the home until the far edge knows the setting. Test two edges with the app registered only at home.

   **Invariant:** spec §5a’s escape switch applies to every edge enforcing protection for the app.

3. **P1 — Task 5: the CLI’s “show current state” operation has no read interface.**

   [Plan line 179](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:179) promises a no-flag read but specifies only `sess.telemetryPut`. That method returns only an error ([apimode.go:4132–4140](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/apimode.go:4132)); the telemetry route is PUT-only ([authcli.go:724](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/internal/console/authcli.go:724)). The analytics read exposes analytics fields, not protection settings ([apianalytics.go:22–46](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/internal/console/apianalytics.go:22)).

   **Fix:** specify an authenticated read endpoint, response shape and CLI client method. Add `main.go` dispatch and CLI documentation to the task’s files; neither is currently listed. Exercise the actual binary for both setting and reading. The documentation gate requires a heading for each dispatched command ([cli_test.go:58–74](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/internal/docsite/cli_test.go:58)).

   **Invariant:** the command alone must complete and verify the operation without infrastructure access.

4. **P2 — Task 5: the API write needs an explicit serial bump.**

   [Plan line 177](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:177) specifies `bumpSerial` for the browser handler, but describes the API change only as accepting `protection.mode`. The existing API bumps serial only when `body.Analytics != nil` ([apierrors.go:189–194](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/internal/console/apierrors.go:189)).

   Following that instruction narrowly makes a protection-only CLI write succeed without promptly updating edges.

   **Fix:** explicitly extend the API’s serial-bump condition, audit fields and response for protection writes. Test protection-only PUTs for both on and off, including their subsequent settings pass.

   **Invariant:** the emergency switch takes effect within seconds through both supported interfaces.

5. **P2 — Task 2: the entry caps do not bound timestamp storage within one counter.**

   [Plan lines 80–90](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:80) cap map entries but allow counters “holding timestamps or a ring per window.” They impose no per-counter limit. Task 3 continues calling `note` for qualifying responses during cool-down ([plan:114](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:114)).

   A timestamp-per-request implementation therefore retains scan-volume-dependent memory despite passing the distinct-key eviction test.

   **Fix:** require a fixed bound per counter, such as the latest 60 timestamps, with explicit behavior during cool-down. Add a repeated-single-key flood test.

   **Invariant:** memory remains bounded independently of request volume, not merely the number of clients.

6. **P2 — Task 4: one slow peer stalls notice delivery to every healthy peer.**

   [Plan line 147](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:147) specifies one queue-draining goroutine using the backhaul transport. Its header timeout is 30 seconds, and it deliberately has no whole-body deadline ([edge.go:3746–3753](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/internal/edge/edge.go:3746), [edge.go:3943–3944](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/internal/edge/edge.go:3943)).

   A stalled peer holds the sole worker while notices for healthy peers accumulate or overflow. Queue bounds alone do not satisfy platform-wide delivery within seconds.

   **Fix:** specify a short notice-specific deadline, response-body handling, and bounded concurrency or scheduling that isolates slow peers. Sign at dispatch and discard expired queued notices. Test a stalled peer alongside a healthy peer.

   **Invariant:** failure of one recipient must not prevent timely delivery to other recipients.

7. **P2 — Tasks 3–4: the trip reference cannot travel through the declared record interface.**

   [Plan line 111](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:111) declares `Trip struct { Response; Until time.Time }`, but `Response` has no reference field ([recorder.go:90–104](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/internal/reqrec/recorder.go:90)). The plan nevertheless passes a trip reference to notices. Minting belongs to the edge, which has the box identity and mesh key ([reqrecords.go:101–103](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/internal/edge/reqrecords.go:101)). Explain finds records by their `ref` field ([apiedgeref.go:86–91](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/internal/console/apiedgeref.go:86)).

   **Fix:** add `Ref` to `Trip`, mint it once at the trip site, and pass that same value to the recorder and notices. Require `tier=burst`, the burst rule ID and `ref` in the trip record; test lookup through Explain.

   **Invariant:** a trip’s advertised reference identifies its own app-scoped record.

No P3 findings. All cited locations were checked at the requested commit. No files changed; no test suites ran.

**NOT READY**