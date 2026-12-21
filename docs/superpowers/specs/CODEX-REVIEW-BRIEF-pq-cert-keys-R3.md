# Review brief: P-384 certificate keys and post-quantum TLS guard spec, round 3 of 3

Repo carlos/platform, branch `pq-cert-keys`, commit ada19f4386b4e8c553c1d23e15a161906e0c401b.
Under review: `docs/superpowers/specs/2026-12-21-pq-cert-keys-design.md`.
Authorities: AGENTS.md on main; the code on main 08386e72d (the branch's
base); the Go toolchain go1.26.12 source (in the module cache under
`golang.org/toolchain@v0.0.1-go1.26.12.linux-amd64/src/crypto/tls`) and
`golang.org/x/crypto@v0.62.0/acme/autocert` in the module cache. Do not
review against unmerged branches; if this work needs one, say so as a P1
and stop.

You are an independent reviewer. Read the document, then the code it
names, and check every claim against that code.

## Fixed: do not re-argue

- Scope set by Paul's brief (2026-12-21): out of scope are ML-DSA, SSH
  host keys, stored-secret ECDH work, rolling and releasing, and a Go bump.
  VAPID keys and imported customer certificates are left alone.
- The choice among approaches A (wait for upstream), B (temporary fork of
  the upstream CL stack) and C (own ACME) is Paul's, made when he approves
  the spec. Review whether each is described accurately and whether the
  design under A works; do not pick for him. Facts about the upstream CLs
  (golang/go#83663, CLs 714280 and 870823-870826) come from Gerrit and
  cannot be checked from the repo; flag only internal inconsistency.

- Round 1's per-host pacing findings (R1 P1-3, P1-4, P1-5, P2-10) were
  resolved by a cut: §4 now lists requirements for a separate spec, written
  with the per-host change. Check only that §4's requirements would rule
  out each failure round 1 named. Do not design the pacing, and do not
  raise its absence as a finding.

- Paul's ruling after round 2 (2026-12-21, recorded in the spec, §2
  "Boundary"): the guard covers repository source and the effective
  built-in GODEBUG of every shipped GOOS/GOARCH with GOWORK=off. Run-time
  overrides (process env, host.env, the devbox env file, config decoded
  from data) are operator territory and not guarded. The P-384 classical
  preference is left to Go's defaults. Do not raise findings that ask the
  guard to cover run-time overrides or to test Go's preference order.

## What to check

Round 3 is scoped by Paul's ruling to two things only:

1. R2 P1-2: does §1 now keep every exact (pre-issued) hostname on P-256
   until the per-host change, so a hello like `modernHello`
   (`internal/edge/certimport_test.go:119-129`) still works for exact names?
   Is the wildcard compatibility boundary stated and tested accurately?
2. The boundary in §2: is it stated so that the guard's coverage matches
   it, with no gap inside the repository's own source and shipped builds:
   all six targets, GOWORK=off, a target-only negative fixture?

Also give the one-line status of every round 2 P1 and P2.

## Round 3

Earlier rounds: `docs/superpowers/specs/CODEX-FINDINGS-pq-cert-keys-R1.md`
(round 1) and `docs/superpowers/specs/CODEX-FINDINGS-pq-cert-keys-R2.md` (round 2). The round number counts every earlier review of this design or
change, under any file name or reviewer.

First give one line per P1 and P2 from round 2: resolved, partly, or not.
Carry every unresolved or partly resolved finding forward at its current
severity, then add new findings. The verdict covers everything
outstanding, earlier rounds included.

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

In round 3, a NOT READY also says whether the P1s share one cause, and
whether refusing the case up front or cutting the feature would remove
them.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
