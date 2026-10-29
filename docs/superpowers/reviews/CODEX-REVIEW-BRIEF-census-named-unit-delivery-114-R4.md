# Census review brief: named-unit-delivery-114, round 4

Repo carlos/platform, branch `named-unit-delivery-114`, code tip e5f278e4d83ab6a79fdf7ef04fcd09fa66a0926d (main 9bcbab0f).

Same role and instructions as round 1 (`docs/superpowers/reviews/CODEX-REVIEW-BRIEF-census-named-unit-delivery-114.md`). Your round 3 verdict, ESCALATED 6, is `docs/superpowers/reviews/CODEX-FINDINGS-census-named-unit-delivery-114-R3.md`; branch review round 4 is `docs/superpowers/reviews/CODEX-FINDINGS-named-unit-delivery-114-r4.md`.

Paul's ruling after those (amadan #114, last reply): refuse mid-pass declaration changes up front by serializing. Commit b1238dea: `SyncUnits` reads named-units.json once under the config-sync flock and uses that snapshot for the whole pass; the only carlos writer, `carlos system named-units install` (`internal/host/unitops.go` `InstallNamedUnits`), validates with the same decoder and installs atomically under the same flock; a single tripwire before the first mutation abandons the pass if the file changed (hand edits are documented unsupported); clean-up and the declared-host refusal keep any host a surviving carlos drop-in still loads (`referencedEnvHosts`); absent and empty declaration files are distinct. Card and claims regenerated.

First one line per round 3 escalation: resolved or not. Then do exactly what the card's "Review" paragraph says against `git diff origin/main...e5f278e4d83ab6a79fdf7ef04fcd09fa66a0926d`: approve or escalate per unit and per re-pinned envelope, one-line reason. Escalate only for the card's review question (root opening, running, querying or following something a tenant, app or box agent can create, write or name; or a weakened check). An operator with root editing a root-only file by hand while carlos runs is out of the threat model by that ruling. End with APPROVED or ESCALATED (n).

Do not edit files. Do not spawn Anthropic-model reviewers or subagents. Do not run the full test suites. Leave GOCACHE unset.
