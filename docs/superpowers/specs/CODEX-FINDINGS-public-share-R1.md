Reviewed the requested design at `f1b2cb8` against code at `e210550b1`. The checkout’s later commits do not change that design or implementation. No files edited, agents spawned, or tests run.

The core serving approach is viable: the hub does not require `ClaimHomeLink` or the home edge’s pinned pipeline. `Loop` applies `Mark`, including the upgrade shim, so a plain `ReverseProxy` can carry WebSockets. Direct use of `Serve` requires explicitly wrapping the handler with `Mark`. The person-only mint’s interpretation of the credential rule is also correct.

**P1 findings**

1. **§4.1, §4.3 — The proposed lock does not enforce share limits on every supported deployment.**

   **Evidence:** `internal/console/plancaps.go:247–251` makes `planLock` a no-op when `PlanCatalog` is nil. Publication currently takes that conditional lock and a lock scoped to the requested app name (`internal/console/apilinks.go:230–232`).

   **Failure scenario:** With plans disabled, concurrent mints can each count fewer than three live shares and then insert separate links. Likewise, concurrent publications of different names can both pass a new “no existing publication” check if it relies on those existing locks.

   **Fix:** Require an unconditional account lock across live-share count and mint, and across the share’s publication check and insertion. Count live **link rows**, including links that never publish. State the lock ordering explicitly and test concurrent requests with plans disabled.

   **Fault family:** Atomic enforcement of account and link cardinality limits.

2. **§4.4, §6.5, §6.6 — `LinkSeen` cannot reliably implement the promised disconnect grace.**

   **Evidence:** `internal/edge/tunnel.go:339–355` writes connection state only at connect and disconnect. Failed writes are logged without retry (`:383–385`). `internal/registry/links.go:294–301` resets `connected` on hub startup **without updating `seen_at`**.

   **Failure scenario:** A share connected for an hour experiences a hub restart. Before it reconnects, the sweep reads `connected=false` with an hour-old timestamp and permanently revokes it, although it has been down for seconds. Conversely, a failed disconnect write can leave `connected=true` indefinitely, preventing grace-based cleanup.

   **Fix:** Define a reliable liveness mechanism and its failure semantics. A console-side “first observed disconnected” timestamp prevents the premature-revocation case, but does not repair stale `connected=true`; that requires fresh liveness evidence or an explicitly weaker guarantee. Do not describe the existing event record as sufficient.

   **Fault family:** Liveness evidence used to authorize termination.

3. **§4.2 step 6, §4.4, §6.5 — Reusing self-unlink does not guarantee revocation during a registry outage.**

   **Evidence:** For a live credential, `linkRoute` synchronizes the registry **before** invoking the handler and returns 503 if that fails (`internal/console/apilinks.go:71–80`). Thus `unlink`’s initial console revocation at `:542–548` is never reached. Even when owner/operator/sweep paths reach `unlink`, registry failure explicitly leaves revocation pending (`:524–548`); the hub closes the channel only after receiving changed authentication state (`internal/edge/tunnel.go:558–613`).

   **Failure scenario:** The registry becomes unreachable and the member presses Ctrl-C. `DELETE /api/link` returns 503 without revoking the credential. The process exits, but its token remains usable until a later termination mechanism succeeds. For an operator stop against a still-connected client, serving can continue throughout the outage, exceeding the stated bound.

   **Fix:** Let authenticated self-unlink record revocation before attempting registry synchronization. Specify handling for 202, 503 and transport failures, and distinguish local shutdown, recorded revocation and confirmed hub cutoff. Make the timing table conditional on registry availability; a hard cutoff during an outage requires an enforcement mechanism beyond the current reuse.

   **Fault family:** Durable revocation and truthful termination guarantees.

**P2 findings**

4. **§6.1 — “No share orders a certificate of its own” is false.**

   **Evidence:** A missing or expired wildcard returns nil from `internal/edge/wildcard.go:354–373`; the wrapper then calls the per-host certificate path (`:1128–1131`). `internal/edge/certwarm.go:816–817` excludes apps-domain names from proactive warming, not handshake-triggered issuance.

   **Failure scenario:** Visitors reach new share names before the account wildcard is available, or while it is expired. Those handshakes can initiate per-host ACME orders.

   **Fix:** Correct the ACME-budget claim and document existing fallback behavior. If wildcard-only issuance is mandatory, specify an enforcing gate and revise the “no edge changes” constraint accordingly.

   **Fault family:** Certificate issuance and resource-budget guarantees.

5. **§3 anti-goal 5, §4.4 — Unlink performs object-store requests.**

   **Evidence:** `dropLinkedApp` invokes object cleanup before deleting the app row (`internal/console/apilinks.go:575–585`). That cleanup calls `Releases.List` even for an empty prefix (`:420–426`).

   **Failure scenario:** Every published share’s cleanup can issue a bucket LIST. A bucket failure can also leave its app row pending after the channel is revoked.

   **Fix:** Specify a share-specific cleanup path that skips bucket access, supported by the invariant that shares cannot create bucket objects. Alternatively, explicitly revise and budget the anti-goal. Add a store-call-counting witness.

   **Fault family:** Storage-free share lifecycle.

6. **§4.1, §4.3 — Rotation discards the share credential’s expiry.**

   **Evidence:** `RotateLinkToken` inserts its replacement with `expires_at = 0` (`internal/console/links_store.go:310–312`). Link-token authentication accepts zero as non-expiring (`internal/console/svcprincipal.go:170–172`).

   **Failure scenario:** Rotating a share token removes its independent expiry, leaving termination entirely dependent on the sweep.

   **Fix:** Preserve the share’s original absolute expiry during rotation and refuse rotation after it. Test that rotation never extends or removes the deadline.

   **Fault family:** Credential lifetime preservation.

7. **§4.2 step 6 — `Loop` does not notify the CLI that a channel was revoked.**

   **Evidence:** Dial failures are logged and retried indefinitely (`internal/tunnelclient/tunnelclient.go:123–132`). Connection loss produces only `StateReconnecting` (`:142–143`); registration rejection is returned as an ordinary error (`:324–326`).

   **Failure scenario:** Owner unlink or operator stop closes the tunnel, but the proposed CLI continues reconnecting instead of detecting revocation and exiting.

   **Fix:** Specify a bounded console-status check on disconnection, or add a structured terminal-authentication signal to the client API. Distinguish revocation from temporary registration failure while initial synchronization catches up.

   **Fault family:** CLI lifecycle observability.

8. **§4.1 — The mint door needs the intent-level security pin as well as `closedDoors`.**

   **Evidence:** `internal/console/svcroutes_test.go:42–47` explicitly distinguishes `closedDoors` bookkeeping from the `mintDoors` invariant. The latter drives the independent no-role assertion at `:688–703`.

   **Failure scenario:** Adding only the specified `closedDoors` entry leaves the new credential mint outside the established mint-family guard; a later registration-and-list edit can reopen it without that guard objecting.

   **Fix:** Require the new share mint in both inventories and their refusal witnesses. This does not require a new exception to the person-mint rule.

   **Fault family:** Structural protection of credential-mint authority.

**P3 findings:** None.

**NOT READY**