# Region HA G3 fixes — plan

Branch `region-ha-g3-fixes` from origin/main cf762224. Spec:
`docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md`
(§7.4 scan and import, §9.3 after confirmation, §9.4 expiry), the two-box
spec `2026-10-15-region-ha-two-box-regions-design.md` (line ~294: per-box
latency steering stays off) and the nearest-region spec
`2026-10-01-nearest-region-default-design.md` (:637, :945 pooled defaults).
Evidence: the G3 flagship log (13:00-13:45Z 2026-11-07). Root-cause notes
from read-only investigation are in the SDD workspace `inv/` (f4.md,
departure.md, f2-f1.md); each task brief below carries what it needs.

## Global constraints

- Never rebase. Small commits; subjects < 80 chars; gofmt clean.
- Local tests: run the FULL test set of each package you touch
  (`go test ./internal/<pkg>/ -count=1`), not only `-run`; cross-package
  census/inventory tests (e.g. `TestGroupNameClassCensus`,
  `TestPlan14RootReadCensus` in internal/provision) must stay green or be
  reported. Socket-binding packages (host, edge, activator) need
  `TMPDIR=/tmp/g GOFLAGS=-buildvcs=false` (mkdir -p /tmp/g). GOCACHE default.
- Production-wired witnesses: acceptance tests go through real constructors
  and the real entry point a running box calls, not stand-ins of the seam
  under test.
- No AWS calls, no release, no apply.
- No copy changes beyond log lines; user-facing strings unchanged unless the
  task says so.

## Task 1: steering never targets pool-only boxes, and one bad change cannot wedge the converge (G3-F4)

Cause (internal/steering): `armedEdges` (steering.go:~119) accepts any edges
file with an EIP and an AWS-region-shaped `region`; the file reader (~:73)
never reads `serves_shared_pool`. Group members (`serves_shared_pool:false`,
`named_pools:[ha]`) became latency targets in us-east-1 beside the fixed box
adi, and Route 53 allows one latency RRSet per (name, type, region).
`applyChanges` (route53.go:~930-952) sends chunks of 100 and stops at the
first failed chunk (later chunks and the health-check cleanup never run), so
every 5-minute pass failed on chunk 0-100 of 135. Nothing enforces one
latency target per (name, AWS region); the test fake `validateZone`
(route53_test.go:~81) does not model the rule either.

Do:
1. Membership: read `serves_shared_pool` (`*bool`) in the edges reader; an
   edge that publishes `false` is never a steering target (log once per
   pass which refs were skipped and why). Absent field = keep (older boxes).
   Do not key on the `g-` name shape.
2. Invariant, enforced in ONE place before building changes: at most one
   steering target per AWS region. When several qualify, keep the one an
   existing latency record in that region already points at (stability);
   otherwise the lowest box ref. Log the dropped refs loudly (error level).
3. Resilience: a failed chunk must not stop the others. On
   InvalidChangeBatch, bisect the failed chunk down to the single offending
   change(s), apply the rest, and log each refused change with its name,
   set identifier and Route 53 message; deletes keep their order before
   upserts within a chunk. The health-check cleanup runs whatever happened
   to the record chunks, but never deletes a health check a surviving
   record still references. Report the converge as partially failed (error
   returned or counted) so it is visible.
4. Test fake: make the Route 53 fake apply each ChangeBatch atomically and
   reject a second latency RRSet for the same (name, type, region) with
   InvalidChangeBatch, as Route 53 does.
5. Production-wired test: extract the closure the housekeeper loop runs
   (internal/host/steering_loop.go:~237-241) into a named function that the
   loop and the test both call. Build the G3 world: fixed box adi (us-east-1
   EIP, shared pool), three group-member edges files (serves_shared_pool
   false, named_pools [ha], one of them the dead member), plus enough
   steered hosts that the first pass needs ~135 changes. Assert: on the
   unfixed membership the fake would refuse (prove the fake enforces the
   rule with a direct test); with the fix, the first pass converges, writes
   no record or health check for any g- ref, and a second pass writes
   nothing. Separate test: a world with one conflicting change among 135
   applies the other 134 and logs the one.

Files: internal/steering/{steering.go,route53.go,*_test.go},
internal/host/steering_loop.go (+ test). Review: own Opus review (DNS of
every tenant).

## Task 2: a departure waiting out a dead holder's lease finalizes promptly (G3 departure)

Cause (internal/host/hadepartures_scan.go, `ScanPass`): the walk covers the
whole deployment inventory (~260 records on the flagship, 32 per page = 9
pages). A dead-owned, unexpired lock (:258-262) correctly sets `NotBefore`
and counts as Unresolved, but `Unresolved` is cumulative across the walk
(:294), so every later page ends `retryScan(..., "scan", page=true)` which
maps to `"blocked"` (:312, :328-330), takes the failure backoff ladder
30 s/1 m/2 m/5 m (internal/registry/ha_journal.go:487-497) and pages
("Duties ... have not been recovered", hourly). Completion then needs a
clean walk plus an independent rescan walk. On the flagship the dead file
was still present 55 minutes after termination. Waiting for expiry is
correct (spec §9.4); treating the wait as a failure is the bug.

Do:
1. Track lease-expiry waits separately from real blockers in the scan
   state (e.g. `Waiting` and the earliest `NotBefore`), reset wherever
   `Unresolved` resets (:132, :303).
2. A page whose only unresolved items are waits ends with code `"scan"`
   (no backoff, no page, RetryCount reset): the walk keeps moving at 30 s.
3. At walk end with only waits left: no page, code `"scan"`, next attempt =
   max(now + 30 s, earliest NotBefore + small margin) so the next walk
   starts right after expiry.
4. Unchanged: adopt-before-delete; a validated higher-generation successor
   (a peer's takeover by expiry) counts as recovery (:218-235); real
   blockers still back off and page.
5. Production-wired test through `armHADepartures`/the real journal,
   `ValidateSuccessor` and `Adopt` (see `testDepartureWiringImportMode` in
   hadepartures_production_test.go): inventory of ~100 records (more than 3
   pages; the others have no lock in the data bucket), the HA host on page 1
   with lock.json owned by the dead bound group ref, HA owner, expiring in
   15 min; a test clock that runs a pass ONLY when the departure's
   next_attempt is due. Variants: (a) a bound peer takes the lock over at
   expiry + 5 s (gen+1); (b) no takeover, the scanner adopts after expiry;
   (c) the successor is unbound: stays unresolved, backs off and pages.
   For (a) and (b) assert: nothing adopted or deleted before expiry; no page
   and no `blocked` while only waiting; then phase complete, the edges file
   deleted on its ETag, the SQS receipt acked, within 2 × pages × 30 s +
   1 min of expiry. This test must fail on cf762224.
6. Repeated fault family (departures not finalizing: G2 W3, G3): state the
   invariant in a comment at the decision point — "a departure finalizes
   within a bounded time after every dead-owned lease has expired, unless a
   real blocker exists, and never deletes the edges file before every
   dead-owned host is adopted or superseded" — and add ONE seeded
   simulation (deterministic seeds, default ≤ 200 seeds, `-short`-friendly)
   over random inventory sizes (1-300), random lease states per host (none,
   released by dead box, dead-held unexpired with random expiry, peer
   takeover after expiry, unbound successor), random page positions,
   checking both halves of the invariant.

Files: internal/host/hadepartures_scan.go, internal/registry/ha_journal.go
only if the retry API needs the explicit next time, tests in internal/host.
Review: own Opus review (termination path).

## Task 3: a pooled app's instance auto-create honours the app's HA region (G3-F2)

Cause: internal/console/apiinstances.go:~1814-1825 applies the app's region
default only when `m.Pool == ""` (nearest-region spec :637, written before
`ha_pools`). `carlos deploy` auto-create of a pooled HA app (app region us,
pool ha, us has `ha_pools:[ha]`) therefore created a home-region legacy
record nobody serves.

Do: when the request has no region and the manifest names a pool, apply the
app's region if and only if that pool is listed in that region's
`ha_pools` (strict: `len(s.haPools[r]) > 0 && contains`; do NOT reuse
`haCreate`, which is true for any pool when a region has no list). Everything
else unchanged (a pooled app whose region does not list the pool stays on
home as today). Add a small helper next to `haCreate` (seedmove.go). If the
region-guess endpoint reports `pooled` for such an app, make it use the same
predicate so the CLI and the door agree. Tests in internal/console
(regiondefault_test.go, apiinstances_test.go, hacreate_test.go): pooled +
ha_pools → region us, stamped HA; pooled with a pool not in the region's
list → unchanged; explicit region still wins. Census: the console create
path may be in the root-read census; run internal/provision's census tests.

Review: covered by the whole-branch review.

## Task 4 (if small): startup HA ingress does not hold admission on transient record re-reads (G3-F1)

Evidence: on adi (74 hosts) the startup HA ingress pass
(internal/host/haingress.go:~145, 4 attempts each bounded by
`haIngressStartupAttempt = 5 s`, :141) failed twice with "incomplete record
view" after `RecordView.Refresh` (internal/provision/recordview.go:~179)
left 8 failed scopes pending "until the next refresh"; admission opened 57 s
after start. The coupling to admission (`Reconciled`, agent.go:~2150) is via
the shared `reconcileMu` and the shared view; it is not proven.

Do: first write a test that reproduces the delay mechanism (a view with ~80
scopes where a few reads fail once): show how many refreshes the startup
pass needs today. Then: (1) inside `Refresh`, retry the scopes that failed
once more within the same call while the context has time; (2) size the
startup attempt deadline to the record count (e.g. 5 s + 50 ms per scope,
capped at 20 s). If the test shows admission is not gated by this path at
all, stop and report instead of changing it.

Files: internal/provision/recordview.go, internal/host/haingress.go (+
tests). Review: whole-branch review.

## Additions (Paul adopted the step-back plan, 2026-11-07 ~16:20Z, via 8a3d302)

Review rounds so far: R1 whole-branch (Fable) READY; R2 fix-wave re-review found
one P1 (reverted); the additions below are reviewed in R3, the last round.

## Task 5: audit every reader of control/edges/ and write the rule into the spec

Every subsystem that reads edges files met its first group member (`g-`
file: named_pools only, serves_shared_pool false, 0 hosts, accepts_inbound
true) on the flagship and several broke (steering F4, W2b housekeeper, W3
departures, hostname history, hosts-used floor). Do:
1. Audit (read-only, separate step): list every reader of `control/edges/`
   (steering, domains/aliases, wildcard certs, departures, hosts-used and
   hostname history, forwarding/backhaul and the holder cache, housekeeper,
   metrics, console capacity observation, anything else; find them by code
   search, not by this list). For each: file:line, what it uses the files
   for, what it does today with a group member's file and with a dead
   member's stale file, the rule (member-aware: must treat members
   specially, and how; or member-blind: correct for any box), and whether
   today's code is right.
2. Fix every reader the audit rules wrong, with a test each.
3. Spec: add a section to
   docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md
   ("Readers of edges files") with the audit table and the rule for future
   readers (a new reader must state which it is, and a group member's file
   must never be assumed to carry hosts, aliases, steering eligibility or
   housekeeper candidacy).

## Task 6: a terminated member retires without a full inventory walk

Target: a terminated member with EC2 proof and a released or expired lease
retires (edges file deleted, receipt acked) within 5 minutes under write
churn, on a ~260-record deployment with several departures pending.
Locks a dead box can own or have released live only in its data scope's
bucket (`instances/<host>/lock.json`). At the start of each walk (after the
departure's ObservedAt), list that bucket's lock objects once; inventory
records with no lock object there are covered without a read and do not
count toward the 32-read page budget; previously seen hosts are always
read. If the listing fails (e.g. AccessDenied), fall back to today's full
walk and log it once. Check the box roles' IAM (fixed boxes and group
members) grants s3:ListBucket on the data bucket for `instances/`; if not,
add it in infra modules (not applied here) and say so. Production-wired
test: 260 records, one HA host, dead lease expired or released, one write
every 30 s, three departures pending: finalize ≤ 5 min after proof. Keep
the safety invariant and the seeded simulation (extend it with the listing).

## Task 7: flagship-shaped replay test

A production-wired replay over an anonymised flagship-shaped world: 4 fixed
boxes (home ie ~320 hosts, us/au/uk ~75 each), ~70 steered names, ~60
custom-domain aliases, per-account wildcards, 3 `g-` member files in one
region (one terminated, with EC2 proof and an expired lease), run through
the real steering, domains/aliases, departures and hosts-used passes for
several cycles under record-write churn. Assert: no invalid steering change
(Route 53 fake enforces the regional latency rule and atomic batches), no
member ever a steering target, aliases stable (no alias removed or moved),
wildcards unchanged, hosts-used/hostname history unaffected by members,
the dead member retired within 5 min. Shapes: anonymised templates of a
real fixed-box and member edges file in the SDD workspace `shapes/`.
Never use tenant names.

## Task 8: flaky console perf budget

`TestPerfWriteRoutesMeetTheBudget` (internal/console/perfwrites_test.go
~:350) failed on CI at 82b30f05 ("ship: median 543.8 ms ... budget 500ms")
with console code that passed twice before: a wall-clock budget on a shared
CI worker. Make it robust without hiding regressions (e.g. assert the S3
request counts it already measures and keep wall-clock as a generous
guard, or take the best of several runs).

## Task 9: region-host accepts an existing alerts topic (8a3d302, rides v0.34.21)

The flagship gets a permanent `carlos-flagship-us-ha-alerts` topic outside
the module (carloku-infrastructure PR #34). Today the only safe setting is
`alerts_email = ""`, which leaves every group alarm without an action, and
the G3 topic was destroyed with the group before its email was confirmed.
Add an input `alerts_topic_arn` (default "") to infra/modules/region-host:
when set, every alarm and rule that today targets the module's own alerts
topic (group alarms: capacity, clock, clock-missing, memory,
suspect-holder, termination queue; the launch-failed EventBridge rule
target; and the fixed-mode alarms in main.tf that use the same topic)
targets that ARN, the box's publish permission (alert_publish.tf) covers
it, and the module creates NO topic, subscription or topic policy. Setting
both `alerts_topic_arn` and `alerts_email` is refused by a validation with a
clear message. `alerts_email` keeps today's create path unchanged. The
alerts-topic output returns the ARN in use. Module tofu tests
(infra/modules/region-host/tests) for both paths and the refusal, in both
fixed and group mode; existing tests unchanged. README of the module
updated. No apply.
