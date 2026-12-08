**READY** — no P1, no P2 at `a52e3a743`. One condition outside this review: the tip still fails `TestEdgeRulesCopyIsApplied` (ER-1, ER-8, ER-24, ER-25, ER-27), so the merge waits on the copy commit.

## Round 2 findings

| Finding | Status |
|---|---|
| Astra P1-1, Connection-nominated CDN field and the cache | Resolved. `stripArrivingClaims` skips any field the Connection header names (`internal/edge/clientip.go:94-102`), so it is never stashed or released. |
| Astra P1-2, hop to an older home | Resolved by the cut. `backhaulProxy` calls `setForwarded` (`internal/edge/edge.go:5586`), and every hop branch runs before `edgeRulesAdmit` (`edge.go:2856`), so the stash is unreleased and the pair is stripped. |
| Astra P1-3, hop re-adding the pair to fills and the demo API | Resolved. `setHopForwarded` is gone; `forwardHeaders` only keeps what is already on `pr.Out.Header` (`internal/edge/homemap.go:1832-1835`), so a hand-built allowlisted header cannot regain it. |
| Astra P1-4, census over a stale base | Resolved. `origin/main` (10c55f389) is an ancestor, main's chain line is kept, and `TestPlan14RootReadCensus` passes. |
| Astra P1-5, copy gate | Not resolved, pending Paul's copy review. Not carried, per the brief. |
| Astra P2-1, guard | Resolved as described: the strip must be the first statement, and captured Rewrites resolve per function (`internal/edge/clientip_guard_test.go:196-211`). Imported factories remain unfollowed (accepted). |
| Fable P2-1, census chain conflict | Resolved, as Astra P1-4. |

## New findings

No P1 or P2.

**P3 (follow-up list)**

- **A stale stash survives re-entry.** `stripArrivingClaims` returns `r` unchanged when no pair arrives (`clientip.go:116-118`), so a context that already holds a stash would keep it. No caller does this today: the door, hairpin and link handlers all start from fresh server contexts. Installing a fresh stash on every arrival would make "a local caller keeps nothing" hold by construction.
- **"No leg to another box carries it" overstates.** A leg after admission that uses `tunnelRewrite` (`edge.go:4439`, `4807`; `replicaproxy.go:65`) runs `setForwarded` with a released stash and keeps the pair. I did not confirm that such a route can hold an opted-in rules row. If it can, the pair goes only to the same opted-in app, so it is safe; the comment in `clientip.go:24-28` and the brief should say "no leg before admission".
- **Carried from round 2:** no behavioural test for `ServeLinked` dropping the pair or for an opted-in app not being held; no two-reader test of the EOF scrub; `internal/share/share.go:92` is safe only behind `linkProxy`; turning the opt-in on silently disables held streams and the far cache for that app.

## Brief questions

1. **Paths without the strip:** none. Only the managed probe, managed hold and HA control run before `stripArrivingClaims` (`edge.go:2345-2376`, `2417`), and all answer locally. Every Rewrite in the package reaches `forwardHeaders`. The schedule deliverer's proxy carries platform-made requests only.
2. **Platform headers:** none is in the list. No non-test Go code reads or writes a claim name except the hairpin's own delete and a reserved-name list in `edgerules`.
3. **CDN pair:**
   - It returns to `r.Header` only in `edgeRulesAdmit` for an opted-in matcher (`internal/edge/edgerules.go:248`).
   - Door, hairpin and linked callers are stripped before `ServeHTTP`, so they have no stash.
   - A new ingress to an older home sends nothing.
   - An older ingress to a new home is decided by the home's own admission.
4. **Stash after admission:** there is one call site, after login re-resolution and the door scope. `up` is not reassigned afterwards, and the activator, caches, upgrades and proxy all use the same request context.
5. **Guard:** a method value fails as unreadable, embedding fails, `Director` and `NewSingleHostReverseProxy` fail. A proxy built in another package is not seen (accepted).
6. **Compatibility:** `omitempty` keeps the off-state bytes; the console's strict decode accepts the field (`internal/console/apiedgerules.go:325`); the CLI maps an older console's 400 to its own message. I did not re-read the host pass row this round; round 2 confirmed it and the diff does not touch it.

## Census

| Item | Verdict | Basis |
|---|---|---|
| `Edge.ServeHTTP` (body) | Approve | One wrapped call at `edge.go:2417`: header deletes and a context value, no read added, existing admission checks intact. |
| `claimTrailerBody.Read` (new, accepted-legacy) | Approve | Reads the request body it wraps and deletes trailer keys once at EOF (`clientip.go:141-147`); same disposition as `edgeRulesTrailerBody.Read`. |
| Envelope `.` | Approve | `reserved_cli.go` adds a flag and a PUT field, client side only. |
| Envelope `internal/clientip` | Approve | Pure functions over an in-memory header map. |
| Envelope `internal/edge` | Approve | Strips, a context stash and one release point; the door's strip is a superset of the old list; nothing opened, run or followed. |
| Envelope `internal/edgerules` | Approve | One bool through `Normalize`, `Compile`, `Equal` and `Empty`; `Parse` and `Valid` unchanged; `Empty` is stricter. |

The commits are Claude-authored and I am the same family, so these verdicts do not satisfy the card's other-family rule. Astra's verdict is the one to record on #280.

## Tests

- **Passed:** `internal/clientip`, `internal/edgerules`, the edge `TestClientIP*`, guard, door, hairpin and edge-rules tests, console `EdgeRules`, `TestPlan14RootReadCensus`, `TestCodeHealth`.
- **Failed:** only `TestEdgeRulesCopyIsApplied`, in the root-package `Reserved|EdgeRules` run.
- **Sandbox:** three Unix-socket door tests, the census, code-health and CLI runs needed the sandbox off.

No files edited, nothing posted.
