# Review brief: branch edge-cache-range-368, round 1 of 3

Repo carlos/platform, branch `edge-cache-range-368`, commit 9f12b00a3ad0143ff2c4bf15ddccd91466075412.
Under review: the diff `efd5bd59f..9f12b00a3ad0143ff2c4bf15ddccd91466075412`. Discussion #368.

You are an independent reviewer. Read the diff, then the code it names,
and check every claim against that code.

## The invariant

The edge's response LRU (`internal/edge/cache.go`) never answers a request
with a byte range, never stores the answer to one, and never stores an
answer that is a part (206, or any status with Content-Range).

## What to check

1. Every path that reads or fills that LRU, on this box and across a hop,
   holds the invariant. Is a Range header ever removed or changed on the
   request before `rangedRequest` reads it, or before the app sees it?
2. The asset cache, the page cache and the image source cache are left as
   they were. Do they have the same fault? If so, name the file and line.
3. Does a plain GET still hit the cache as before?
4. Do the tests fail without the change, and would they miss a way round it?
5. The census: read
   `docs/superpowers/notes/census-proposal-edge-cache-range-368.md` and
   `internal/provision/edge_cache_range_368_census_test.go`. For
   `Edge.ServeHTTP`, the envelope `internal/edge` and `Edge.maybeStore`,
   answer the card's question and give **approve** or **reject** for each.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. A follow-up list, never another round.

A P1 states its failure scenario and the evidence (file:line).

## Output

Findings ranked P1, P2, P3, each with evidence (file:line), the failure
scenario, a fix and the invariant it breaks. Then the census verdicts. End
with exactly one of **READY**, **READY AFTER FIXES**, **NOT READY**.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
