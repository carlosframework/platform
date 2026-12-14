Astra review — Task 10, round 1
Commit: `7750e4834c545980420a6c0ceab04c35d395f728`

Read-only inspection. No builds, tests, or edits performed.

1. **P1 — A source fill waiting for headers can run indefinitely.**

   **Evidence:** `internal/edge/imageserve.go:189` detaches the work from cancellation. `internal/edge/imagesource.go:82` sends that request through `runFlightFill`. In `internal/edge/assetcatch.go:677`, the upstream context also loses its deadline. When the fill deadline fires, `settleLocked` keeps the upstream alive before headers whenever `clientGone` is false (`assetcatch.go:909`). This detached request can never trigger `clientLeft`. The TCP transport has no response-header timeout (`internal/edge/edge.go:4223`).

   **Failure scenario:** An app accepts the source request but sends no headers. After 60 seconds, the source flight closes, but the leader, upstream connection, rate-limit slot and variant-flight entry remain held indefinitely—even after the visitor disconnects. Further variants can accumulate more stuck work.

   **Fix:** Give headless source fills an explicit deadline that cancels upstream regardless of whether headers arrived. Preserve ordinary asset streaming separately. Add a stalled-before-headers regression verifying cancellation and release of both flights and the rate slot.

   **Fault family:** Detached work must have an effective bound and release its resources.

2. **P1 — Source-path guard checks omit the probe-burst refusal.**

   **Evidence:** `internal/edge/imageserve.go:139` checks the source catalogue and calls only `guardDecide` at line 150. The ordinary path first checks `cooling` and calls `burstDecide` (`internal/edge/edge.go:2985`). `/wp-admin` is an anchored, watch-mode catalogue rule (`internal/edgeguard/catalogue.txt:39`).

   **Failure scenario:** An app declares `/wp-admin/` as an asset folder. In the default protection mode, a cooling client’s direct request for `/wp-admin/a.jpg` is refused. `/.carlos/img/w=80/wp-admin/a.jpg` does not match that anchored rule during the outer check; the source check records the watch rule but never applies the cooldown. It can fetch, transform or serve the image.

   **Fix:** Reuse the ordinary guard decision sequence for the source, including cooldown precedence and static-site treatment. Test the default catalogue mode with an active cooldown, both cold and warm. The existing test at `internal/edge/image_local_test.go:840` exercises `guardBlock`, which cannot expose this omission.

   **Fault family:** Resizing must preserve the source’s request-protection gates.

3. **P1 — Tunnel delivery bypasses source-path rate limits and source guard checks.**

   **Evidence:** `internal/edge/imageserve.go:69` leaves tunnel and forward routes to ordinary forwarding. The hub therefore rate-limits the image URL (`internal/edge/edge.go:3244`), rather than its source. At the receiving box, `rateAdmit` exempts tunnel deliveries (`internal/edge/ratelimit.go:130`), including the source fill called at `internal/edge/imagesource.go:75`. Likewise, tunnel deliveries receive no guard state (`internal/edge/edge.go:2945`), so `guardImageSource` returns without checking (`internal/edge/imageserve.go:140`).

   **Failure scenario:** A fleet route has a restrictive `/media/` rate rule. Direct source misses meet it at the hub; resize requests meet the base rule instead, and their source fills meet no rate rule on the receiving box. Distinct cold source queries bypass the configured limit. An anchored source probe such as `/wp-admin/a.jpg` also bypasses a hub configured to block probes: the hub sees the wrapper path, and the receiving box skips protection.

   **Fix:** Ensure source-path protection and rate admission occur at the edge responsible for enforcing them, before source work, without treating admission of the wrapper path as admission of the source. Add tunnel integration cases comparing direct source requests with resize requests under exhausted path limits and anchored guard rules.

   **Fault family:** Transport exemptions must not exempt work the sending edge never admitted.

4. **P1 — Upgrade and held-stream branches forward the reserved image URL to the app.**

   **Evidence:** The new hook is at `internal/edge/edge.go:3127`, after the held-stream dispatch at line 3059 and upgrade proxy dispatch at line 3112. The image handler’s marked-request refusal (`internal/edge/imageserve.go:87`) is therefore unreachable for an actual held stream. `isUpgradeRequest` requires only a `Connection` token (`internal/edge/edge.go:3325`).

   **Failure scenario:** On an armed local route, adding `Connection: Upgrade` to an image request sends the original `/.carlos/img/...` URL to the app, without image parsing or authorisation. On an eligible hibernating route, `carlos_hold=1` with `Accept: text/event-stream` similarly enters `serveHeld`. The app receives the visitor request rather than the allow-listed source fill. The marked-request test at `internal/edge/image_local_test.go:191` uses a non-hibernating fixture and misses this branch.

   **Fix:** Intercept armed local image requests before these dispatches, and prevent hold classification from claiming them. Preserve the specified pinned and tunnel exceptions and existing route gates. Add real upgrade and hibernating held-stream cases proving the image URL never reaches the app.

   **Fault family:** The reserved image namespace must terminate at its handler.

5. **P2 — `errAssetUnstorable` misclassifies both transient failures and permanent refusals.**

   **Evidence:** `internal/edge/assetcatch.go:794` labels every rejected status/header verdict unstorable. A connection failure produces a synthetic 502 through `defaultProxyError` (`internal/edge/edge.go:983`), which follows that same path and becomes 422 in `internal/edge/imagesource.go:88`. Conversely, oversized stored metadata returns `assetcache.ErrTooLarge` (`internal/assetcache/fill.go:509`), but the commit-error path at `internal/edge/assetcatch.go:973` never marks it unstorable.

   **Failure scenarios:** A temporarily unavailable upstream yields `422 source-not-cacheable` although no source response was obtained. A cacheable 200 carrying an end-to-end header large enough to exceed `MaxMeta` repeatedly yields `503 busy`, although that response cannot fit.

   **Fix:** Distinguish upstream/proxy failures from actual response-admission refusals, and classify permanent commit-size failures explicitly. Add request-level cases for a failed dial and oversized metadata.

   **Fault family:** Source outcomes must distinguish retryable acquisition failures from intrinsically unstorable responses.

6. **P2 — Concurrent-request tests can hang during failure cleanup.**

   **Evidence:** `imgTogether` closes its backend gate only after `waitUntil` succeeds (`internal/edge/image_local_test.go:665–675`). The backend waits unconditionally on that gate (`image_local_test.go:679`). Its server cleanup calls `Close` (`internal/edge/asset_local_test.go:119`). The source-sharing test repeats the same arrangement at `image_local_test.go:734`.

   **Failure scenario:** A flight regression prevents the expected waiter count from forming. `waitUntil` fails the test, leaving the gate closed to progress; server cleanup waits indefinitely for the blocked handlers. CI hangs instead of reporting the regression.

   **Fix:** Register an idempotent gate release before starting requests, release it on every failure path, and join the request goroutines before fixture cleanup.

   **Fault family:** Concurrency tests must terminate and clean up when their assertions fail.

NOT READY