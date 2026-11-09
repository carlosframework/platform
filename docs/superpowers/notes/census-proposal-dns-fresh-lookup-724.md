# Census approval: dns-fresh-lookup-724

Ruling `census-ruling-dns-fresh-lookup-724`. The independent reviewer approves or rejects every change below, 1 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/host/agent.go` `domainsTickConfig` | body | unchanged (2) | wires ResolveFresh to a FreshResolver over net.DefaultResolver (LookupNS, LookupHost, LookupCNAME) (#724) |
| `internal/domains/reconcile.go` `StampHealth` | sites | +registry:Alias, +registry:Host, +whole:Route ×3, +whole:RouteAlias ×3 | section 4 now computes every cached verdict first, then freshUpgrade gives up to 64 randomly ordered names that could have a public zone (not under the apps domain, not special-use like .internal) and whose verdict is "" or "elsewhere" an uncached lookup (30 s pass budget) that may only upgrade to "pointing", then stamps; the extra sites are the indexed loops over the same rows (#724) |

Envelopes re-pinned: `internal/domains`, `internal/host`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/host/agent.go` `domainsTickConfig`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input
- `internal/domains/reconcile.go` `StampHealth`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J1;basis=root-route

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/domains/freshdns.go:FreshResolver.exchange`: reads +file:Read; written legacy, accepted-legacy, frozen

Seal: `f05716181a82721b38cba9b2d89c47925dc2ca426e5c4876ebf1df7b45895ee3` → `7ac2bde8301c37c7546e9aa19d375f1468fc8061876a618fa8f93dd4543c5652`.

Overlay: `internal/provision/testdata/plan14-root-reads-dns-fresh-lookup-724.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
