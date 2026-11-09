# Census approval: no-negative-prime-724

Ruling `census-ruling-no-negative-prime-724`. The independent reviewer approves or rejects every change below, 3 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/host/agent.go` `domainsTickConfig` | body | unchanged (2) | builds the one FreshResolver per config as a local and wires five of its methods into domains.Config: Resolve (ResolveFresh), ResolveUpgrade (new: for names already "pointing" only, asks the name's nearest zones first, climbing its levels below the registrable domain through cached NS sets, at most three levels that have one, and then the same top-down walk), Forget (FreshForget, clears that resolver's in-memory backoff and strike for a host), Strike (new FreshStrike, the in-memory two-strike rule for a new name's fresh failure) and Retain (new FreshRetain, drops that resolver's in-memory backoff and strike entries for names not in the pass's route and alias hostnames; it only deletes map entries, sends and reads nothing); drops LookupCNAME from the resolver; comment updated to say which cached lookups each path makes; reads nothing new, no file, path, env var or command input added (#724) |

Envelopes re-pinned: `internal/domains`, `internal/host`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/host/agent.go` `domainsTickConfig`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input;rev3=census-ruling-dns-fresh-lookup-724;basis=wires ResolveFresh to a FreshResolver over net.DefaultResolver (LookupNS, LookupHost, LookupCNAME) (#724)

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/domains/freshdns.go:FreshResolver.query`: reads +file:Read; written legacy, accepted-legacy, frozen
- quiet `internal/domains/freshdns.go:FreshResolver.exchange`: reads nothing now; retired while it reads nothing (or its row keeps no sites)
- reads `internal/domains/reconcile.go:StampHealth`: -registry:Alias, +registry:DNSCheckedAt ×2, +registry:DNSStatus ×2, -registry:Host, -whole:Route, -whole:RouteAlias; keeps legacy, task accepted-legacy

Seal: `8924fafc5b6083858a72f45c764081abe3bcad6a6de71901470586c076c64bb6` → `ab10145ee873e26b87a653f728cd0c9737592fefe94b659ac5988201c195cb7a`.

Overlay: `internal/provision/testdata/plan14-root-reads-no-negative-prime-724.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
