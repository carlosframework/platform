# Region HA P1b-2: forwarding between boxes Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A visitor request for a born-HA host that reaches a box which does not hold the host's lease is forwarded to the box that does, over the existing signed backhaul hop, instead of answering 503 "instance is waking elsewhere".

**Architecture:**
- **Forward at the front (Paul, 2026-10-30, after Astra round 2; stopping rule 2).** The forwarding box decides right after route lookup, before it runs any per-request step (gate, door scope, import and plan gates, guards, request records, rate limits, assets, compression, cache, usage, analytics). A forwarded request therefore has exactly one box doing every per-request step: the holder, as with cross-region backhaul today.
- **The activator** answers one question for the edge: "should this request go to another box, and which?", from a bounded in-memory holder cache, or on a miss from one read of `lock.json`. It also answers forwarded requests it cannot serve with a holder diagnostic.
- **The edge** checks the named box is in its view and forwards over the backhaul hop with its own failure answers.

**Tech Stack:** Go 1.26, `internal/edge` (backhaul hop, `homeMap`), `internal/activator`, `internal/lease` (`ReadLock`), `internal/hafresh` (owner parsing).

**Spec:** `docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md` §6.2, §6.4, §6.6, §4.3 (views), on main.

**Status: rev 4, final. Astra round 3 NOT READY (2 P1, 2 P2), each P1 closed by a refusal up front; Paul (2026-10-30): apply as rev 4 with no fourth round, then build subagent-driven. Review closed.**

## Rulings

- **N-HA8 slicing (2026-10-29):** P1b-2 is forwarding only; see Scope.
- **N-HA10 (Paul, 2026-10-30): forward at the front.** Rounds 1 and 2 both found a per-request step that ran on both boxes (the gate cookie, usage, analytics, asset fills, request records, rate-limit counters). Instead of patching each step, the forward happens before all of them. Cost accepted: on a cache miss, a cold wake on the forwarding box reads `lock.json` twice (one extra GET).

## Round history

| Round | File | Verdict |
|---|---|---|
| 1 | `CODEX-PLAN-REGION-HA-P1B2-R1.md` | NOT READY: 4 P1, 3 P2 |
| 2 | `CODEX-PLAN-REGION-HA-P1B2-R2.md` | NOT READY: 1 P1, 3 P2 |
| 3 | `CODEX-PLAN-REGION-HA-P1B2-R3.md` | NOT READY: 2 P1, 2 P2; applied as rev 4 (Paul), no fourth round |

| Round 3 finding | Disposition in rev 4 |
|---|---|
| r3.1 P1 a headerless 503 from the holder never invalidates the cache | Refusal up front: a forwarded response with status 503 and no `X-Carlos-Holder` drops the entry (`Holder` reported as ""); the next request reads the lock. Task 3 test `TestHolderCacheDroppedOnHeaderless503`; Task 2 test `TestForwardHAHolderLostHost`. |
| r3.2 P1 the view admits a box with another data store | Refusal up front: a box is in view only when its published `data_bucket` is non-empty and equals this box's, and its `secrets_key_fp` equals this box's (both empty counts as equal: a deployment without a key; one empty and one set is a mismatch). Task 1. |
| r3.3 P2 the diagnostic mapping misses the early fence refusal and changes legacy hops | The mapping applies only to HA routes, and to every refusal exit of an HA hop, `maintenanceResponse` included. Legacy hops keep today's answers. Task 3. |
| r3.4 P2 the accounting test does not prove the fixes | Task 2's one-owner test uses an ungated asset route with catching on, and asserts requests and delivered bytes for HEAD, range, conditional and coalesced requests, watched and 404 request records, and observe-mode rate-limit counters. |

| Finding | Disposition in rev 3 |
|---|---|
| r1.1 P1 gate cookie | Gone by construction: the forwarding box forwards before `gate.Admit`, so the cookie is never stripped there. The holder's gate checks it. |
| r1.2, r2.1 P1, r2.2 P2 accounting (usage, analytics, asset fills, records, rate-limit counters) | Gone by construction (N-HA10): none of those steps runs on the forwarding box for a forwarded request. Task 2's tests assert one owner for each. |
| r1.3 P1 scheduled ticks | Gone by construction: ticks enter the activator through `ServeScheduled`, never through the edge's `ServeHTTP`, so they never meet the front-door decision. Task 3 keeps the witness. |
| r1.4 P1 regional names | Kept: a route reached through a regional name never forwards (`up.regional != regionalNone`); it keeps today's answer. |
| r1.5 P2 transport timeout | Kept: the forward has its own transport cache with a 2 s dial timeout. |
| r1.6 P2, r2.3 P2 refusals of a forwarded request | One mapping (Global Constraints, "Answers"): a held lease of any owner answers `Retry-After: 1` and the holder's reference; every other refusal keeps today's answer and adds `X-Carlos-Holder: none`. |
| r1.7 P2 nil activator | Gone: the edge discovers the interface on the activator it already has; a box with no activator has nothing to discover. |
| r2.4 P2 test commands | Fixed: every named test is in its task's `-run` expression. |

## Scope

| Spec | In P1b-2 | Later |
|---|---|---|
| §6.2 decision | Steps 1, 2 and the held-by-owner-in-view outcome of step 4 | §6.3's placement outcome; the terminated outcome needs nothing new (P1b-1's acquire takes over on the holder's next request) |
| §6.3 cold-wake placement | Cold wakes happen where the request lands, as today | Proven reuse and `ChooseRoomiest`: P1b-3 |
| §6.4 forwarded requests | All of it | |
| §6.5 one retry by the first box | | A later slice |
| §6.6 holder cache | All of it, plus a 10 s negative entry | |
| §4.3 views | The view test | Roles, `booting`: P3 |
| §7 duties, §10 latch, §12.4 hairpin | | P1b-3; P3 |

Visible result on dev: with `hapair-a1` awake on leo, a request through sophie's address is answered by leo's instance (200).

## Global Constraints

- **Which requests forward:** a request that reaches the front-door decision with a local route (`ok`), not a verified hop, not a door call, not from a tunnel, whose route is HA (`up.route.HA`), activator-managed (`up.hibernating`), and not reached through a regional name. Nothing else changes.
- **Where:** in `Edge.ServeHTTP`, immediately after the `!ok` block (`internal/edge/edge.go` ~1731-1773) and before the login POST handling (~1774). Nothing between route lookup and that point may move.
- **One hop, ever (§6.4).** The edge's structural rule stays. The front-door decision refuses verified hops before it asks the activator.
- **View (§4.3):** box `ref` is in view only when its edges file is in the current fold, `ref` is not this box, the file's `generation` is no older than `boxchoice.MaxEdgesAge` (15 min) and no more than 1 min in the future, and its `region` and `placement` equal this box's own file's, and its `data_bucket` is non-empty and equals this box's, and its `secrets_key_fp` equals this box's (both empty is equal; one empty is a mismatch). If this box's own file is not in the fold, nothing is in view.
- **Holder cache (§6.6):** host to box reference; at most 50,000 entries; an entry lives at most 1 hour; a negative entry ("not held elsewhere") lives 10 s. No S3 request on a hit.
  - Set from a lock read naming an unexpired HA box-format owner (`hafresh.ParseOwner`, `HA` true) whose `Ref` is not this box's, and from a forward's `X-Carlos-Holder: <ref>`.
  - Dropped when this box takes the lease, when the named box is not in view, when a forward fails to connect, on `X-Carlos-Holder: none`, and on a forwarded 503 that carries no `X-Carlos-Holder` (the holder's existing no-route refusal).
  - One lock read in flight per host (concurrent misses wait for it).
- **Answers.**
  - A forward that cannot connect within 2 s: the forwarding box answers 503, `Retry-After: 10`, "instance is waking elsewhere; retry shortly".
  - A forwarded request for an HA route that the receiving box cannot serve (legacy routes keep today's answers): if the acquire answers held (any owner, this box's own previous process included): 503, `Retry-After: 1`, `X-Carlos-Holder: <owner's ref>`, "instance is waking elsewhere; retry shortly". Any other refusal, from every refusal exit (`serveWakeError` and the early `maintenanceResponse` fence refusal alike): today's status, `Retry-After` and body, plus `X-Carlos-Holder: none`.
  - Everything else is today's answer.
- **S3 budget:** a request for a host held elsewhere costs 0 S3 requests on a hit and one `lock.json` GET on a miss. A cold wake on the forwarding box after a miss costs one GET more than today. The negative entry caps repeated misses at one GET per host per 10 s per box.
- **Copy:** none new. Headers are diagnostics.
- **Cross-compile** darwin and windows; linux/arm64 under 64,000,000 bytes. **Tests:** touched packages only, `-run`, `nice -n 19`. `GOCACHE` default.
- **Census:** agent-run packages. Expected classes: `body` and `sites`.

## Review Focus

1. **The holder dies.** The cached holder's dial fails: 503 `Retry-After: 10`, entry dropped, and the next request reads the lock again. Task 2: `TestForwardHADialFailureIs503RetryTen`; Task 3: `TestHolderCacheDroppedOnUnreachable`.
2. **The holder moved.** `X-Carlos-Holder: C` or `none` from B updates A. Task 3: `TestHolderCacheFollowsHolderHeader`.
3. **A forwarded request at a box that is not the holder.** Never forwarded on; answered with the holder. Task 3: `TestHoppedHeldAnswersWithTheHolder`.
4. **A password-gated host and an asset request held elsewhere.** One gate check and one billable request, both on the holder. Task 2: `TestFrontForwardRunsNoLocalStep`.
5. **A burst of requests for a cold host.** One lock read, not one per request. Task 3: `TestForwardTargetSingleFlight`.

---

Tasks 2 and 3 are **[own review]** (stopping rule 3). Task 5 is the dev drill and needs Paul's go.

### Task 1: The edge's view of a box

**Files:** Modify `internal/edge/homemap.go`; create `internal/edge/holderview.go`; test `internal/edge/holderview_test.go`.

**Interfaces:**
- Produces:
  - `edgesFileView` gains `Generation string \`json:"generation"\``, `DataBucket string \`json:"data_bucket"\`` and `SecretsKeyFP string \`json:"secrets_key_fp"\`` (the writer's names, `internal/host/edgesfile.go:284, 336`; `internal/edgesfile/snapshot.go:48, 66, 86`).
  - `func (m *homeMap) boxInView(ref string, now time.Time) (dial string, ok bool)`: the View rule. `dial` is `edgesfile.Reader.Dial` for that file with this box's own file as `Self` and this edge's `privateDial`, as `foldHomes` builds its reader (`homemap.go:796`).
  - `func HopVerified(r *http.Request) bool`: exported `hopVerified(r.Context())`.

- [ ] **Step 1: Write the failing tests:** `TestHolderViewRules` (own file `{Box:"a", Region:"ie", Placement:"p", Generation:now}`; peer `b` same region/placement at now-1m in view with its EIP; now-16m out; now+2m out; region "uk" out; placement "q" out; self out; unknown out; own file absent: all out; peer `data_bucket` empty out; peer bucket differs out; `secrets_key_fp` differs out; peer empty and own set out; both empty in), `TestHolderViewDialsPrivateWithRegionHA`, `TestHopVerifiedExported`.
- [ ] **Step 2: Run** `nice -n 19 go test ./internal/edge -run 'TestHolderView|TestHopVerifiedExported' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** the Step 2 command. Expected: PASS.
- [ ] **Step 5: Commit** `region-ha p1b-2: the edge's view of a box`.

### Task 2: The front-door forward in the edge [own review]

**Files:** Create `internal/edge/forwardha.go`; modify `internal/edge/edge.go` (one call at the insertion point); test `internal/edge/forwardha_test.go` (two-edge scene from `backhaul_e2e_test.go`).

**Interfaces:**
- Consumes: `boxInView` (Task 1); the hop signing and admission `backhaulTo` uses (`edge.go:3398-3445`, `backhaulProxy` `:3589`).
- Produces:
  - `type HAForwarder interface { ForwardTarget(ctx context.Context, rt registry.Route) string; NoteForward(host string, res ForwardResult) }`. The edge finds it with a type assertion on its `Activator`; absent, nothing forwards.
  - `type ForwardOutcome int` (`ForwardNotInView`, `ForwardUnreachable`, `ForwardDone`); `type ForwardResult struct { Outcome ForwardOutcome; Status int; Holder string }` (`Status` is the upstream's status; `Holder` is its `X-Carlos-Holder`, "" when absent).
  - `func (e *Edge) frontForwardHA(w http.ResponseWriter, r *http.Request, host string, up upstream, hopped, isDoor bool) bool`: at the insertion point. False (serve here) unless every Global Constraints condition holds and `ForwardTarget` names a box. Then `forwardHA`, `NoteForward`, and true unless the outcome is `ForwardNotInView` (then false: serve here).
  - `func (e *Edge) forwardHA(w http.ResponseWriter, r *http.Request, host, ref string) ForwardResult`: `boxInView` false or no mesh key: writes nothing, `ForwardNotInView`. Otherwise signs the hop for `host` and proxies through `backhaulAdmit` over its own transport cache (`forwardDialTimeout = 2 * time.Second`, a `forwardDial` seam for tests); `backhaulTo`'s 5 s transports are untouched. Connect failure: the 503 above, `MarkAnswered`, `ForwardUnreachable`. Otherwise the response is relayed as is: `ForwardDone` with `Holder` from `ModifyResponse`.

- [ ] **Step 1: Write the failing tests** (annie forwards to betty, both "ie", same placement; a fake `HAForwarder` on annie naming "betty"):
  - `TestFrontForwardReachesTheHolder`: 200 with betty's body; betty saw a verified hop.
  - `TestFrontForwardRunsNoLocalStep`: (a) a gated HA route on both edges: a visitor with a valid gate cookie at annie gets betty's 200; without one, betty's login page. (b) An ungated HA route with asset catching on: a GET, a HEAD, a range request, a conditional request (304) and two coalesced concurrent GETs for one asset path. For each, annie runs no asset fill and records nothing (usage requests and bytes, analytics, request records); betty records exactly one request each with the bytes the client received. (c) A watched guard match and a 404: one Match record and one not-found record, both on betty. (d) Observe-mode rate limiting: betty's counter moves by one per request, annie's not at all.
  - `TestForwardHAHolderLostHost`: betty stays in view but no longer serves the host; annie forwards, betty answers its existing no-route 503 (`Retry-After: 2`, no `X-Carlos-Holder`); `NoteForward` gets `{ForwardDone, ""}` with status 503.
  - `TestFrontForwardSkips`: no forward (the fake is not asked) for a verified hop, a door call, a regional-name route, a non-HA route, a non-activator route, and an activator without the interface.
  - `TestForwardHANotInView`: ref "carol" with no file → `ForwardNotInView`; annie serves locally.
  - `TestForwardHADialFailureIs503RetryTen`: a stalling `forwardDial` → 503, `Retry-After: 10`, the body, `ForwardUnreachable` after 2 s; a later `backhaulTo` to the same address still uses its 5 s transport (both call orders).
  - `TestForwardHAReadsHolderHeader`: betty's 503 with `X-Carlos-Holder: carol` reaches the client; `NoteForward` gets `{ForwardDone, "carol"}`; with `none`, `"none"`.
  - `TestForwardHAUpgradeSwitchesProtocols`: a WebSocket upgrade gets 101 and echoes one message.
- [ ] **Step 2: Run** `nice -n 19 go test ./internal/edge -run 'TestFrontForward|TestForwardHA' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.** Share the sign-admit-proxy code with `backhaulTo` through one unexported helper taking the transport, error answer and response hook as parameters.
- [ ] **Step 4: Run** the Step 2 command and `nice -n 19 go test ./internal/edge -run 'Backhaul|Hop|Home|Regional|Gate' -count=1`. Expected: PASS.
- [ ] **Step 5: Commit** `region-ha p1b-2: the edge forwards an HA host's request at the front door`.

### Task 3: The activator's answer and its holder cache [own review]

**Files:** Create `internal/activator/hacache.go`, `internal/activator/haforward.go`; modify `internal/activator/activator.go` (`serveWakeError`, ~6026-6070); test `internal/activator/haforward_test.go`.

**Interfaces:**
- Consumes: `edge.HAForwarder`, `edge.ForwardResult`, `edge.HopVerified`; `lease.ReadLock` (`internal/lease/ha.go:169`); `hafresh.ParseOwner`; `lease.CurrentSelf().Ref`.
- Produces:
  - `func (a *Service) ForwardTarget(ctx context.Context, rt registry.Route) string`: "" when `!rt.HA`, or the host is awake or waking here (the live-entry check `begin` makes first). A positive cache hit: its ref. A negative hit: "". A miss: one `ReadLock` (single-flight per host); an unexpired HA owner with another `Ref` sets the entry and returns it; anything else sets the 10 s negative entry and returns "". A read error returns "" and caches nothing.
  - `func (a *Service) NoteForward(host string, res edge.ForwardResult)`: `ForwardUnreachable`, `ForwardNotInView`, `Holder "none"`, and `Status` 503 with `Holder` "" drop the entry; a `Holder` ref sets it.
  - `var _ edge.HAForwarder = (*Service)(nil)`.
  - `holderCache` with `get(host) (ref string, positive, found bool)`, `set`, `setNegative`, `drop`; 50,000 entries (oldest evicted), 1 h and 10 s lifetimes, `now` seam.
  - A successful acquire drops the host's entry.
  - For an HA route (`rt.HA`) and a request with `edge.HopVerified(r)`, at every refusal exit (`serveWakeError` and the early fence refusal at `activator.go:~5966`): `errLeaseHeld` → 503, `Retry-After: 1`, `X-Carlos-Holder: <ref of errLeaseHeld.holder>`, the existing body; every other refusal → today's answer plus `X-Carlos-Holder: none`. Cancellation keeps today's behaviour. Legacy routes are unchanged.

- [ ] **Step 1: Write the failing tests** (HA lease fakes as in `hatakeover_test.go`, a fake store counting GETs):
  - `TestForwardTargetNamesTheHolder`: lock held by `box/v1;ref=b;iid=i-b;pid=7;ha=1`, unexpired → "b", one GET; again → "b", no GET.
  - `TestForwardTargetServesHere`: awake here → ""; a release marker → "" and a negative entry (a second call within 10 s makes no GET; at 11 s one GET); a legacy route → "" with no GET.
  - `TestForwardTargetSingleFlight`: 20 concurrent misses → one GET.
  - `TestHolderCacheDroppedOnUnreachable`, `TestHolderCacheFollowsHolderHeader` ("c" sets, "none" drops), `TestHolderCacheBounds` (50,001 sets keep 50,000; 61 min reads absent), `TestTakingTheLeaseDropsTheEntry`.
  - `TestHoppedHeldAnswersWithTheHolder`: a verified hop, held by "b" → 503, `Retry-After: 1`, `X-Carlos-Holder: b`; held by this box's own ref (previous process) → the same with its own ref.
  - `TestHoppedOtherRefusalsSayNone`: an HA verified hop with a config refusal, a lease refusal, a wake timeout and the early fence refusal → today's status and `Retry-After`, plus `X-Carlos-Holder: none`.
  - `TestLegacyHopUnchanged`: a legacy verified hop held elsewhere → today's 503 and `Retry-After`, no `X-Carlos-Holder`.
  - `TestHolderCacheDroppedOnHeaderless503`: `NoteForward` with `{ForwardDone, 503, ""}` drops the entry; `{ForwardDone, 200, ""}` keeps it.
  - `TestScheduledTickNeverForwards`: `ServeScheduled` for a host held by "b" → today's answer; `ForwardTarget` not called.
- [ ] **Step 2: Run** `nice -n 19 go test ./internal/activator -run 'TestForwardTarget|TestHolderCache|TestTakingTheLeaseDrops|TestHopped|TestScheduledTickNeverForwards|TestLegacyHopUnchanged' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.** Replace the "mesh seam" comment at `activator.go:~6013` with one line pointing at `haforward.go`.
- [ ] **Step 4: Run** the Step 2 command and `nice -n 19 go test ./internal/activator -run 'HA|SameBox|Takeover|Lease' -count=1`. Expected: PASS.
- [ ] **Step 5: Commit** `region-ha p1b-2: the activator names a holder to forward to`.

### Task 4: Wiring and builds

**Files:** test `internal/host/` (the nearest agent-wiring test).

- [ ] **Step 1: Write the test** `TestAgentActivatorForwards`: the activator the agent hands the edge (`agent.go:724`, `act = svc`) satisfies `edge.HAForwarder`; with no activator configured, the edge gets none and forwards nothing.
- [ ] **Step 2: Run** it, then the three builds and the linux/arm64 size. Expected: PASS, under 64,000,000 bytes.
- [ ] **Step 3: Commit** `region-ha p1b-2: wiring check`.

### Task 5: Dev drill. Needs Paul's go before anything touches dev.

Release dev-only as the README and the roll-order rule say. Log UTC times.

- [ ] **Step 0: Pre-check the view.** leo's and sophie's edges files carry the same non-empty `data_bucket` and the same `secrets_key_fp`. In mid-October leo had no `CARLOS_SECRETS_KEY` while sophie did; if they still differ, copying the dev secrets key to leo as dennis got it (2026-10-15, SSM path) needs Paul's go, and forwarding stays refused until then.
- [ ] **Step 1: Forward.** `hapair-a1` awake on leo; 20 requests through sophie's address. Expected: 20 × 200 from leo's instance; sophie reads `lock.json` at most once.
- [ ] **Step 2: One owner.** Leo's usage for the 20 requests counts 20; sophie's counts 0.
- [ ] **Step 3: Holder dies.** `systemctl kill -s KILL carlos-edge` on leo, probes through sophie every 0.5 s. Record: the 503 `Retry-After: 10` window (the unit restarts in about 1 s), and when 200s resume after leo's same-box re-take (P1a waits for its lease to expire).
- [ ] **Step 4: Report** on amadan #421.

## Census

Agent-run changes only: `make census-card`, CLAIMS, `make census-propose`, cross-model reviewer. If 9B8 reports a changed digest, add a re-pin layer as `fresh_box_446_census_test.go` did.

## Spec gaps and follow-ups

- §6.3 placement and the over-capacity alert: P1b-3. §6.5's retry: later.
- **Regional names** keep today's answer on a box that is not the holder; same-region forwarding for them is a later slice.
- **Cross-region requests** for an HA host backhaul to the box the fold elects as home. If it is not the holder, the hop is answered 503 `Retry-After: 1` with `X-Carlos-Holder` and not forwarded on: no worse than today. A far edge using the holder is the §6.5 slice.
- **Roles, `booting`, the serving latch, the lifecycle hook, hairpin:** P3.
