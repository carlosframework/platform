# Review brief: imported certificates design (#1429), spec round 2 of 3

Repo carlos/platform, branch `cert-import-1429`. Under review:
`docs/superpowers/specs/2026-11-25-cert-import-1429-design.md` at the
commit named in your prompt. Authorities, all MERGED on main: #1293's
DNS-01 pre-issue (internal/edge/precert.go, dns01scope.go) and its
alias-before-pointing follow-up 49bcf97 (internal/host/edgesfile.go
edgesFileWriteClaims, internal/edge/homemap.go AliasNotPointing,
internal/edge/certsync.go issuerHostPolicyAt, internal/domains/certusable.go);
the cert mirror and backfill (internal/edge/certsync.go), the cert warm
and sweep (internal/edge/certwarm.go, certsweep.go), the console domains
doors (internal/console/apidomains.go, domainpolicy.go
principalPlatformOperator), autocert in golang.org/x/crypto v0.58.0.

You are an independent reviewer. Read the spec, then the code it names,
and check every claim against that code. Two reviewers (Astra and
Fable) read this independently.

## Context

Tito Pro moves ~70 customer-owned custom domains (customers' DNS zones,
so no DNS-01) from Kubernetes cert-manager to CARLOS by repointing one
shared CNAME target. Without an import, each name has minutes of TLS
errors. Private keys are involved, so security is the first concern.
Tito asked for an operator-only import; Paul approved the work.

## Fixed: do not re-argue

- Operator-only (platform operator, a person) and inside an account the
  operator is a member of.
- Storage at the same at-rest protection as CARLOS-issued keys in
  control/certs/ (SSE-S3 bucket default, 0600 on disk); no new envelope
  encryption.
- No revocation checking.

## What to check

1. Authorization: can anyone other than a platform operator who is a
   member of the claim's account get an imported certificate served, or
   cause one to be served for a name they don't hold? Races between
   import, detach and re-attach by another account.
2. Validation: anything that lets a certificate that should not be
   served (wrong name, broader wildcard without the flag, CA cert,
   untrusted chain, mismatched key, expired) through, or any parse path
   that could echo key bytes into a log, error, audit row or response.
3. Serving: is the handshake layer's placement right? Check against
   edge.go's chain (around the perHostCert capture), wrapGetCertificate,
   the wildcard wrapper, and the warm. Can a real handshake still make
   autocert order or arm a renewal timer for an imported name before it
   points? Does a CARLOS-issued entry always win?
4. Removal: does a removal stick on every box (mirror memory, local
   disk, backfill on new AND old binaries, autocert's in-memory state)?
   Does the local-delete rule ever delete on a failed or partial listing?
5. The relay-before-pointing extension: does adding "usable +import on
   disk" to the edges-file writer's early-publish rule widen what a
   tenant can make the issuer do, or what any edge relays, beyond what
   49bcf97 reviewed?
6. After the move: does the warm actually order for the name (its set,
   the dns_pointing filter, the HostPolicy, the order budget), and does
   the sweep's retirement rule ever delete an import while nothing else
   serves the name?
7. Mixed-version fleet during a roll: old boxes meeting +import objects.

## Round 2

Earlier rounds: round 1 by Astra (`ASTRA-FINDINGS-SPEC-R1.md`, NOT READY,
3 P1) and Fable (`FABLE-FINDINGS-SPEC-R1.md`, READY AFTER FIXES), both in
this directory. Rev 2's dispositions are at the end of the spec.

First give one line per P1 and P2 from BOTH round-1 files: resolved,
partly, or not. Carry every unresolved or partly resolved finding forward
at its current severity, then add new findings, especially any the rev 2
changes introduced (the binding block, the issuer reconcile, the
HostPolicy refusal for imported names, SupportsCertificate selection,
memory-only serving, identity reconcile of disk copies, no retirement).
The verdict covers everything outstanding.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section, the problem, the
evidence (file:line, verified), the failure scenario, a concrete fix and
the invariant or trust boundary it breaks (that is its fault family).
End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn reviewers or subagents of your own. Do
not run the full test suites.
