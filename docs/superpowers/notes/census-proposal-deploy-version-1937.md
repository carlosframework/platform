# Census approval: deploy-version-1937

Ruling `census-ruling-deploy-version-1937`. The independent reviewer approves or rejects every change below, 5 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `deploy.go` `runDeploy` | body | unchanged (1) | takes its default version from deployVersion, and checks the artifacts through prepareDeploy, which calls the same deployArtifactPreflight at the same point and, when git has no commit, names the build after its contents; the help text of --version changes; no read added here, read site unchanged (1) |

Envelopes re-pinned: `.`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `deploy.go` `runDeploy`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input;rev3=census-ruling-edge-asset-cache-1;basis=takes --assets and --no-assets, refuses both together and bad folders before anything runs (deployAssets), reads the folders saved in .carlos/config for the session's console through configAssets (the config walk the CLI already makes), and saves a new list there as it saves the other deploy settings; read site unchanged (1), none added;rev3=census-ruling-gated-deploy-watch-164;basis=the static-deploy branch passes its watch targets through passGatedTargets (a console POST for a gate pass per gated host) and passes the gated-host set to watchDeployed; no new local read, read site unchanged (1), none added;rev3=census-ruling-region-labels;basis=builds a host-to-label map (hostPlaces) from the instance list it already read and passes it to the static watch targets and watchDeployed, so the watch lines say where; no read added;rev3=census-ruling-first-deploy-493;basis=Sequences existing console APIs for confirmed-missing app and first instance creation, with repeatable environment values; local artifact preflight before these new writes. Existing config artifact stat read retained.;rev3=census-ruling-account-subdomains;basis=builds its watch targets with watchTargetsFor (host, watchOrigin(host), the instance list's public_host as Display, place, probe) from the instance list it already read, and passes them to watchDeployed; deployingLine prints the public host from that same list; the watch still dials and matches host; no read added, read site unchanged (1); fix round 1: a first static deploy keeps the create answer mintPlatformHost now returns (the whole record, not its host) and carries its public_host into the record it appends, for printing only; mintPlatformHost makes the same two console requests as before;rev3=census-ruling-mail-submission-followups;basis=takes --mail and refuses a value but submit before the console is asked anything (the git reads for the version and the dirty-tree check run earlier, as before) (validShipMail, joined with the existing --swap check), and sets the session's shipMail, which the existing ship request sends to the console and checks the echo of (checkMailEcho); its usage text moves to the deployUsage const; no read added, read site unchanged (1);rev3=census-ruling-staticcheck-sa4006;basis=SA4006 dead store: the static-deploy re-list after attaching --host discards the instance total (third result), which nothing after it read; recs, truncated and err are kept and checked as before. No read added, read site unchanged (1).

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `deploy_version.go:apiSession.shipPart`: reads +file:Open; written legacy, accepted-legacy, frozen
- new `deploy_version.go:digestArtifact`: reads +file:Open; written legacy, accepted-legacy, frozen
- new `deploy_version.go:gitAnswer`: reads +file:Command; written legacy, accepted-legacy, frozen
- new `deploy_version.go:insideCheckout`: reads +file:EvalSymlinks, +file:ReadDir, +file:Stat; written legacy, accepted-legacy, frozen
- quiet `deploy.go:gitShortHead`: reads nothing now; retired while it reads nothing (or its row keeps no sites)

Seal: `9387329cc16408fc7006009fb0cde954b0103d9b71343f3bf18d8135568a0b71` → `f1a3aa9501b75c3a602630cfb6d828dac21ad7238f0c42dcfc9739bb0d1f82da`.

Overlay: `internal/provision/testdata/plan14-root-reads-deploy-version-1937.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
