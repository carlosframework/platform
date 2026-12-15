# Hub HA: fleet traffic through hub restarts and hub loss (#1388, #908)

Design, 2026-11-25, **rev 3.2, APPROVED** by Paul on 2026-11-25 (all five §6 recommendations, relayed by agent manager 8a3d302 and by Tito). Asked for by agent manager 8a3d302 with Paul's go, relayed through Tito. Branch `design-hub-ha`, cut from `origin/main` at bac71e00. Nothing here is built. Review budget: at most three Astra rounds (AGENTS.md stopping rules); a P1 in round three means cut scope and go to Paul.

- **Rev 1** (dfd46a8e) was reviewed by Astra round 1 (`CODEX-FINDINGS-hub-ha-R1.md`): NOT READY, 6 P1 and 5 P2. **Rev 2** answers all eleven; §7 maps each one. The largest change is §2: on a W6-armed hub the listeners close at the **start** of W6's 30 s connection wait, so today's gap through other edges is about a minute on dev, not seconds. Part 1 gains S0 (a hub keeps accepting through its drain) and moves S3's hold inside connection acquisition. Part 2 drops the hub-to-hub forward for per-channel claims and the §25 handover answer, signs the hub view, and gives every hub's fleet credentials a lease.
- **Rev 3** answers Astra round 2 (`CODEX-FINDINGS-hub-ha-R2.md`, 36f9a498): NOT READY, 2 P1 and 4 P2; R1-3, R1-5, R1-7 to R1-11 closed. Revocation and stale-hub reachability drew findings in both rounds, so under stopping rule 2 rev 3 **narrows** instead of adding mechanism: the lease is cut, and a revocation stays pending until every hub in the signed hub set acknowledges it (§4.4); Part 2 serves only fleets whose boxes are all at the floor, and the hub handover and client forward are cut (§4.5). S3's dialer no longer switches destination (§3.5), and S0's drain cuts only requests admitted before it (§3.2). §7 maps each finding.
- **Rev 3.1** applies Astra round 3, the last allowed (`CODEX-FINDINGS-hub-ha-R3.md`, e81d2798): NOT READY on one P1 and one P2; everything else closed. The P2 is fixed (§3.5). The P1 is in the stale-reachability family for the third time, so it goes to Paul (§6 Q5) with Astra's recommended narrowing of H-3 already written in (§4.11). No fourth round.

Line citations are to `origin/main` at bac71e00.

The spec has two parts:
- **Part 1 (short term, small):** a planned restart of the hub's edge drops no fleet request. It keeps one hub per region.
- **Part 2 (the real fix):** two or more hubs per region, so losing a hub, planned or not, leaves fleet apps serving.

## 1. The problem

Every fleet box dials one reverse tunnel, to the region's hub: the console's box, whose edge has `CARLOS_TUNNEL_HOST` set and `CARLOS_FLEET` unset (`internal/edge/fleetforward.go:17-19`). Only the hub serves forward rows and replica-set rows (`fleetforward.go:72-73,89-90`), and only the hub publishes those names in its edges file (`internal/host/edgesfile.go:682-685`). Every other edge sends a fleet request to the hub by backhaul (`internal/edge/edge.go:4596`), dialling the hub's address directly on 443.

So the hub's edge process is a single point of failure for every fleet app in the deployment. On Tito's v0.43.2 roll (2026-11-25 02:15Z) the IE hub's edge restart took billing.tito.io out for 15 s through every edge, UK included, while both copies (box-a, box-c) stayed healthy (#1388). Classic and Pro move to Tito's production fleet next. #908 asks for the same redundancy for the console, the home box's own apps and fleet entry.

## 2. Today's gap, measured

### 2.1 The dev hub (sophie), six restarts on 2026-11-24

Read-only journal of `carlos-edge` on sophie (i-05498eada6f0afd23). Sophie has W6 armed for two target groups and `CARLOS_GROUP_ADMISSION=1`. Every drain report said `1 cut` or `2 cut`, which means W6's 30 s connection wait (`internal/host/ingressdrain.go:51`) ran to its bound. W6 closes the listeners at the **start** of that wait and logs "drain done" at its end (`ingressdrain.go:399`), so the listeners closed about 30 s before the logged time.

| Restart | Drain began | Listeners closed (≈ done − 30 s) | Drain done | New edge started | Tunnel back | Tenant admission open |
|---|---|---|---|---|---|---|
| 10:32 | 10:31:39.05 | ≈10:32:12 | 10:32:42.18 | 10:32:43.04 | 10:32:44.25 | 10:33:13.74 |
| 10:48 | 10:47:02.84 | ≈10:47:38 | 10:48:08.01 | 10:48:08.03 | 10:48:09.22 | 10:48:38.66 |
| 12:31 | 12:30:20.32 | ≈12:30:56 | 12:31:25.51 | 12:31:26.58 | 12:31:27.71 | 12:31:57.32 |
| 12:46 | 12:45:44.44 | ≈12:46:20 | 12:46:49.65 | 12:46:51.00 | 12:46:52.21 | 12:47:21.73 |
| 13:01 | 13:00:56.15 | ≈13:01:29 | 13:01:59.30 | 13:01:59.32 | 13:02:00.51 | 13:02:30.05 |
| 18:51 | 18:50:20.33 | ≈18:50:56 | 18:51:25.52 | 18:51:27.33 | 18:51:28.46 | 18:51:57.99 |

Admission waited on `Reconciled, RolePublished, TerminationStarted, hosting, activator` every time.

Reading it, for a fleet request that enters through another edge:
1. **About 31 to 33 s refused.** From the listener close to the new process binding, every hop is refused, and the sender answers 502 (§2.3). Tenant units stop and the agent shuts down inside this window too; on dev that took about 1 s (drain done to new start), but its budgets are 18 s per tenant unit (`internal/host/units/carlos-instance@.service:14`) and 90 s for the agent's duties and activator (`internal/host/agent.go:1469`).
2. **Tunnels come back fast:** about 1.1 s after start. The box's backoff starts at 250 ms (`internal/tunnelclient/tunnelclient.go:42-43`) and the hub loads fleet credentials before it listens (`edge.go:1060,1541`).
3. **Then about 30 s more.** Until admission opens, sophie's edges file says `booting, admitted=false` (`internal/host/group_admission.go:150`). Every home claim needs `HomeEligible()` (`internal/edge/homemap.go:1070`, `internal/edgesfile/admission.go:19-27`), so senders treat the fleet names as having no eligible server. Locally, forward and replica-set rows are not exempt from tenant admission (`internal/host/group_admission.go:100` exempts only platform and unit-backed rows), so the hub itself answers 503 `Retry-After: 10` (`internal/edge/group_admission.go:10-24`). A fleet row needs neither the activator, a lease nor a reconcile.

So a dev hub restart costs fleet traffic about **a minute** through other edges. This is read from the code and the journal; no fleet probe ran during these restarts. The witness (§3.9) counts it at a client before and after.

### 2.2 Tito's hub (no NLB, no W6, no tenant admission)

Tito's 15 s is not visible from here. Reconstructed from code, to be confirmed by Tito's witness:
- **SIGTERM closes the listeners at once,** then waits up to 10 s for in-flight requests (`edge.go:5236-5248`). A tunnel is a hijacked connection, so `Shutdown` neither waits for it nor closes it; it dies at process exit. Any long response through the hub (a proxied SSE stream, a slow download) makes the wait the full 10 s.
- **Agent shutdown and restart:** about 1 s typical (`carlos-edge.service`, `Restart=always`, `RestartSec=1`).
- **Tunnels:** about 1 s.
- **Replica copies:** a fresh process has no probe history. A copy is live after two passing probes one second apart (`internal/edge/replicaprober.go:18-21`). Until then a replica-set row answers 503 `Retry-After: 2` (`internal/edge/replicaproxy.go:57-60`). The fallback to the previous forward row's box needs a previous map entry, which a new process does not have.

About 10 + 1 + 1 + 2 = 14 s, which matches the 15 s Tito saw.

### 2.3 What each client gets during the gap

| Where the request entered | Answer today |
|---|---|
| Another edge (another region, a region HA member, a fixed box) | **502 with no `Retry-After`** while the hub refuses (`internal/edge/backhaul_holder.go:298-316`; the alternative lookup finds no second claimant for a fleet name). While the hub's file says booting, no eligible server. Then whatever the hub answers. |
| The hub's own listener (DNS straight to the hub's address) | connection refused |
| The hub, after start, no tunnel yet | 503 `Retry-After: 2`, "fleet unreachable: no connected box" (`edge.go:4337-4340`) |
| The hub, after start, copies not yet risen | 503 `Retry-After: 2`, "no healthy copy is available" |
| The hub, admission closed | 503 `Retry-After: 10` |

Nothing on the hub waits for a tunnel to come back, and nothing on a sending edge waits for the hub. W6 withdraws the hub from the NLB, but hops from other edges dial the hub's own address and never read its health answer.

## 3. Part 1: a hub restart that drops no fleet request

### 3.1 The critical path, and the guarantee

For a planned restart of the hub's edge (a roll, `carlos system apply` or `rollback`, a host.env change, `systemctl restart`), the time during which a new fleet request cannot be served is:

> **T = (listener closed → new process accepting) + (accepting → the request's tunnel back and its copy live)**

Part 1 makes the first term as short as the process restart itself (S0, S4), makes the second about 1 to 2 s and waits through it (S2), keeps fleet names eligible while the new process boots (S1), and makes senders wait through T instead of failing (S3).

**Guarantee.** A fleet request gets no error, and waits about T, when all of these hold:
- the fleet box serving it stays connected before and after the restart, and its copy was healthy before;
- it entered through another edge, through the NLB with W6 armed on the hub, or (with S4) through the hub's own listener;
- T is under the **hold budget: 20 s at the sender plus 10 s at the hub, inside the hop's 30 s response-header timeout** (`edge.go:4580-4581`). On dev T is expected to be 2 to 4 s; on Tito about 12 s without S4 (the 10 s in-flight wait at SIGTERM, §2.2) and 2 to 4 s with it;
- it is not already in flight through a tunnel when the old process exits. That keeps today's rule: the 10 s drain, then cut and never retried.

Outside the budget, the answer is a retryable 503, never a bare 502. An unplanned hub death is not covered; it is Part 2's job.

### 3.2 S0: a hub keeps accepting through its W6 drain

W6 step 3 (`CloseIngress`, `internal/edge/ingressdrain.go:147`) closes the public listeners and then waits up to 30 s. On a hub that refuses every hop for the whole wait (§2.1). On a box where `TunnelsArmed` holds, step 3 changes:
- it does **not** close the listeners; they close at SIGTERM, as on a box without W6;
- it still sends `Connection: close` on every response, closes idle keep-alives and edge-held SSE streams at an event boundary (`closeAllHeld`), and waits up to 30 s for in-flight requests;
- **the drain cohort** (R2-new-2): at the bound, `cut()` (`internal/edge/hadrainconns.go:190`, called at `ingressdrain.go:190`) cuts only requests admitted **before** step 3 began. A request admitted after that, fleet or not, is left to SIGTERM's own drain, so a short request arriving just before the bound is not cut at once. The tracker records each request's admission time against the step-3 boundary; on a box where S0 does not apply, nothing is admitted after the boundary, so behaviour is unchanged;
- the 3-minute self-exit after step 3 stays.

After step 2 the NLB sends no new flows, so what still arrives is hops from other edges and direct clients, which the hub can serve: fleet traffic does not depend on the tenant units that stop next. Requests for the hub's own tenants (the console, home-box apps) that arrive during the tenant stop get today's answer for a stopping host; those hosts are single-box and down for the restart anyway. W6's guarantee for NLB flows is unchanged, and a late NLB flow is now served rather than refused.

### 3.3 S1: fleet rows ignore tenant admission, locally and in the edges file

Two halves, both needed (R1-1):
- **Local.** `fixedAdmission.exempt` (`internal/host/group_admission.go:100`) returns true for a row the fleet arm serves on a hub: a forward row or a replica-set row (`FleetBoxes != ""`) that `FleetServeEligible` accepts. Group members never take it (`a.group` stays authoritative).
- **Published.** The edges file gains a box-level field, `fleet_serving: true`, written by a hub whose fleet state is loaded (§4.4: for the console's box, from its first Reload). A fleet claim's eligibility is `fleet_serving && addr != ""`, **not** `HomeEligible()`. `HomeEligible` stays the rule for every other claim, so ordinary tenants keep their admission. The booting write that admission already makes (`RolePublished`) carries `fleet_serving`, so a restarting hub's fleet names stay eligible throughout.
- **Alternatives** (R2, R1-1 remainder). `backhaulAlternative` validates a candidate with `boxInRegionSnapshot`, which needs `HomeEligible()`, a fresh region HA headroom generation, the same data bucket and placement (`internal/edge/holderview.go:85-100`). Those are tenant-holder checks; a booting hub, or a hub in a flat region with no headroom record, fails them. For a fleet claim the candidate check is the fleet rule instead: same name authority (owner, class, target), `fleet_serving`, an address, and the same region as the claim. The owner and address checks stay; the holder checks do not apply.

Why it is safe: tenant admission protects lease acquisition, local wakes and placement on a box that has not finished its first reconcile. A fleet row has none of these. Its readiness inputs are the routing map and fleet credentials, loaded before the listeners bind (`edge.go:4947,5314-5341`), and the tunnel, which S2 waits for.

Test: the real path from the hub's edges-file writer through a sender's home map to a request, during startup, with admission closed.

### 3.4 S2: the hub waits for a tunnel and a copy instead of refusing

A **warm-up window** starts when the edge starts serving and lasts 60 s. In it, a request the fleet arm would answer "no connected box" or "no healthy copy" is **held**, at the front of the fleet arm, before any body preparation (R1-10: `replicaReplayableBody`, `replicaproxy.go:96`, reads known-length bodies up to 64 KiB, so the wait must come first):
- it waits for the fleet's channel to register (forward row) or a copy to rise (replica-set row), or the bound;
- the hub reads none of its body while it waits;
- then it is served by a fresh selection: a new prober snapshot, then body preparation as today. At the bound it gets today's 503 `Retry-After: 2`.

A copy whose channel registered inside the window rises on its **first** passing probe instead of two. A fresh channel and a passing probe both prove the copy answers now; the second probe guards against flapping, and a new process has no history of it. Outside the window the rise stays at two.

| Bound | Value | When exceeded |
|---|---|---|
| Hold per request | 10 s, or the hop's remaining header time less 2 s if shorter | today's 503 `Retry-After: 2` |
| Held per host | 256 (64 until #1388) | the new request gets today's answer |
| Held per hub | 1,024 | the same |
| Warm-up window | 60 s from first serve | no holds |

One place: `fleetWarmHold`, called first in `fleetProxy` (`edge.go:4289`) and in the replica arm before `replicaReplayableBody`. Registration (`tunnel.go:326`) and the prober's rise signal a per-fleet condition.

### 3.5 S3: a sending edge waits inside connection acquisition

R1-2: on a dial failure Go's transport closes the request body (`net/http/transport.go`, `req.closeBody()` on connection-acquisition failure), and re-entering `backhaulAttempt` spends an attempt (`backhaul_holder.go:209`). So the hold cannot be a retry of the request. It is a wait **inside the dial**: the backhaul transport's dialer itself retries, and the transport sees one connection or one final error.

- The backhaul dialer, on a refused connection, a reset before the TLS handshake ends, or the 5 s dial or handshake timeout, does not return. It waits 250 ms, 500 ms, then 1 s between tries, and re-dials **the same address**. It never switches destination (R2-new-1: the cached transport, its connection pool and the attempt's admission all belong to the original destination, `edge.go:4630,4699,4732`). Moving to another box is the attempt layer's job (Part 2, §4.5).
- It gives up at the **sender hold bound, 20 s** from the first failure, or when the request's context ends, or, in Part 2 only, at once when another eligible claimant exists (§4.5).
- The request is one attempt throughout: the attempt counter is untouched and I4 holds. No byte of the request has been written and the body has not been read, because the transport writes the request only on a connection it has. `Expect: 100-continue` is unaffected: the inbound server sends `100` only when the handler reads the body.
- **Body ownership at the final failure** (R2, R1-2 remainder). The transport closes the outbound body when acquisition fails for good (`net/http/transport.go`), and today's `watchBody` passes that close to the inbound body (`replay.go:133`), whose close can block draining a stalled upload (`transfer.go`). For a backhaul attempt the outbound body becomes a wrapper whose `Close` does **not** reach the inbound body and which counts bytes read. On the final failure the edge answers **503 `Retry-After: 5`** through `edge.Unavailable` with a new site name, `backhaul-unreachable` (instead of today's bare 502), and ends the exchange through the bounded cleanup the edge already uses for an early answer, `finishEarlyAnswer` (`internal/edge/replay.go:167`): `Connection: close`, a read deadline `exitLingerBound` ahead, flush, then discard the client's body until it ends or the deadline passes, before the handler returns. (A response `Connection: close` alone is not enough: once the handler returns, net/http drains the body with no bound, `net/http/server.go`.) So a refused upload releases its connection within a bounded time.
- Bounds: 64 waiting per destination host, 1,024 per sending edge. Over a bound, the new request gets the 503 at once. Held counts are logged once per episode per destination.

This applies to every backhaul, not only fleet names. A single-claimant name whose box refuses connections now gets a wait of up to 20 s and then a retryable 503, instead of an instant bare 502 (Q2). A fixed box's planned restart (leo) also stops costing hops.

Tests: slow, chunked and `Expect: 100-continue` POSTs held across a refused period, delivered once with the body intact; a cancelled client mid-hold; a box that never returns gives the 503 at 20 s even when the client's body never arrives (a stalled chunked upload), and the handler returns and the connection closes within the cleanup bound; two path routes sharing one wire hostname each keep their own destination; a connection that succeeded and then failed is not held (today's rules).

### 3.6 S4: the hub's own listener survives the restart (socket handoff)

S0 and S3 cover traffic from other edges and the NLB. A client whose DNS points straight at the hub (Tito today: no NLB) still meets a closed listener between SIGTERM and the new process's bind, about 12 s on Tito. S4 closes that.

- **Two socket units** (R1-11: `FileDescriptorName=` names every descriptor of one unit): `carlos-edge-http.socket` (`ListenStream=80`, `FileDescriptorName=http`) and `carlos-edge-https.socket` (`ListenStream=443`, `FileDescriptorName=https`), each `Service=carlos-edge.service`, `Backlog=4096`. The edge takes its two listeners from `LISTEN_FDS` by name when present, and binds itself otherwise, so a box without the units is unchanged (`edge.go:5196`).
- During a restart the sockets stay open in systemd. New connections complete the TCP handshake in the kernel and wait in the accept queue for the new process. Clients see a pause.
- On SIGTERM the old process stops accepting and closes edge-held SSE streams at an event boundary **before** the 10 s in-flight wait, so a long stream no longer holds the wait at 10 s.
- **The queue does not shorten the agent's own shutdown** (R1-3): duties and the activator still have their 90 s budget. A queued connection waits through it; a sender's TLS handshake times out at 5 s and S3's dialer re-dials. The pause is T, and the guarantee in §3.1 states the budget, not a promise that shutdown is short.
- W6 (S0 applies on a hub, so `CloseIngress` does not close listeners there; on a non-hub fixed box it closes the process's copy and systemd's stays open, so a late NLB flow queues).
- PPv2 wraps an inherited listener the same way it wraps a bound one.
- **Rollback.** A binary below the S4 floor binds `:443` itself and fails while a socket unit holds it. So the root installs and enables the socket units only when it applies a release at or above the floor, and `rollback` to a release below the floor stops and disables both socket units first, then swaps the binary, in the one root verb. The floor goes in `release` beside the other floors.
- **Tests on real systemd** (the root runner): first activation, restart under load, rollback below the floor, and the two named descriptors.

S4 is the largest piece of Part 1 and matters only where clients reach the hub directly. It is listed separately in §5 so Paul can take Part 1 without it; Tito would then put its fleet app names on its NLB (#908's draft carlos-infrastructure #58) or the UK edge.

### 3.7 Request budget

No new store requests: S0 to S4 are memory, process and unit changes. S3's re-dials go to boxes, not to S3. Steady state per box per day with nothing changing: **0 additional requests.** A store-call counting test covers the hold paths.

### 3.8 Tests

- S0: a hub's W6 drain keeps accepting and serves a hop arriving during the 30 s wait; a non-hub fixed box still closes.
- S1: as in §3.3; a group member still refuses; an ordinary tenant row on a booting hub still gets 503 and stays ineligible to senders.
- S2: served on registration; the bound; caps; no body read while held (a POST whose body is blocked until a copy rises); the one-probe warm-up rise; two probes outside the window.
- S3 and S4: as in §3.5 and §3.6.
- `unavailable_guard_test.go` gains the new site names.

### 3.9 Dev witness (after a release, in a booked window on #421)

Probes from an in-region host, one address only (RELEASE-ROLL-CARD rule), about 20 requests a second each, against a fleet app on dev with two copies and against a forward-row app:
- **P1** through leo's edge (backhaul);
- **P2** through the IE NLB;
- **P3** straight at sophie's EIP (only with S4).

First a control on the current release, three restarts of sophie's edge, to count today's gap per probe. Then the same on the Part 1 release. Pass: 0 non-2xx, 0 timeouts, longest request under 10 s on dev, every POST landed exactly once. Tito repeats P1 and P3 on staging before production.

### 3.10 Floor and rollout

S0, S1 and S2 act when the hub runs the release; S1's published half acts on senders that read `fleet_serving`, so senders roll first. S3 acts on each sending edge as it gets the release. Order: dev boxes, dev console box (the hub), witness, flagship, Tito staging, Tito production (Tito rolls its own). No host.env changes; S4's units are installed by the root.

## 4. Part 2: more than one hub per region

### 4.1 The model

A region has a **hub set**: two or more boxes, each a hub by today's definition. Every fleet box at the Part 2 floor keeps **one tunnel to every hub** in its home region. A hub publishes a fleet name only while it can serve it over its own tunnels, and senders choose among the hubs that publish it. So no tunnel or route has a single owner to fail over: losing a hub removes one of several equal paths.

Rejected:
- **One tunnel per box, failing over between hubs:** the publication lag of "which hub has the box now" is the outage.
- **Non-hub edges dialling fleet boxes directly:** fleet boxes accept no inbound connections (#53).
- **Hubs behind the NLB for tunnels:** the NLB picks the target per flow, so a box cannot reach each hub once.
- **A hub forwarding a hop to another hub** (rev 1 §4.6): a hop cannot be forwarded again under I4 (R1-6). Per-channel claims (§4.5) make it unnecessary.

### 4.2 Which boxes are hubs

v1: fixed boxes with elastic IPs that the operator names. On dev, sophie and leo; for Tito, the IE home box plus one new small box in IE in another AZ. Group members are not hubs in v1: their public addresses are not stable.

A hub that is not the console's box runs no tenants. It is set up with `CARLOS_POOLS=@none`, a new reserved token that serves no pool (`provision.ParseBoxPools`, `internal/provision/reconcile.go:3523`), so it adopts no tenant record, flat or nested. This works without region HA, so Tito's flat production can have two hubs before any HA migration.

### 4.3 Fleet boxes reach every hub

- The tunnel hostname resolves to every hub's address. That record is operator DNS (no code here writes it; `infra/remote-host.md`). The operator adds one A record per hub.
- The box resolves the name on each dial pass and runs **one `tunnelclient.Loop` per address**, each with today's backoff and handshake bounds, TLS server name = the tunnel hostname. Every hub holds that certificate through the shared certificate mirror.
- The hub's `101` answer adds `Carlos-Hub: <box ref>`. The box keys its loops by hub ref, so two addresses of one hub collapse to one tunnel.
- The box re-resolves every 60 s, so a hub added or removed in DNS is picked up within a minute plus the record's TTL. A loop whose address left DNS ends with its connection.
- The box's status reports each hub; "degraded" means some hubs but not all.
- Each hub enforces its own upgrade cap (128 per channel), so a box may carry up to 128 upgrades per hub.

**Floor gate** (R2, R1-6 remainder). A box below the floor keeps one tunnel and moves between hubs whenever its tunnel drops, which no sender can follow in time. So Part 2 is all or nothing per region: the console adds a second hub to the signed hub set (§4.4) only while every active fleet box of that region reports the floor in its registration caps (`Carlos-Tunnel-Caps` gains `multihub/1`), and lists the boxes below it otherwise. Once the set has two hubs, every hub refuses a registration without `multihub/1`, and system status lists that box. The release floor for fleet boxes keeps a box from being rolled below it while its region has more than one hub. A fleet box's install takes the current release, so new boxes are at the floor.

### 4.4 Every hub has the fleet state, signed

The fleet state a hub needs lives today only in the console box's registry, written by the console (`internal/console/fleets.go:258`, `hostsused.go:386-435`, `managedhistory.go:111`): the fleets table, fleet boxes with the sha256 of each bearer token (the credential set for `SetDynamicAuth` and the store door), and replica assignments. Forward rows are already derived on any hub by its bindings pass (`internal/host/fleetbind.go`).

**The hub view.** After every committed change to those tables, the console publishes `control/fleet-hub/view.json` under a new change-index scope. It holds, per fleet: owner, the active boxes with label and token hash, and each replica host's assignment, plus a monotonic revision and a timestamp. Every hub that is not the console's box folds it into its registry, as the only writer of those tables there.

- **Authority is a signature, not a storage path** (R1-5). Box roles can write deployment-wide objects (`infra/modules/region-host/main.tf:184`), and legacy direct-S3 fleet credentials exist (`internal/edge/replicaconsole.go:25`), so the object's location proves nothing. The console signs the view with an Ed25519 key that only the console holds (in its secrets, beside its other keys). Each extra hub carries the public half in host.env, `CARLOS_FLEET_HUB_VIEW_KEY`. A hub folds only a view whose signature verifies and whose revision is higher than the last it folded; anything else is logged and ignored.
- **Token hashes in the store** are sha256 of 256-bit random tokens. They cannot be reversed; the plaintext never leaves the console's mint.
- **The hub set is in the signed view.** The view names the hubs allowed to fold it (box refs). A hub folds only a view that names it, so a box the console does not know about never holds fleet credentials. The operator adds a hub with a console command (`carlos fleets hubs add <box>`, refused under the floor gate, §4.3) before its DNS record.
- **No lease** (R2: rev 2's lease renewed from the change index, which is unsigned and best effort, `internal/release/changeindex.go:35,185`, so it proved nothing). Freshness of the view affects only how soon a new credential or assignment reaches a hub, never whether a revoked one is dropped.
- **Revocation waits for every hub.** When the console removes or rotates a fleet box's credential, it updates its own table, publishes the new view, then sends a signed `/.carlos/fleet-revoke` hop (mesh key, bound to method, path, body and time, as `/.carlos/ha-take` is) to every other hub in the hub set. A hub applies it atomically under the tunnel hub's lock: it removes the credential from the table that registration **and** the store door authenticate against (`tunnel.go:473`), records the revision, and only then closes the matching tunnel (`tunnel.go:624`). A later fold of an older view cannot restore it. The revocation is **pending** until every hub in the set has acknowledged it: the console retries each unacknowledged hub every 10 s, the command and system status say "revoked on A; pending on B since <time>", and the fleet box stays listed as revoking. If a hub stays unreachable, the operator removes it from the hub set (`carlos fleets hubs remove <box>`, which re-signs the view without it and needs no acknowledgement from it) and stops the box or removes its DNS record. A removed hub cannot fold a view that does not name it, and its old credentials die with its process.

**H-1:** once a revocation is reported complete, no hub in the hub set admits the credential, for registration or the store door. While it is pending, exactly the hubs named as pending may.

### 4.5 Hubs publish only what they can serve

Each hub's edges file publishes a fleet name only while it can serve it over its own tunnels:
- a forward row: when the row's bound box (or, unlabelled, any box of the fleet) is connected to this hub;
- a replica-set row: when at least one assigned copy's box is connected to this hub.

Fleet claims are unstamped, like a static site's (`homemap.go:1140-1146`: unstamped duplicates are normal), with S1's `fleet_serving` eligibility. Name authority already accepts several claimants of a name with the same owner, class and target, and `backhaulAlternative` picks another eligible claimant (`backhaul_retry.go:54-93`). Among eligible hubs a sender prefers its own region and AZ, then spreads by a rendezvous hash of the host, so one hub's restart moves only its share.

A sender's view lags a hub's file by up to the home map's poll (30 s, plus a change-watch). Two stale cases, each with one answer:
- **The hub went away.** On the first refused connection, when the fleet rule (§3.3) finds another eligible claimant, S3's dialer gives up at once instead of holding, and the existing connect fallback (`backhaul_holder.go:298-316`) sends the request to that claimant as its **second and last attempt** (I4 holds). This fallback is allowed for any body, streamed included, exactly when S3's body wrapper shows zero bytes read: nothing reached any box and nothing of the body was consumed. Otherwise it keeps today's replayable-only rule. With no other claimant, S3 holds as in Part 1.
- **The hub is up but the box's tunnel to it is down for a moment** (a reconnect after a blip). Under the floor gate every box keeps a tunnel to every hub, so this is a reconnect of a few seconds, not a box that moved. The hub holds the request with S2's hold (10 s, before any body read) until the tunnel returns, then serves it, or answers today's 503 `Retry-After: 2`. There is no handover answer and no hub-to-hub forward (cut in rev 3: both drew findings twice).

The builder confirms with a table test that two hubs' fleet claims resolve `NameDialable` with both eligible under the fleet rule, that a hub that loses a box's tunnel for longer than the hold drops the name on its next write, and that withdrawing one hub's file leaves the other serving.

### 4.6 Replica routing with several hubs

Each hub runs its own replica prober over its own tunnels and its own round robin (`replicaprober.go`, `replicaproxy.go`). Copies see one probe a second per hub (tunnel traffic, no store requests). GET and HEAD retries stay within one hub. Placement and assignment stay the console's; extra hubs read the assignment from the view.

### 4.7 The control doors fleet boxes use

- **Arbiters that live in a hub's memory** (added rev 3.2): any hub-side decision that must be made once per fleet app, such as #1442's update turn (`internal/edge/updateturn.go`, one turn per app at a time), is made only on the console's hub. Each such door sits behind one predicate (for #1442, `turnAuthority()`), true on every hub in Part 1; Part 2 makes it true only on the console's box and relays the door there from other hubs, as below.

- **The store door** (`internal/edge/storedoor.go`) is served by any hub with its own role and holds no state; it authenticates against the same credential table as registration, so a revocation covers both (§4.4).
- **The replica coordinator door** (R1-7). The console's box proxies it to its loopback console (`CARLOS_REPLICA_CONSOLE_ADDR`, which accepts only a literal loopback address, `replicaconsole.go:52`, and speaks plain HTTP to it, `:134`). An extra hub does not proxy to the console itself. It relays the call to the **console box's edge** over the ordinary signed backhaul (TLS, mesh-signed hop to that box's address), and that edge applies its own coordinator door and loopback proxy as today. The loopback rule and its guarantees are unchanged; the fleet box's bearer token only ever travels inside TLS.
- **Interactive sessions and other console doors** stay on the console's box, relayed the same way where a fleet box calls them through the tunnel host.

When the console's box is down, coordinator calls fail on every hub, as today; serving does not depend on them.

### 4.8 Planned and unplanned hub loss

- **Planned restart of one hub:** Part 1 applies to it, and most senders do not notice: at the first refused connection S3's dialer moves to another claimant. Its tunnels end at exit; fleet boxes keep serving through the others and re-dial it with today's backoff.
- **Hub death:** senders move away at the first refused connection and mark it suspect for 60 s at a time (`backhaul_retry.go:11`). Its edges file ages out of the claim set by the normal rule. A hung hub (accepts, never answers) costs requests already sent to it up to the 30 s header timeout, as any hung box does today.
- **The console's box dies:** fleet apps keep serving through the other hubs, which hold their last folded view; nothing expires. A revocation cannot complete while the console is down. The control plane (deploys, scaling, the coordinator, new fleet boxes) waits for the console. Console HA is region HA G6's pool console path, not this spec.

### 4.9 What this gives #908

| #908 ask | After Part 2 |
|---|---|
| 1. The console and the home box's apps on more than one box | **Not covered.** Console HA is G6. Home-box apps (Tito Go) stay single-box until the existing-host migration slice (region HA N-HA7). |
| 2. Existing hosts and fleet traffic entering through any box | Fleet traffic: yes, through any edge and any hub, surviving one hub's loss. Existing placed hosts already enter through any edge by backhaul; their home box stays their single point. |
| 3. Migration path for a flat home region | Part 2 needs no HA migration: add one fixed box with `CARLOS_POOLS=@none`, `CARLOS_TUNNEL_HOST` and `CARLOS_FLEET_HUB_VIEW_KEY`, add it to the hub set (`carlos fleets hubs add`), then its A record. No moves or imports are refused while it runs. |
| 4. DNS on the NLB | Unchanged: the hairpin redirect (region HA A21) covers a box reaching its own NLB. Part 2 does not need fleet app names on the NLB. |

### 4.10 Request budget

Per extra hub, steady state with nothing changing:
- **The hub view:** one GET per change, seen through the change-index read the box already makes, plus the 30-minute backstop's conditional GET (48 a day). About **50 requests a day**.
- **The fleet bindings pass** (R1-9): today it runs every 5 to 6 minutes, ungated (`internal/host/agent.go:4673`): one LIST of `fleets/`, one LIST per fleet, one GET per binding (`fleetbind.go:269`). That is 288 × (1 + F + B) a day for F fleets and B bindings, about 860 for one fleet with one binding, and it already costs that on today's single hub. Part 2 would multiply it by the number of hubs, so Part 2 first puts it behind a change-index scope that every binding write bumps (the store door's writes go through the hub's store wrapper, which bumps the index; the builder confirms, or adds the bump), with the 30-minute backstop. After that: about 48 × (1 + F + B) a day per hub, about **150 for one fleet with one binding**.

A store-call counting test runs an idle extra hub for a simulated day and pins both.

### 4.11 Tests

- Seeded simulation of two or three hubs and several fleet boxes under restarts, deaths, store outages, revocations, hub set changes and folds. Invariants, each with a mutation that must fail the sweep:
  - **H-1** as in §4.4;
  - **H-2** a request is forwarded at most twice overall, and never after arriving as a hop;
  - **H-3** (narrowed in rev 3.1, R3-1) under the floor gate, with one hub down, a request for a fleet is served within the hold budget when the sender's home map **already lists** a surviving hub's eligible claim for the name and that hub has the serving box's tunnel within its 10 s hold, unless the request's first attempt had already reached the dying hub. A claim published within the sender's last home-map poll (up to 30 s; in steady state every box is connected to every hub, so this is a box that connected to a hub less than 30 s before the other hub died) may not be listed yet; such a request gets the 503 at the hold bound. The simulation includes that publication interval as an explicit, expected-failure case.
- Tunnel client: one loop per resolved address, dedupe by `Carlos-Hub`, DNS changes picked up.
- Edges: per-channel publication, unstamped claims, the fleet alternative rule (a booting hub and a flat-region hub are valid candidates), sender preference and spread, a streamed POST falling back on a zero-bytes-read connect failure as its second attempt and never as a third.
- Hub view: an unsigned, wrongly signed, lower-revision or not-naming-this-hub view is refused; a revoke cannot be undone by an older fold; the store door refuses a revoked credential; a revocation stays pending while one hub is unreachable and completes when it is removed from the hub set; the floor gate refuses a second hub while a box is below the floor.
- `CARLOS_POOLS=@none` adopts no record.
- Census card for `control/fleet-hub/view.json` (writer: the console; readers: hubs, by signature).

### 4.12 Dev drill

Add leo to dev's hub set. Probes as §3.9 P1 and P2. Pass:
1. restart sophie's edge, then leo's: 0 errors;
2. stop sophie's EC2 instance (the console's box) under load: fleet apps serve through leo with 0 errors after at most one held pause; deploys wait; start it again;
3. revoke a throwaway fleet box's credential: both hubs drop its tunnel and refuse its store-door calls within 2 s;
4. block the console's revoke hop to leo (a test-only deny): the revocation shows pending on leo; remove leo from the hub set: it completes;
5. `carlos fleets hubs add` is refused while a pre-floor fleet box is active.

### 4.13 Rollout and floor

1. Release with Part 2 on every box; inert until a second hub exists.
2. Fleet boxes reach the floor (they then dial every address).
3. Console signing key minted; the second hub box (fixed, EIP, `CARLOS_POOLS=@none`, `CARLOS_TUNNEL_HOST`, `CARLOS_FLEET_HUB_VIEW_KEY`); `carlos fleets hubs add` (refused below the floor gate); then its A record.
4. Dev drill, then flagship, then Tito staging, then Tito production.

## 5. Estimate

Rough, build only, Opus implementing with Astra reviewing, after approval:

| Piece | Work | Notes |
|---|---|---|
| S0 hub keeps accepting through W6 | 1 day | |
| S1 admission exemption and `fleet_serving` | 2 days | sender-side eligibility, real-path test |
| S2 hub warm-up hold | 2 days | |
| S3 hold inside the backhaul dialer | 3 days | §25/§7.5 boundary tests in CI |
| S4 socket handoff (optional) | 4 days | root apply and rollback ordering, real systemd |
| Part 1 dev witness and release | 2 days | one booked dev window |
| **Part 1 total** | **about 2 weeks** (1½ without S4) | |
| Bindings pass behind the change index | 2 days | worth doing for today's single hub too |
| Signed hub view, hub set, revoke hop, floor gate | 5 days | census card |
| Multi-hub tunnel client | 3 days | |
| Per-channel claims, fleet alternative rule, sender choice | 4 days | |
| `@none`, coordinator relay, simulation | 4 days | |
| Infra (second hub module, DNS) and drill | 3 days | operator repos |
| **Part 2 total** | **about 4 weeks** | |

Part 1 on dev about two weeks after approval; Part 2 on dev about six weeks after approval. Both fit Tito's target of about two months before Classic and Pro cut over, with a thin margin for the release train and Tito's own rolls. If the date is tight, Part 1 without S4 plus Tito's fleet app names on its NLB is the fastest relief.

## 6. Paul's rulings (2026-11-25)

Paul took all five recommendations: Q1 build S4; Q2 S3 for every backhaul; Q3 the hub set is fixed boxes with EIPs, one extra small box for Tito; Q4 Part 1 first, then Part 2; Q5 accept the narrowed H-3. Build order from 8a3d302: Part 1 plan (one Astra plan review), subagent-driven build with Astra per task, Astra and Fable on the whole branch, census on #280, region HA tests in CI, merge on green. The dev drill and releases are Paul's GOs.

The questions as asked:

1. **S4 (socket handoff): build it, or require fleet app names to enter through an NLB or another edge?** Recommendation: build it. Tito has no NLB today, and it removes Tito's 10 s in-flight wait from the gap.
2. **S3 applies to every backhaul, not only fleet names.** A dead single-home box's clients then wait up to 20 s and get a retryable 503, instead of an instant 502. Recommendation: yes, everywhere.
3. **Part 2's hub set is fixed boxes with EIPs.** For Tito that is one more small always-on box in IE (roughly $15 to $30 a month). Recommendation: yes; group members as hubs later, if ever.
4. **Order:** Part 1 first, then Part 2. Recommendation: yes. Part 1 is small, helps single-hub regions for good, and Part 2 relies on S1 and S3.
5. **Astra's last P1 (R3-1): accept the narrowed H-3, or defer Part 2?** If a hub dies within about 30 s of a fleet box first connecting to the other hub, a sender may not yet know the surviving hub, and its requests for that box's apps get a retryable 503 after the 20 s hold until its next home-map poll. In steady state every box is connected to every hub long before, so the case is a hub death right after a box boots or reconnects. Recommendation: accept the narrowed H-3. Closing it fully needs a push from hubs to senders (or senders polling faster), which is a new mechanism for a rare window.

## 7. Review record

### Astra round 1 (dfd46a8e, NOT READY): where each finding went

| Finding | Sev | Disposition | Where |
|---|---|---|---|
| R1-1 S1 local only; senders still see a booting hub ineligible | P1 | Accepted: `fleet_serving` publication and fleet-claim eligibility separate from `HomeEligible`; real-path test. | §3.3 |
| R1-2 a failed dial closes the body; re-entry spends an attempt | P1 | Accepted: the hold moved inside the backhaul dialer; one attempt, body untouched; slow/chunked/100-continue tests. | §3.5 |
| R1-3 gap and guarantee omit shutdown work; listeners close before W6's wait | P1 | Accepted: §2 corrected (about a minute on dev); S0 keeps a hub accepting through W6; the guarantee is stated as a hold budget on T, with shared deadlines. | §2.1, §3.1, §3.2, §3.6 |
| R1-4 revocation cannot satisfy H-1 | P1 | Accepted: atomic credential removal covering registration and the store door, then close; acknowledgements or a 5-minute lease; H-1 restated. | §4.4 |
| R1-5 hub view authority not established | P1 | Accepted: console Ed25519 signature, public key in hub host.env, monotonic revision. | §4.4 |
| R1-6 hub-to-hub forward breaks I4; pre-floor reachability | P1 | Accepted: hub-to-hub forward of hops removed; hubs publish only names they can serve; §25 handover answer for stale senders; a client-entered request may be forwarded once. | §4.1, §4.5 |
| R1-7 coordinator address must be loopback | P2 | Accepted: extra hubs relay to the console box's edge over signed TLS backhaul; loopback rule unchanged. | §4.7 |
| R1-8 freshness rule closes idle hubs | P2 | Accepted: an unchanged generation read renews freshness. | §4.4 |
| R1-9 bindings scan ungated | P2 | Accepted: budgeted honestly; put behind a change-index scope first. | §4.10 |
| R1-10 replica hold after body preparation | P2 | Accepted: hold before `replicaReplayableBody`, then reselect. | §3.4 |
| R1-11 one socket unit cannot name two descriptors | P2 | Accepted: two socket units; tests on real systemd. | §3.6 |

### Astra round 2 (36f9a498, NOT READY): where each finding went

R1-3, R1-5, R1-7, R1-8, R1-9, R1-10 and R1-11 were closed. Revocation (R1-4) and stale-hub reachability (R1-6) drew a P1 in both rounds, so rev 3 applies stopping rule 2 by narrowing scope, as Astra recommended, rather than adding a third mechanism.

| Finding | Sev | Disposition | Where |
|---|---|---|---|
| R1-1 remainder: alternatives and handover use `boxInRegionSnapshot`, which rejects a booting hub | P2 | Accepted: fleet claims have their own candidate rule; handover cut. | §3.3, §4.5 |
| R1-2 remainder: the final failure still closes and may drain a stalled body | P2 | Accepted: outbound body wrapper whose close never reaches the inbound body; 503 with `Connection: close`; stalled-upload test. | §3.5 |
| R1-4 remainder: the lease renews from an unsigned, best-effort index | P1 | **Narrowed:** lease cut. Revocation is pending until every hub in the signed hub set acknowledges; an unreachable hub is removed from the set by the operator. H-1 restated. | §4.4 |
| R1-6 remainder: pre-floor boxes move between hubs; streamed POST; handover lacks `gen` | P1 | **Narrowed:** floor gate (Part 2 only when every fleet box is at the floor; below-floor registrations refused once two hubs exist); handover answer and client forward cut; a zero-bytes-read connect failure falls back as the second attempt. H-3 restated. | §4.3, §4.5 |
| New 1: switching destination inside the dialer breaks the transport's destination identity | P2 | Accepted: the dialer re-dials the same address only; switching is the attempt layer's existing connect fallback. | §3.5, §4.5 |
| New 2: S0 admits requests into a drain that cuts all at its bound | P2 | Accepted: the drain cuts only requests admitted before step 3. | §3.2 |

### Astra round 3 (e81d2798, final, NOT READY): where each finding went

R1-1, R1-4 (under the narrowed H-1), R2-new-1 and R2-new-2 were closed.

| Finding | Sev | Disposition | Where |
|---|---|---|---|
| R1-2 remainder: net/http drains an unread body after the handler returns; `Connection: close` does not stop it | P2 | Accepted: the final failure goes through `finishEarlyAnswer`'s bounded cleanup; the test checks connection closure and handler return. | §3.5 |
| R1-6 remainder (R3-1): a surviving hub whose claim reached the sender's map less than one poll ago cannot be chosen within the hold | P1 | **To Paul (Q5).** Astra's recommended narrowing is written into H-3; the alternative is to defer Part 2. | §4.11, §6 |

No new findings in round 3. The review budget is spent.
