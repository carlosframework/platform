# Review brief: branch fix/edge-zero-byte-retry, round 1 of 3

Repo carlos/platform, branch `fix/edge-zero-byte-retry`, commit 031af8f86c1b3d5c94e1014a32655a856aef9aba.
Under review: the diff `origin/main...031af8f86c1b3d5c94e1014a32655a856aef9aba`. Product code is one file,
`internal/edge/genproxy.go`; the rest is tests and the census card.
Authority: AGENTS.md. There is no separate spec: this brief states the rule.

You are an independent reviewer. Read the diff, then the code it names and
Go's own net/http (transport.go, transfer.go, request.go and
httputil/reverseproxy.go under `go env GOROOT`), and check every claim
against that code.

## The invariant

A request is sent again only when no byte of it was accepted by any app
connection. Otherwise it gets the 502 it gets today. A visitor's write is
never delivered twice, and never delivered with a changed, truncated or
reordered body.

## Fixed: do not re-argue

- Scope: the generations proxy only. The fixed-socket proxy (`unixProxy`)
  has the same gap and gets its own discussion.
- Go itself can replay a bodyless POST that carries an Idempotency-Key
  (#1944). Older than this branch and out of scope.
- A body net/http has begun to read (its one-byte probe of an unknown-length
  body with no transfer encoding) is not retried and keeps today's 502.
- Not in v0.68.0.

## Claims to check

1. On every error path after a connection was assigned, RoundTrip returns
   only once the write loop has ended (persistConn.mapRoundTripError), so
   appWriteConn's accepted count is final. Look for a path where it is not.
2. The only reader that can outlive RoundTrip is the probe goroutine, and
   `heldBody.next` makes it harmless: a Read after next touches nothing, a
   Read before it means no retry.
3. Headers are flushed before the body is read, so an unread body is the
   normal case when no byte was accepted, and nothing needs buffering.
   Memory added per request with a body: two small structs.
4. The retry (`dead < genDeadConns`) happens only when: the failed
   connection was a kept-alive one, zero bytes accepted on all of them, body
   unread, client context alive, no Upgrade header. It re-chooses the
   generation, so never a retired one, and the dial hold, its drain, stop
   and refusal endings apply as to any request.
5. When it gives up with nothing sent, the error is now appNotReachedError,
   so a drain, an outside stop or a retiring copy can refuse the request to
   the hub, which sends it to another copy. Is that safe for every caller of
   refuseUnreachedApp, defaultProxyError and appSocketProxy (including
   scheduled delivery in internal/host)?
6. The request body is closed once on every exit (bodyCloser, settle,
   release), and a held Close is not lost after an answer.
7. Trailers, Expect: 100-continue, chunked, empty and large bodies arrive as
   on a healthy connection. Tests: `internal/edge/gen_deadconn_test.go`.
   Name any request shape that is missing and matters.
8. The log line (`lostConns`) holds counts only, at most one a minute, and
   does not count visitors who left or whose own body broke off.
9. Census: read `docs/superpowers/notes/census-proposal-edge-zero-byte-retry.md`
   and AGENTS.md "The census", step 4. Give a verdict (approve or reject)
   for unit `internal/edge/genproxy.go:heldBody.Read` and for envelope
   `internal/edge`, citing the lines you read.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the problem, the evidence (file:line,
verified), the failure scenario, a concrete fix and the invariant or trust
boundary it breaks (that is its fault family). Then the two census verdicts.
End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
