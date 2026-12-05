# Review brief: edge reserved headers and private paths (branch), round 1 of 3

Repo carlos/platform, branch `edge-reserved-rules-1689`, commit named in your
prompt. Under review: the diff `06ccb1f7d..<that commit>` (merge base with
main to branch tip).

Authorities:
- `docs/superpowers/specs/2026-12-04-edge-reserved-rules-design.md` (rev 2
  plus a build-time correction on link homes, approved by Paul 2026-12-04).
- `docs/superpowers/plans/2026-12-04-edge-reserved-rules.md` (the plan; its
  Erratum supersedes spec §2's delete-on-clear).
- Copy record `docs/superpowers/plans/2026-12-04-edge-reserved-rules-copy.md`.
  Every string in it was approved by Paul verbatim. Do not reword them.

No unmerged branch is an authority.

You are an independent reviewer. Read the spec, then the diff, and check
every claim against the code.

## Fixed: do not re-argue

- Paul's rulings (spec "Paul's rulings"):
  - **P1.** Rules apply to every request the edge serves for the app, door
    callers included. There is no private-route carve-out.
  - **P2.** Rules are an app-level bucket object, mirrored into each box's
    registry and enforced from there.
- The builder-check answers B1 to B4 in the spec, with B1 as corrected:
  link homes are armed.
- Controller rulings during the build, in the plan's ledger:
  - Clearing writes an empty object and never deletes.
  - An audit row is written on every PUT.
  - The edge-rules door has its own owner-only refusal text.
  - `app_edge_rules` is hashed in `SnapshotFingerprint`.

Report only mechanisms that fail to honour these.

## What to check

1. **Bypass.** Can a request the edge serves for an app with loaded rules
   reach the app with a reserved header (any spelling, including `_` and
   case, and trailers) or a private path (any spelling `path.Clean` plus a
   lower-case fold should catch)? This includes:
   - the upgrade and held-stream branches;
   - door callers;
   - path routes, aliases and regional entries;
   - backhauled and hopped requests;
   - linked requests.

   Check every `ServeHTTP` branch in `internal/edge/edge.go` that can reach
   the app's proxy, the activator, a cache or a held stream.
2. **Fail-open.** Can an armed edge serve an app route whose rules it has
   not loaded? Consider:
   - boot ordering: the ready hook, `Watch`, the store opening and the seed
     pass;
   - a failed reload, including the owed-reload flag;
   - a garbled row;
   - the fleet version-skew path;
   - a route with no row that never gets one, which would mean a permanent
     503.
3. **Fail-safe.** Can a failed, refused or garbled read, or a race between
   the host pass and the missing-rules fetcher
   (`internal/host/edgerules_pass.go`), clear or weaken a row, or leave a
   stale weaker row standing?
4. **The store door mark** (`internal/edge/storedoor.go`, `internal/fleetapi`).
   Is there an oracle on another account's keys? Does an unmarked 404 ever
   read as absent?
5. **Console door** (`internal/console/apiedgerules.go`):
   - authz (Operate, owner authority, the app's own token refused);
   - CAS: `If-None-Match: *` creates, `If-Match` replaces, `If-Match: *` and
     a missing precondition are refused, a conflict gives 412;
   - validation of the normalized rules;
   - the audit row.
6. **Request budget.** With the change index armed, are there zero
   steady-state S3 reads? Is there a steady-state cost on fleet boxes or
   during version skew (for example an invalid or schema-2 object read every
   pass)?
7. **CLI** (`reserved_cli.go`):
   - every printed string is from the copy record, byte for byte;
   - `set` merges only the named list;
   - a 412 is retried;
   - a 502 for show and set gives the unreadable message;
   - `clear` uses the 502's ETag.
8. **Census.** The census card is
   `docs/superpowers/notes/census-proposal-edge-reserved-rules-1689.md`. You
   are the independent cross-model reviewer for it (#280). For every unit on
   the card, answer approve or reject. The question: does any root read now
   open, run, query or follow a path or input that a tenant, app or box agent
   can create, write or name, or is a check weakened? Known: the record-write
   census (`TestPlan9B8RecordWriteCensus`) needs `handleAPIEdgeRulesPut`'s
   digest re-pinned after Task 7. That is already on the fix list, so don't
   report it.
9. **Deferred minors.** These are listed at the end of this brief. Say which,
   if any, you would fix before merge (P2), and which can wait (P3).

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

Rank findings P1, P2, P3. For each, give:
- the section or task;
- the problem;
- the evidence (file:line, verified);
- the failure scenario;
- a concrete fix;
- the invariant or trust boundary it breaks (that is its fault family).

Then give the census verdict table: one row per unit, approve or reject,
and why.

End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites; a focused `go test -run` is fine.

## Deferred minors from the per-task reviews

1. T1: refuse `%`, `?` and `#` in path entries, because they can never
   match (needs new copy).
2. T1: `;` path parameters and backslash are outside spec scope. Add a
   non-goal line.
3. T3: `missing` hook goroutines are not deduplicated in the edge (the host
   fetcher deduplicates in-flight pairs).
4. T3: a short box-wide 503 window at every agent start, between arming and
   the first publish.
5. T3: Watch logs "registry changed" on an owed-only reload.
6. T4: stale doc comments at `fleetapi.go:134` and `storedoor.go:693`.
7. T5: the fetcher can overwrite a newer row written by the pass, and it
   never marks the read gate. The row can then be stale until the 30-minute
   backstop, and an app's first route costs 2 GETs.
8. T5: an invalid or schema-2 object is re-read on every pass while armed.
9. T5: the seed pass holds `edgeRulesPassMu` across serial GETs at boot.
10. T5: nothing pins the pass legs or the seed wiring, and nothing tests the
    fetcher's `ErrRefused` path or the fetcher racing the pass.
11. T6: the empty-body path depends on Content-Length.
12. T6: no tests for an unknown field (400), a garbled object (502 with
    ETag), a body over 16 KiB (413), or a service credential minted by a
    non-owner.
13. T7: the notHeader copy says "letters, digits and - only", but the token
    grammar accepts other token characters. An empty entry's message starts
    with ": ".
14. T7: the route role check's 403 for an app token relays text that was
    never approved.
