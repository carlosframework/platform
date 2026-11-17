# Review brief: branch bounded-systemctl, round 2 of 3

Repo carlos/platform, branch `bounded-systemctl` (tip in the reviewer's
prompt). Under review: the diff `origin/main...<tip>` (base 7e50962).
Authorities: `docs/superpowers/plans/2026-11-16-go-code-health.md` (batch 3),
AGENTS.md ("The census", "Writing Go here", "Stopping rules").

You are the independent reviewer and the census reviewer (card:
`docs/superpowers/notes/census-proposal-bounded-systemctl.md`, 48 claims;
verdict per unit and envelope, citing lines read). Root-side.

## Round 2

Earlier rounds: round 1, Astra,
`docs/superpowers/reviews/FINDINGS-bounded-systemctl-R1.md` (NOT READY: one
P1, four P2s). First give one line per round-1 P1 and P2: resolved,
partly, or not. Carry unresolved ones forward at their severity, then add
new findings. The verdict covers everything outstanding.

What changed since round 1 (commits 888c4b88, c306f717, 6b4c47ea, f0e81caf):
- **Scope cut (answers the P1 and P2-3):** only state-free verbs (show,
  is-active, list-units, cat, other read-only verbs) and journalctl get a
  30 s bound. Every mutating verb (start, stop, restart, try-restart,
  reload, daemon-reload, the system apply and recovery) runs under the
  caller's context only, exactly as before the branch, through the helper
  so the guard sees it. The 5 min and 18 min classes are gone. Bounding job
  verbs is moved to a spec: amadan #1214.
- **P2-2:** caps Ops.systemctl wraps with %w. The settle rule is kept as
  before: a show that fails until the deadline stays UnitNotUpError, so the
  not-up recovery (reset-failed + restart) replaces the process. A first
  attempt to make it an "unknown" outcome was reverted because rollback
  plus a plain start would recreate the P1 mismatch; that change is now
  part of #1214. Judge whether keeping the old rule is right for this
  branch.
- **P2-4:** the guard folds constants and inspects local sh/bash/dash -c
  arguments, fmt.Sprintf command lines, vars and concatenation; grouproll's
  remote script is a named, checked exception.
- **P2-5:** Detached() removed; context-free callers use an explicit,
  commented context.Background(), raising host-context by 17 sites, each
  with a `# raised: bounded-systemctl: ...` record line.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
- **P2**: wrong or missing. Fixed without reopening this review (root and
  census changes in the fix still get a scoped check).
- **P3**: clarity or polish. Follow-up list only.

## Output

Findings ranked P1, P2, P3 with file:line, failure scenario and fix, and
the invariant each breaks. Then the census verdicts. End with exactly one
verdict: READY, READY AFTER FIXES, or NOT READY. In round 2 a NOT READY
also says whether the P1s share one cause with round 1's, and whether
cutting further would remove them. Do not edit files, spawn reviewers or
run full suites.
