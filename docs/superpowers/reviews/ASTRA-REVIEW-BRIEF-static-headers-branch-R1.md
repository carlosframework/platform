# Review brief: static-headers branch (`_headers` for static sites), round 1 of 3

Repo carlos/platform, branch `static-headers`, tip named in the prompt.
Under review: the diff `a8b52609...<tip>` (merge base is origin/main a8b52609).
A packaged copy (commit list, stat, full diff with context) is at
`.superpowers/sdd/2026-10-29-static-headers/review-a8b52609..e2a049f1.diff`.
Authorities: `docs/superpowers/specs/2026-10-29-static-headers-design.md`
rev 4 (review closed) and `docs/superpowers/plans/2026-10-29-static-headers.md`
rev 3 (review closed), both on this branch; the code on main. Paul approved
the spec on 2026-10-29 and the docs copy in `docs/site/cli.md` verbatim.

You are an independent reviewer. Read the spec, then the diff, and check the
code against both.

## Fixed: do not re-argue

- The spec's calls (pre-rewrite matching, last-rule-wins, five-header
  allowlist, ACAO `*` only, no preflight, 200/206/304 only, static routes out
  of the shared cache). Report only code that fails to honour them.
- The docs wording in `docs/site/cli.md` (approved by Paul). Report a doc
  sentence only if it is factually wrong about the code.
- Per-task reviews already done: Task 1 (parser) and Task 2 (serving, writer,
  cache) each reviewed by Astra, all findings fixed.

## What to check

1. Any response that is not the file's bytes under 200/206/304 carrying a
   `_headers` header (412, 416, 404, redirects, rewritten 404 pages, guard
   refusals, open failures, HEAD of each). That is a P1.
2. `internal/edge/headerwriter.go` against AGENTS.md's ResponseWriter rule and
   `gzipWriter`: private map, wholesale sync, trailers, Flush, no ReaderFrom,
   interaction with the gzip wrapper above and the usage meter below.
3. The `cacheable` change in `Edge.ServeHTTP`: lookup and store both bypassed
   for every static-kind route, and no other route kind affected.
4. The `pathPattern` refactor in `redirects.go`: every `_redirects` behaviour
   and error string unchanged.
5. A tree with no `_headers`: any header change on any response (the golden
   test's coverage).
6. Deferred items to triage (fix before merge, or leave): the compression
   test checks headers only, not the decompressed body
   (`static_headers_test.go`); the writer is installed on the 200 path before
   the tag lookup rather than exactly "after os.Open"; a reworded `no-cache`
   comment in `staticSite.ServeHTTP`.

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

Findings ranked P1, P2, P3. Each gives the file, the problem, the evidence
(file:line, verified), the failure scenario, a concrete fix and the
invariant or trust boundary it breaks (that is its fault family). End with
exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites; a focused `go test -run` is fine
if a doubt needs it.
