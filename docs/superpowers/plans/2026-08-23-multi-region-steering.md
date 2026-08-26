# Multi-region ingress, plan 3 of 3: steering (spec Part 4)

> **For agentic workers:** REQUIRED SUB-SKILL: Use
> superpowers:subagent-driven-development (recommended) or
> superpowers:executing-plans to implement this plan task-by-task. Steps
> use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Ship spec Part 4 — the per-route `steering` opt-in, the Route53
latency-record + health-check converger, and the custom-domain steering
hostname — dormant until a deployment arms `CARLOS_STEERING_ZONE_ID`.

**Architecture:** `steering` is an additive record/registry field
(`"latency"` or absent), member-settable through the console door and
CLI, refused on non-shared-pool routes (v1 guardrail from the plan-2
ledger). A housekeeper duty (the one election) converges Route53: one
latency A record per steered host per armed edge (armed = present in
`control/edges/` with an EIP; SetIdentifier = box label; Region = the
edge's AWS region, an additive edges-file field), each bound to a
per-EIP HTTPS health check; withdrawal and health-check GC are part of
the same convergence. `edge.<apps-domain>` is the always-steered CNAME
target for custom domains. Task 1 first lands the two
MUST-BEFORE-STAGE-5 gates from plan 2's final review.

**Tech Stack:** Go; aws-sdk-go-v2 route53 service package (new direct
dep beside the existing SDK family); the edge-side `route53dns.go`
provider shows the house auth/client idioms; `release.Store` for state
reads. No DNSimple path for steering (Route53-only; both production
zones are Route53 — dated spec note in Task 8).

## Global Constraints

- Spec: `docs/superpowers/specs/2026-08-20-multi-region-ingress-design.md`
  Part 4 (as amended through main 920d599). Steering field values:
  exactly `""`(absent) and `"latency"` — a string, never a bool.
- **Writer-map rules**: nothing writes `control/serial` from a box; the
  DNS converger is a HOUSEKEEPER duty (Task 8 amends the spec's
  "console-driven" phrasing, dated — the console SETS the field; the
  elected housekeeper CONVERGES DNS; "never tofu-per-app" unchanged).
- **Registry column rule**: adding `steering` touches FOUR places
  (ALTER list, routeCols, scanRoute, Upsert) — currently 35 columns,
  becomes 36; `TestUpsertRoundTripsAllColumns` catches a miscount.
  **AMENDED (controller, 2026-08-23, on Task 2's review):** only
  `SnapshotFingerprint` rides routeCols — pin it. `Fingerprint` is a
  hand-curated reload-relevance set with NO steering consumer on the
  edge (the converger is a host duty reading bucket records directly —
  **corrected 2026-08-22, T8**: Task 6's review ruled the converger
  reads `provision.ListAllRecords`, never the registry; see that task's
  carry below and the spec's Part 4 amendment):
  steering stays OUT of `Fingerprint`, recorded as a deliberate
  exclusion in the unit-column idiom. Likewise `shapeMismatch` does NOT
  compare steering — it is a record-owned column (Channel/Environment
  precedent); comparing it can permanently refuse adoption for the
  exact case adoption exists for.
- **Wire-shape changes are additive**: `steering` and the edges-file
  `region` field are omitempty; records written before this plan parse
  unchanged (round-trip test on a pre-plan fixture).
- **Pool guardrail (v1, from plan-2 ledger)**: the door and CLI REFUSE
  `steering:"latency"` on a route whose Pool != "" — a steered
  non-shared-pool route would get latency records pointing at edges
  that structurally cannot serve it. Refusal text names the constraint;
  the per-pool-record-scoping alternative is a recorded future, not v1.
- **Dormancy**: with `CARLOS_STEERING_ZONE_ID` unset the converger duty
  returns immediately (log once at arm, then silent); setting the field
  on a route changes NOTHING until a deployment arms the zone. Every
  task states its inertness.
- Gate before every commit: `go build ./... && go vet ./... &&
  go test ./... -count=1`, `GOOS=darwin go build ./...`, `gofmt -l`
  clean on touched files, `-race` on packages with concurrency tests,
  env `GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off`
  (if /tmp fills: `go clean -cache`).
- Production channel names (`internal/release/laddercheck_test.go`)
  untouched. carlosTestEnv + scratch cmd.Dir for CLI-shelling tests.

## File Structure

- `internal/host/edgesfile.go` — Task 1 (seed `last` from bucket; fix
  the :124 heal-cycle comment; additive `region` field)
- `internal/edge/homemap.go`, `internal/edge/edge.go` — Task 1
  (stuck-state visibility)
- `internal/provision/provision.go`, `internal/registry/registry.go`,
  `internal/provision/reconcile.go` — Task 2 (the field, 4-place)
- `internal/console/apiinstances.go`, CLI `instances_cli.go`/`cli.go` —
  Task 3 (door + CLI + pool rail)
- `internal/steering/steering.go` + `route53.go` + tests — Tasks 4-6
  (desired-state builder, converger, fake-API tests)
- `internal/host/agent.go`, `internal/host/housekeeper.go` — Task 4
  (the duty loop, mintMeshKeyLoop's shape)
- `infra/modules/region-host/` — Task 7 (IAM)
- Spec + this plan — Task 8

---

### Task 1: The stage-5 gates (plan-2 final-review debts)

**Files:**
- Modify: `internal/host/edgesfile.go` (loop at ~:122-153; the :124
  comment; the pass's schema struct)
- Modify: `internal/host/edgesfile_test.go`
- Modify: `internal/edge/homemap.go` (`staleHopRefusal` ~:545-565)
- Modify: `internal/edge/edge.go` (the backhaul 502 ErrorHandler ~:1962)

**Interfaces:**
- Produces: the edges-file schema gains `"region":"<aws-region>"`
  (omitempty). **RULED (controller, 2026-08-23, superseding the original
  sketch):** the value is the AWS region (e.g. `eu-west-1`), NOT
  `CARLOS_REGION` (which is the CARLOS placement code, `ie` — Task 1's
  review caught the mismatch). Source: IMDS at loop arm
  (`/latest/meta-data/placement/region`, same token idiom as
  `readPublicIP`), overridden by `CARLOS_AWS_REGION` when set (testing /
  non-EC2). Empty on non-EC2 boxes → such an edge is unarmed for
  steering, which is correct (health checks target EIPs). Task 4's
  armed gate additionally validates the AWS-region pattern
  (`^[a-z]{2}(-[a-z]+)+-\d$`), never just non-empty. `edgesFileLoop` seeds its
  change-gate from the bucket at arm.

- [ ] **Step 1: failing tests** — (a) seed: pre-populate the fake store
  with a prior edges file, run one pass with identical registry state,
  assert ZERO writes (today it always writes on first tick); a pass with
  a transient blank EIP right after arm keeps the bucket's EIP (the
  restart-blip case from the final review). (b) region: the raw wire
  body carries `"region":"eu-west-1"` when the env is set, omits it
  when unset (extend the existing raw-body pin). (c) visibility:
  `staleHopRefusal` logs first-and-every-tenth per (box,host) like the
  file's partial-poll pattern; the backhaul ErrorHandler goes through
  `logThrottled` keyed `"backhaul-error "+box`.
- [ ] **Step 2: verify failures. Step 3: implement.** Seeding: at loop
  arm, Get `edgesFileKey(box)`; if present, unmarshal, recover the EIP
  for the hold AND recompute the change-gate body (marshal the fetched
  file with Generation cleared) into `last`. Fix the :124 comment (the
  heal cycle is this loop + the 30s mirror — the same correction the
  docs wave made in homemap.go). Region: read `CARLOS_REGION` once at
  arm (the domains loop's read-once precedent), thread into the pass.
- [ ] **Step 4:** `go test ./internal/host/ ./internal/edge/ -count=1`
  + `-race`. **Step 5: Commit**
  `host+edge: stage-5 gates — seeded edges gate, region field, stuck-state visibility`.

---

### Task 2: The steering field, storage to converge

**Files:**
- Modify: `internal/provision/provision.go` (Record struct + validation)
- Modify: `internal/registry/registry.go` (4-place column add +
  `SetSteering(host, steering string)` narrow UPDATE)
- Modify: `internal/provision/reconcile.go` (`routeFor`,
  `shapeMismatch`, `convergeOwned` carry it)
- Test: each package's existing suites + a pre-plan-fixture round-trip

**Interfaces:**
- Produces: `Record.Steering string json:"steering,omitempty"`;
  `ValidSteering(s string) bool` (`""` or `"latency"`);
  `Route.Steering` registry column (36th); `SetSteering`. Task 3's door
  and Task 4's desired-state builder consume all three.

- [ ] **Step 1: failing tests** — validation table (`""` ok, `"latency"`
  ok, `"Latency"`/`"geo"`/garbage refused); registry round-trip via the
  existing `TestUpsertRoundTripsAllColumns` extension; `Fingerprint`
  AND `SnapshotFingerprint` change when steering changes (pin, don't
  assume routeCols coverage); a record JSON written WITHOUT the field
  (pre-plan fixture, verbatim bytes from a current production-shaped
  record) parses and round-trips with `Steering == ""`.
- [ ] **Step 2-4: red, implement, green** (4-place rule; shapeMismatch
  gains the Steering case so a record edit converges the row;
  convergeOwned updates it via SetSteering). **Step 5: Commit**
  `provision+registry: the steering field — additive, 4-place, converge-owned`.

---

### Task 3: Setting it — console door + CLI, with the pool rail

**Files:**
- Modify: `internal/console/apiinstances.go` (PATCH handler — the
  existing CAS/`DerivesPaths`-rail shape at ~:649-768 is the idiom;
  steering joins the PATCHable set with its own rails)
- Modify: CLI (`instances_cli.go` verbs; follow the set-upstreams verb's
  shape for a `steering` verb: `carlos steering -app X -host H latency`
  and `... off`)
- Test: console API tests + CLI tests (carlosTestEnv rule)

**Interfaces:**
- Consumes: `ValidSteering`, `provision.UpdateRecord` CAS,
  `s.bumpSerial(ctx)` on success (console-mediated write — serial is
  CORRECT here; it is the box-side that never bumps).
- Produces: PATCH `{"steering":"latency"}` / `{"steering":""}`;
  refusals: invalid value 400; **Pool != "" 409** with body naming the
  v1 constraint ("steering requires the shared pool — pool-scoped
  steering is a recorded future"); route-kind refusals NONE (any served
  kind may steer — the spec's any-edge-any-app; home-boxed kinds steer
  via backhaul).

- [ ] **Step 1: failing tests** — door: set/clear round-trip + serial
  bump; invalid 400; pool 409 (fixture route with Pool set); CAS 409 on
  stale etag (existing idiom). CLI: verb round-trip against a fake
  console; refusal text surfaced.
- [ ] **Step 2-4: red, implement, green.** **Step 5: Commit**
  `console+cli: steering opt-in — member-settable, pool-railed`.

---

### Task 4: The desired state — steered hosts × armed edges

**Files:**
- Create: `internal/steering/steering.go` + `steering_test.go`

**Interfaces:**
- Consumes: records (steered routes) via `release.Store` listing the
  records prefix (the audit doc's enumeration recipe); edges files
  (armed set: box, EIP non-empty, region non-empty — an edge without a
  region CANNOT receive latency records, log-once and skip); the
  deployment's apps domain (`PLATFORM_APPS_DOMAIN` — already box env).
- Produces (pure functions, no AWS here):

```go
// A desiredRecord is one latency A record: name -> eip, keyed by the
// edge that serves it. SetIdentifier is the box label; Region is the
// edge's AWS region; HealthCheckRef ties it to the edge's check.
type desiredRecord struct {
	Name   string // fqdn, trailing-dot normalized
	EIP    string
	Box    string // SetIdentifier
	Region string // AWS region for latency routing
}

// desiredState folds steered routes × armed edges. The steering
// hostname edge.<apps-domain> is ALWAYS present when any edge is
// armed (custom-domain CNAME target). Non-shared-pool routes are
// excluded defensively (the door refuses them; the bucket may not
// have) with a loud log.
func desiredState(routes []registry.Route, edges []edgesFileView, appsDomain string) []desiredRecord
```

- [ ] **Step 1: failing tests** — table-driven: one steered host × two
  armed edges = two records with distinct SetIdentifiers/regions;
  unsteered host absent; edge with empty EIP or region skipped (logged);
  `edge.<apps-domain>` present whenever ≥1 edge armed, absent at zero;
  pool-carrying steered route excluded + logged; wildcard registry rows
  NEVER produce records (steering is per-concrete-host — a `*.parent`
  row with steering set is skipped + logged, spec's per-host DNS rule).
- [ ] **Step 2-4: red, implement, green (pure, no mocks needed).**
  **Step 5: Commit** `steering: desired state — steered hosts × armed edges`.

---

### Task 5: The Route53 converger

**Files:**
- Create: `internal/steering/route53.go` + `route53_test.go`
- Modify: `go.mod` (aws-sdk-go-v2/service/route53)

**Interfaces:**
- Consumes: `desiredState`; env `CARLOS_STEERING_ZONE_ID` (bare Z-id,
  validated like the region-host module's pattern; unset = dormant);
  AWS creds via the default chain (instance profile — same as the
  edge's route53dns.go, read its client construction).
- Produces: `Converge(ctx, client, zoneID string, want []desiredRecord) error`:
  - Lists current carlos-managed records in the zone (managed = name
    matches a steered set member OR carries the SetIdentifier scheme;
    NEVER touches records without a SetIdentifier — the zone's static
    records are out of bounds, stated in code).
  - Health checks: one per distinct EIP, HTTPS:443,
    FullyQualifiedDomainName = the steering hostname (SNI a cert every
    edge holds), IPAddress = the EIP, tagged
    `carlos-steering=<deployment-zone-id>`; GC checks no desired record
    references.
  - Upserts/deletes via ChangeResourceRecordSets batches (latency A
    records, TTL 60, HealthCheckId bound); deletes only records whose
    (name, SetIdentifier) is managed-but-unwanted.
  - Idempotent: a second Converge with identical want = zero API writes
    (the test asserts call counts on the fake).
- [ ] **Step 1: failing tests against a fake Route53 API** (an
  httptest-backed or interface-faked client — the SDK client is an
  interface-shaped dependency; define `route53API` with the four calls
  used and fake it; NO network): create-from-empty; add-an-edge;
  remove-an-edge (record + orphaned check GC'd); remove-steering
  (records gone, shared check retained while another host uses it);
  idempotency zero-writes; static-record in zone untouched.
- [ ] **Step 2-4: red, implement, green.** **Step 5: Commit**
  `steering: route53 converger — latency records + health checks, bounded to managed set`.

---

### Task 6: The duty — wiring the converger into the housekeeper

**Files:**
- Modify: `internal/host/agent.go` (a `steeringLoop` beside
  `mintMeshKeyLoop` — read that loop first; IDENTICAL shape: fleet-skip,
  openDeployStore, 5min+jitter ticks of
  `runHousekeeperDuties(housekeeperGate, convergeSteering)`)
- Test: `internal/host/` loop-arming tests (mirror the mesh-key loop's)

**Interfaces:**
- Consumes: Tasks 4-5; `CARLOS_STEERING_ZONE_ID` (unset → the loop arms,
  logs once "steering: zone unset — dormant", duty returns nil
  immediately); the store for edges files and (**corrected 2026-08-22,
  T8, per the review ruling below**) for routes too — the registry is
  NOT consulted; `provision.ListAllRecords` walks bucket records
  instead, because routes are not uniformly provisioned across boxes.
- Dormancy statement: on today's boxes the env is unset → one log line
  at arm, zero API calls, zero writes. With the env set but one box: the
  steering hostname + any steered hosts get single-edge latency records
  (harmless — same answers as today's static DNS, and the health check
  adds rung-2 withdrawal for steered hosts even single-box: state this
  in the report as the first REAL behavior).
- [ ] **Step 1: failing tests** — arming independence (no pubkey needed,
  fleet-skip, dormant-when-unset logged once); duty invokes Converge
  only when held (the housekeeper contract tests' shape).
- [ ] **Step 2-4: red, implement, green + -race.** **Step 5: Commit**
  `host: steering converger rides the housekeeper`.

---

### Task 7: IAM + attach guidance

**Files:**
- Modify: `infra/modules/region-host/variables.tf` + `main.tf` (new
  `steering_zone_ids` list var, same Z-id validation as
  `route53_zone_ids`; policy: `route53:ChangeResourceRecordSets` +
  `route53:ListResourceRecordSets` scoped to those zones, plus
  `route53:CreateHealthCheck`/`DeleteHealthCheck`/`UpdateHealthCheck`/
  `ListHealthChecks`/`ChangeTagsForResource`/`ListTagsForResource`
  (health checks are not zone-scoped — condition on the
  `carlos-steering` tag where the API supports it, and say plainly in a
  comment where it does not))
- Modify: `internal/console/apidomains.go` (attach guidance string:
  custom domains gain the CNAME-to-`edge.<apps-domain>` steering option
  beside the A-record guidance; apexes keep A-records — the spec's
  honesty rule, quoted)
- Test: guidance string test; `tofu validate`-style check is manual
  (module has no test harness — state it)

- [ ] **Step 1-3: implement + guidance test + gate.** **Step 4: Commit**
  `infra+console: steering IAM surface + custom-domain guidance`.

---

### Task 8: Bookkeeping + rollout notes

**Files:**
- Modify: spec (Part 4 rows → implemented-dormant with commits; the
  dated housekeeper-not-console DNS-writer amendment; Route53-only
  note; the pool-rail v1 note) + this plan's rollout notes.

- [x] Fill rollout notes from the ledger + these knowns: arming order
  per deployment = tofu apply (steering_zone_ids) → set
  `CARLOS_STEERING_ZONE_ID` on the box → verify the housekeeper's
  converge log → steer one guinea-pig host → dig from two vantage
  points; the stage-5 checklist from plan 2 consumed here (edges files
  present per armed box FIRST); the egress ruling request stays open
  (#-ref); Paul's applies rule (sessions blocked on tofu apply —
  commands ready-to-run); edges-file `role` over-claim note (steering
  reads the ARMED-EDGE set, not roles — unaffected, but read-local
  still wants the replica role first, restated).
  **RULED (2026-08-24), superseding this item's "egress ruling request
  stays open (#-ref)":** the T7 ruling landed — sender-side per-home-box
  in-flight cap plus home-box hop annotation, pricing deferred to Paul
  and absorbed by default. Authoritative text: the **Amendment
  (2026-08-24)** in Part 3 of
  `docs/superpowers/specs/2026-08-20-multi-region-ingress-design.md`.
  The arming checklist below is unchanged except for its ordering: the
  ruling's code must be rolled to every box of a deployment BEFORE that
  deployment arms a second edge, i.e. ahead of step 0.
- [x] Full gate; commit `docs: steering rollout notes`.

## Rollout notes (filled by Task 8 at execution)

This plan ships stage 4 (spec Part 4) dormant on single-box deployments —
nothing below is armed by merging this branch. It is the checklist and
open-questions list for the stage-5/6 rollout that follows, synthesized
from the SDD ledger (`progress.md`) across all seven implementation
tasks and their reviews, reconciling plan-2's (multi-region-backhaul)
rollout notes and constraints where they name Part 4 directly.

### Arming checklist (per deployment, in order)

0. **Prove the backhaul path on the dev/Kass deployment across two REAL
   boxes — plan-2 rollout note 3 — before any flagship arming.** This is
   a PREREQUISITE, not parallel work: nothing in either this branch or
   plan 2 (multi-region-backhaul) has run across two real boxes — Task
   6's two-edge e2e (`67de75f`) is in-process, with edges files written
   directly into a fake store, not a real cross-box network hop. Arm a
   second box on dev/Kass, verify checklist items 1–2 below hold LIVE
   (not just in a fake store), drive one real cross-box hop with
   `curl --resolve` against the far box's EIP for a host homed on the
   near box, and confirm the marker/XFF/one-hop behaviour Task 6 pinned
   in-process also holds over a real network hop. Flagship AU remains
   the first STEERING target once this proving ground has passed — it
   is the spec's designated low-stakes choice for steering specifically,
   not a substitute for proving backhaul over a real network first.
1. **Confirm plan-2's stage-5 checklist items 1–2 already hold for this
   deployment before arming steering at all** (consumed here, not
   repeated in full — see `2026-08-22-multi-region-backhaul`'s rollout
   notes): every box meant to be armed has published
   `control/edges/<box>.json` (`aws s3 ls
   s3://<control-bucket>/control/edges/` — one object per armed box,
   no gaps), and `control/edge-mesh-key` exists and every armed box's
   mirror has loaded it. Steering's desired-state fold only ever sees a
   box through its edges file (Part 4's `armedEdges`), so a box missing
   one is invisible to the converger exactly as it is invisible to the
   home map — it gets no latency records and answers no traffic, silently.
   Also confirm each edges file carries a non-empty `region` field, not
   just that the file exists: `armedEdges` requires the AWS-region shape
   too, so a box still running a pre-region binary folds to ZERO armed
   edges regardless of health, and with every edge unarmed the converger
   hits its own empty-set refusal instead of writing records — the
   alarming failure mode, not the informative one.
2. `tofu apply` with `steering_zone_ids` (and, per the IAM note below,
   `steering_record_names`) set for the deployment's region-host module —
   **Paul's applies rule**: tofu apply sessions are blocked on Paul
   running them; this plan does not run one. Have the exact command
   ready (module path + var values) so the apply is a single approved
   step, not a design conversation at apply time.
3. Set `CARLOS_STEERING_ZONE_ID` on **both units on both armed boxes** —
   the agent unit (converger duty + edge probe + wildcard parent, one
   process) and the console unit (custom-domain CNAME guidance). See the
   "two units" mechanism note below; a unit that misses the env stays
   silently on old behaviour, not broken, so this step has no error
   signal of its own — the next two steps are how you catch a miss.
4. Verify the housekeeper's converge log on whichever box holds the
   lease (`journalctl -g steering` — unanchored: the armed line is
   `agent: steering loop armed...` and a duty failure is `agent:
   housekeeper: steering converge: ...`, neither of which starts the
   journal line with `steering:`, so an anchored `^steering:` grep shows
   NEITHER; this is the canonical operator surface, not the
   housekeeper's own error log; see the duty-status mechanism note
   below) — expect the "steering loop armed... converges only while
   this box holds the housekeeper lease" line, then an actual
   convergence pass once records exist. (No `-u <unit>` above —
   confirm the agent's actual unit name on the box, e.g. `systemctl
   status carlos-edge.service`, before filtering the journal by unit;
   don't assume `carlos`.)
5. **Per-EIP wildcard verification BEFORE treating steering as live —
   this is a hard gate, not a nice-to-have.** For every armed EIP:
   `curl --resolve edge.<apps-domain>:443:<EIP> https://edge.<apps-domain>/`
   and expect the steering-probe 200 body
   (`carlos steering probe ok`), or confirm the wildcard line in that
   box's journal (`edge: wildcard *.<apps-domain> obtained` on the
   issuer, `loaded from cache` on the others). Until every EIP passes
   this, some of the health checks Route53 is about to run WILL fail at
   the handshake — see the wildcard-propagation mechanism note.
6. Steer one guinea-pig host (`carlos steering -app X -host H latency`)
   — pick something low-stakes, per the spec's flagship-AU-first
   rationale (a mistake here "burns nobody's ticket sales").
7. Dig from two vantage points (different geographic resolvers — e.g. a
   local machine plus a cloud shell in another region) and confirm each
   gets a DIFFERENT armed EIP back, consistent with its own latency to
   each edge. A single vantage point cannot distinguish "latency routing
   worked" from "there is only one record."
8. Only after 1–7 hold for the first armed pair: repeat for the next
   region, then move to the next deployment (tito UK/SE, stage 6).

### Mechanism notes

- **A dead box is never retired by anything but the health check.** A box
  writes `control/edges/<box>.json` and nothing ever deletes it: an
  instance that is terminated, or simply stops running the agent, keeps
  contributing its EIP to `desiredState` forever, so the converger keeps
  writing a latency record for an address nobody answers on. The Route53
  health check is the ONLY withdrawal — which is why the probe has to
  actually pass on a live box (Task 7's edge half) — and it withdraws the
  ANSWER, not the record. Retiring a region is therefore a two-step
  operator action: stop the box, then delete its edges file from the
  control bucket. Until that second step, the zone still names it.
- **`CARLOS_STEERING_ZONE_ID` has to reach TWO units on a box.** The
  **agent unit** — `carlos agent` runs the converger duty and the edge in
  ONE process, so one read arms both the DNS pass and the edge's
  steering-probe answer plus its `*.<apps-domain>` wildcard parent (the
  cert the health-check handshake needs) — and the **console unit**, whose
  custom-domain guidance only offers the CNAME to `edge.<apps-domain>`
  where the value is set. Both read the same variable and validate it
  identically; a unit that did not get it stays on the old behaviour
  silently (dormant, not broken). The edge additionally needs a DNS
  provider configured (`CARLOS_DNS_PROVIDER`) — without one the apps-domain
  wildcard is never issued and every health check fails at the handshake.
- **Arming makes every NON-ISSUER edge unhealthy until the new wildcard
  reaches it, and the converger does not wait.** Only the elected issuer
  orders `*.<apps-domain>`; the other edges SERVE it, which means they
  cannot answer a health check until the PEM has been published to
  `control/certs/` and mirrored down. Two paths, both verified in the code
  rather than assumed: the ordinary one is the cert mirror's 30s poll,
  which detects changed wildcard material and wakes the wildcard manager
  (`edge.go`: `mirror.wake = w.refresh`), so the gap is the issuer's own
  DNS-01 order (TXT publish, propagation wait, validation — a couple of
  minutes) plus one poll; the fallback, if that wake is ever missed, is the
  non-issuer's own stand-down pass, which is HOURLY (`wildcardManager.pass`
  shortens its 12h sleep to 1h when it stood down). Meanwhile the converger
  has already created the health checks and bound the records, so steered
  traffic concentrates on the issuer for the duration. Sequence
  accordingly: arm, then confirm the wildcard in EVERY edge's journal
  (`edge: wildcard *.<apps-domain> obtained` on the issuer, `loaded from
  cache` on the others) — or
  `curl --resolve edge.<apps-domain>:443:<EIP> https://edge.<apps-domain>/`
  once per EIP, which is the same check Route53 will run — BEFORE treating
  steering as live.
- **Set `steering_record_names` when you set `steering_zone_ids`.** Left
  empty, the IAM grant covers A-record UPSERT/DELETE across the whole
  steering zone, the apex A included; `["*.<apps-domain>"]` bounds it to
  the names the converger actually writes. Steered CUSTOM domains need
  nothing here — they reach steering through a CNAME in the customer's own
  zone.
- **`PLATFORM_EDGE_IPS` must list every armed edge's EIP once steering is
  armed**, not just the local box's: the DNS check that stamps a custom
  domain `pointing` compares the resolved address against that list, and a
  steered name resolves to whichever edge the resolver is nearest.
- **The desired set comes from BUCKET RECORDS, never the lease-holder's
  local registry.** `provision.ListAllRecords` (Task 6's review fix,
  `dc30c28`) walks `accounts/` + `apps/` FAIL-CLOSED: any unreadable
  account manifest or any record `Get` failure aborts the whole read with
  no partial result, because a short list here is indistinguishable from
  records having been deleted and would NXDOMAIN a live host. This is why
  a housekeeper lease migration does not flap home-boxed steered hosts —
  every box reads the same bucket truth regardless of which one holds
  the lease.
- **A refused pass reports green.** `steeringDuty` returns `nil` whether
  the tick actually converged or was refused by one of the two safety
  guards (empty desired-set, or the shrink guard below) — deliberately,
  so a routine 5-minute error cadence does not bury the one log line that
  explains what happened. The housekeeper's own success/failure surface
  is therefore NOT where steering health lives: read the journal
  (`journalctl -g steering` — unanchored, and without `-u`; verify the
  agent's actual unit name on the box before adding a unit filter, see
  step 4 of the arming checklist above) after any arming or retirement
  action, don't trust a clean housekeeper status alone.
- **A GENUINE >half-record withdrawal has no escape hatch.** The
  proportional shrink guard (Task 5, hardened in the fix rounds) refuses
  to delete more than half the zone's managed records — or more than a
  small floor for tiny zones — on EVERY tick, forever, once triggered,
  with no override flag. This is deliberate (an accidental multi-box
  retirement should never silently wipe a zone), but it means a REAL
  multi-box retirement needs an operator action, not a wait: either
  delete the excess records by hand in Route53, or retire boxes in
  batches that each stay under the limit. Threading a status flag back
  through the housekeeper duty contract to make this self-healing was
  considered and deliberately left out (Task 6) — it would change the
  contract for every housekeeper duty, not just this one.
- **"Zero API calls" when dormant is honest about Route53, not about
  every credential path.** The steering duty's own dormancy log says
  "the duty reads nothing and calls no AWS API," which is true for
  Route53 — `steering.NewClient` is only constructed inside the
  zone-armed branch. It is NOT a claim that a dormant box touches
  nothing at all: `openDeployStore` (common to every housekeeper duty,
  not steering-specific) resolves AWS credentials through the default
  chain, which may reach IMDS regardless of whether steering is armed.
  Read "dormant" as "no Route53 calls, no DNS writes" — not literally
  zero network activity.
- **An empty accounts listing is a theoretical failure mode, not a
  designed-for one.** If `provision.ListAllRecords` ever returned
  success with zero accounts (every account manifest simultaneously
  unreadable in a way that somehow does not trip the fail-closed path —
  not reachable by any known code path today, but named here because the
  consequence would be severe if it ever happened), every tenant's
  steered records would look managed-but-unwanted and the ONLY thing
  standing between that and mass deletion is the shrink guard above.
  Worth an eye during arming (does the first real convergence log a
  record count that matches expectations?), not a blocker.
- **A soft-deleted account's records are a deliberate, silent drop —
  correct, not a bug.** `knownAccounts` (`internal/provision/reconcile.go`)
  skips any account manifest with `m.Deleted() == true`, so that
  account's records fail `ParseRecordKey`'s known-account guard and
  never reach `ListAllRecords`'s output. DNS follows the same retirement
  `Reconcile` already applies elsewhere — an account a member deleted
  should not keep steering traffic. `ListAllRecords`'s own doc comment
  does not currently name this behaviour explicitly (Task 6 minor,
  triaged below as a fix-wave candidate); the behaviour itself is
  correct and needs no change.

### Constraints from plan 2 (multi-region-backhaul), checked against what shipped

- **Both of plan 2's whole-branch-final-review MUST-FIX-BEFORE-STAGE-5
  gates already landed, in this plan's own Task 1.** Gate (a) — seed the
  edges-file change-gate (`*last`) from the bucket at loop arm, so a
  restart during a transient IMDS blip doesn't publish `"eip":""` over a
  box's own last-good file — and gate (b) — visibility for the two
  silent stuck-state paths (`staleHopRefusal` logging, the backhaul 502
  `ErrorHandler` going through `logThrottled`) — are exactly this plan's
  Task 1 (commit `8bd84c6`, "host+edge: stage-5 gates — seeded edges
  gate, region field, stuck-state visibility"). Named explicitly here
  because the reconciliation above was otherwise silent on them: they
  are not still-open items, they are done, and step 0's dev/Kass proving
  ground is the next gate in the same sequence, not a duplicate of these.
- **Pool narrowing (backhaul plan's constraint #6): honored, and more
  strictly than asked.** The constraint required that a steered
  non-shared-pool route only get latency records for the armed edges
  that actually serve its pool. Task 3's v1 pool rail goes further: the
  console door and CLI REFUSE `steering:"latency"` outright on any route
  whose `Pool != ""` (409), so no pool-scoped route ever reaches the
  desired-state fold in the first place; the fold's own defensive
  exclusion (logged) is the belt-and-suspenders backstop for a route
  that reaches the bucket by some other path. Per-pool record scoping —
  the constraint's original, narrower ask — is recorded as future work
  (spec "Anticipated, not built" §3).
- **Edges-file `role` over-claim (backhaul plan's item 9): resolved by
  construction, not by a role change.** The concern was that Part 4
  might read the `role: "home"` field a static-route adopter over-claims
  and make a wrong read-local decision. Confirmed by code
  (`internal/steering/steering.go`'s `edgesFileView`): the steering
  converger's edges-file reader carries only `V`/`Box`/`EIP`/`Region` —
  `Hosts`/`role` is deliberately absent, with a doc comment stating why
  (steering is any-edge-any-app; the fold never needs to know which
  hosts a box homes). Steering is therefore unaffected today. The
  underlying want — a `"replica"` role before the read-local
  anticipation can trust this map — is restated in the spec (Part 3
  amendment) as still open for whoever builds that feature, not solved
  here.
- **T7 egress ruling (backhaul plan's item 5): stays open, no issue
  number yet.** Under-metered, abuse-surface-shaped egress for
  backhauled bytes — billed on the sending box's AWS account, never
  attributed in CARLOS usage — needs Paul's ruling on the containment
  approach (a per-home-box in-flight semaphore is the option on the
  table) before it gets a numbered issue, per the backhaul plan's own
  note. That plan flagged this as needing resolution BEFORE steering
  sends real, sustained cross-region traffic — which stage 5 of this
  plan is about to start doing. **Recommendation: raise this with Paul
  before or alongside the stage-5 arming decision, not after** — the
  window the backhaul plan called out ("today it is dormant/low-volume
  by construction... which is the window in which to decide, not
  after") ends the moment stage 5 begins.
  **RULED (2026-08-24), inside that window:** the ruling landed and both
  halves are implemented — containment is the semaphore option named
  above (a per-home-box in-flight cap on the sending edge,
  `CARLOS_BACKHAUL_MAX_INFLIGHT`, default 64, 503 + `Retry-After: 2` at
  the limit with no dial), and attribution is a home-box hop annotation
  (`usage.EdgeRow`'s additive, `omitempty`, SUBSET `hop_requests` /
  `hop_bytes_out`), so backhauled bytes are attributed to the route,
  account and app that caused them. Pricing them stays Paul's call and
  ships absorbed: `backhaul_gb` is reserved and wired into nothing, so
  bills are byte-identical to before. Authoritative text: the
  **Amendment (2026-08-24)** in Part 3 of
  `docs/superpowers/specs/2026-08-20-multi-region-ingress-design.md`.
  Still owed: the numbered issue, to be filed with the ruling's text
  when the PR opens. Stage-5 consequence: this must be rolled to every
  box of a deployment before that deployment arms its second edge.

### Deferred-minor triage (every task's ledger entry, included or excluded with a reason)

**Task 1** (stage-5 gates):
- seed degrade-path untested (no-prior/corrupt → nil) — RECORDED. Has a
  behavioural precedent (the snapshot loop's analogous case) to pin
  against later; no known defect.
- backhaul throttle key-isolation unpinned package-wide — FIX-WAVE
  CANDIDATE. The suggested pin (stub `logThrottled` + erroring
  `RoundTripper`) is cheap and non-flaky; a future constant-key refactor
  could silently collapse per-box throttle buckets with no test to catch
  it.
- edgesFileView needs `region` when Task 4 consumes it — DONE. Task 4
  added it (`Region` field, `edgesFileView`); closed, no action.
- spec Part 3 prose lacks region — DONE, this task (spec amendment
  above, Part 3's Home-resolution section).

**Task 3** (console door + CLI):
- pool 409 on an addrs-only patch over a hand-written already-steered
  +pooled bucket object — RECORDED. Unreachable via any supported
  writer; a wording note only if a hand-edited bucket object ever
  produces it in practice.
- steering-verb refusal branch untested (`os.Exit` path) — FIX-WAVE
  CANDIDATE. Same-shaped precedent already exists elsewhere in the CLI
  test suite to copy from; cheap to add.
- `provision.go:113`'s "Task 3" prose reads as forward-looking —
  RECORDED, not fixed here. Verified: it refers to a DIFFERENT plan's
  Task 3 (`2026-08-04-instance-provisioning-design`), not this plan's —
  stale-sounding but not factually wrong, and outside this task's
  declared file scope (spec + this plan only). One-line doc-comment
  polish for a future docs pass.

**Task 4** (desired state):
- 3-way collision subtest wanted — FIX-WAVE CANDIDATE. Correct by trace
  through `dedupeCaseCollisions`/`dedupeRecords`, but unpinned by a test
  that actually exercises three colliding rows at once.
- a member steering a route literally named `edge.<apps-domain>` —
  RECORDED, verified this session. `dedupeRecords`'s (Name, Box) key
  collision catches it (first kept, collapse logged); confirmed by
  reading `internal/steering/steering.go`'s `desiredState`/`dedupeRecords`
  directly. No code change needed.

**Task 5** (Route53 converger) — the largest minors list, and the one
most already self-documented as deliberate scope notes in the code
itself (`internal/steering/route53.go`), verified by direct reading this
session rather than assumed from the ledger:
- `steeringHostname` matches any `edge.*` prefix (order-dependence on
  the synthetic record being first) — RECORDED. Documented in code;
  `desiredState` always emits the synthetic record first, deterministically.
- malformed record wedges-vs-skip-loudly — RECORDED. Matches
  `ListAllRecords`'s documented skip-and-log policy; consistent with
  every other defensive layer in this package, not a gap.
- duplicate-check self-heal takes two passes (comment reads optimistic) —
  RECORDED. Self-heals correctly; a comment-accuracy nit, not a defect.
- GC's foreign-surviving-reference gate untested — FIX-WAVE CANDIDATE.
  Safety-relevant code path (`gcHealthChecks`'s "still referenced, leave
  it" branch) with no direct test.
- 32KB batch limit unmentioned — RECORDED. `changeBatchLimit` is already
  conservative relative to Route53's real cap; a documentation nicety.
- wanted-key self-defense in the delete loop (relies on an upstream
  guarantee) — RECORDED, see the `wantKey`/`recordKey` item next; same
  underlying invariant.
- `wantKey` builds `rec.Name` unlowercased while `recordKey` explicitly
  lowercases — the ledger flagged this for "final review" to triage.
  Verified this session: `recordKey`'s own comment already states the
  invariant honestly (`desiredRecord.Name` is lowercase by contract, via
  `steering.go`'s `fqdn`) — the risk is a silent miss ONLY if some future
  caller ever handed `wantKey` an unfolded name, which nothing in this
  package does today. Triage: RECORDED as an accepted, documented risk
  (matches this file's own "structural backstop" pattern elsewhere);
  FIX-WAVE CANDIDATE for defense-in-depth (a one-line
  `strings.ToLower(rec.Name)` in `wantKey` would remove the invariant
  dependency entirely) — not urgent, since the fold that feeds it cannot
  currently produce a counterexample.

**Task 6** (housekeeper duty):
- "zero API calls" dormancy overclaim — ADDRESSED, this task (mechanism
  note above corrects the wording: no Route53 calls, not literally zero
  network activity).
- edges files have no retirement path — ALREADY CARRIED (Task 7's
  pre-filled dead-box mechanism note above; Task 6 independently flagged
  the same fact).
- keyed parse-log variant when the `[][]byte` pin lifts (~6 lines) —
  RECORDED. A forward-looking hook for a refactor that has not happened;
  no current need.
- duty-status surface + >half-withdrawal no-escape — ADDRESSED, this
  task (spec's Failure-modes bullet + the two mechanism notes above).
- soft-deleted account doc naming on `ListAllRecords` — FIX-WAVE
  CANDIDATE. Cheap, correctness-adjacent doc-comment addition (behaviour
  itself is verified correct, see the constraint section above).
- `ListAllRecords` wants its own package-level table test — FIX-WAVE
  CANDIDATE. New exported surface with only indirect test coverage today
  (via the steering loop's tests).
- successful-but-empty accounts listing (theoretical) — ADDRESSED, this
  task (mechanism note above).
- stale no-registry-reads test comment — FIX-WAVE CANDIDATE. Trivial
  wording fix in a test file, no functional impact.

**Task 7** (IAM + guidance): no standalone minors — every fix-round item
(the autocert reasoning correction, the trailing-dot normalization, the
IAM name bound, the two-units correction, the disclosure sentence) was
folded into either the code or the pre-filled mechanism notes above by
the task's own two fix rounds. Nothing left to triage.

### For Paul

- **The tofu applies** (arming checklist step 2): `steering_zone_ids` +
  `steering_record_names` for each deployment's region-host module —
  commands ready, not run by any agent session per the applies rule.
- **The env sets** (arming checklist step 3): `CARLOS_STEERING_ZONE_ID`
  on both units on both boxes, per deployment, alongside the apply.
- **The T7 egress ruling** (cross-ref above): a decision on the
  containment approach (or an explicit "ship steering first, decide
  later") is needed before or alongside the stage-5 arming decision —
  raised here rather than left buried in plan 2's own notes, since this
  is the plan whose stage-5 work makes the ruling time-sensitive.
  **RULED (2026-08-24) — no longer blocking, one question left.** The
  containment approach is decided and built (per-home-box in-flight cap
  on the sending edge, default 64, 503 + `Retry-After: 2`), as is
  attribution (home-box `hop_requests`/`hop_bytes_out` on
  `usage.EdgeRow`); see the **Amendment (2026-08-24)** in Part 3 of
  `docs/superpowers/specs/2026-08-20-multi-region-ingress-design.md`.
  What is still Paul's: **whether backhauled bytes should be PRICED** (a
  `backhaul_gb` rate-card line or an egress multiplier) or absorbed as a
  platform cost of any-edge serving. Shipped default: absorbed — the
  counters accumulate dormant, so the decision can be made on real data
  after stage 5, and nothing in the engineering depends on the answer.
  Also owed: file the numbered issue carrying the ruling's text, and
  roll this to every box of a deployment before arming its second edge.
- **PR routing**: this branch merges to `main` directly — no stack, no
  base branch other than `main` (see the PR body, drafted in the task
  report).
