**Verdict: READY AFTER FIXES.** No P1, one P2 (the branch is one commit behind main and the census chain conflicts). The code holds up on all six brief questions.

## Round 1, one line each

| Finding | Status |
|---|---|
| Astra P1-1, held streams after opt-out | Resolved. `Matcher.Empty()` counts the opt-in (`internal/edgerules/edgerules.go:379`), so `holdableRules` (`internal/edge/edgerules.go:222`) and `deferredDeliveryAllowed` (`:166`) refuse an opted-in app; `Equal` counts it, so a change closes held streams. |
| Astra P1-2, cache Vary | Resolved. The pair is off `r.Header` from arrival (`internal/edge/clientip.go:88`) until `releaseCDN` at admission (`edgerules.go:248`), which runs before every cache. |
| Astra P1-3, mixed-version hop | Declined, and I agree: a new ingress to a home on main behaves exactly as main does, only during the roll. Not carried. |
| Astra P1-3, links | Resolved the other way: `linkProxy` strips (`linkforward.go:43`) and `ServeLinked` keeps nothing (`edge.go:2130`). |
| Astra P1-4, trailer race | Resolved by `sync.Once` (`clientip.go:126-134`). |
| Astra P1-5, gates | Resolved at this tip: `make code-health`'s test and `TestPlan14RootReadCensus` both pass. See P2-1 for after the merge. |
| Astra P2-1, guard | Resolved for the hop allowlist, conditional calls, embedding and `releaseCDN` callers. Imported factories are still not followed (P3). |
| Astra P2-2 / Fable P2-1, trailer test | Resolved: `TestClientIPTrailers` is committed and passes. |
| Fable P2-2, unarmed edges and fleet apps lose the pair | Accepted by the builder as #1791's default-off. Not carried, on condition the fleet operator is told before the roll. |

## P2

**P2-1. The census chain conflicts with main, and the card's seal predates main's tip** (census)
- **Problem:** `origin/main` moved one commit (10c55f389) after the branch point 191a5c648. That commit appends its own line to the census chain and changes `internal/edge/certsync.go`.
- **Evidence:** `git merge-tree origin/main HEAD` reports a content conflict in `internal/provision/testdata/plan14-root-reads-chain.tsv`. The card's seal starts from `6edbd82c…`, while main's chain now ends at `ac27b6eb…`. The two-dot diff named in the prompt also shows main's commit as reverted.
- **Failure scenario:** the squash onto main cannot keep both chain lines with this seal. The `internal/edge` envelope pinned here does not cover main's `certsync.go`, so `TestPlan14RootReadCensus` fails after the merge unless the proposal is regenerated.
- **Fix:** take main, rerun census-propose, and have the regenerated card checked. The code verdicts below should carry over, since main's change does not touch the strip.
- **Invariant:** the approved root-binary source inventory matches the merged tree.

## P3 (follow-up list)

- **Missing witnesses.** No behavioural test covers `ServeLinked` dropping the pair, or an opted-in app's marked request not being held or far-served. Only the guard and `TestCDNClientIP`'s `Empty()` check pin them.
- **No two-reader test for the EOF scrub.** `TestClientIPTrailers` reads with one reader.
- **Guard and imports.** It still cannot see a `ReverseProxy` built in another package. This is harmless now, because arrival leaves nothing on `r.Header` for a hand-built path to copy.
- **`internal/share` Rewrite** (`share.go:92`) has no strip of its own; it is safe only behind `linkProxy`. The comment is already on the builder's list.
- **Opt-in side effect.** Turning `-cdn-ip on` also turns off held streams and the far asset cache for that app, and nothing tells the owner.
- **Import grouping.** The `clientip` import sits inside the standard-library group in `homemap.go:81` and `linkforward.go:5`.

## Brief questions

1. **Paths without the strip:** none found. Only the managed probe, managed hold and HA control branches run before `stripArrivingClaims` (`edge.go:2404`, `:2417`), and none forwards a client request. Every Rewrite reaches `forwardHeaders`. The proxies outside the edge do not pass client headers: `console/apipdf.go` builds a fresh header, and `share` sits behind `linkProxy`.
2. **Platform headers:** none is in the list. The real spellings of Forwarded and X-Forwarded-* are untouched. No Go code outside the strip reads or writes the CDN pair.
3. **CDN pair:** a request that did not pass `edgeRulesAdmit` for an opted-in app has no way to keep it. Legs before admission (demo, replica console, demo API) see an unreleased stash and strip. Door, hairpin and linked callers are stripped before `ServeHTTP`, so they have no stash to release.
4. **Stash after admission:** `edgeRulesAdmit` has one call site (`edge.go:2856`), after login re-resolution and the door scope. Nothing reassigns `up` afterwards, and only the door and `ServeLinked` re-enter `ServeHTTP`, both with fresh requests.
5. **Guard:** see the P3 above.
6. **Compatibility:** `omitempty` keeps the off-state bytes, the CLI maps an old console's strict-decode 400 to its own message, and the host row carries the field through `Normalize`.

## Census

All verdicts are for this tip only (see P2-1).

| Item | Verdict | Reason |
|---|---|---|
| `Edge.ServeHTTP` (body) | Approve | One wrapped call; header deletes and a context value; no read added. |
| `claimTrailerBody.Read` (new, accepted-legacy) | Approve | Reads the request body it wraps and deletes trailers at EOF; recorded like `edgeRulesTrailerBody.Read`. |
| Envelope `.` | Approve | `reserved_cli.go` adds a flag and a PUT field, client side only. |
| Envelope `internal/clientip` | Approve | Pure header-map functions. |
| Envelope `internal/edge` | Approve | Strips, a context stash and the hop carry-on; the door's strip is a superset of the old list; nothing opened or followed. |
| Envelope `internal/edgerules` | Approve | One bool carried through `Normalize`, `Compile`, `Equal` and `Empty`; `Parse` and `Valid` unchanged; `Empty` is stricter. |

The commits are Claude-authored and I am the same model family. The card asks for the other family, so these verdicts do not satisfy the census rule on their own; Astra's verdict is the one to record on #280.

## Tests

Every targeted run passed: `internal/clientip`, `internal/edgerules`, the edge `TestClientIP*`, guard, door, hairpin, edge-rules and deferred tests, console `EdgeRules`, CLI `Reserved`, `TestPlan14RootReadCensus` and `TestCodeHealth`. The census, CLI, code-health and one Unix-socket door test only ran with the sandbox off (read-only Go cache, sockets denied). No files were edited.
