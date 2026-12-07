# Review brief: fleet policy admission spec (#1717), round 2 of 3

Repo carlos/platform, branch `fleet-policy-admission-1717`, commit named in
the reviewer's prompt.
Under review: `docs/superpowers/specs/2026-12-06-fleet-policy-admission-design.md`.
Authorities (merged on main): `docs/superpowers/specs/2026-10-21-instance-sizes-and-egress-design.md`,
AGENTS.md. Background (unmerged, for context only, do not review it): branch
`process-formation-1743`, `docs/superpowers/reviews/*-process-formation-R3.md`
(where earlier versions of this fix were found wanting).

You are an independent reviewer. Read the document, then the code it
names, and check every claim against that code.

## Fixed: do not re-argue

- Paul's ruling (§5): an admission gate before tier selection and the
  overlap reservation for every fleet swap; policy publication bound to
  deploy admission.
- The sizes spec's rulings 11 (no new polling) and 12 (no live memory
  change).

## What to check

Rev 2 reworks §6 after round 1: restarts out of scope; a console
`published_revision`; stamping in the signer path; a monotonic per-row
`policy_required` raised at adoption; a never-lowered `policy_applied`; the
gate's four outcomes; `admittedSize` carried into overlap and hold.

1. §6.2: does the signer-path stamp reach every console pointer write and
   nothing else; is the lock use deadlock-free and single-acquisition?
2. §6.3: is the monotonic per-row requirement sound across channel
   advances, copies permits, agent restarts and registry forwarding?
3. §6.4: does refusing a lower `policy_applied` stop every stale writer
   (reconcile passes, the hook) without blocking a legitimate fail-closed or
   expiry clear?
4. §6.5: can any outcome hold a swap forever or let one through at a stale
   size; does the read pattern keep ruling 11?
5. §6.6: does `admittedSize` close the size-pass and hold-wake races?

## Round 2

Earlier rounds: round 1 at 9ca5b9bf2 (`CODEX-FINDINGS-fleet-policy-admission-R1.md`,
Astra 9 P1, 4 P2; `FABLE-FINDINGS-fleet-policy-admission-R1.md`, Fable 2 P1,
7 P2). First give one line per P1 and P2 from round 1 (both files):
resolved, partly, or not. Carry every unresolved or partly resolved finding
forward at its current severity, then add new findings. The verdict covers
everything outstanding.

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
