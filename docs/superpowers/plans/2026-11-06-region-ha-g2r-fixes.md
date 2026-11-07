# Region HA G2-rerun fixes (W1-W4; W2b pending ruling)

Branch `region-ha-g2r-fixes` from origin/main 98c43eea. Spec:
`docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md`.
Evidence: G2 rerun log (agent manager 8a3d302's cache, lines 33-58).
Investigation (file:line evidence for every task):
`docs/superpowers/notes/2026-11-06-region-ha-g2r-investigation.md`.

## Global constraints

- Single writer: only the lease holder serves an HA instance; every
  receiver re-checks the lease. Nothing here changes placement or the
  proof conditions.
- One forwarded hop ever, except the spec §6.5 single follow to a named
  holder. A connect failure (no request byte written) is not a hop.
- A holder named in `X-Carlos-Holder` is trusted only after validating it
  against the region's view (§4.3); an app-set header is already stripped
  (`stripAppHolder`) and must stay stripped.
- Serving a cert is never gated; ordering is (certsync.go header,
  wildcard.go:105-111).
- No new per-box S3 polling. One extra full record walk per departure is
  allowed; note it.
- Production-wired tests: real edges/registry/RecordView over a dir store,
  not mocks of the code under test. Local runs: touched packages with -run.
- Log lines are diagnostics (no copy review); docs prose gets the copy pass.
- No spec ruling changes in T1-T6.

## Task 1: W2a: serve a mirrored wildcard without a DNS provider

Files: `internal/edge/wildcard.go`, `internal/edge/devbox.go`, tests.

- `newWildcardFromEnv` (wildcard.go ~877): when `dnsProviderFromEnv`
  returns nil AND the box is gated (`e.issuer != nil`; `armCertIssuance`
  clears it when there is no store/mirror), build the manager with
  `dns == nil` and log `edge: wildcard certs on, serve only (<reason>);
  this box cannot order wildcards`. Ungated boxes keep returning nil
  (today's single-box behaviour).
- `passWithClock`: before `w.issuerGate()`, a `dns == nil` manager loads
  and serves but never reaches `obtain`; it stands down with a
  rate-limited line in the style of `logStandDown`. If the gate IS held
  and dns is nil, log once per pass window a warning that this box holds
  the issuer lease but cannot renew wildcards.
- `devbox.go:190-195`: keep refusing when no provider: `w == nil || w.dns == nil`.
- Tests: (1) production-wired: edge with real dir store, issuer gate false,
  no DNS env, wildcard PEM in the mirror/cache; real TLS chain
  (`wrapGetCertificate` + mirror); handshake SNI `x.<parent>` gets CN
  `*.<parent>`. Must fail on 98c43eea. (2) gate true + dns nil: `obtain`
  never called, no panic, warning logged. (3) ungated + no DNS: nil.
  (4) devbox with no provider still refuses.

## Task 2: W4: cross-region backhaul follows the named holder once (§6.5)

Files: `internal/edge/edge.go` (`backhaul`/`backhaulTo`/`hopTo`),
`internal/edge/holderview.go` and/or `homemap.go`, tests.

Root cause: dennis backhauls a pool host to the first region box in
sorted edges-file order (`homemap.go:862`, `edgesfile/dial.go:24-40`);
that box answers `answerForwarded` 503 Retry-After 1 `X-Carlos-Holder`
(`activator/haforward.go:313-324`) and `backhaulTo` relays it verbatim.

- For GET/HEAD with no body, or an upgrade that has not switched: on a
  503 carrying `X-Carlos-Holder` = ref (not `none`, not the dialed box),
  re-hop once to that holder. Implement via `ModifyResponse` returning a
  sentinel error and the `ErrorHandler` re-hopping (ReverseProxy closes
  the first body), or an equivalent that never writes the first 503 to
  the client.
- The holder must pass a new region-view check (e.g.
  `homeMap.boxInRegionView(ref, region)`): holder file has the same
  Region, Placement and DataBucket as the dialed box's file, is
  `HomeEligible()`, and is fresh (same freshness bound the home map uses).
  `boxInView` (holderview.go:33-59) only accepts the caller's own region;
  do not loosen it, add the cross-region variant.
- Bounded per-host memory on the backhauling side: host -> holder ref,
  TTL 10 min, bounded size; dropped on dial failure to it, on a 503
  naming someone else or `none`, or when the holder leaves the view.
  Later requests for the host (POST included) dial the remembered holder
  first.
- Never a third hop: the holder's own 503 is relayed.
- Tests (real edges both ends, far end answering through the real
  `answerForwarded`): GET followed once -> 200 from holder; POST not
  followed but the next POST goes to the remembered holder; holder
  outside region view or `none` -> no follow; holder's own 503 relayed,
  no third hop; app-set `X-Carlos-Holder` cannot steer the hop.

## Task 3: W3: backhaul tries another candidate on connect failure

Files: `internal/edge/edge.go`, `internal/edge/homemap.go`, tests.

- In `backhaulTo`, the dialer marks connect errors (as
  `forwardConnectError` does in forwardha.go). On a connect failure (no
  request byte written), try once the next eligible box for the same name
  (another serving claim / home candidate in the same region view),
  excluding the failed one. Safe for any method because nothing was sent.
- Mark the failed box suspect in the home map for 60 s so selection
  prefers another eligible claim meanwhile (never drops the only claim).
- No retry after connect. Non-HA single-home hosts with no second
  eligible claim behave as today.
- Interplay with Task 2: a remembered holder that fails to connect is
  dropped and selection falls back to the normal choice (one fallback).
- Tests: two far boxes advertising the same HA host, first one
  blackholed via a dial seam: GET and POST served by the second; a
  failure after connect gives 502 with no retry; suspect expires.

## Task 4: W3: departure scan gets a fresh inventory promptly

Files: `internal/host/hadepartures_scan.go`, `internal/host/hadepartures_wiring.go`
(or where `armHADepartures` lives), `internal/host/changeindex.go`, tests;
optionally `internal/sim/regionha/duties_model_test.go`.

Root cause: scan and `complete` need `inv.FreshAfter(d.ObservedAt)`
(`hadepartures_scan.go:138`, `:435`); `SourceReadStartedAt` moves only on
a full RecordView rebuild (`provision/recordview.go:261`): boot or the
30 min +-10% backstop. Dead members' edges files stayed up to ~33 min
(observed 10 min).

- Give the controller a `RequestInventory` hook set in `armHADepartures`.
  When a departure is blocked only on `!FreshAfter`, trigger one full
  rebuild (the existing backstop path), at most once per departure per
  60 s. I3 unchanged: the scan still needs a full walk after the evidence.
- Do not change the incremental Refresh contract.
- Tests: production `Controller` with real registry and real RecordView
  over a dir store, change index quiet, departure enrolled after the last
  rebuild: edges file deleted within ~2 steps after the nudge (fails on
  base: waits for backstop); rate limit holds.

## Task 5: W1: withdrawal proof logs its cause and retries promptly

Files: `internal/activator/poolwithdrawal.go`,
`internal/provision/poolwithdrawal.go`, tests; optionally
`internal/instancectl/server.go` (follow-up 12).

- `poolWithdrawalPendingError` gains an optional wrapped cause; log
  `cause=%v` at `proof_finish`. Codes unchanged.
- Backoff for a pending code: 30 s first, doubling to the current 5 min
  cap, per host, reset on success.
- Follow-up 12 (only if small): instancectl `probeLoop` re-probes after a
  failed probe on a short backoff (e.g. 15 s doubling to `ProbeEvery`).
- Tests: through the real reconcile path with `TenantStartAllowed`
  false then true: withdrawal finishes within ~1 min and the log names
  the cause.

## Task 6: docs

- `docs/region-ha-runbook.md` group section: required regional SSM
  parameter `CARLOS_WILDCARD_DOMAINS` (same value as the region's fixed
  boxes), why it is not derived, and that `CARLOS_DNS_PROVIDER` is not
  needed on members after Task 1.
- Follow-ups note: add W1-W5 entries with status; W5 (lease-renew blip
  latches loss) recorded for later design, not built.

## Task 7: W2b (WAITING on Paul's ruling, separate final commit)

Group members (`groupReferenced`) never contend for the housekeeper
lease (`housekeeper.go:181-202` -> `housekeeperNever`). Amends spec §7.2,
§17. Build only after the ruling.
