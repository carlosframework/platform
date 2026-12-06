## Round 2 dispositions

| R2 finding | R3 disposition |
|---|---|
| P1-1 — hub-issued gate cookie reaches a fleet app | **Moot under the gate ruling.** A fleet prefix can select only an ungated local target. The hub strips the gate cookie before handing the request to that target. `internal/edge/pathselect.go:488`, `internal/edge/edge.go:4554` |
| P1-2 — `.carlos` routes differently by ingress | **Partly resolved.** New publishes get 422 and every box excludes the segment during derivation. A row persisted before upgrade can still intercept a fleet login. See P1 below. |
| P1-3 — replica-backed forward loses its map | **Resolved.** Reload assigns `ArmReplica`, and `fleetForwardEntry` admits both fleet arms while excluding `ArmLink`. `internal/edge/edge.go:1221`, `internal/edge/pathremote.go:125`, `internal/edge/fleetforward_test.go:766` |
| P1-4 — an unselectable target grants purge authority | **Resolved for target eligibility.** Dispatch and both purge checks use `sameBoxTarget`. A retained `.carlos` row can still count because dispatch itself accepts it during the upgrade window. `internal/edge/pathselect.go:327`, `internal/edge/purge_header.go:649`, `internal/edge/purge_header.go:878` |
| P1-5 — a valid map exceeds the CLI read-back limit | **Resolved.** The GET now uses a bounded 16 MiB reader against an 8 MiB publish cap. `apimode_domainpaths.go:19`, `apimode_domainpaths.go:33`, `apimode_limit.go:21` |
| P1-6 — trailing input can clear a map | **Resolved.** The parser requires a closing brace followed by EOF before the command can PUT. Tests include both stray closing delimiters. `domains_cli.go:531`, `domains_cli.go:658`, `domains_cli_test.go:814` |
| P1-7 — golden and code-health mismatches | **Resolved in source.** The changed help strings match both leaf records and all six parent records. Writer errors return to the command boundary, `ServeHTTP` substitutes one gate call, and the API methods moved out of `apimode.go`. `domains_cli.go:509`, `internal/edge/edge.go:2951`, `testdata/clireg-golden.jsonl:259`, `testdata/clireg-golden.jsonl:269` |
| P2-1 — published owner disagrees with effective target | **Moot under the owner ruling.** Publication excludes forward-host path rows, and the hub checks a door caller against the final upstream. `internal/host/edgesfile.go:842`, `internal/edge/edge.go:2746` |
| P2-2 — platform-alias target cannot purge | **Resolved in code.** Purge resolves the alias to the same canonical instance as dispatch. The added test exercises the predicate only. `internal/edge/pathselect.go:385`, `internal/edge/purge_header.go:651`, `internal/edge/fleetforward_test.go:1119` |
| P2-3 — fully filtered map lacks a no-read witness | **Moot under the gate ruling.** Login classification no longer branches on map length or nilness. The oversized-body test covers an absent map and a populated map. `internal/edge/edge.go:2684`, `internal/edge/fleetforward_test.go:742` |
| P2-4 — parent help says read-only | **Resolved.** Parent help describes wholesale replacement and all three write modes. `domains_cli.go:53` |
| P2-5 — console presents desired state as guaranteed routing | **Not resolved.** The table still says “Served by” and promises that matching requests go there. `internal/console/accountdomains_copy.go:260` |

I reviewed `ada7f8d3a...d63d5d838559c1077c1311ccf4129e99bfcd0e7b`. The supplied tip `f4184564609dfb89d7de1f30c76baf64e4e363dc` adds only the R3 brief. `git diff --check` and `gofmt -l` on the changed Go files were clean. Targeted Go tests stopped before compilation because the read-only filesystem refused Go’s work directory.

## P1

**A previously valid `.carlos` row can stop fleet logins after upgrade.** The startup reconcile deliberately preserves existing `route_paths` rows. An ordinary pass also preserves a row when it cannot read that host’s claim. Reload takes those persisted rows and attaches them to the newly eligible fleet front. If its old `.carlos` entry names an ungated hub app, the initial selection for `POST /.carlos/gate` returns that app. The login check examines the selected app’s `IsForward()` value, so the hub reads the form. An ordinary fleet login then gets a hub 404, or a body-limit refusal, before the fleet receives it. This breaks the byte-for-byte login contract. The new derivation test starts with an empty path table and misses the upgrade case. `internal/host/aliaspass.go:38`, `internal/domains/pathwrite.go:105`, `internal/edge/edge.go:1541`, `internal/edge/pathremote.go:115`, `internal/edge/edge.go:2474`, `internal/edge/edge.go:2684`, `internal/edge/edge.go:2947`, `internal/domains/aliases_paths_test.go:623`

There is one blocking cause: the new edge can serve an old routing table before reconciliation establishes the new invariant. **My recommendation to Paul is to refuse a fleet front’s map up front while its persisted rows contain the reserved segment.** The forward row can keep serving through the fleet during that interval. Cutting hub-side maps for fleet forwards also removes the failure. A regression test should start with the old row already on disk, run the no-removal startup pass, and check that the fleet receives the original login body.

## P2

1. **The census understates purge authority on existing non-fleet fronts.** When a prefix names a platform alias and the responding app identifies itself by the canonical instance hostname, main’s literal comparison refuses the purge. The new comparison admits it. This is the intended R2 alias fix, but the card says “narrows, never widens.” The distinction matters because a whole-host LRU purge can evict other prefixes on that front. Correct the card and overlay basis, and cover a real alias-routed response through purge admission and execution. `docs/superpowers/notes/census-proposal-path-maps-1722.md:11`, `internal/edge/pathselect.go:389`, `internal/edge/purge_header.go:651`, `internal/edge/purge_header.go:757`, `internal/edge/purge_header.go:814`
2. **The console still promises delivery from a published map.** A published `/docs` entry does not match `/docs-old`, and an unavailable or gated hub target leaves a fleet request with the fleet. Label the table as the published map and describe the first-segment match and fallback. The page reads the saved claim, so it can also display an old `.carlos` entry after its derived row is gone. `internal/console/accountdomainspage.go:163`, `internal/console/accountdomains_copy.go:257`, `internal/edge/pathselect.go:244`, `internal/edge/pathselect.go:418`
3. **The branch’s dated design amendment records superseded rulings.** It says the hub resolves fleet logins by `next` and counts forward-host prefixes toward published ownership. The implementation and R3 brief require the opposite on both points. Update the amendment and mark the superseded Task 1 steps in the plan. `docs/superpowers/specs/2026-10-29-fleet-public-routes-design.md:4`, `docs/superpowers/plans/2026-12-06-path-maps-1722.md:40`
4. **An explicitly empty `--file` silently changes the requested operation.** `--file ""` becomes a read, and `--file "" --clear` passes the mutual-exclusion check and clears the map. Track whether the flag was supplied and reject an empty filename before choosing a write mode. `domains_cli.go:498`, `domains_cli.go:518`, `domains_cli.go:536`
5. **The large read-back regression lacks the requested test.** The writer test publishes two short entries. A successful PUT followed by a GET over 1 MiB would catch a future return to the default reader. `domains_cli_test.go:737`, `domains_cli.go:559`, `apimode_domainpaths.go:33`
6. **Cookie stripping rewrites unrelated cookies on ungated prefixes.** The new call also runs when the request contains no gate cookie. The scrubber deletes and rebuilds the entire header, dropping values Go cannot parse and removing quotes from quoted values. This changes what existing non-fleet, ungated path targets receive. Preserve unrelated cookie fields when removing the gate credential. `internal/edge/edge.go:4558`, `internal/gate/gate.go:278`, `internal/gate/gate.go:289`

## P3

The edges-file comment still says a forward host has no path map at the edge. The ownership rule is narrower: publication ignores that map. The updated test already states the distinction accurately. `internal/host/edgesfile.go:836`, `internal/host/edgesfile_forward_test.go:597`

## Census verdicts

| Card unit | Verdict and evidence |
|---|---|
| `attachPaths` | **Reject.** It folds a retained reserved row into a fleet front before ordinary reconciliation removes it. `internal/edge/pathremote.go:106`, `internal/edge/pathremote.go:115` |
| `Edge.selectUpstream` | **Approve its recorded change.** Exact fleet-front selection sets the target’s HA identity from the same routing snapshot. Aliases retain their public-name ordering. `internal/edge/pathselect.go:108`, `internal/edge/pathselect.go:145`, `internal/edge/pathselect.go:475` |
| `Edge.resolvePurgeOwnersIn` | **Approve.** It preserves the live serving-identity check and passes its existing snapshot to the tenancy check. `internal/edge/purge_header.go:548`, `internal/edge/purge_header.go:557` |
| `purgeHostInTenancy` | **Reject as recorded.** The account check holds, but canonical platform-alias resolution adds a previously refused cross-app case. `internal/edge/purge_header.go:624`, `internal/edge/purge_header.go:651` |
| `purgeOwns` | **Reject as recorded.** Execution admits that same new case after rechecking the primary instance. `internal/edge/purge_header.go:878`, `internal/edge/purge_header.go:882` |
| `Edge.ServeHTTP` | **Reject.** Its login decision uses the initially selected target. A retained reserved row can therefore move a fleet login into the hub’s body reader. `internal/edge/edge.go:2474`, `internal/edge/edge.go:2684`, `internal/edge/edge.go:2694` |
| `readPathsFile` | **Approve for root reads.** The interactive command reads stdin or the filename its caller supplied. Parsing completes before the authenticated write. `domains_cli.go:531`, `domains_cli.go:623`, `domains_cli.go:658` |
| `Edge.admitGate` | **Approve for the gate boundary.** Gated routes retain `Admit`, and a selected ungated local target has the gate cookie removed. Unrelated-cookie handling is P2-6. `internal/edge/edge.go:4554`, `internal/gate/gate.go:289` |
| `fleetForwardEntry` | **Approve.** It requires forward kind and an admitted fleet or replica arm. `internal/edge/pathremote.go:125`, `internal/edge/edge.go:1222`, `internal/edge/edge.go:1241` |
| `fleetFrontTarget` | **Approve.** It excludes tunnel-served, forward and password-gated targets using the selected entry already in memory. `internal/edge/pathselect.go:488` |
| `isFleetForwardFront` | **Approve.** It requires exact membership and canonical host equality, and excludes aliases and regional entries. `internal/edge/pathselect.go:475` |
| `sameBoxTarget` | **Approve.** It resolves a platform alias to its verified instance, checks the front’s account and applies fleet target eligibility. `internal/edge/pathselect.go:361`, `internal/edge/pathselect.go:385` |
| `pathRoutesTo` | **Reject as recorded.** It shares dispatch’s target predicate, but its recorded claim that authority only narrows omits the canonical-instance grant. `internal/edge/purge_header.go:649`, `internal/provision/testdata/plan14-root-reads-path-maps-1722.tsv:28` |
| `Edge.pathMatch` | **Approve the quiet disposition.** It delegates route-field checks to `sameBoxTarget` and retains one-hop selection. `internal/edge/pathselect.go:315`, `internal/edge/pathselect.go:327` |

| Re-pinned envelope | Verdict and evidence |
|---|---|
| `.` | **Approve for root reads.** The new file read belongs to the interactive CLI. The write uses the existing authenticated API client and owner-checked endpoint. `domains_cli.go:623`, `apimode_domainpaths.go:64`, `internal/console/apidomains.go:1027` |
| `internal/domains` | **Approve.** The publisher refuses the reserved segment and derivation omits it on every box. The stored claim remains readable. `internal/domains/claims.go:1154`, `internal/domains/claims.go:1176`, `internal/domains/aliases.go:1131` |
| `internal/edge` | **Reject.** A retained row breaks fleet login during upgrade, and the recorded purge basis omits the platform-alias grant. `internal/edge/pathremote.go:115`, `internal/edge/edge.go:2684`, `internal/edge/purge_header.go:651` |
| `internal/gate` | **Approve for root reads.** The exported wrapper delegates to the existing request-header scrubber and adds no external read or credential source. `internal/gate/gate.go:287` |

**NOT READY**