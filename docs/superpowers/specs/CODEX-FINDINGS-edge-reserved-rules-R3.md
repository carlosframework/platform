## Round 2 findings at `a24238037`

| Round 2 finding | Round 3 disposition |
|---|---|
| P1-1 · Held-stream registration | **Partly resolved.** Every successful local leg admission reaches the new guard. The guard checks the current host entry, while the leg uses the app and proxy captured at registration. |
| P1-2 · Capability shared across fleet clients | **Moot under the cut.** A correctly identified door-backed fleet box starts no rules reader. Fleet identification itself has a separate defect below. |
| P1-3 · Store-open recovery | **Moot under the cut.** Rev 4 explicitly excludes recovery when both pass loops exit at boot. |
| P1-4 · App-lifetime writes | **Partly resolved.** Replacement during the body read is covered. Replacement between the app gate and the identity snapshot is still accepted. |
| P1-5 · Far-cache waiter | **Resolved.** After a joined fill returns, the waiter checks the published owner rules before calling `hit`. The buffered fill leader has a separate delivery path. |
| P1-6 · Stalled object body | **Resolved for pass progress.** Each read gets ten seconds. A timeout preserves the row, leaves the read due, and lets the pass advance. A reader-lifetime issue remains below. |
| P1-7 · JSON `null` clears rules | **Resolved.** A nonempty body must start with an object and decode to exactly one value. The witness checks both the ETag and audit count after refusal. |
| P2-1 · Far-cache admission and accounting | **Resolved at entry and for joined waiters.** The owner check precedes canonicalization, guard, metering, cache lookup, and Range handling. |
| P2-2 · Existing unconfirmed row after capability discovery | **Moot for fleet capability discovery.** Rev 4 removes the fleet reader. The separate requirement that an optimized app have a *confirmed* empty row is still missing on an armed edge. |
| P2-3 · Stored-object memory bound | **Resolved.** Both readers require streaming. The console retains a capped prefix and hashes the same DirStore stream for the recovery ETag. |
| P2-4 · Console and host agree on readable rules | **Resolved.** Both call `Parse` and `NormalizeValid`. Console GET retains the ETag on a validation failure. |
| P2-5 · Approved CLI refusal bytes | **Partly resolved.** All 27 recorded literals match, including ER-27. Merged lists are checked before PUT, but valid lists can still produce the unapproved 413 text. |
| P2-6 · Positional arguments | **Resolved.** All three verbs require `fs.NArg() == 0` before resolving the target. |

## P1

1. **T3 · A buffered far-cache leader can deliver an entry after the app gets rules.** A Range, HEAD, or conditional request can lead a cold fill and wait without committing a response. While it waits, the far edge can publish nonempty rules for the owner. The new check protects joined waiters, but `leadAssetFill` sends the leader directly to `serveAssetEntry`. A Range leader can therefore receive bytes from a newly private path. Recheck the owner immediately before buffered far delivery and forward through ordinary home admission if the row is pending or nonempty. Cover the initiating Range request as well as a joined waiter. **Invariant:** every deferred delivery from the far cache requires a currently eligible owner. `internal/edge/assetcatch.go:222`, `:570`, `:773`, `:1294`, `:1317`.

2. **T3 · The held-leg guard can authorize a different app from the one the leg calls.** The task retains `rt` and `proxy`. At leg open, `heldRulesAllow` looks up only the hostname and returns true for a missing host or a current entry with empty rules. If a reload removes or reassigns that hostname while the original app acquires rules, an already-admitted leg can pass the guard and call the old proxy. Publication precedes both activator retirement and the held-stream sweep. Require the current route to match the admitted app and route identity, require confirmed empty rules for that app, and end the stream on a missing or changed route. **Invariant:** the policy checked at leg open belongs to the backend receiving the leg. `internal/edge/heldstream.go:365`, `:529`, `:650`, `:658`; `internal/edge/edgerules.go:174`; `internal/edge/edge.go:1678`, `:1692`, `:1702`.

3. **T3 · The hub can forward a hold marker for an app whose rules it has loaded.** `classifyHold` preserves the marker unconditionally for `viaTunnel`. Fleet forward rows take that branch. A hibernating destination on an unarmed fleet box can then open and reopen held legs without returning to hub admission. This applies to traffic passing **through the hub**, beyond Rev 4’s accepted limit for direct fleet routes. Strip the marker at the enforcing hub when the selected app has rules. For downstream streams that cannot observe subsequent hub policy changes, refuse remote holding up front or arrange for the hub to terminate them on change. **Invariant:** forwarding must preserve the hub’s decision that the app cannot be held. `internal/edge/edge.go:1234`, `:2351`, `:2772`, `:3273`, `:3280`, `:4699`; `internal/host/edgerules_pass.go:149`.

4. **T5 · Fleet exclusion depends on the store transport.** `edgeRulesFleetBox` calls `doorFleet`. That helper returns empty when a deployment bucket or directory is configured, and when fleet identity resolution fails. A fleet box with a directory store can consequently arm, seed, and run both passes. A fleet-marked box with an unusable label can arm with no usable store and leave routes pending. The host already recognizes an invalid fleet identity and a fleet-shaped `CARLOS_REGION` as fleet cases. Use box role and placement for the exclusion at all three entry points. Cover directory-backed and invalid-identity fleet configurations alongside the existing door-backed witness. I found no ordinary region configuration incorrectly excluded by the current predicate. **Invariant:** fleet membership determines whether v1 arms. `internal/host/edgerules_pass.go:118`, `:128`, `:149`, `:209`; `internal/host/agent.go:2172`; `internal/host/fleetidentity.go:112`; `internal/host/edgerules_wiring_test.go:241`.

5. **T6 · The console can accept rules for an existing legacy fleet instance.** `edgeRulesOnFleet` scans instance records only. The console also supports earlier fleet instances whose placement exists solely on their registry route. There is an existing fixture for exactly that case. The new PUT sees an empty record list and saves the rules even though the fleet instance already exists. Include live, account-and-app-matched legacy instance routes in the check under the app lock. Preserve the existing treatment of stale forward rows and permit clearing. **Invariant:** a successful nonempty PUT must cover every existing supported representation of a fleet instance. `internal/console/apiedgerules.go:59`, `:225`, `:235`; `internal/console/regionfacts.go:116`; `internal/console/fleets.go:766`; `internal/console/fleets_test.go:393`.

6. **T6 · The app gate and the lifetime check can authorize different app lifetimes.** The resolver checks linked-app policy and app existence before returning. The PUT then takes a separate identity snapshot. If the admitted app is replaced between those operations, both the snapshot and the locked comparison see the replacement. In particular, an ordinary app can pass the linked-app refusal and be replaced by a linked app before the snapshot. Its link then compares equal under the lock, allowing a write through a door declared `linkedRefuse`. Capture lifetime and link in the read used to admit the app, apply the door policy to that identity, and compare it under the lock. The new body-read witness starts after this window. **Invariant:** admission and mutation must refer to the same app lifetime and link. `internal/console/apicli.go:91`, `:95`; `internal/console/linkedpolicy.go:205`; `internal/console/apiedgerules.go:172`, `:178`, `:225`; `internal/console/claim_route_writes.go:101`; `internal/console/apiedgerules_test.go:594`.

## P2

| Task and fault family | Failure and concrete fix |
|---|---|
| T3 · Held-stream registration | A sleeping app can acquire rules before registration and still occupy a held slot. `holdsHost` checks hibernation alone. A refused leg calls `hold()` and commits an event stream before reaching the new guard. Check policy immediately after registration as well as at leg open. `internal/edge/heldstream.go:356`, `:515`, `:529`, `:632`; `internal/edge/edge.go:3331`. |
| T3 · Confirmed policy state | `loadEdgeRules` discards `Unconfirmed`. If an armed edge loads a persisted unconfirmed empty row, both optimizations treat it as confirmed. Omit unconfirmed rows from the armed matcher map so the ordinary missing-row path requests confirmation. `internal/registry/edgerules.go:27`; `internal/edge/edgerules.go:79`, `:87`, `:125`; `internal/edge/edge.go:3273`. |
| T5 · Reader lifetime | The timeout releases the pass, but a body whose `Close` does not interrupt `Read` leaves its goroutine behind. The new witness starts two such reads and releases them only in test cleanup. Require interruptible reads from supported stores, or retain one outstanding read per app until it exits so retries cannot accumulate workers. `internal/host/edgerules_pass.go:419`, `:428`; `internal/host/edgerules_pass_test.go:504`, `:541`, `:572`. |
| T7 · Valid CLI input and approved output | `NormalizeValid` checks entry counts and lengths. The sender then uses `json.Marshal`, whose HTML escaping can expand valid token characters such as `&` sixfold. A legal list can exceed the 16 KiB wire cap and print `request body too large`. Send the validated rules with compact JSON and HTML escaping disabled, and pin the maximum valid encoded case. Direct-bucket mode also emits a borrowed sentence outside ER-1–27. Use approved usage there or record that sentence. `reserved_cli.go:144`, `:282`, `:356`, `:406`; `apimode.go:823`; `internal/console/apiedgerules.go:26`; `internal/console/authcli.go:705`; `canary_retire.go:23`. |

**P3.** Correct the census card’s `serveAssetFar` description, which still says the far edge answers a private-path 404. Rev 4 forwards it. Deferred items #2, #3, #4, #9, and #13 can wait. #1 can close because the decoded characters can match. #5 and #6 were corrected. The earlier fixes cover #7, #8, #10, #11, #12, and #14 for their reported cases. Audit durability remains deferred by ruling. `docs/superpowers/notes/census-proposal-edge-reserved-rules-1689.md:21`; `internal/edge/assetcatch.go:1164`.

**Stopping rule.** The P1s have three causes: deferred delivery under an earlier admission, incomplete fleet identification, and a console write bound to a later identity. Cutting held streams and far-cache delivery wherever eligibility cannot be established removes the first family. Refusing fleet cases up front removes the second only if the check covers both box role and legacy placement. The console lifetime defect needs one identity from admission through mutation. Round 3 exhausts the review budget. The branch should stay unmerged.

## Census verdict

I approve all **35 card entries and six envelopes** for root-input authority at `a2423803770251c22613634dc3fcf9eaf6bc7283`. The serving findings above concern what the edge delivers and what the console admits. The edge service runs as `carlos`, and the registry worker refuses root. `internal/host/units/carlos-edge.service:58`; `internal/registry/remote.go:252`.

| Card unit or envelope | Verdict | Basis at this tip |
|---|---|---|
| `Edge.ServeHTTP` | Approve | Applies an in-memory policy to the selected route and request. `internal/edge/edge.go:2772` |
| `classifyHold` | Approve | Reads the matcher already attached to the upstream. `internal/edge/edge.go:3273` |
| `storeDoor.serveObject` | Approve | The read ACL and canonical key precede the absence mark. `internal/edge/storedoor.go:248`, `:259` |
| `store.Delete` | Approve | Same authenticated DELETE target. `internal/fleetapi/fleetapi.go:321` |
| `store.Get` | Approve | Same keyed GET, with stricter absence classification. `internal/fleetapi/fleetapi.go:142`, `:255` |
| `store.ListETags` | Approve | Same scoped listing and decoder. `internal/fleetapi/fleetapi.go:355` |
| `store.Open` | Approve | Streams the existing keyed GET. `internal/fleetapi/fleetapi.go:169` |
| `store.Put` | Approve | Preserves the target and CAS headers. `internal/fleetapi/fleetapi.go:286` |
| `store.listDecode` | Approve | Preserves the listing endpoint and prefix. `internal/fleetapi/fleetapi.go:393` |
| `fastConvergeLoop` | Approve | Seeds through the agent’s existing deploy store. `internal/host/agent.go:3762` |
| `runAgent` | Approve | Wires the matcher into the unprivileged edge ready hook. `internal/host/agent.go:1323` |
| `Registry.Fingerprint` | Approve | Adds a fixed query on the existing registry handle. `internal/registry/registry.go:4413` |
| `Registry.SnapshotFingerprint` | Approve | Hashes the same fixed section. `internal/registry/registry.go:4722` |
| `Registry.migrate` | Approve | Chains fixed additive DDL. `internal/registry/registry.go:953` |
| `Edge.serveAssetFar` | Approve | Reads published owner identity and the existing cache. The added route values supply no privileged pathname or dial target. `internal/edge/assetcatch.go:1156`, `:1294` |
| `Registry.dispatchRemote` | Approve | Delegates to a closed method switch. `internal/registry/remote_dispatch.go:536` |
| `Edge.edgeRulesPendingFor` | Approve | Reads the selected route and in-process arm state. `internal/edge/edgerules.go:162` |
| `Edge.ownerRulesCacheable` | Approve | Looks up the published account/app matcher in memory. `internal/edge/edgerules.go:117` |
| `edgeRulesApply` | Approve | Tests the supplied route’s app field. `internal/edge/edgerules.go:68` |
| `edgeRulesFor` | Approve | Attaches a matcher or records a pending pair in memory. `internal/edge/edgerules.go:97` |
| `edgeRulesTrailerBody.Read` | Approve | Filters trailers on the already-open request body. `internal/edge/edgerules.go:219` |
| `loadEdgeRules` | Approve | Parses supplied rows as matcher data. `internal/edge/edgerules.go:77` |
| `edgeRulesPairs` | Approve | Derives identities from supplied routes. `internal/host/edgerules_pass.go:168` |
| `edgeRulesPassAt` | Approve | Reconciles agent-owned rules rows through the configured store and registry. `internal/host/edgerules_pass.go:225` |
| `edgeRulesRowFor` | Approve | Filters rows from the fixed registry query. `internal/host/edgerules_pass.go:515` |
| `edgeRulesServed` | Approve | Combines registry routes with the existing asset-owner source. `internal/host/edgerules_pass.go:197` |
| `readEdgeRulesObject` | Approve | Streams the selected setting through the agent’s store. Its contents cannot select another object or command. `internal/host/edgerules_pass.go:407` |
| `Registry.DeleteEdgeRules` | Approve | Uses fixed SQL with two bound values. `internal/registry/edgerules.go:114` |
| `Registry.ListEdgeRules` | Approve | Reopens the established registry path and runs a fixed SELECT. `internal/registry/edgerules.go:58`, `:69` |
| `Registry.SetEdgeRules` | Approve | Binds identity and opaque rule bytes to a fixed upsert. `internal/registry/edgerules.go:103` |
| `Registry.dispatchRemoteEdgeRules` | Approve | Allows three named operations and refuses unknown methods. `internal/registry/edgerules.go:155` |
| `Registry.migrateEdgeRules` | Approve | Uses a fixed table, columns, and primary key. `internal/registry/edgerules.go:33` |
| `fingerprintEdgeRules` | Approve | Hashes data from a fixed ordered query. `internal/registry/edgerules.go:130` |
| Changed registry schema | Approve | Row and worker fields carry identity, rules, and confirmation state. `internal/registry/edgerules.go:24`; `internal/registry/remote_dispatch.go:102` |
| `Edge.Reload` | Approve | Publishes compiled rows and signals the existing held set. `internal/edge/edge.go:1151`, `:1678`, `:1702` |
| Envelope `.` | Approve | CLI operations use the existing authenticated console transport and object CAS. `reserved_cli.go:318`, `:342` |
| Envelope `internal/edge` | Approve | Changes use request streams, published routes, the existing cache, and authorized store-door replies. `internal/edge/heldstream.go:529`; `internal/edge/assetcatch.go:1164`; `internal/edge/storedoor.go:259` |
| Envelope `internal/edgerules` | Approve | Key construction, validation, compilation, and matching operate on supplied values. `internal/edgerules/edgerules.go:64`, `:148`, `:336`, `:392` |
| Envelope `internal/fleetapi` | Approve | Records reply metadata without expanding credentials, targets, or permissions. `internal/fleetapi/fleetapi.go:124`, `:201`, `:255` |
| Envelope `internal/host` | Approve | The agent uses its existing store selector, registry, route source, and asset-owner source. `internal/host/edgerules_pass.go:148`, `:197`, `:410` |
| Envelope `internal/registry` | Approve | Fixed SQL and worker dispatch operate on the established database. `internal/registry/edgerules.go:34`, `:69`, `:103`, `:155` |

The local Amadan branch ref matched the requested tip, and the merge base matched `06ccb1f7d`. I checked both diff ranges. Changed Go files were `gofmt`-clean, and all 27 copy literals matched their designated files byte for byte. The fix diff passed `git diff --check`. The whole-branch check flagged trailing empty TSV fields at `parity/parity.tsv:99`. The read-only sandbox prevented the focused Go test from starting. Amadan DNS was blocked, so live CI is unverified and the branch discussion and #280 census record remain pending. The worktree stayed clean.

**NOT READY**