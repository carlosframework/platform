# Review brief: egress allows by DNS name (#1732), round 4

Repo carlos/platform, branch `egress-dns-1732`. Paul approved a round 4
("1732 round 4", 2026-12-13) to apply round 3's fix. This round reviews
only `git diff 061e193da6834971c8d2e59bb88dfb4ebac02ea2..HEAD`. Round 3's
brief and findings (`CODEX-REVIEW-BRIEF-egress-names-1732-R3.md`,
`ASTRA-FINDINGS-egress-names-1732-R3.md`) give the background; rulings A3
and B stand.

## The fix

Round 3's P1 (failure-retention family): an answer whose every address is
refused took `apply`'s early branch, which rebuilt `e.held` from all of
`gone`, uncapped, so a name could hold 9 addresses and a later incomplete
answer could close a held one at root's truncation.

Now every failure that reaches the address list (an all-refused answer,
complete or incomplete, and an incomplete answer with usable addresses)
keeps the held set through one helper, `keptHeld`
(internal/egressname/cache.go): `e.held` filtered only by addresses apply
just dropped from `gone` as now refused. Nothing rebuilds the held set
from `gone` except a complete good answer, which caps it. Guard test
`TestCacheAllRefusedAnswerNeverExceedsTheCap` runs round 3's sequence
(and the all-refused incomplete variant) and fails on round 3's code.

## What to check

1. Is there any remaining path where a lookup failure, an all-refused
   answer or an incomplete answer removes a held address (other than one
   now refused) or takes a name past `egressaddr.MaxPerName`? Consider
   `Seed`, `apply`, `applyIncompleteLocked`, `failLocked` and the host
   loop's rewrite of tokens.
2. Does the guard test pin the invariant?
3. Census: the re-proposed card re-pins only the `internal/egressname`
   envelope. Give its verdict; earlier unit verdicts carry forward unless
   this diff changes them.

## Output

One line for round 3's P1: resolved, partly or not. Then new findings with
severity, evidence (file:line), a concrete fix and the fault family. Then
the census verdict. End with READY or NOT READY. A new P1 in the
failure-retention or fleet-isolation family means the author stops and
reports (no round 5).
