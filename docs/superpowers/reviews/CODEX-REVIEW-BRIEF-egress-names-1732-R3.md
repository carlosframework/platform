# Review brief: egress allows by DNS name (#1732), round 3 of 3

Repo carlos/platform, branch `egress-dns-1732`. This round reviews only
the change since round 2's fixes landed and CI went green: `git diff
8929f4922592b9fd0b33ba8b14097d025a1a7725..HEAD` (commit 52da9a83f and
this brief). Round 1 and 2 briefs and findings
(`CODEX-REVIEW-BRIEF-egress-names-1732*.md`,
`ASTRA-FINDINGS-egress-names-1732-R1.md`, `-R2.md`,
`FABLE-FINDINGS-egress-names-1732-R1.md`) give the background.

## Why there is a round 3

Round 2 hit stopping rule 2 on two families: fleet isolation (finding 1)
and failure retention (finding 2, with P2 finding 3 on restart seeding).
Paul ruled (2026-12-13):

- **A3, operator-only.** The fleet-box gap is accepted as a documented
  ruling: a fleet box checks a name's later answers only against its own
  addresses, and granting a name trusts its DNS zone. On one condition:
  only a system operator may add a name. That is the policy door's own
  caller set (`apiSystemRoller`: an owner of the OPS account or an address
  on SystemOperators), checked again at the grant so it holds if the door
  ever widens. Follow-up #1929: a signed list of box addresses on every
  box, after which the restriction can lift. Spec §5 records this.
- **B.** "An incomplete answer never removes a held address", enforced in
  one place (`egressname.Cache.applyIncompleteLocked`); a restart seeds
  each name from the union of every row's addresses; guard tests.

Under the rules this round is in budget. Do not reopen finding 1 as a
design objection: it is ruled. Judge instead whether the ruling's
condition is implemented correctly and completely.

## What to check

1. **A3 enforcement.** `checkEgressGrant` (internal/console/apipolicy.go)
   and `egressNamesGrantor` (internal/console/egressfleet.go). Can anyone
   other than an OPS owner or a listed system operator add a name through
   any console path (the policy PUT door, the demo door, seed or import,
   process-size, anything else that signs an app policy)? Does keeping or
   dropping a name, or any address or range change, stay unaffected? Does
   a failed role read refuse?
2. **B invariant.** `Cache.apply` and `applyIncompleteLocked`
   (internal/egressname/cache.go). Is there any path where an answer with
   `Incomplete` set removes an address the name held (other than one the
   rules or Check now refuse, which is the documented exception)? Does it
   add only within `egressaddr.MaxPerName`, keep held addresses first,
   report a failure with backoff, and leave no never-opened address in
   `gone` to linger in later? Does a complete answer still behave as in
   round 2?
3. **Union seeding.** `egressNames.seed` (internal/host/egress_names.go):
   both row orders, an empty token first, rows holding different
   addresses, the per-name cap.
4. **Tests.** `TestCacheIncompleteAnswerAtTheCapRemovesNothing`,
   `TestCacheIncompleteAnswerAddsOnlyWithinTheCap`,
   `TestCacheIncompleteFirstAnswerKeepsTheSeed`,
   `TestEgressNamesRestartSeedsFromEveryRow`,
   `TestEgressNamesNeedASystemOperator`, and the lookup test's `Missing`
   check. Do they pin the invariants, and would they fail on round 2's
   code?
5. **Census.** The re-proposed card
   (`docs/superpowers/notes/census-proposal-egress-dns-1732.md`, changed
   unit `egressNames.seed`, envelopes `internal/egressname` and
   `internal/host` re-pinned). Round 2 rejected `egressNames.pass` and the
   `internal/host` envelope on finding 1 alone. With finding 1 ruled
   (A3), give a verdict for every unit and envelope on the card, and say
   whether those two now pass under the ruling.

## Output

First one line each for round 2's findings 1 to 3: resolved, resolved by
ruling, partly, or not. Then new findings with severity (P1, P2, P3),
evidence (file:line) and a concrete fix, naming the fault family. Then the
census verdicts table. End with READY or NOT READY. If you find a new P1
in the fleet-isolation or failure-retention families, say so plainly:
the author stops and reports rather than fixing.
