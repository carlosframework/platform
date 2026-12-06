### Findings

1. **P1 · An attached hostname can apply its claim’s map to another account’s routes.** Reconciliation writes the alias and path rows from the same claim, and the registry permits only one alias row per name. The gap is at reload. If the primary changes owner before the stale alias is removed, `Reload` copies the current primary into the alias entry. `attachAliasPaths` checks the path row against the alias row, while `sameBoxTarget` checks the target against the current primary. Both checks can pass for different accounts. Before installing the alias’s map, require the resolved primary’s effective account and app to match the alias row. [Alias writer](internal/domains/aliases.go:621) · [Path writer](internal/domains/aliases.go:1172) · [Deferred alias removal](internal/domains/aliases.go:763) · [Primary lookup](internal/edge/edge.go:1607) · [Map admission](internal/edge/pathremote.go:147) · [Target check](internal/edge/pathselect.go:366)
2. **P1 · An alias of a link-forwarded route can divert traffic on the hub.** `attachPaths` excludes link-forwarded primaries. The new alias fold omits that check, so an `ArmLink` alias can acquire its own map. A matching prefix can then select a hub route, and the same selection can grant that route cross-app purge authority under the alias. Apply the existing forward-entry eligibility check to the alias fold. The current link regression test covers the primary only. [Primary exclusion](internal/edge/pathremote.go:115) · [Alias admission](internal/edge/pathremote.go:151) · [Link forwarding contract](internal/edge/edge.go:1257) · [Target selection](internal/edge/pathselect.go:369) · [Purge authority](internal/edge/purge_header.go:649) · [Existing test](internal/edge/fleetforward_test.go:825)
3. **P2 · The new test exercises only the hub’s routing decision.** It supplies no routes to the fleet box and substitutes a recorder for the box edge. It also discards the recorder’s login observation. Add a case that runs the receiving edge with a local primary and an attached name whose own map selects a gated local target. Check that the alias GET and login `next` resolve to that target, and that a sibling with no rows still inherits. [Fixture](internal/edge/fleetforward_test.go:123) · [Test setup](internal/edge/fleetforward_test.go:1274) · [Login assertion](internal/edge/fleetforward_test.go:1317) · [Non-forward login resolution](internal/edge/edge.go:2734)

For an alias with no matching rows, the fold leaves its inherited map intact. An alias with matching rows gets a fresh map, so its primary and siblings keep theirs. Regional replacement and demo filtering run afterward. The remote map excludes locally served names, and the edges file continues to publish the primary’s owner. [Map replacement](internal/edge/pathremote.go:154) · [Reload order](internal/edge/edge.go:1635) · [Remote exclusion](internal/edge/pathremote.go:242) · [Published owner](internal/host/edgesfile.go:953)

### Census verdicts

Reviewed Task 7 commit `bd2b0af503ed5f1b27096dd1d47a9aba6a06ca3b` at branch tip `0ed913a6074e84083c85bf2421d2bc4b9e7bf935`. The tip adds only the brief. Prior approvals carry forward for units and envelopes outside the Task 7 diff.

| Unit | Verdict | Basis |
|---|---|---|
| `attachAliasPaths` | **Reject** | Installs maps without establishing current primary tenancy or excluding link-forwarded entries. [Admission](internal/edge/pathremote.go:147) |
| `Edge.Reload` | **Reject** | Calls the new fold on the resolved alias entries and publishes its routing decisions. [Call](internal/edge/edge.go:1618) |
| `Edge.selectUpstream` | Approve | Selects from the existing snapshot. [Selection](internal/edge/pathselect.go:136) |
| `Edge.resolvePurgeOwnersIn` | Approve | Rechecks the serving route before evaluating the override. [Owner check](internal/edge/purge_header.go:548) |
| `purgeHostInTenancy` | Approve | Cross-app purge requires a selected path and matching effective account. [Tenancy check](internal/edge/purge_header.go:624) |
| `purgeOwns` | Approve | Rechecks the owner’s current primary before executing a path-based purge. [Execution check](internal/edge/purge_header.go:878) |
| `Edge.ServeHTTP` | Approve | Re-resolves non-forward logins by `next` and stops on gate refusal. [Login](internal/edge/edge.go:2734) · [Gate](internal/edge/edge.go:2969) |
| `attachPaths` | Approve | Excludes ineligible forward primaries and the reserved prefix. [Local fold](internal/edge/pathremote.go:115) |
| `buildRemotePaths` | Approve | Excludes served, held, regional and forward names, and drops conflicting claim owners. [Remote fold](internal/edge/pathremote.go:242) |
| `readPathsFile` | Approve | Reads the CLI caller’s file or stdin. [Input](domains_cli.go:627) |
| `Edge.admitGate` | Approve | Applies the route gate or strips the gate cookie on an ungated local selection. [Gate decision](internal/edge/edge.go:4572) |
| `fleetForwardEntry` | Approve | Recognizes only admitted fleet-forward and replica arms. [Predicate](internal/edge/pathremote.go:171) |
| `fleetFrontTarget` | Approve | Requires an ungated target served on the hub. [Predicate](internal/edge/pathselect.go:488) |
| `isFleetForwardFront` | Approve | Requires the exact fleet-front hostname and excludes aliases. [Predicate](internal/edge/pathselect.go:475) |
| `sameBoxTarget` | Approve | Enforces target eligibility against the supplied front. Finding 1 concerns how the new fold binds the claim to that front. [Target check](internal/edge/pathselect.go:361) |
| `pathRoutesTo` | Approve | Uses dispatch’s target check for purge authority. [Predicate](internal/edge/purge_header.go:649) |
| `Edge.pathMatch` | Approve quiet disposition | Delegates route-field checks to `sameBoxTarget`. [Delegation](internal/edge/pathselect.go:327) |

| Envelope | Verdict | Basis |
|---|---|---|
| `.` | Approve | CLI input remains caller-scoped. [File read](domains_cli.go:630) |
| `internal/domains` | Approve | The alias and path writers carry the same claim’s account and app. [Alias](internal/domains/aliases.go:621) · [Path](internal/domains/aliases.go:1172) |
| `internal/edge` | **Reject** | Task 7 introduces both P1s in the alias fold. [Fold](internal/edge/pathremote.go:140) |
| `internal/gate` | Approve | The prior cookie-removal and refusal checks carry forward. [Cookie handling](internal/gate/gate.go:312) |

`git diff --check` passed. The targeted edge and census tests could not start because the sandbox denied creation of Go’s work directory. The sandbox also blocked access to amadan, so the verdict was not recorded on #280.

**NOT READY**  
**CENSUS REJECTED** — `attachAliasPaths`, `Edge.Reload`, and the `internal/edge` envelope.