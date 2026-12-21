# Review brief: pq-cert-keys Task 2 (wildcard layer selection), round 1 of 3

Repo carlos/platform, branch `pq-cert-keys`, commit 81b534ffcdbe137d0f127a8766880a5951023f0b.
Under review: the diff `444b2e5e1..81b534ffc` (Task 2's single commit).
Authorities: the spec `docs/superpowers/specs/2026-12-21-pq-cert-keys-design.md` §1
and the plan `docs/superpowers/plans/2026-12-21-pq-cert-keys.md` Task 2, both
approved by Paul on 2026-12-21 and committed on this branch (they land with it;
this is the branch that carries them, so review against them).

You are an independent reviewer. Read the diff, then the code it names, and
check every claim against that code.

Context: Task 1 (444b2e5e1) made wildcard certificate keys P-384 while
per-host and pre-issued exact names stay P-256. Task 2 adds a selection step
in the wildcard layer so a client that cannot use the P-384 wildcard is given
an existing compatible exact certificate instead.

## Fixed: do not re-argue

- Paul's ruling after spec round 3 (recorded in the spec §1): serve the
  wildcard only if `usableAt` and `hello.SupportsCertificate` accept it; else
  the first existing exact entry the hello accepts, `<host>` then
  `<host>+rsa`; never order; if nothing fits, serve the wildcard.
- Paul's ruling after plan round 2 (recorded in the plan Task 2): no memo or
  cache; lookups are lazy, snapshot then local disk, per candidate.
- Approach A: per-host certificates stay P-256 until the upstream autocert
  change; out of scope here.
- Report only mechanisms that fail to honour these.

## What to check

1. No path orders a certificate or enters autocert's issuance from the new
   branch (`exactFor` / `exactFit`, `wrapGetCertificateImports`).
2. tls-alpn-01 hellos and `imported` names reach `inner` exactly as before;
   import precedence is unchanged.
3. With `exact == nil` (`wrapGetCertificate`, devbox), behaviour is identical
   to the base commit.
4. What an attacker-chosen ClientHello (SNI, signature schemes, groups,
   versions, ALPN) can make the layer serve or read: cross-name leakage
   (an exact certificate for a different name), reads of arbitrary cache keys
   via SNI, unbounded or amplified disk reads, panics on malformed input.
5. Coverage uses the raw SNI via `w.certFor(hello.ServerName)`; lookups use
   `serverName(...)`; the name must pass `domains.NormalizeAliasHost`
   unchanged before any read. Check that the two cannot disagree in a way
   that serves a certificate for a name the wildcard does not cover.
6. The tests in `internal/edge/wildcardfit_test.go` actually exercise the
   claims (in particular that `modernHello` refuses the P-384 wildcard, and
   the lazy read counts).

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
