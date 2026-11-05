# Census approval: agent-start-demo-log-skip

Ruling `census-ruling-agent-start-demo-log-skip`. The independent reviewer approves or rejects every change below, 1 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/edge/analytics.go` `Edge.analyticsEnabled` | sites | -registry:Host, +whole:Route | the demo refusal moves into demoUnrecorded(rt, nil): same rt.IsDemo() and reserved rt.Host checks over already-loaded demo config; can only disable analytics; no new read, open or follow |
| `internal/edge/analytics.go` `Edge.observeAnalytics` | sites | +whole:Route | the reserved r.Host refusal moves into demoUnrecorded(rt, r); same checks; only suppresses an observation; no new read |
| `internal/edge/edge.go` `Edge.emitEdgeError` | sites | +whole:Route | returns early when demoUnrecorded(rt, r): files no edge error record for a demo; only suppresses an in-memory record; no new read |
| `internal/edge/guard.go` `Edge.noteBurst` | sites | +whole:Route | skips only the in-memory Trip record when demoUnrecorded(rt, r); cooling, the limiter and peer notices are unchanged; no new read |
| `internal/edge/reqrecords.go` `Edge.observeRecords` | sites | +whole:Route | returns early when demoUnrecorded(rt, r): files no Response or Match for a demo; only suppresses an in-memory record; no new read |

Envelopes re-pinned: `internal/edge`, `internal/host`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/edge/analytics.go` `Edge.analyticsEnabled`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J1;basis=root-route;rev3=census-ruling-agent-start-demo-analytics-fix;basis=analytics.go:61-63 returns false for rt.IsDemo() or a reserved demo route Host (new read registry:Host, compared against already-loaded demo config); can only disable analytics, opens or follows nothing.
- `internal/edge/analytics.go` `Edge.observeAnalytics`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J1;basis=root-route;rev3=census-ruling-agent-start-demo-analytics-fix;basis=analytics.go:121 also refuses requests whose Host is a reserved demo name (demoAuthority/demoReserved over already-loaded demo config); only suppresses an observation, no new read, open or follow.
- `internal/edge/edge.go` `Edge.emitEdgeError`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J1;basis=root-route
- `internal/edge/guard.go` `Edge.noteBurst`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-probe-burst-limit;basis=new: in the observer defer, counts a not-found (a 404, or a hard or probe match) from a non-browser client (no Sec-Fetch-Mode) toward the in-memory probe-burst limiter, keyed by the route's account/app; on a trip mints a reference code, files a Trip record into the in-memory recorder and queues notices to peer edges; the sites are the route value passed in; reads no file, store or registry; no new root read or write kind
- `internal/edge/reqrecords.go` `Edge.observeRecords`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-edge-request-records;identity=the edge inside the agent (/opt/carlos/carlos agent, carlos-edge.service, user carlos);basis=new: called from ServeHTTP's observer defer after observeAnalytics, with the route the defer already holds; returns at once when no recorder is wired or the request arrived over a tunnel (the forwarding box records it); otherwise builds the Response through requestResponse from that route and the request and hands it to the in-memory recorder, which files it into the box's log sink; its one scanned site is the route value passed in; it reads no file, no store and no box state, writes nothing outside the log sink, and makes no serving or root decision; the class of Edge.observeAnalytics (J1 root-route);rev3=census-ruling-edge-protection-2;basis=files one reqrec.Match in place of the Response when the request's outcome carries a guard verdict (kind block or watch, the verdict's rule tier, id, fragment and reference code; a block woke nothing), and the plain Response otherwise; still in-memory, its one scanned site is the route value passed in; no read added;rev3=census-ruling-probe-burst-limit;basis=the Match it files also carries the verdict's cool-down start and end (CooldownFrom, CooldownUntil, set only for the burst rule); RequestRecorder gains Trip; still in-memory into the log sink, the same one route site; no new root read or write kind

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/edge/analytics.go:Edge.demoUnrecorded`: reads +registry:Host; written legacy, accepted-legacy, frozen

Seal: `89841c50d08090185e24cb03c6bb4878ab8a4ccb84b7d2f0113f88b617df8026` → `ed24b69243622fc702159e0b22c732f4f8297438b87f10c499887cd1a13f6fce`.

Overlay: `internal/provision/testdata/plan14-root-reads-agent-start-demo-log-skip.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
