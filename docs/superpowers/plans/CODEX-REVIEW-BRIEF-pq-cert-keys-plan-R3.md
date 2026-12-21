# Review brief: pq-cert-keys implementation plan, round 3 of 3

Repo carlos/platform, branch `pq-cert-keys`, commit b3a0f2b980bbc258d984b4c02a0080b381a3a8ca.
Under review: `docs/superpowers/plans/2026-12-21-pq-cert-keys.md`.
Authorities: the approved spec `docs/superpowers/specs/2026-12-21-pq-cert-keys-design.md`
(revision 4, approved by Paul 2026-12-21 with approach A); AGENTS.md; the
code on main 08386e72d; go1.26.12 and x/crypto v0.62.0 in the module cache.
Do not review against unmerged branches; if this work needs one, say so as
a P1 and stop.

You are an independent reviewer. Read the plan, then the spec and the code
it names, and check every claim against that code.

## Fixed: do not re-argue

- The spec is approved. Its rulings stand: approach A (per-host and exact
  names stay P-256); the guard boundary (repository source and built-in
  GODEBUG of every shipped target; run-time overrides are operator
  territory); the wildcard layer selects by compatibility and never orders.
  Report only where the plan fails to implement the spec, or would not work.
- Paul's ruling after plan round 2 (2026-12-21, recorded in the plan's
  Task 2 and Review history): the exact fallback has no memo; it checks the
  snapshot first, then reads the edge's own cache files directly, lazily,
  after validating the hostname. Do not ask for a cache back.
- The spec review's findings files (CODEX-FINDINGS-pq-cert-keys-R1..R3.md)
  are closed.

## What to check

1. Task 2 (security-relevant, Paul asked for scrutiny here): does the
   specified behaviour of `wrapGetCertificateImports` with `exactEntries`
   keep every existing precedence (tls-alpn-01, imports, nil exact), never
   order, and serve only usable entries? Can a client-chosen hello make it
   serve something it should not, or cost a disk read per handshake on a hot
   path? Does `hello.SupportsCertificate` behave as the plan assumes when
   called from inside GetCertificate (chi.config set)?
2. Task 3: is the extraction of edge.go 6160-6271 into
   `edgeServerTLSConfig` mechanically possible with the stated signature
   (captured variables, `m` used later at 6293, `wm`, `perHostCert`,
   `endStep`, preBind)? Is the `perHostClient` seam behaviour-neutral in
   production?
3. Task 4: are the asserted expectations right for go1.26.12 and autocert
   v0.62.0, row by row (negotiated groups, per-host leaf types, the strict
   child's TLS 1.2 failure as a CertificateVerificationError, the agreement
   hellos)? Is the harness constructible from the named helpers?
4. Tasks 5 and 6: will the guards pass on main today and catch each
   fixture as claimed (including the windows-only selector and the
   darwin-only //go:debug)? Is `go list -f {{.DefaultGODEBUG}}` per target
   with GOWORK=off a correct reading of the shipped binaries' defaults?
5. Task 1: does switching the fake CA root to P-384 and its JWK decoder to
   both curves break any existing test the plan does not name?
6. Census (Task 8): are the listed units complete for what Tasks 1-3 change?

## Round 3

Earlier rounds: `docs/superpowers/plans/CODEX-FINDINGS-pq-cert-keys-plan-R1.md`
(round 1) and `docs/superpowers/plans/CODEX-FINDINGS-pq-cert-keys-plan-R2.md` (round 2). The round number counts every earlier review of this plan,
under any file name or reviewer.

First give one line per P1 and P2 from round 2: resolved, partly, or not.
Carry every unresolved or partly resolved finding forward at its current
severity, then add new findings. The verdict covers everything
outstanding, earlier rounds included. Focus new checks on what revision 3
changed (see the plan's "Review history").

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
