# Census approval: devbox-mode

Ruling `census-ruling-devbox-mode`. The independent reviewer approves or rejects every change below, 25 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/edge/edge.go` `Edge.staticHandlerFor` | sites | +whole:Route | devbox mode (#474): when WithLocalStatic set localStaticRoot (only edge.ServeDevbox sets it, run by carlos devbox serve as the unprivileged carlos-devbox user), a static route is handed to newLocalStaticHandler instead of the release store. Reads the same Route (its App) as before; with the root unset the store path is byte-for-byte unchanged. No new read |

Envelopes re-pinned: `.`, `infra/devbox`, `internal/devbox`, `internal/edge`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/edge/edge.go` `Edge.staticHandlerFor`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J1;basis=root-route

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `devbox_cli.go:devboxCLI.call`: reads +file:ReadAll; written legacy, accepted-legacy, frozen
- new `devbox_cli.go:gitCurrentBranch`: reads +file:Command; written legacy, accepted-legacy, frozen
- new `devbox_cli.go:packDevboxFolder`: reads +file:EvalSymlinks, +file:Stat, +file:WalkDir; written legacy, accepted-legacy, frozen
- new `devbox_cli.go:runDevboxServe`: reads +data-literal ×2, +file:Open; written legacy, accepted-legacy, frozen
- new `devbox_cli.go:serveDevboxParts`: reads +file:Lstat; written legacy, accepted-legacy, frozen
- new `infra/devbox/carlos-devbox.service:external`: reads +file:external; written legacy, accepted-legacy, frozen
- new `infra/devbox/route53-acme-policy.json:external`: reads +file:external; written legacy, accepted-legacy, frozen
- new `internal/devbox/links.go:Links.write`: reads +file:CreateTemp; written legacy, accepted-legacy, frozen
- new `internal/devbox/links.go:OpenLinks`: reads +file:ReadFile; written legacy, accepted-legacy, frozen
- new `internal/devbox/links.go:syncDir`: reads +file:Open; written legacy, accepted-legacy, frozen
- new `internal/devbox/registrar.go:Registrar.claim`: reads +whole:Route; written legacy, accepted-legacy, frozen
- new `internal/devbox/registrar.go:Registrar.linkDir`: reads +file:Lstat; written legacy, accepted-legacy, frozen
- new `internal/devbox/registrar.go:Registrar.list`: reads +file:EvalSymlinks; written legacy, accepted-legacy, frozen
- new `internal/devbox/registrar.go:Registrar.serveShareFolder`: reads +file:Query, +file:Read, +whole:Route; written legacy, accepted-legacy, frozen
- new `internal/devbox/registrar.go:Registrar.serveShareLive`: reads +whole:Route; written legacy, accepted-legacy, frozen
- new `internal/devbox/registrar.go:Registrar.serveUnshare`: reads +whole:Route; written legacy, accepted-legacy, frozen
- new `internal/devbox/registrar.go:Registrar.undoUnshare`: reads +registry:Host, +whole:Route ×2; written legacy, accepted-legacy, frozen
- new `internal/devbox/registrar.go:pruneSnapshots`: reads +file:ReadDir; written legacy, accepted-legacy, frozen
- new `internal/devbox/registrar.go:spoolUsage`: reads +file:WalkDir; written legacy, accepted-legacy, frozen
- new `internal/devbox/registrar.go:var#1`: reads +file:Lstat; written legacy, accepted-legacy, frozen
- new `internal/edge/localstatic.go:localStatic.ServeHTTP`: reads +file:EvalSymlinks; written legacy, accepted-legacy, frozen
- new `internal/edge/localstatic.go:newLocalStaticHandler`: reads +registry:App ×6; written legacy, accepted-legacy, frozen
- new `internal/edge/static.go:readRuleFile`: reads +file:Open, +file:ReadAll; written legacy, accepted-legacy, frozen
- quiet `internal/edge/static.go:staticSite.loadHeaders`: reads nothing now; retired while it reads nothing (or its row keeps no sites)
- quiet `internal/edge/static.go:staticSite.loadRedirects`: reads nothing now; retired while it reads nothing (or its row keeps no sites)

Seal: `eaeb153ab7a7a849edc9c6e92f2ac5c709c6e39044a647971cf1fa5ebcb660c8` → `43d1824141f0ce7024cc3740ab5feac3f3539322f8afb856c9ca2f10d5095e95`.

Overlay: `internal/provision/testdata/plan14-root-reads-devbox-mode.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
