**Verdict: READY AFTER FIXES** — no P1, two P2s. I found no path to an app or the console that skips the strip, and no platform header that the strip removes.

Targeted tests pass in this checkout (`internal/clientip`, `internal/edgerules`, the edge `TestClientIP*`, guard, door and hairpin tests, CLI `Reserved`, console `EdgeRules`). The checkout has an uncommitted change to `internal/edge/clientip_paths_test.go`, so the edge run included it (see P2-1).

## P2

**P2-1. The trailer path test is not in the commit under review** (task 4, tests)
- **Problem:** the brief lists trailers among the cases in `clientip_paths_test.go`, but `TestClientIPTrailers` exists only as an uncommitted working-tree change (+26 lines).
- **Evidence:** `git show 41695644:internal/edge/clientip_paths_test.go` has six tests (lines 129–293) and none mentions a trailer; `git status` shows the file modified.
- **Failure scenario:** a refactor drops `claimTrailerBody` or the `r.Trailer` strip in `stripArrivingClaims` (`internal/edge/clientip.go:56-62`) and nothing fails. The guard only checks that `clientip.Strip` is called somewhere in the function.
- **Fix:** commit the test as it stands; it passes.
- **Invariant:** every claimed path has a committed witness.

**P2-2. Unarmed edges now always remove the CDN pair, and their apps cannot opt in** (design, `setForwarded`)
- **Problem:** `cdnKept` is set only from `up.rules` (`edge.go:2859`), which is nil on any edge that never arms rules: fleet boxes, the devbox edge, a standalone edge. Before this branch those apps received CF-Connecting-IP and True-Client-IP.
- **Evidence:** `forwardHeaders` strips with `keepCDN=false` unless marked (`homemap.go:1840-1843`). The console refuses the opt-in for fleet apps (`apiedgerules.go:254-262`), and the spec lists the unarmed edges (`2026-12-04-edge-reserved-rules-design.md:194-197`, `:392`).
- **Failure scenario:** a fleet app behind Cloudflare that reads CF-Connecting-IP loses it at the roll. It then sees the CDN's address as the visitor, and the owner has no setting to restore it.
- **Fix:** I am not re-arguing where the opt-in lives. Either accept this explicitly and tell fleet owners before the roll, or have an unarmed edge leave the pair as it did before, until fleet boxes read rules.
- **Invariant:** a default-off strip must come with a reachable opt-in.

## P3 (follow-up list)

- **Rollback leaves opted-in apps on 503.** A new agent writes the registry row with `cdn_client_ip`. An edge rolled back below this version fails the strict `Parse` in `loadEdgeRules` (`internal/edge/edgerules.go:94-99`), treats it as no row, and answers 503. The old host pass cannot repair it because it refuses the object and keeps the row (`host/edgerules_pass.go:502-511`). The brief's "keeps its previous row" does not cover this, nor an old box with no previous row. Add to the roll recipe: before rolling back, run `-cdn-ip off` for opted-in apps.
- **The guard only sees `ReverseProxy` in package `edge`.** It fails closed on a method value, a named function other than `tunnelRewrite`, an embedded literal, a missing `Rewrite` and a `Director`. It would miss a handler that sends the inbound request with `Transport.RoundTrip`, a hand-built request copying `r.Header`, or a proxy built in another package. None exists today, but arrival leaves the pair in `r.Header` on purpose, so such a path would hand it to an app that never opted in. A sturdier design moves the pair into the request context on arrival and has `forwardHeaders` restore it.
- **The guard accepts a conditional call.** A `Rewrite` that calls `setForwarded` only inside one branch passes.
- **`internal/share`'s `Rewrite` has no strip** (`share.go:92-104`). It is safe only because the hub's `linkProxy` runs `tunnelRewrite` first; worth a comment there.
- **A linked caller can send the pair to an opted-in publishing app.** `ServeLinked` enters `ServeHTTP`, which keeps the pair on arrival and marks the pinned app. That is no worse than the public path, but a linked caller is another app, not a CDN, the same reasoning that makes the door and hairpin keep nothing.

## What I checked, by brief question

1. **Paths without the strip:** only the managed probe, managed hold and HA control paths run before `stripArrivingClaims`, and none forwards a client request. Every `Rewrite` in the package reaches `forwardHeaders`. Replay, asset fill, held legs and demo paths all go through one, and requests built with `http.NewRequest` carry no client headers.
2. **Platform headers:** the list is ten fixed names plus the underscore spellings of four. None matches X-Carlos-*, Carlos-Link-App, Carlos-Tunnel-Upgrade or the asset fill names, and the real-spelling X-Forwarded-For chain is never touched.
3. **CDN pair:** every app leg reached before `edgeRulesAdmit` (demo, replica console, demo API) has no mark, so it strips. Door and hairpin strip everything before `ServeHTTP`. A hop to an older home passes the pair as it does today, no worse.
4. **`cdnKept`:** set after the login re-resolution and path selection, and nothing reassigns `up` afterwards. Held legs, asset fills and upgrades derive their context from the marked request. `Matcher.Equal` counts the flag, so a reload closes held streams when it changes.
5. **Guard:** covered in the P3s above.
6. **Compatibility:** with the opt-in off the stored bytes are unchanged (`omitempty`). An old console's strict decode names the field, which the CLI's 400 check matches. The host pass row carries the field through `Normalize`.
