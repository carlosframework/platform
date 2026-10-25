# Census approval: gated-deploy-watch-164

Ruling `census-ruling-gated-deploy-watch-164`. Every change below keeps the disposition it already has, so it needs an approval, not a decision.

| unit | change | read sites | what changed |
|---|---|---|---|
| `deploy.go` `checkTarget` | body | unchanged (1) | builds the watch poll as a request so it can carry a gate pass cookie (#164), and names a 401 with no X-Carlos-Version as the password gate; same one HTTP GET of the target origin, read site unchanged (1), none added |
| `deploy.go` `runDeploy` | body | unchanged (1) | the static-deploy branch passes its watch targets through passGatedTargets (a console POST for a gate pass per gated host) and passes the gated-host set to watchDeployed; no new local read, read site unchanged (1), none added |

Envelopes re-pinned: `.`, `internal/console`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Escalate if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. An escalation goes to the census owner as a decision.

Recorded dispositions, which each change must still satisfy:

- `deploy.go` `checkTarget`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input
- `deploy.go` `runDeploy`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input;rev3=census-ruling-edge-asset-cache-1;basis=takes --assets and --no-assets, refuses both together and bad folders before anything runs (deployAssets), reads the folders saved in .carlos/config for the session's console through configAssets (the config walk the CLI already makes), and saves a new list there as it saves the other deploy settings; read site unchanged (1), none added

Seal: `c71b2974cd929122afc730f22cb53c63f3fdefdb4b26f7ca60db76fface906de` → `c5d8767f883f4a8677330039f54aa556124f6dde888e0b4a36095a49b634e634`.

Overlay: `internal/provision/testdata/plan14-root-reads-gated-deploy-watch-164.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
