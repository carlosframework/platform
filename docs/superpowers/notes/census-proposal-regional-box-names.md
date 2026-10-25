# Census approval: regional-box-names

Ruling `census-ruling-regional-box-names`. Every change below keeps the disposition it already has, so it needs an approval, not a decision.

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/console/templates/fleet.html` `external` | body | unchanged (1) | both Label cells render {{.Name}} with {{.Label}} in a .small span when Name is set, else {{.Label}} as before; html/template escapes both; no read added |
| `internal/host/agent.go` `statusLoop` | body | unchanged (4) | resolves STATUS_NAME_REGION once via resolveNameRegion (env read, trim, validate, "" for fleet boxes) and sets Probes.NameRegion; no read added |
| `internal/host/agent.go` `statusTick` | body | unchanged (4) | after the label override, sets box.Name = status.DisplayName(box.Label, p.NameRegion) when NameRegion is set; a pure hash over the label; no read added |
| `internal/status/assets/index.html` `external` | body | unchanged (1) | renderBoxes shows b.name with b.label in a .box-label span via asText when a name is set; no read added |
| `internal/status/assets/status.css` `external` | body | unchanged (1) | adds the .box-label rule; no read added |
| `internal/status/fleet.go` `BuildFleet` | body | unchanged (2) | copies Box.Name to FleetBox.Name; no read added |

Envelopes re-pinned: `internal/console`, `internal/console/templates`, `internal/host`, `internal/hostenv`, `internal/moves`, `internal/status`, `internal/status/assets`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Escalate if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. An escalation goes to the census owner as a decision.

Recorded dispositions, which each change must still satisfy:

- `internal/console/templates/fleet.html` `external`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input
- `internal/host/agent.go` `statusLoop`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-region-ha-2b;basis=the agent (/opt/carlos/carlos agent, carlos-edge.service, user carlos): main's body with its tick through groupStatusTick, so a box whose host.env carries the group marker (CARLOS_BOX_REFERENCE=group) publishes its status report only under its group reference, resolved afresh each tick, and nothing until it resolves, never under status.Label; every other box, fleet boxes included, gets statusTick with today's label and key; read sites unchanged
- `internal/host/agent.go` `statusTick`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J1;basis=root-route
- `internal/status/assets/index.html` `external`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input
- `internal/status/assets/status.css` `external`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input
- `internal/status/fleet.go` `BuildFleet`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J1;basis=root-route

Seal: `5f9f8435788e8bdaa965e1dc68cfccd5264b2b2121366ec73004b9ca3cb48ecb` → `b13c19503f42ea8cb7057dbe5f6517eb39b2d8ba81b172bd4eaf487b715e335c`.

Overlay: `internal/provision/testdata/plan14-root-reads-regional-box-names.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
