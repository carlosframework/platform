# Review brief: branch edge-ipstrip-1791 (#1791), round 3 of 3

Repo carlos/platform, branch `edge-ipstrip-1791`, commit named in the
reviewer's prompt. Under review: the diff `origin/main..HEAD`.
Authorities: amadan discussion #1791 (quoted below), the edge rules
design `docs/superpowers/specs/2026-12-04-edge-reserved-rules-design.md`
(merged), and the #1348 fleet client address behaviour on main
(`hubVisitor`, `setForwarded` in `internal/edge/homemap.go` and
`internal/edge/edge.go`).

You are an independent reviewer. Read the diff, then the code it touches,
and check every claim against that code.

## The ask (#1791)

On the public path the edge removed only Forwarded and
X-Forwarded-For/Host/Proto; client-sent Client-IP, X-Real-IP,
True-Client-IP and similar reached apps (Rails raises
IpSpoofAttackError when Client-IP disagrees with X-Forwarded-For; apps
that trust X-Real-IP can be fed any address). The door already stripped
a full list. Asked for:

1. One shared strip of that list on the public, same-box, tunnel, hop
   and door paths, so the lists cannot drift.
2. The underscore spellings (X_Forwarded_For, Client_IP, ...) that Rack
   servers map onto the real headers.
3. A per-app opt-in, off by default, to keep CF-Connecting-IP and
   True-Client-IP for apps fronted by a CDN.
4. A table test over every path, and a guard test that fails if a path
   proxies without the shared strip.

The strip must apply to client-supplied values only, never to the
platform's own hop headers.

## The design, as built

- `internal/clientip`: the list, the CDN pair, and `Strip(h, keepCDN)`,
  folding case and `_`/`-`. Underscore spellings of Forwarded and
  X-Forwarded-For/Host/Proto are stripped; their real spellings never are
  (setForwarded and ReverseProxy own them).
- `internal/edge/clientip.go` (read its header comment: it states the
  invariant). On arrival (`stripArrivingClaims`, inside ServeHTTP's
  `conns.track` call) every claim leaves the header and trailers (again
  at EOF, once); CF-Connecting-IP and True-Client-IP (hyphen spelling)
  are set aside in the request context (`cdnStash`). `edgeRulesAdmit`
  alone puts them back (`releaseCDN`), for an app with `cdn_client_ip`,
  and marks the stash released. `setForwarded` (every Rewrite) strips the
  outbound header, keeping the pair only when released.
  No leg to another box carries the pair: a backhaul hop happens before
  admission, so its stash is never released (round 2 cut, agreed with the
  coordinator under stopping rule 2). The opt-in works where the CDN
  reaches the box that serves the app. The door, the hairpin,
  `ServeLinked` and `linkProxy` keep nothing. A field the Connection
  header nominates is never set aside.
- The opt-in is a field in the app's existing edge-rules object
  (`edgerules.Rules.CDNClientIP`, json `cdn_client_ip,omitempty`), set by
  `carlos reserved set -cdn-ip on|off`. Omitted while false so boxes from
  before the field (strict Parse) keep reading every object that does not
  use it. `Rules.Empty()`, `Matcher.Empty()` and `Matcher.Equal` count it, so an
  opted-in app is never held and never served from the far cache. The console refuses it for
  an app on a fleet, as it refuses the lists.
- Tests: `internal/edge/clientip_paths_test.go` (public, verified hop,
  each Rewrite leg, tunnel end to end, door, hairpin, trailers),
  `internal/edge/clientip_guard_test.go` (AST guard over every Rewrite in
  the package), `internal/clientip/clientip_test.go`.

## Fixed: do not re-argue

- The opt-in lives in the edge-rules object and the `carlos reserved`
  verb (builder's call, recorded on the branch). Fleet apps cannot use it
  until fleet boxes read edge rules (the #1689 v1 limit).
- User-facing strings are under Paul's copy review; do not review wording.
- Known version-skew limits, accepted: an older `carlos` CLI's
  read-merge-write drops the field (turns the opt-in off, the safe
  direction); a box on v0.49-v0.54 refuses an object carrying the field and
  keeps its previous row.

## What to check

1. Is there any path by which a request reaches an app (or the console)
   without the strip: a handler that proxies without a Rewrite, a
   request built by hand (held-stream legs, replay, asset fills, the
   activator's dispatch, the demo API proxy, `internal/share`), a
   Director, or a branch of ServeHTTP that runs before
   `stripArrivingClaims`?
2. Does anything the platform itself sends between its legs, or reads,
   use a name the strip removes? Name each header the hop, tunnel and
   link legs carry and confirm none is stripped (X-Forwarded-For chain,
   X-Carlos-Hop*, X-Carlos-Forwarded-Proof, X-Carlos-Geo-*,
   Carlos-Link-App, Carlos-Tunnel-Upgrade, X-Carlos-Replayable, asset
   fill headers).
3. The CDN pair: can a request that did not pass `edgeRulesAdmit` for an
   opted-in app keep it on an app leg or in `r.Header`? Can a door or hairpin caller get it
   to an opted-in app? Is the hop pass-through safe when the home edge is
   an older build (it would pass the pair to the app as today)?
4. The stash released inside `edgeRulesAdmit`: does every later use of
   the request (held streams, the activator, the asset catch, page cache,
   upgrades) see that context, and does a re-selection after that point
   (path routes, login re-resolution) ever carry the mark to a different
   app?
5. The guard test: would it miss a new proxy written another way (a
   method value as Rewrite, a struct embedding ReverseProxy, a
   ReverseProxy built in another package and used here)?
6. Compatibility: the stored object's bytes with the opt-in off; the
   console's strict decode of the CLI's PUT; the host pass row.

## Round 3 (the last)

Earlier rounds: round 1 (`CODEX-FINDINGS-edge-ipstrip-1791-R1.md`,
`FABLE-FINDINGS-edge-ipstrip-1791-R1.md`, at 4169564) and round 2
(`CODEX-FINDINGS-edge-ipstrip-1791-R2.md`, `FABLE-FINDINGS-edge-ipstrip-1791-R2.md`,
at 99112e1), all in `docs/superpowers/reviews/`.

First give one line per P1 and P2 from round 2 (both files): resolved,
partly, or not. Carry every unresolved or partly resolved finding
forward at its current severity, then add new findings.

The builder's dispositions of round 2:

- Astra R2 P1-1 (Connection-nominated CDN field and the cache): fixed in
  `stripArrivingClaims`: a field the request's Connection header names is
  never set aside, so it is never released to `r.Header`
  (`TestClientIPConnectionNominatedCDNFieldIsNotKept`).
- Astra R2 P1-2 and P1-3 (hop to an older home; hop re-adding the pair to
  asset fills and the demo API's filtered requests): removed by the cut.
  `setHopForwarded` is gone; `backhaulProxy` calls `setForwarded`, and a
  hop's stash is never released, so no hop carries the pair. The
  coordinator agreed the cut on 2026-12-07 (stopping rule 2) and asked that
  the limit be said in the setting's help text; that sentence is in the
  copy review.
- Astra R2 P1-4 (census over a stale base): main (10c55f389) is merged,
  main's chain line kept, and the proposal regenerated over the combined
  tree (`docs/superpowers/notes/census-proposal-edge-ipstrip-1791.md`).
- Astra R2 P1-5 (copy gate): pending Paul's copy review, not code. The
  approved literals and the copy record land together, byte for byte,
  after approval; that commit changes copy only. Do not re-raise it.
- Astra R2 P2-1 (guard): every Rewrite must call the strip as its FIRST
  statement (no early return or branch ahead of it), and captured
  Rewrites resolve within the enclosing function. Imported factories are
  not followed: none exists, and arrival leaves no claim on the header for
  one to copy (stated in the guard's comment).
- Fable R2 P2-1 (census conflict): as Astra P1-4.
- Fable R2 P3s: the follow-up list (branch description).

In round 3 a NOT READY also says whether the P1s share one cause, and
whether refusing the case up front or cutting the feature would remove
them.

## The census (this round)

`TestPlan14RootReadCensus` needs an independent reviewer's verdict. The
card is `docs/superpowers/notes/census-proposal-edge-ipstrip-1791.md`
(overlay `internal/provision/testdata/plan14-root-reads-edge-ipstrip-1791.tsv`).
Give a verdict for every unit and every re-pinned envelope it lists,
following the card's own review paragraph and AGENTS.md "The census".

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The
  census, and review of any newly changed security, root, termination
  or production-storage behaviour, still check the fix; see AGENTS.md,
  "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem,
the evidence (file:line, verified), the failure scenario, a concrete
fix and the invariant or trust boundary it breaks (that is its fault
family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites (targeted `go test -run` on one
package is fine; leave GOCACHE unset).
