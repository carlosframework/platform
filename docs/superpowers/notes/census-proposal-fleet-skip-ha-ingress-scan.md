# Census approval: fleet-skip-ha-ingress-scan

Ruling `census-ruling-fleet-skip-ha-ingress-scan`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/host/haingress.go` `refreshHAIngressAtStart` | body | unchanged (1) | a fleet box (region a fleet placement) reads no records at startup and does not wait on reconcileMu; it publishes the empty projection only where none exists (CompareAndSwap from nil), so a published refusal marker stands (#964); every other box unchanged |

Envelopes re-pinned: `internal/host`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/host/haingress.go` `refreshHAIngressAtStart`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-region-ha-g2-fixes;basis=Serialize a bounded startup refresh with instance reconciliation; use armed RecordView or the extracted judged record scan, then publish HA metadata. New indirect record/account/manifest/lifetime reads reuse existing store/judge paths.

Seal: `c6655e82e81ccd2a7547655eb393ec3fd10bba396255a1edb30d59b7ad1e682e` → `30b6ee553f864b11c18481ce747ad98d696de462e2cb9bec5832b01c2e224104`.

Overlay: `internal/provision/testdata/plan14-root-reads-fleet-skip-ha-ingress-scan.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
