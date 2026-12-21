# Review brief: pq-cert-keys whole branch, round 4 (scoped, Paul's go)

Repo carlos/platform, branch `pq-cert-keys`, tip named in your prompt.
Under review: ONLY the fix diff `3b1019720..<tip>`, with the code it touches.
This is a fourth round Paul approved on 2026-12-22, limited to that diff
(`docs/superpowers/reviews/pq-cert-keys-branch-R3-rulings.md`).
Authorities: the spec and plan on this branch, and the rulings files
`pq-cert-keys-branch-R2-rulings.md` and `pq-cert-keys-branch-R3-rulings.md`.

You are an independent reviewer. Read the diff, then the code it names, and
check every claim against that code. The implementer's account is
`docs/superpowers/reviews/pq-cert-keys-fix-wave-R3-report.md` (verify, do not
trust).

## Fixed: do not re-argue

- Everything in both rulings files. Report only mechanisms that fail to
  honour them.
- Findings outside this diff are out of scope unless the diff introduces or
  re-opens them.

## What to check

First give one line per P1 and P2 from round 3
(`CODEX-FINDINGS-pq-cert-keys-branch-R3.md`): resolved, partly, or not.

1. A covered name never reaches the inner chain except an ALPN-01 hello, under
   every interleaving of mirror snapshot changes, import withdrawal or expiry,
   and wildcard renewal. The import eligibility rule is one helper shared by
   both layers.
2. Uncovered names and nil-exact callers (`wrapGetCertificate`, devbox) behave
   as before.
3. The changed tests still prove what they claimed (in particular the renamed
   `TestWildcardFitLeavesOnlyALPN` and `TestWildcardFitNeverOrders`).
4. The release and GODEBUG guards: any `go build` outside the exact prefix is
   refused; `UnsetEnvironment=` is excepted only in systemd unit files. Look
   for false negatives and false positives on the real tree.

## Census re-verdict (separate output section)

The seal moved to `00f5f41f…`. Re-judge the card
`docs/superpowers/notes/census-proposal-pq-cert-keys.md` and the record-write
layer at this tip. Output a verdict table and one line: CENSUS APPROVED or
CENSUS REJECTED.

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
your own. Do not run the full test suites.
