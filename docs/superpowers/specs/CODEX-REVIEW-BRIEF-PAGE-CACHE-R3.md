# Review brief: edge page cache spec, round 3 of 3

Repo carlos/platform, branch `design-edge-page-cache`, the commit named in
your prompt.
Under review: `docs/superpowers/specs/2026-11-08-edge-page-cache-design.md`.
Authorities (merged on main): `docs/superpowers/specs/2026-10-24-edge-asset-cache-design.md`,
`docs/superpowers/specs/2026-11-01-stateless-replicas-design.md`, the code
under `internal/edge/` (cache.go, purge.go, purge_header.go, asset*.go,
burst_notice.go, mesh.go, homemap.go, forwardha.go), `internal/assetcache/`,
`internal/host/assetpolicy.go`. Do not review against unmerged branches; if
this work needs one, say so as a P1 and stop.

You are an independent reviewer and also the person who will plan the
build from this document without being able to ask its author anything.
Read the document, then the code it names, and check every claim against
that code.

## Fixed: do not re-argue

Paul's requirements, recorded in spec §1:
- an app opts in with a response header and a page stays until the app
  clears it;
- clearing one page or all pages, from inside the app or by an agent;
- no stale content left hanging around;
- a clear reaches far readers in low seconds.

Also fixed: no new per-box polling of the S3 bucket (S3 request cost
rulings), and page bytes count as usage (asset cache ruling R2). Report
only mechanisms that fail to honour these. The calls listed in spec §14
are the author's, not Paul's, and are open to challenge.

## What to check

1. **Invariant I1 (§8.4).** Can a far box, or the home, serve a page
   covered by a clear more than L after the home applied it? Try lost,
   delayed and reordered pushes, renewals racing clears, home restarts,
   HA holder changes, moves, clock skew, and a fill that races a clear
   (§6, §7 step 4).
2. **Personalised pages (I2).** Can a response drawn for a signed-in or
   cookie-carrying request be stored or served to someone else? Check
   the ignore-list learning on far boxes (§7 step 5), HEAD, and the
   interaction with today's LRU, which doesn't check request cookies.
3. **Tenancy (I3).** Can an entry be served under the wrong account, app
   or host? Check the fill acknowledgement, the lease's host set, and the
   home-map checks against how `farAssetCatch` and `AssetsFor` work
   today.
4. **Trust.** Are the new push, lease and fill messages bounded and
   unforgeable at least to the standard of asset fills and burst notices?
   Can any of them be replayed for a wrong effect?
5. **Fit with the code.** Is the claimed position of the page-store
   lookup (after the plan throttle, before the rate limit and activator)
   right, and does the far branch have a place to look up before
   backhaul? Does anything in §2 misstate the code?
6. **Builder check.** As the planner: list the questions you would still
   need answered before planning well, where a wrong guess would matter.
   Rank them. Skip anything §15 leaves to the builder or that you could
   reasonably decide yourself.

## Round 3

Earlier rounds: `CODEX-FINDINGS-PAGE-CACHE-R1.md` (round 1, rev 1) and
`CODEX-FINDINGS-PAGE-CACHE-R2.md` (round 2, rev 2). The round number
counts every earlier review of this design or change, under any file
name or reviewer. This is the last round in the budget.

First give one line per P1 and P2 from round 2: resolved, partly, or
not. Spec §16 says how the author resolved each. Carry every unresolved
or partly resolved finding forward at its current severity, then add new
findings. The verdict covers everything outstanding, earlier rounds
included.

Stopping rule 2 fired after round 2. Paul chose the fixes (spec §16).
These are fixed; do not re-argue them, and report only a mechanism that
fails to deliver them:
- R2-1: one page index per box is the only code that publishes, clears,
  resets or looks up (§6.1);
- R2-2: an opted-in instance never uses the LRU, checked at the lookup
  gate (§5.3, §6.2).

Refusing region HA routes in v1 is the author's cut for R1-2, and round
2 accepted it.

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

Findings ranked P1, P2, P3. Each gives:
- the section;
- the problem;
- the evidence (file:line, verified);
- the failure scenario;
- a concrete fix;
- the invariant or trust boundary it breaks. That is its fault family.

Then the builder questions (item 6), as a separate ranked list. End with
exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
