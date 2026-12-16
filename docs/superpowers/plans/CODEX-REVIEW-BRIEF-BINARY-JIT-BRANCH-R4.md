# Review brief: binary-app JIT opt-in branch (#405), round 4 (scoped)

Repo carlos/platform, branch `binary-jit-405`. Paul approved a fourth round
on one condition: it reviews only the round-4 fix diff and the census.
Nothing else reopens.

Under review: the diff `bb77833a2..<tip>` (the tip is named with its full
SHA in your prompt), plus the census card
`docs/superpowers/notes/census-proposal-binary-jit-405.md` with its claims
(`docs/superpowers/notes/census-binary-jit-405-claims.tsv`) and overlay
(`internal/provision/testdata/plan14-root-reads-binary-jit-405.tsv`).

History you need:
- your round-3 findings,
  `docs/superpowers/plans/CODEX-FINDINGS-BINARY-JIT-BRANCH-R3.md`;
- the round-3 brief, `CODEX-REVIEW-BRIEF-BINARY-JIT-BRANCH-R3.md` (its
  "Fixed: do not re-argue" section still applies);
- the implementer's report,
  `.superpowers/sdd/2026-12-15-binary-jit/round4-report.md`. It makes
  claims; check them against the code rather than trusting them.

Authority: the spec `docs/superpowers/specs/2026-12-15-binary-jit-design.md`,
"The invariant", rules 1-6. Rule 6 (spec rev 5, bb77833a2) is new and is
Paul's cut: **jit only for a start that names its staged build. A
live-link start never grants jit.** That rule is fixed; do not re-argue it.
It removes R3 P1-2 by design.

## What to check

1. **For each R3 finding (P1-1 to P1-5, P2-6 to P2-8), give a verdict:
   FIXED, PARTLY FIXED or NOT FIXED**, with file:line evidence.
   - P1-1: is a removal's reload debt visible to every decision that can
     skip a reload, at the moment the file is gone? Check
     `beginJITRemoval`, `jitRemovalsPending`, `jitReloadOwed`, the start
     gate, `restartGate`'s absent-file shortcut, rootfs `removeJITDropIn`,
     and the drop-in directory removal in `removeGenFiles`. Also check
     that a reload which starts during a removal cannot pay that
     removal's debt.
   - P1-2: confirm that no path left in the code grants jit without
     `x.Path` (staged exe). Check `resolveBinaryJIT` and every caller
     across run, sidecar, seed, gen, cmd and tty.
   - P1-3: does `eligible()` make `<acct>/<app>` name exactly one pair for
     every value that can reach the stamp, including legacy accounts and
     the empty account?
   - P1-4 and P1-5: are the activator invariant tables and the census
     consistent with the final source? Recompute the census seals.
   - P2-6: does the guard reject every shape of a `startGen` caller other
     than `handleStart` after the claim and its deferred release?
   - P2-7: is the staged exe validated (path and digest, against the
     registered owner) before any manifest read, mount or start in every
     role?
   - P2-8: is the downgrade prerequisite correct and sufficient?
2. **New breakage the fix diff introduces**, and only that: races,
   deadlocks or lock-order changes involving `s.mu`, removals now
   bracketed, changed HTTP status codes, guard false positives or
   negatives, test seams (`jitRemovalHook`) reachable from production,
   and any rootfs behaviour change (rootfs jit through R11 must be
   unchanged apart from the debt bracket).
3. **The census verdict:** approve or reject every unit and envelope on the
   card, citing the lines you read. Record the verdict in your output; you
   cannot post it.

Known and accepted (do not raise): retiring a generation now always owes one
reload on the next start (fail closed); a generation start naming a bad exe
on a gVisor box now gets 403 rather than 503 or 501; `decisions.md` in the
SDD notes is superseded by the spec.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without another round.
- **P3**: clarity or polish. Goes on the follow-up list.

A P1 states its failure scenario and evidence (file:line). Do not raise a
P2 to P1 to keep the review open, and do not raise anything outside the fix
diff unless the fix diff makes it worse.

## Output

First the per-finding verdict table for R3 P1-1 to P2-8. Then any new
findings, ranked P1, P2, P3. Each gives the problem, the evidence (file:line,
verified), the failure scenario, a concrete fix, and the invariant it breaks.
Then the census verdict table. End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed. Say whether a P1 is a defect in a
  fix, which can be patched, or a design gap, which needs Paul.

Do not edit files. Do not spawn subagents. Do not run full test suites.
Targeted `go test -run` on instancectl, activator, release and provision is
fine if your sandbox allows it. Leave GOCACHE unset.
