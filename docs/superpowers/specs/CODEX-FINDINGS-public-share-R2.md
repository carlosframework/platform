R1 dispositions:

- **R1-1 — resolved:** conditional inserts enforce live-link and simultaneous-publication cardinality without `planLock`.
- **R1-2 — partly resolved, remains P1:** heartbeat evidence replaces unreliable sightings, but registry failure still prevents recording that evidence.
- **R1-3 — partly resolved, now P2:** self-unlink can durably revoke before synchronization; termination guarantees still omit failure cases.
- **R1-4 — resolved:** wildcard absence and per-host issuance are acknowledged. The new name-budget issue is below.
- **R1-5 — partly resolved, remains P2:** cleanup requests are acknowledged, but the replacement request budget undercounts publication.
- **R1-6 — resolved:** share-token rotation is explicitly refused.
- **R1-7 — resolved:** console-status checks provide the missing terminal signal.
- **R1-8 — resolved:** both `closedDoors` and `mintDoors` are required.

Reviewed the requested revision at `3b98b6a045743776de88eedbc33da3b1f6440998` against implementation at `e210550b1`. The checkout’s later commits leave the reviewed document and cited implementation unchanged. No edits, subagents or tests.

The central serving approach remains viable. The hub checks link ownership and channel credentials, without requiring `ClaimHomeLink` or a CARLOS home edge. `linkProxy` supplies the publication header (`internal/edge/linkforward.go:34–44`). `Loop` applies `Mark`, whose upgrade shim supports `ReverseProxy` (`internal/tunnelclient/tunnelclient.go:137,364–375`). Direct `Serve` requires the explicit `Mark` wrapper. The person-only mint interpretation also matches the existing security inventories.

**P1 findings**

1. **§4.2 step 6, §4.3, §4.4 — Healthy heartbeats disappear during a registry outage.**

   **Fault family:** R1-2 — liveness evidence used to authorize termination.

   **Evidence:** The spec records the heartbeat in `GET /api/link`, but exempts only self-unlink from pre-sync (design lines 243–250 and 287–294). [`internal/console/apilinks.go:71`](/Users/paulcampbell/github.com/carlosframework/platform-share/internal/console/apilinks.go:71) returns 503 before invoking the handler when registry synchronization fails.

   **Failure scenario:** The CLI remains connected to the hub and sends a heartbeat every minute to a healthy console. The console cannot write the registry for five minutes. None of those heartbeats reaches its recording handler; the sweep permanently revokes a healthy share as disconnected. Replacing sightings has not removed the false-termination case.

   **Concrete fix:** Record authenticated share heartbeats independently of registry availability. Perform authentication and the conditional update of a still-live share locally, without requiring successful registry synchronization. Witness a registry outage longer than the grace while heartbeats continue, followed by actual heartbeat loss.

2. **§4.3, §6.1–6.3 — One simultaneous publication does not enforce one authorized name or the person’s name-create budget.**

   **Fault family:** Share credential’s publication authority and create-budget confinement.

   **Evidence:** The proposed insert checks only existing `apps` rows, and unpublish remains open (design lines 269–285). Unpublish deletes that row (`internal/console/apilinks.go:384–405`). Subsequent publication uses `allowAppCreate(p)` at [`apilinks.go:252`](/Users/paulcampbell/github.com/carlosframework/platform-share/internal/console/apilinks.go:252), which keys a link on its link ID and uses `svcCreate` (`internal/console/svcprincipal.go:704–726`). That budget is 100/day, versus the person’s 10/day (`internal/console/authcli.go:121,146`).

   **Failure scenario:** A person spends one create on a share, then uses its credential to publish A, unpublish A, publish B, and repeat. Every conditional insert succeeds with at most one publication present. No further person budget is spent. A custom client can serve all those names and trigger per-host certificate orders when the wildcard is unavailable. The CLI’s own header check does not restrict the credential’s authority.

   **Concrete fix:** Bind the share to its normalized mint-time name durably and require that exact name on every publication, including after unpublish. Keep the existing atomic cardinality check. Witness first-publication name substitution and sequential unpublish/republish under another name.

**P2 findings**

3. **§3 goal 3, §4.4, §6.5 — Termination bounds remain stronger than the mechanisms.**

   **Fault family:** R1-3 — durable revocation and truthful termination guarantees.

   **Evidence:** The design retries every non-401 heartbeat failure indefinitely (lines 243–250), yet says only a modified CLI can keep serving during pending registry revocation (lines 431–440). The sweep also resets its grace baseline on console restart (lines 306–311). Existing synchronization runs serially inside a synchronous pass, so its ten-second ticker is not a completion deadline (`internal/console/links_sync.go:140–175`).

   **Failure scenario:** The ordinary CLI loses access to the console while retaining its tunnel, and the console cannot deliver revocation to the registry. It receives no 401 and continues serving. Separately, restarting the console extends cleanup of a dead CLI beyond “five minutes plus one sweep”; slow synchronization can delay later sweep work.

   **Concrete fix:** Qualify serving-stop guarantees on receiving the heartbeat response or hub cutoff, and state the accepted partition case explicitly. Include restart grace and pass duration in timing claims; distinguish registry acknowledgement from the subsequent hub reload. If hard local bounds are intended, specify local expiry and heartbeat-failure enforcement instead.

4. **§6.7 — The stated request budget omits existing publication work and reconnect traffic.**

   **Fault family:** R1-5 — lifecycle storage-request accounting; related heartbeat request accounting.

   **Evidence:** Beyond `appInstanceCount`:
   - `validateClaimAppName` calls `claimNamePrefixes`, which performs another LIST, plus the legacy-prefix LIST for the ops account (`internal/console/server.go:5361–5370,5465`).
   - With effective plan limits, `runningThings` lists each counted app’s records (`internal/console/plancaps.go:78–85,110–118`).
   - Apex collision checking reads sibling apps’ records (`internal/console/apex.go:151–166`).
   - `Loop` reports `StateReconnecting` before **every dial attempt**, not only connection-state transitions (`internal/tunnelclient/tunnelclient.go:114–123`). The proposed immediate heartbeat therefore runs repeatedly during failed redials, not merely once per minute.

   **Failure scenario:** Even an empty ordinary account needs at least two publication LISTs. Populated accounts need additional reads. A disconnected CLI generates repeated registry-sync attempts through heartbeat requests. The proposed whole-life budget witness cannot pass the stated budget.

   **Concrete fix:** Budget the full existing call graph, including account-size dependence and retries. Coalesce or rate-limit reconnect-triggered heartbeats, and count both steady-state and reconnect traffic in the witness.

5. **§4.2 step 7 — Successful self-unlink returns 204, not 200.**

   **Fault family:** CLI/API response-contract compatibility.

   **Evidence:** The design specifies 200 at line 257; [`internal/console/apilinks.go:521`](/Users/paulcampbell/github.com/carlosframework/platform-share/internal/console/apilinks.go:521) returns `http.StatusNoContent`.

   **Failure scenario:** A CLI implementing the listed response cases has no success case for the existing door’s normal response.

   **Concrete fix:** Specify and test 204 as successful registry acknowledgement, retaining 202 for pending synchronization.

**P3 findings:** None.

**Stopping rule 2 applies:** R1-2 has produced a second-round finding against the same liveness invariant. Before another fix, Paul must choose the prescribed direction: refuse unsupported cases up front, cut heartbeat-based termination, or enforce the invariant in one place with a guard test/simulation. I recommend the third: authenticated heartbeat recording independent of registry delivery, with an outage witness. No branch discussion was posted because this brief requests review output only.

**NOT READY**