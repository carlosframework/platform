# Census approval: edge-request-records (branch design-edge-request-protection)

Approved by Paul (census owner), in session, 2026-10-25 (AskUserQuestion:
"Approve all four (Recommended)"), for the four decision rows below. The
approvals table at the end is census-propose's own: each of those units keeps
the disposition it already has.

Ruling `census-ruling-edge-request-records`. Every row already carries it
(#369). Branch `design-edge-request-protection`, Plan 1 of
`docs/superpowers/specs/2026-10-24-edge-request-protection-design.md`: edge
request records (sampled 404 and rule-match records, per-minute counts, and
the block page's reference code). No root read is added. Every unit below
runs in the edge inside the agent (`carlos agent`, `carlos-edge.service`,
user `carlos`), never as root.

## What you are asked

- **Approvals (12): 6 changed units and 6 envelopes.** 5 are `body` changes
  and 1 is `sites`: `Edge.ServeHTTP` has one more `whole:Route` read, the
  route its observer defer already holds, passed to `observeRecords`.
  census-propose wrote these rows into
  `plan14-root-reads-edge-request-records.tsv`. Their table is under
  "Approvals" below.
- **Decisions (4): 4 new units.** census-propose cannot write these. They
  are hand-written in `plan14-root-reads-edge-request-records-decisions.tsv`,
  which loads before the approvals overlay. Each new unit is accepted legacy
  at the class of the row it mirrors:

  | decision | unit | disposition | mirrors | reads | digest |
  |---|---|---|---|---|---|
  | new | `internal/edge/reqrecords.go` `Edge.observeRecords` | legacy, accepted-legacy (J1 root-route) | `Edge.observeAnalytics` | `whole:Route@491`, the route the observer defer passes in. It files one Response into the in-memory recorder; it skips tunnel-delivered requests (the forwarding box records them) | `63bfaff2…0a87` |
  | new | `internal/edge/reqrecords.go` `Edge.recordMatch` | legacy, accepted-legacy (J1 root-route) | `Edge.observeAnalytics` | `whole:Route@327`, the route passed in. It mints the reference code with the mesh key the edge already holds in memory, then files a Match. No production caller in Plan 1: Plan 2's rules call it | `423c62d0…9ba9` |
  | new | `internal/edge/reqrecords.go` `requestResponse` | legacy, accepted-legacy (J1 root-route) | `Edge.emitEdgeError`, `UsageMeter.Record` | `whole:Route@182`, `registry:App@192`, `registry:Host@206`, `registry:Environment@228`: fields of the route row the edge already resolved. The account and app come from that row, never the Host header. A pure constructor | `ce22da9c…74fd` |
  | new | `internal/reqrec/ref.go` `NewRef` | legacy, accepted-legacy (J4 root-input) | `mintMeshKey`, `dbreads nonce` (census-ruling-db-region-forward-1) | `file:Read@484`, which is `crypto/rand.Read` of the code's 8-byte nonce, not a file. The code is a reference the owner looks up, never an authorization | `a2e27bb0…09c8` |

- **Record-write census (9B8): 1 entry re-digested, class and kinds
  unchanged** (`internal/provision/edge_request_records_census_test.go`,
  hand-written as 9B8 still requires). `registerCLIRoutes` (key-site) is
  main's body plus one route line: `GET .../edge-refs/{code}` on the logs
  read's gate and roles. The handler only reads. Nothing in this plan writes
  an instance or sidecar record.

## History

Paul approved the four decisions on the dry-run card, before the masking
round (`internal/reqrec/redact.go`, e48b542f and 7fdb1a83) and before main
was merged in (be9a3119). This card was regenerated after both. It shows the
same four decisions with the same reads, and the same six approvals. The
masking round moved only the `internal/reqrec` envelope. The merge moved
`registerCLIRoutes`'s 9B8 digest, since main changed the run doors in the
same function.

The second merge of main (15a85ddf, which brought in wake-latency-4, plans-3b
and rootfs-apps-1) changed none of this branch's units. The card regenerated
after it shows the same four decisions with the same reads and digests, and
the same six approvals with the same claims; only the `internal/console`
envelope moved, with main's own changes. The decision rows are unchanged; the
chain seals after them moved because main's overlays now come first.

## Seal

The chain ends at main's `rootfs-apps-1`: `9cf49b68…4ddc`.

- The decisions overlay adds four frozen declarations:
  `c6dfb1753f33c96aee894496c2e7e8e9d87cea4f0ff61cb15dbbd8e78ed5021b`.
- The approvals overlay re-freezes five:
  `84cb1e17c2f9cabddcc1e6ed5b39b00ffa70395639b4418c2cc5cf9b444b3eee`.

Both lines are in `plan14-root-reads-chain.tsv`, after main's.

Re-running `make census-propose NAME=edge-request-records` rewrites the
section below and replaces this whole file. Restore the sections above
after a re-run.

## Approvals (written by census-propose)

Ruling `census-ruling-edge-request-records`. Every change below keeps the disposition it already has, so it needs an approval, not a decision.

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/activator/activator.go` `Service.begin` | body | unchanged (6) | gains a req *http.Request parameter and one edge.MarkWoke(req) call on the path that starts a wake, so the edge's request record can say which request woke the app; no read added |
| `internal/activator/activator.go` `Service.beginRequest` | body | unchanged (1) | passes nil for begin's new req parameter; no read added |
| `internal/activator/activator.go` `Service.serve` | body | unchanged (16) | passes the member request r to begin's new req parameter; no read added |
| `internal/activator/cmd.go` `Service.RunCmd` | body | unchanged (8) | passes nil for begin's new req parameter; no read added |
| `internal/host/agent.go` `runAgent` | body | unchanged (5) | builds the edge request recorder against the existing log sink and data dir (newRequestRecorder, passed os.Getenv and time.Now) and starts reqrecLoop on a minute ticker; no read added |
| `internal/edge/edge.go` `Edge.ServeHTTP` | sites | +whole:Route | one more call in the observer defer, observeRecords(up.route, ...), passing on the route the defer already holds; no new kind of read |

Envelopes re-pinned: `internal/activator`, `internal/applog`, `internal/console`, `internal/edge`, `internal/host`, `internal/reqrec`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Escalate if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. An escalation goes to the census owner as a decision.

Recorded dispositions, which each change must still satisfy:

- `internal/activator/activator.go` `Service.begin`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-carlos-run;basis=Re-digested at the pre-land merge: the body includes main's own change under census ruling 292, with no further change from this branch. the agent (/opt/carlos/carlos agent, carlos-edge.service, user carlos): main's body; the stop now carries its reason for a run it interrupts (beginStopLocked's why argument); read sites unchanged, offsets moved
- `internal/activator/activator.go` `Service.beginRequest`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J1;basis=root-route
- `internal/activator/activator.go` `Service.serve`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-hotfix281;basis=Startup repeats the existing Kind and Hibernate checks; error logging moved to serveWakeError. A request held through startup re-reads its own route's Socket and Addr and can only refuse (wake-timeout 503) when recovery moved them; agent-side, deny-only, no root decision.
- `internal/activator/cmd.go` `Service.RunCmd`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-carlos-run;basis=the agent (/opt/carlos/carlos agent, carlos-edge.service, user carlos): admits one run against an awake entry under the agent's own lease, fence and swap checks; it starts nothing itself and root validates what it later names
- `internal/host/agent.go` `runAgent`: authority, task B,C,D,F. Basis: rev3=census-ruling-seeded-instances;basis=the agent (/opt/carlos/carlos agent, carlos-edge.service, user carlos): main's body with wireSeedPlacement called in the activator start's Configure step, before armMovesPass, and the startup sweep's result stored for the import rollback in Recover; read sites unchanged, offsets moved; main's B,C,D,F authority retained PROPOSED E46: captured claim selection and root journal mutation; root RPC outside service host exclusion; SQL/route data never grants root authority. Executing identity: service controller; root for inventory/retirement callbacks.;rev3=PROPOSED-325;identity=the agent (/opt/carlos/carlos agent, carlos-edge.service, user carlos);basis=passes the agent's log sink to armRunsPass; reads unchanged;rev3=census-ruling-db-region-forward-1;identity=the agent (/opt/carlos/carlos agent, carlos-edge.service, user carlos);basis=arms the db-reads loop (armDBReads) beside armRunsPass in the activator start's Configure step; reads unchanged, offsets moved; main's authority retained;rev3=PROPOSED-s3-change-index;identity=the agent (/opt/carlos/carlos agent, carlos-edge.service, user carlos);basis=arms the change index (armChangeIndex) and starts the record view's backstop loop before the loops that read through it, and hands the edge the watch loader (edge.WithChangeWatch); read sites unchanged at the same offsets
- `internal/edge/edge.go` `Edge.ServeHTTP`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-seeded-instances;basis=the edge inside the agent (/opt/carlos/carlos agent, carlos-edge.service, user carlos): main's body with the import gate checked after the door's scope and a gated row left out of the response cache; serving only

Seal: `c6dfb1753f33c96aee894496c2e7e8e9d87cea4f0ff61cb15dbbd8e78ed5021b` → `84cb1e17c2f9cabddcc1e6ed5b39b00ffa70395639b4418c2cc5cf9b444b3eee`.

Overlay: `internal/provision/testdata/plan14-root-reads-edge-request-records.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
