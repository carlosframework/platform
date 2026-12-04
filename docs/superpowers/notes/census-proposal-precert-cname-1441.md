# Census approval: precert-cname-1441

Ruling `census-ruling-precert-cname-1441`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/edge/wildcard.go` `newWildcardFromEnv` | body | unchanged (3) | the edge process (carlos-edge.service, user carlos), not root: the CARLOS_ACME_DELEGATION_ZONE parse (lowercase, trim, ValidHostShape, log and turn delegation off when invalid) moves unchanged into acmeDelegationZone, which the pre-issuer also calls (#1441); same getenv, same 3 sites, no read added. The pre-issuer (same process) adds up to two absolute DNS CNAME queries per order: _acme-challenge.<host>, and on a foreign answer one random sibling _acme-challenge-<random>.<host> to recognise a wildcard; host limited to the operator zones+accounts; the answers are only compared with each other and with two locally built names, never followed, opened or written to |

Envelopes re-pinned: `internal/edge`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/edge/wildcard.go` `newWildcardFromEnv`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J1;basis=root-route;rev3=census-ruling-agent-start-demo-1;basis=Includes the configured demo domain in the existing wildcard manager's explicit parent input.;rev3=census-ruling-region-ha-g2r-fixes;basis=W2a: on a gated box (issuer gate armed: store and mirror exist) with no DNS provider, builds a serve-only wildcard manager that loads and serves wildcard PEMs from the existing local cache/mirror and never orders (dns nil never reaches obtain). Ungated boxes still get nil. Same parent inputs; no new path or provider credential read.;rev3=census-ruling-account-subdomains;basis=with PLATFORM_APPS_DOMAIN set, also gives the wildcard manager a names reader: the edge's own registry handle's ListAccountNamespaces (the box's own registry database, as carlos, as ListWildcardDomains beside it), keeping the last good names on a read error; refresh() inverts them to sqid -> name and parentsFor adds <name>.<apps-domain> as a parent only beside a sqid parent it already derives from a route host, and only for a name in the subdomain shape; no apps domain, no reader; same read sites (body change only); no file, path, command or bucket read added

Seal: `d57c8e17fe2db097089c9dad5cf108c10d9bd4bf749831a6e32b3f057355b3d9` → `c566f93a6751a5c801787d2b0c6d965301af68fcf6d3a288d762f08be90f3248`.

Overlay: `internal/provision/testdata/plan14-root-reads-precert-cname-1441.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
