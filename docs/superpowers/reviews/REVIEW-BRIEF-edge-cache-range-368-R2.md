# Review brief: branch edge-cache-range-368, round 2 of 3

Repo carlos/platform, branch `edge-cache-range-368`, commit 0c132c362b65d1ad7616f83259f410b0c4d2d4d1.
Under review: the diff `origin/main...0c132c362b65d1ad7616f83259f410b0c4d2d4d1`. Discussion #368.

You are an independent reviewer. Read the diff, then the code it names,
and check every claim against that code.

## The invariant

The edge's response LRU (`internal/edge/cache.go`) never answers a request
with a byte range, never stores the answer to one, and never stores an
answer that is a part (206, or any status with Content-Range).

The harm this prevents: a plain request answered with part of a file, or a
ranged request answered from the cache with something the app would not have
sent it. The invariant is about the request and the response as this edge's
proxy forwards and receives them.

## Round 2

Round 1: `REVIEW-FINDINGS-edge-cache-range-368-R1.md`. The author's answers:

- **P1-1 (`Connection: Range` drops the range before the next edge):
  declined.** HTTP says a field named by Connection is removed, so what is
  forwarded is a plain GET. The app answers it with the whole file, and the
  receiving edge stores the whole file under the plain URL, or answers with
  a whole file it already has. No visitor is ever given a part.
- **P1-2 and P2-1 (a 200 whose Content-Range the app hid behind Connection,
  or sent as a trailer): declined.** Only the app can send it, only for its
  own hostname, and it has already broken HTTP by sending a part as a 200.
  With the field removed it is indistinguishable from any wrong 200. A real
  part is a 206, and a status cannot be stripped.
- **P2-2 (asset cache takes a 200 with Content-Range): not in this branch**,
  as the finding itself allows. The same malformed 200 as P1-2.
- **P2-3: accepted.** A 206 with no Content-Range, and the refusals driven
  directly at GetFor, GetForRoute and maybeStore.
- **Integration note: done.** main is merged and the census regenerated.

First give one line per P1 and P2 from round 1. A declined finding stands
only if you can show a visitor given wrong bytes by an app that sends its
parts as 206; say so with the exact request sequence. Then check the merge
and the regenerated census, and add any new finding.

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
