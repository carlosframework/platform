# Region HA G2 follow-ups

These items remain after the G2 fix branch. The agent manager owns each item
unless another owner is named. Evidence labels F-A through F-E and T1 refer to
`/home/paulca/.cache/region-ha-next/G2-FINDINGS.md`. That analysis uses v0.34.7
line numbers; the code paths below name the current files.

1. **F-A: cancel and join S3 work on stop.**
   Owner: agent manager. Trigger: before G5.
   Evidence: findings F-A; `internal/lease/release.go` calls `SyncAndWait`;
   Litestream `Replica.Sync` waits for `syncMu` without context cancellation.
   In-flight background sync uses the DB context and a 24 h HTTP timeout.
   `internal/activator/hafiles.go` has an unbounded `<-done` in `stopFiles`.
   Finish: cancel and join replica sync and file publishers before release,
   with a witness for blocked work. Never abandon publishers.

2. **F-E: recover drill access and retain journals.**
   Owner: agent manager. Trigger: the next partition drill.
   Evidence: findings F-E and the lost holder journal in drill 4.
   Finish: the harness restarts `amazon-ssm-agent` at fault expiry. Ship the
   `carlos-edge` journal off-box during drills through the CloudWatch agent,
   or copy it to S3 before termination. Verify access recovery and journal
   retention after the fault and termination.

3. **F-B: withdrawal shapes left pending by design.**
   Owner: agent manager. Trigger: a request to support these shapes.
   Evidence: `internal/activator/poolwithdrawal.go` and
   `internal/provision/poolwithdrawal.go`. Pending cases include any HA row
   with timer or duty state, a successor that consumed the marker before
   observation with no local clean record, missing or deleted instance
   records, unsupported owners, and a static-only box without an activator.
   There is no live-box duty transfer. The operator path today is to leave
   the host fenced: it no longer serves or advertises.
   Finish: a live-box duty transfer design and evidence that each supported
   shape can complete withdrawal without losing duties or dropping an
   unfinished stop/release handle.

4. **F-B: crash recovery on an ineligible holder (review P3-3).**
   Owner: agent manager. Trigger: the card/runbook update before another
   drill with a previously ineligible holder.
   Evidence: findings F-B, the ineligible box's generation 207, and dispatch review P3-3.
   An ineligible box that crashes while holding an HA lease has no automatic
   recovery. It may not re-take the lease. Eligible peers need EC2 termination
   proof while that box is still live.
   Finish: the card/runbook tells the operator to restart it cleanly for a
   clean release, or terminate it. Neither route relaxes pool eligibility.

5. **T1: instrument termination before changing shutdown.**
   Owner: agent manager. Trigger: before changing stop order or
   `TimeoutStopSec`; resolve before G5.
   Evidence: findings T1; `internal/host/units/carlos-instance-gen@.service`
   has `After=carlos-edge.service`. The drill 1 and 2 journals were lost.
   Finish: run an instrumented terminate drill with retained journals, then
   use that evidence to decide any ordering or timeout change.

6. **F-A: an unexpired lease still permits forwarding to a hung holder.**
   Owner: agent manager. Trigger: a later forwarding-latency investigation.
   Evidence: `internal/activator/hacache.go`,
   `internal/activator/haleaseloss.go`, `internal/edge/forwardha.go`, and the
   F-A controller ruling in the Task 12 dispatch.
   Silence suspicion no longer refuses a same-holder unexpired lease. A
   truly hung holder with a valid lease can still hang forwarded clients
   until expiry, as before this branch. The holder-side lost-lease 503
   covers the drill-4 case.
   Finish: measure the remaining hang and decide whether to measure the
   three seconds from `GotConn` instead of dispatch. Preserve the rule
   against replaying uncertain requests.

7. **Copy: revisit C1 in the next copy round.**
   Owner: agent manager. Trigger: the next shared refusal-copy review.
   Evidence: `/home/paulca/.cache/region-ha-next/g2fix/luna-result.md`, C1.
   Luna suggested: "This service is temporarily unavailable. Please try
   again shortly." The controller retained the existing approved C1.
   Finish: review the suggestion across existing pages before changing the
   shared `internal/edge/haingress.go` constant.

8. **Deferred minor: forwarding checks take the activator lock.**
   Owner: agent manager. Trigger: a routing-performance investigation.
   Evidence: `forwardTarget` in `internal/activator/haforward.go` takes
   `a.mu` and scans startup obligations on every edge decision, including
   non-HA routes.
   Finish: measure the cost and, if needed, reduce it while preserving
   startup and lease-loss refusals.

9. **Tooling: establish a usable OpenTofu gate.**
   Owner: agent manager. Trigger: the next infrastructure test-tooling pass.
   Evidence: `scripts/region_group_contract_test.py` fails with
   "fixed resource attributes changed from Task 2 base" under OpenTofu
   1.13.9 and AWS provider 6.57.1 on main `25ca6faf` too. This is pre-existing.
   Module mock tests need OpenTofu >= 1.13; 1.12.5 rejects indexed mocks.
   CI has no OpenTofu.
   Finish: resolve the baseline failure and provide a pinned, compatible
   toolchain with a recorded contract and module-mock test result.

10. **F-C: write fencing remains outside this branch.**
    Owner: agent manager. Trigger: before G5.
    Evidence: `G2-FINDINGS.md`, F-C, at the path above.
    Finish: complete the write-fence work and spec text required there.
    No new design is proposed here. The 300 s promise text is unchanged.

11. **G3 card: authorize and verify both US page sinks.**
    Owner: G3 card owner. Trigger: before G3, under its separately approved
    scope. Evidence: findings F-D and the Task 12 dispatch.
    Copy this card item verbatim:

    > Before G3, grant sns:Publish on the US group alerts topic <US group alerts topic ARN> to the US group role <US group role> and the US fixed box's role <US fixed-box role>. Configure and verify both page sinks against that same topic. Record the two identity-policy grants, preserve the CloudWatch/EventBridge topic statements, and verify page delivery under the separately approved G3 scope. Target the suspect log/page at L+10 under continuous probes and the alarm at L+12. Do not add ha to the US old box's CARLOS_POOLS.

    The IE dev grants are in pinfra PR #72, not merged or applied. Fixed
    boxes' sinks must be set to the group topic and read back.
    Finish: record the grants, sink readbacks and page-delivery evidence on
    the G3 card. L is the observed lease expiry.

12. **Instance-control: isolation probe at startup.**
    Instance-control's isolation probe caches a failed first probe for five
    minutes if the control service starts before the edge
    (`internal/instancectl/server.go`, `ProbeEvery`). Production socket
    activation avoids this ordering.

## Seeded escalation locations

If stopping rule 2 selects simulation, extend
`internal/sim/regionha/invariants_test.go` and `actions_test.go` for the
pool/wake/withdrawal family. Call the real predicate, acquire and placement
decisions. Use `internal/activator/hasuspect_test.go` for cache epoch
sequences, `internal/lease/renew_attempt_test.go` for renew/pause/late-ack
order, and `internal/activator/hasuspectholder_test.go` for expiry, owner and
generation sequences. Require fixed seeds and a failing mutation. A new
simulation does not reopen a closed review round.

13. **Startup scan cost (final review P3-4):** retry only the failed scan or alias pass, and skip HA startup scans when region HA is off or no HA records exist; owner: agent manager, trigger: the next startup-cost change.

14. **N1: advertise hand-added rows that serve locally.**
    Owner: agent manager. Trigger: the next edges-file filter change.
    Evidence: final whole-branch review round 2 (controller ledger);
    `internal/host/edgesfile.go:635`.
    The served-pool filter still omits hand-added rows outside those pools.
    A row that serves locally is therefore invisible to peers.
    Finish: scope the filter to `r.HA || r.Provisioned`. Verify that peers
    can see hand-added rows that serve locally.

15. **N2: preserve hand-added non-HA wake behavior.**
    Owner: agent manager. Trigger: the next ingress refusal change.
    Evidence: final whole-branch review round 2 (controller ledger);
    `internal/edge/haingress.go:88`.
    A hand-added hibernating non-HA row still gets the 503 refusal when
    the local ingress projection is zero.
    Finish: preserve legacy wake behavior for that case, with a witness
    that also preserves HA and provisioned pool refusals.

16. **N3: use consistent G3 card wording.**
    Owner: G3 card owner. Trigger: the next G3 card update.
    Evidence: final whole-branch review round 2 (controller ledger).
    Finish: use "the US old box" consistently throughout the G3 card.

17. **N4: measure repeated withdrawal registry reads.**
    Owner: agent manager. Trigger: the next withdrawal-cost change.
    Evidence: final whole-branch review round 2 (controller ledger);
    `PreparePoolWithdrawal` in `internal/activator/poolwithdrawal.go`.
    It re-reads the local registry once per completed job. The cost is small.
    Finish: measure the cost and reduce repeated reads if needed while
    preserving the completion checks.

## G2 rerun findings (W1-W5)

1. **W1: withdrawal cause and retry backoff.**
   Status: built in `b5ff2d50`. A pending withdrawal proof logs its
   underlying cause when available. Retry backoff starts at 30 s, doubles
   to a 5 min cap per host, and resets on success. Follow-up 12, `instancectl` re-probing after a failed startup probe, remains open.

2. **W2a: serve-only wildcards.**
   Status: built in `c7b1df8f`. Group members can serve mirrored wildcards
   without a DNS provider or token. Ordering stays with the issuer.

3. **W2b: group members as housekeeper candidates.**
   Status: built in `938991aa`, Task 7. Paul's ruling 2026-11-07 (W2b)
   at 00:22Z: group members never contend for the housekeeper lease.
   The election runs among fixed boxes. Spec §7.2 and §17 are amended.

4. **W2c: regional wildcard parents.**
   Status: documented in `docs/region-ha-runbook.md`, not derived.
   Investigation commit: `15118be9`. Group members require regional
   `CARLOS_WILDCARD_DOMAINS` with the same value as the region's fixed
   boxes. No allowed source lists those static parents without bypassing
   the current-set bound.

5. **W3: departure inventory and connect-failure fallback.**
   Status: the inventory nudge was built in `68082f7b` and corrected in `a5ecbe76`.
   The backstop loop performs an early full record walk for a departure waiting for fresh inventory. All departures share at most three early attempts during a fixed evidence window. The attempts are spaced at least 60 s apart.
   Connect-failure fallback was built in `39417638`. Before writing any request bytes, try one other eligible box in the same region view. For 60 s after a failed connect, prefer another eligible claim without dropping the only claim. Do not retry after connecting. Worst-case extra latency on a blackholed box is about two 5 s dial timeouts for one request, then that box is skipped for 60 s while another eligible box exists.

6. **W4: cross-region holder follow and memory.**
   Status: built in `445e881d`, corrected in `5ee6d6ae`.
   Under spec §6.5, a cross-region caller follows a named holder once
   after a 503 for a bodyless GET or HEAD, or a bodyless upgrade that has
   not switched protocols. The holder must pass the destination region's
   view checks. A bounded per-host memory cache keeps the holder for 10 min so later requests, including POST, dial it first. The holder's own 503
   is relayed without a third hop.

7. **W5: lease loss after a brief S3 failure.**
   Status: recorded for later design, not built. Since `98c43eea`, an S3 failure of about 30 s overlapping a lease renewal latches lease loss.
   The observed result is an unclean release and re-acquisition on the same box, with 20-40 s of 503 responses per host and no data loss. The open design question is whether a single missed renewal well inside the TTL should latch lease loss.

## P3 follow-ups from the final review

- withdrawal backoff restarts at 30 s after every row change (more record GETs; measure under N4)
- HeadroomFresh gates holder follow and fallback, confirm pool-box headroom cadence on dev
- certwarm skips names under wildcard parents when the issuer has no DNS provider (moot after W2b)
- serve-only boxes complete handshakes for unregistered one-label names (same posture as fixed boxes)
- serve-only journal prints "wildcard certs on" after the serve-only line
- a backstop walk over 60 s can start a second early round (within the cap)
- idle-connection race can drop one holder hint
- forwardConnectError dial wrapper not exercised by tests
- backhaulSuspect takes the homeMap write lock per backhauled request
- one host's TLS failure marks the whole box suspect with no log on first mark
- observeRegional counts a fallback twice and the log key merges follow and fallback
- No alarm when no fixed box contends for the housekeeper lease. Retention prune and domains reconcile stop, and a new deployment never mints its mesh key. A readiness or status check could flag a deployment with no lease holder.
- The housekeeper reads only the `CARLOS_BOX_REFERENCE` marker, while `systemleg.go` also accepts the `/etc` group marker. Boot checks keep them in agreement; do not relax them.
- `TestHousekeeperGroupNeverWritesLease` calls `hk.run` directly; use `startHousekeeper` to match the fixed-box case.
- Legacy ownerless names no longer use remembered holders; `farForward` now goes through backhaul (extra regional metric, 503 when the name is gone).
