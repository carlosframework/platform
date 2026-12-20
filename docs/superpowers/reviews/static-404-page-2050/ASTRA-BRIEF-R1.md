# Review brief: branch static-404-page, round 1 of 3

Repo carlos/platform, branch `static-404-page`, commit named in the
reviewer's prompt. Under review: the diff `origin/main..static-404-page`
(one change commit, plus this brief).
Authorities: the code on main; `docs/superpowers/specs/2026-10-29-static-headers-design.md`
(4.3, 4.4); discussion #2050; AGENTS.md ("The census", "Stopping rules",
"A ResponseWriter wrapper that edits headers needs its own header map").
Do not review against unmerged branches.

You are an independent reviewer from the other model family than the
author (Claude Opus 5.5). Read the diff, then the code it touches and
calls, and check every claim in the commit message and the branch
description against that code. This review is also the census verdict
(card: `docs/superpowers/notes/census-proposal-static-404-page.md`).

## What the change does

A static tree with a regular file at its root `404.html` now answers a
path no file or `_redirects` rule answers with that file's bytes under
status 404, instead of `http.NotFound`'s text. `serveTree`
(`internal/edge/static.go`) calls a new `serveNotFound` where it called
`http.NotFound`; `serveNotFound` Lstats `<tree.dir>/404.html`, picks the
Markdown twin (`selectStaticRepresentation`), runs the hard-tier guard
check on the file it will send, and hands it to `serveFile` with status
404 (the path a `_redirects` 404 rule already uses). With no regular file
there, `http.NotFound` as before.

## What to check

1. Census, unit `staticSite.serveTree` (body): no read added; the only
   change is the call in the `!found` branch. Unit
   `staticSite.serveNotFound` (new, `+file:Lstat`): the path is
   `filepath.Join(tree.dir, "404.html")`, a fixed name in the extracted
   tree, never derived from the request; the Open is `serveFile`'s. The
   agent (carlos-edge.service, user carlos) runs it; root never does.
   Envelope `internal/edge`: re-pinned for these two only.
2. That it never applies to a non-static (binary) route: only
   `staticSite` reaches `serveTree`.
3. Ordering against the guard: the probe tier is decided before the
   `!found` branch (`guardDecide` returns before a 404 page is sent);
   a blocked probe must get the guard's answer, never the site's page.
   The hard-tier check on `/404.html` (or `/404.md`) mirrors the
   rewrite target's.
4. Caching: the 404 page carries `no-cache` (set in `ServeHTTP`), no
   ETag or Last-Modified, and only `pagePolicyHeaders` from `_headers`
   (spec 4.3). Static routes never enter the shared cache (spec 4.4).
   Can any path make the 404 page answer 200, 206 or 304, or carry a
   `_headers` `Cache-Control`?
5. Path handling: the `..` refusal still runs first; a missing
   `.../index.html` gets the page, not the `/index.html` 301; a folder
   with no index gets the page, not the folder-slash 301; `/404.html`
   by name is still a 200.
6. The deliberate change: a `_redirects` rewrite onto a missing file now
   gets the page (it was `http.NotFound`). Say whether that is wrong.
7. The tests in `internal/edge/static_notfound_test.go` and the two
   updated tests exercise what they claim. (Corrected after round 1,
   P3-1: the new tests and the updated `_headers` test go through
   `Edge.ServeHTTP`; the updated `TestStaticRedirects` uses
   `redirectFixture`, the static handler alone. The missing-rewrite case
   now also runs through the edge in `TestStaticNotFoundPage`.)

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
family). Then a census verdict (approve or reject) for each unit and the
`internal/edge` envelope, citing the lines read, for recording on #280
with the tip. End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
