# Review brief: P-384 certificate keys and post-quantum TLS guard spec, round 2 of 3

Repo carlos/platform, branch `pq-cert-keys`, commit 097b7ab03373bbf42023d0a9d9747b85400abd8b.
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

## What to check

1. Are the guard tests (§2, §3) able to catch every realistic way the edge
   or a Go client in this module could stop offering or negotiating the
   hybrid groups on go1.26.12? Name any door they miss (AGENTS.md "A rule
   stated as an absence ... cannot see a second door"). Is anything they
   refuse a false positive against code on main today?
2. Is the end-to-end test (§3) production-wired: does factoring
   `edgeServerTLSConfig` out of `internal/edge/edge.go` around 6160-6240 as
   described give the test the real chain (autocert, mirror, import layer,
   wildcard)? Is anything in that chain impossible to construct in a test?
3. Wildcard change (§1): does any reader, writer, cache path, mirror,
   HA drain or import path assume a P-256 key or `elliptic.P256()`
   anywhere? Check `internal/edge`, `internal/domains`, `internal/host`.
4. Mixed fleets and rollback: can a box from before this change read and
   serve a P-384 wildcard written by a new box, and the reverse?
5. §4 pacing (the follow-up under A, and needed under B too): is
   `issuerHostPolicy` really the gate for every per-host order, and does
   refusing there leave the current entry served on gated and ungated
   boxes (`certsync.go` around 1786-1826)? Is the 30-day rule enough to
   stop a held name expiring?
6. Is the mirror agreement test (§3) sound as a check that
   `helloSupportsECDSA` and autocert's own rule pick the same entry?
7. Non-goals: is anything listed out of scope actually a TLS key the edge
   generates?

## Round 2

Earlier rounds: `docs/superpowers/specs/CODEX-FINDINGS-pq-cert-keys-R1.md`
(round 1). The round number counts every earlier review of this design or
change, under any file name or reviewer.

First give one line per P1 and P2 from round 1: resolved, partly, or not.
Carry every unresolved or partly resolved finding forward at its current
severity, then add new findings. The verdict covers everything
outstanding, earlier rounds included. Focus new checks on what revision 2
changed: §1 (fake CA), §2 (DefaultGODEBUG, module set, refusing every use
of CurvePreferences), §3 (wiring, P-384 root, agreement fixtures) and §4.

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
