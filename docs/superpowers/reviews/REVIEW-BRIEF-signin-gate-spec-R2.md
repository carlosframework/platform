# Review brief: sign-in gate spec, round 2 of 3

Repo carlos/platform, branch `signin-gate`, commit named in your prompt.
Under review: `docs/superpowers/specs/2026-12-07-signin-gate-design.md`.
Authorities (merged on main): the password gate spec and `internal/gate`;
`internal/doorkey` and `internal/edge/doorkeys.go` (signed records and the mirror);
`internal/appconfig/crypto.go` (sealing); `internal/edge` (`admitGate`, login routing,
`serveReservedFirst`, the caches); `internal/console` (session, membership removal,
`apidoorkeys.go`, `serialbump.go`); `internal/host/agent.go` (fastTick, the edge
in-process); `internal/edge/storedoor.go` (fleet reads); #1760's fold (merged 8ac7bca).
Background, not authority: the parked #1750 design and its five rounds of findings on
branch `team-gate` (`docs/superpowers/reviews/*-team-gate-spec-R*.md`, the unblock
files). This spec is a fresh design that replaces it; its §13 says which lessons apply.

You are an independent reviewer. Read the spec, then the code it names, and check every
claim against that code.

## Fixed: do not re-argue

Paul's rulings in the spec's §0 (R1-R6, R8a, R9), and the decision to build a console-signed
sign-in gate with a click-to-sign-in page. Report only mechanisms that fail to honour them.

## What to check

1. **Who can produce an admitting credential.** Only the console's signing key should.
   Check the pass format, domain separation from every other root-key signature
   (door keys, pointers, pipelines, grants sign the bare payload), and that a sign-in
   target admits nothing else (`carlos_gate` refused).
2. **The flow (§3):** does the design keep each signed pass confined to the browser
   that completed sign-in, with the parties in the spec's trust statement (other
   tenants, bucket or fleet readers, intermediaries) unable to obtain one? Check the
   sealed callback, the attempt cookie, `state`, the destination parse in §3.3,
   redirect handling, `next`, and sign-in CSRF.
3. **Revocation within seconds (§6):** every membership-loss path queues; publication,
   CAS and serial bump ordering; the edge mirror's triggers, freshness rule and what
   "missing object" means; the 10-minute fail-closed bound.
4. **Every serving name enforces (§4, §9)** in the v1 shape, with #1760 merged.
5. **Older binaries (§8)** and the unknowable-hash marker.
6. **Request budget:** no per-request console call; bounded bucket reads.
7. Internal consistency, and anything in the existing code the spec gets wrong.

## Round 2

Round 1 findings: `docs/superpowers/reviews/ASTRA-FINDINGS-signin-gate-spec-R1.md` and
`docs/superpowers/reviews/FABLE-FINDINGS-signin-gate-spec-R1.md`; the spec's §14 maps each
to its fix. First give one line per round-1 P1/P2 from YOUR OWN round-1 file: resolved,
partly, or not. Carry anything unresolved forward, then add new findings, including any
the rev 2 changes introduced (the three-leg browser binding and attempt rows, reserved
`/.carlos/signin/` on every ingress, `gid`, HMAC subjects, `valid_until` and the
re-sign rule, unconditional queuing and account-wide cutoffs, `putAppRecord` and
`signinShapeOK`, `password_gate_since`, the two-sided floor lock, the coalesced refresh
worker). Round 3 is the last without Paul's go.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to
P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section, the problem, the evidence
(file:line, verified), the failure scenario, a concrete fix and the invariant or
trust boundary it breaks (its fault family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn reviewers or subagents of your own. Do not run the
full test suites.
