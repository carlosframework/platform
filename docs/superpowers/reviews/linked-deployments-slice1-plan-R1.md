# Linked deployments slice 1 plan, round 1 findings

Plan commit 4b88eeaf. Both reviewers NOT READY. Rev 2 of the plan addresses every P1 and P2 below; P3s were folded in where cheap.

## Astra (gpt-6-astra, high)

1. **P1 — Tasks 7–8: publication authorization is stored as a hostname, not an app identity.** `home_link_apps` retains only `name → home_host`, and `ServeLinked` receives only that host ([plan:227](/home/paulca/.cache/tmp/claude-1001/design-linked-deployments/docs/superpowers/plans/2026-11-10-linked-deployments-slice1.md:227), [plan:255](/home/paulca/.cache/tmp/claude-1001/design-linked-deployments/docs/superpowers/plans/2026-11-10-linked-deployments-slice1.md:255)). Registry upserts can replace the host’s app, kind and backend ([registry.go:1585](/home/paulca/.cache/tmp/claude-1001/design-linked-deployments/internal/registry/registry.go:1585)). After reassignment, requests naming the old publication reach the new, unpublished app. The upstream map also contains edge-owned static and status handlers ([edge.go:1193](/home/paulca/.cache/tmp/claude-1001/design-linked-deployments/internal/edge/edge.go:1193)); mere map membership is insufficient. **Fix:** retain the published home account/app identity and validate it against the selected route on every request, positively admitting only supported local instance backends. Test host reassignment and edge-owned handlers. **Fault family:** published-app identity must bound home access.

2. **P1 — Tasks 7–8: deleting the publication does not immediately revoke home serving.** Unpublish deletes the registry entry before contacting the hub, but `linkHandler` reads an atomic snapshot refreshed only on reload ([plan:234](/home/paulca/.cache/tmp/claude-1001/design-linked-deployments/docs/superpowers/plans/2026-11-10-linked-deployments-slice1.md:234), [plan:256](/home/paulca/.cache/tmp/claude-1001/design-linked-deployments/docs/superpowers/plans/2026-11-10-linked-deployments-slice1.md:256)). The watcher polls every two seconds ([edge.go:3545](/home/paulca/.cache/tmp/claude-1001/design-linked-deployments/internal/edge/edge.go:3545)). Requests therefore still pass after deletion and during the serving-console call. Existing WebSockets never re-enter the handler; the existing upgrade sweep belongs to the hub ([upgrades.go:259](/home/paulca/.cache/tmp/claude-1001/design-linked-deployments/internal/edge/upgrades.go:259)). A misbehaving hub can retain those streams. **Fix:** synchronously revoke home admission before the outbound DELETE and cancel streams belonging to the publication. Test with home reload paused and an already-open WebSocket. **Fault family:** publication revocation must be enforced at home.

3. **P1 — Task 2: the claimed forward-row collision protection does not exist.** The plan says existing `ErrHostHeld` checks prevent overwriting a link row ([plan:103](/home/paulca/.cache/tmp/claude-1001/design-linked-deployments/docs/superpowers/plans/2026-11-10-linked-deployments-slice1.md:103)). In fact, `mint` accepts an existing forward row ([forward.go:288](/home/paulca/.cache/tmp/claude-1001/design-linked-deployments/internal/provision/forward.go:288)), and `PutForward` rejects other **kinds**, then overwrites an ordinary forward row’s account, app and region ([forward.go:401](/home/paulca/.cache/tmp/claude-1001/design-linked-deployments/internal/registry/forward.go:401), [forward.go:299](/home/paulca/.cache/tmp/claude-1001/design-linked-deployments/internal/registry/forward.go:299)). A fleet record naming the publication host replaces the link route; the proposed test fails. `DeleteForward` likewise checks only host and kind ([forward.go:435](/home/paulca/.cache/tmp/claude-1001/design-linked-deployments/internal/registry/forward.go:435)). **Fix:** enforce fleet/link ownership separation atomically in both writes and deletes, including expected link identity for publication deletion. **Fault family:** reconciler ownership must remain disjoint.

4. **P1 — Task 5: the linked-app guard blocks required features and misses forbidden mutations.** Guarding every `apiAccountAppSaying` call ([plan:184](/home/paulca/.cache/tmp/claude-1001/design-linked-deployments/docs/superpowers/plans/2026-11-10-linked-deployments-slice1.md:184)) rejects analytics: `handleAPIAnalytics` uses `instanceGate`, which calls that resolver ([apianalytics.go:51](/home/paulca/.cache/tmp/claude-1001/design-linked-deployments/internal/console/apianalytics.go:51), [apiinstances.go:121](/home/paulca/.cache/tmp/claude-1001/design-linked-deployments/internal/console/apiinstances.go:121)). Meanwhile browser promote and environment handlers use `accountApp`, outside the proposed guard ([server.go:5648](/home/paulca/.cache/tmp/claude-1001/design-linked-deployments/internal/console/server.go:5648), [envform.go:722](/home/paulca/.cache/tmp/claude-1001/design-linked-deployments/internal/console/envform.go:722)). The proposed test excludes routes that do not already reach the guarded resolver. **Fix:** enumerate permitted and forbidden operations across browser and CLI routes, apply one shared linked-app policy, and test coverage independently of existing helper usage. Preserve analytics/protection/usage; refuse code/config operations and slice-1 custom-domain attachment. **Fault family:** serving-side app authority.

5. **P1 — Tasks 4 and 8: the registration URL cannot be dialled.** Task 4 returns `wss://…/register` ([plan:156](/home/paulca/.cache/tmp/claude-1001/design-linked-deployments/docs/superpowers/plans/2026-11-10-linked-deployments-slice1.md:156)); Task 8 passes it directly to `tunnelclient.Loop`. `Dial` accepts only `https` and `http`, returning “unsupported scheme” otherwise ([tunnelclient.go:204](/home/paulca/.cache/tmp/claude-1001/design-linked-deployments/internal/tunnelclient/tunnelclient.go:204)). Every real link remains disconnected. **Fix:** return an `https` registration URL and test the actual approval response through the actual dialler. **Fault family:** registration protocol compatibility.

6. **P1 — Tasks 1, 3 and 5: required interface propagation is incomplete.** Task 5 calls `reg.PutForward`, but `consoleRegistry` exposes neither `PutForward` nor `DeleteForward` ([view.go:522](/home/paulca/.cache/tmp/claude-1001/design-linked-deployments/internal/console/view.go:522)); Task 1’s explicit additions omit both. The changed `FleetArmVerdict` signature also has production callers outside Task 3’s file list: [edgesfile.go:649](/home/paulca/.cache/tmp/claude-1001/design-linked-deployments/internal/host/edgesfile.go:649), [hub.go:72](/home/paulca/.cache/tmp/claude-1001/design-linked-deployments/internal/host/hub.go:72), and [apiinstances.go:429](/home/paulca/.cache/tmp/claude-1001/design-linked-deployments/internal/console/apiinstances.go:429). Leaving these unchanged fails compilation; passing empty link owners would withhold link hosts from backhaul publication. **Fix:** specify every caller’s ownership inputs and update interfaces, implementations and fixtures. Correct the dispatcher path to `internal/registry/remote_dispatch.go`; the named host path does not exist. **Fault family:** shared routing-interface consistency.

7. **P1 — Tasks 5–10: the planned changes fail mandatory parity/documentation gates.** New console routes require parity entries ([parity_test.go:48](/home/paulca/.cache/tmp/claude-1001/design-linked-deployments/internal/console/parity_test.go:48)); new top-level CLI commands require headings on the CLI reference page ([cli_test.go:80](/home/paulca/.cache/tmp/claude-1001/design-linked-deployments/internal/docsite/cli_test.go:80)). Task 10 adds only a standalone guide ([plan:286](/home/paulca/.cache/tmp/claude-1001/design-linked-deployments/docs/superpowers/plans/2026-11-10-linked-deployments-slice1.md:286)). **Fix:** add the parity rows, regenerate the command projection/parity documentation, add `link` and `links` reference headings, and run the targeted parity/docsite checks. **Fault family:** declared public-interface completeness.

8. **P2 — Tasks 4/7 and self-review: unsupported serving consoles are not safely identified.** The version-floor argument relies on eventual tunnel refusal ([plan:303](/home/paulca/.cache/tmp/claude-1001/design-linked-deployments/docs/superpowers/plans/2026-11-10-linked-deployments-slice1.md:303)). Existing `/auth/cli/start` accepts only `label` through a decoder that ignores unknown fields ([authcli.go:762](/home/paulca/.cache/tmp/claude-1001/design-linked-deployments/internal/console/authcli.go:762), [authcli.go:647](/home/paulca/.cache/tmp/claude-1001/design-linked-deployments/internal/console/authcli.go:647)). Sending `purpose: link` to it starts an ordinary user login. **Fix:** require an explicit link capability/purpose acknowledgement before presenting approval, validate the poll response, and test an old serving console. **Fault family:** credential-kind negotiation must not silently widen authority.

9. **P2 — Tasks 3–4: complete the credential-containment proof.** Merging link hashes into dynamic auth makes `VerifyDynamic` return `link:<id>` as a fleet ([tunnel.go:343](/home/paulca/.cache/tmp/claude-1001/design-linked-deployments/internal/edge/tunnel.go:343)), contrary to the spec’s explicit refusal requirement. The proposed store-door refusal protects that caller but leaves the helper’s contract wrong. Also, the route-walk test needs gate-aware fixtures: declarations have configuration gates and placeholders beyond `acct/app/host` ([routedecls.go:35](/home/paulca/.cache/tmp/claude-1001/design-linked-deployments/internal/console/routedecls.go:35), [routedecls.go:456](/home/paulca/.cache/tmp/claude-1001/design-linked-deployments/internal/console/routedecls.go:456)). **Fix:** separate channel authentication from fleet-identity verification, explicitly exclude links from fleet helpers, and exercise every declared gate/route with valid request fixtures and positive registration controls. **Fault family:** link credentials must never become fleet or person authority.

NOT READY

## Fable 5.2

## P1

**1. Task 4: `tunnel_url` uses a scheme the dialer refuses.**
- Problem: the poll response sets `tunnel_url` to `wss://` + `TunnelHost` + `/register`, and Task 8 passes it as `tunnelclient.Config.URL`.
- Evidence: `internal/tunnelclient/tunnelclient.go:204-220` accepts only `https` and `http`; anything else returns `unsupported scheme`.
- Failure: every home dial fails and backs off forever, so no link ever connects. Task 8's tests build their own hub URL and would not catch it.
- Fix: use `https://<TunnelHost>/register`, and have `TestLinkApprovalMintsLinkToken` pass the returned URL to `tunnelclient.Dial`.
- Family: interface contract between tasks.

**2. Task 3: `FleetArmVerdict` changes are under-specified and miss three callers.**
- Problem: the plan gives a new signature for `FleetServeEligible` only and lists only `fleetforward.go` and `edge.go`.
- Evidence:
  - `FleetArmVerdict` is also called at `internal/host/hub.go:72` (alias pass), `internal/host/edgesfile.go:649` and `internal/console/apiinstances.go:429`.
  - `fleetArmInputs` (`hub.go:26-36`) returns fleet owners only.
  - `fleetforward.go:284-286` fills `Arm` only for a `FleetPlacement`; `DispatchArm` (`:172-176`) returns `ArmNone` for a forward row not in `Arm`.
  - `FleetServed` (`:230`) has no link field.
- Failure: `internal/host` and `internal/console` do not compile. If the callers pass nil link owners, link hosts are withheld from the edges file (`edgesfile.go:650-653`), so other edges cannot backhaul to the hub. Even on the hub, an eligible link row gets no map entry.
- Fix: state `FleetArmVerdict`'s new signature, extend `fleetArmInputs` with `LinkOwners()`, add a link field to `FleetServed` and `Arm`, and list all four call sites.
- Family: one verdict, three readers.

## P2

**3. Task 2 step 3: the "host-held" claim is false.**
- Evidence: `mint` (`internal/provision/forward.go:291-302`) treats only non-forward rows as held, and `putForwardSQL` (`internal/registry/forward.go:346`) overwrites any `kind='forward'` row.
- Failure: a fleet record naming a link host rewrites the link row to `fleet/<x>`, so the planned assertion fails. The console's `PutForward` can likewise overwrite a fleet forward row.
- Fix: `PutForward` returns `ErrHostHeld` when the stored row's placement class (link or fleet) differs; `mint` reports it as held.
- Family: forward-row ownership.

**4. Task 5: the linked-app guard misses the browser doors and over-blocks reads.**
- Evidence: the guard lives in `apiAccountAppSaying` (`internal/console/apicli.go:69`). Browser doors at `routedecls.go:225-280` (restart, promote, rollback, environments) never reach it.
- Failure: any browser door that deletes, renames or transfers the app leaves a forward row that Task 2 exempts from retirement. It keeps serving outside the cap, and Unlink misses it because Unlink enumerates `apps` rows (anti-goal 3).
- Second problem: refusing every GET contradicts spec §5.4 and §6.0, which promise analytics, protection and usage for linked apps.
- Fix: guard the browser app resolver too, and extend the walk to `/a/{sqid}/apps/{app}` patterns. Allow-list the read surfaces the spec keeps. Have unlink delete forward rows by `Region == link/<id>` from the registry.
- Family: one guard, every app door.

**5. Task 4: the link token row's lifecycle is unspecified.**
- Expiry: `PollCLIAuth` stamps `now+CLITokenTTL` (`authstore.go:587-590`) and the purge deletes expired rows (`:478`). If inherited, the link API dies at day 90 while the registry hash stays active: the tunnel serves but home cannot unpublish or rotate.
- Side doors: `CLITokens(address)` lists every kind (`:718-720`), `RevokeCLIToken` deletes by hash and address (`:763`), and `RevokeAccountToken` has no kind filter (`svcprincipal.go:534`). Each kills the row without `RevokeLinkChannel`, so the channel and forward rows outlive the revocation.
- Fix: `expires_at = 0`; exclude `kind='link'` from those listings and revokes, or route them through `unlink`. Test both.
- Family: revocation completeness.

**6. Task 8: `ServeLinked` and the published set do not fully hold anti-goal 1.**
- `home_link_apps` stores `name → home_host` only. If that host is later reassigned to another home app, Carloku reaches an app nobody published. Fix: store the home account and app, and have `ServeLinked` require the route's `Account` and `App` to match.
- The cited "dispatch tail" `edge.go:2690-2696` is the upgrade branch. A direct dispatch skips `admissionRefuses` (`:2134`, holds and imports), the password gate (`:2611`) and `trackUpgrade` (`:2666`). Fix: name the stages `ServeLinked` keeps; refuse to publish a gated app, or apply the gate.
- It must use the exact map entry, not `lookupUpstream` or `lookupUpstreamPath` (`:1785`, `:1840`), which add wildcard and path-map targets. Add a test with a `route_paths` prefix pointing at `admin`.
- Family: home-side enforcement by app.

**7. Task 3: WebSockets through a link are not planned.**
- Evidence: an upgrade is admitted only with a non-`ArmNone` tenancy (`edge.go:2687`) that still matches at reserve time (`upgrades.go:210`); otherwise `errNoAdmission` gives a 502. `tenancy` has no link field, and no task or test covers it.
- Fix: define the link tenancy (arm, account, app, link ID) and add a WebSocket case to `TestLinkEndToEnd`.
- Family: spec goal 3.

**8. Task 3: `SetLinkSeen` has no ordering or restart rule.**
- Evidence: `internal/edge` makes no registry writes today, and the hub exposes no state-change hook (`tunnel.go:277-284`, `:308`, `:419`).
- Failure: a hub restart leaves `connected=1` stale. A re-register closes the old connection after the new one publishes, so "disconnected" lands last.
- Fix: guard writes by connection generation and clear all rows at hub start, or answer reachability from the live hub.
- Family: goal 6 truthfulness.

**9. Tasks 4 and 5: the two-store writes are not retry-safe.**
- Publish writes the `apps` row and then `PutForward`. A failure in between makes the retry return 409 "name taken".
- `PutLinkChannel` runs after the poll transaction has burned the request, so a failure leaves a token no hub accepts.
- Fix: make publish idempotent for the same link (re-put the row), and re-assert the link channel on each link API call.
- Family: crash consistency.

## P3

- `remote_dispatch.go` is at `internal/registry/`, not `internal/host/` (Tasks 1 and 7).
- `consoleRegistry` (`view.go:522-544`) lacks `PutForward` and `DeleteForward`; Task 5 needs both.
- The spec says `carlos links list`; the plan says `links ls`.
- `accountfleet.go:144` counts a link row's app as a platform app, and `regionlabel.ForRoute` labels `link/<id>` as a region code.
- A lost rotate response leaves home holding a revoked token; document relinking as the recovery.
- `principalKey` gives every link in an account the same rate key (`svcprincipal.go:577`).

## Checked and sound

- Credential containment holds. The store door 404s through `fleetAccount`, provided link owners are never merged into the map stored at `edge.go:1435`. `fleetIdentityOK` cannot match a `:` fleet name. `CLITokenAddress` refuses every non-user kind. `/register` under a fleet name fails the hash check.
- `cliGateRefused` (`authcli.go:512-515`) would pass a third kind through today, so Task 4's explicit refusal is required. Its `routeDecls` walk does catch routes added later.
- Revocation holds within the 2 s Watch poll plus one reload; `tunnel.go:269-276` closes the registration race.

**NOT READY**: P1s 1 and 2.
