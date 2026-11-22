# Review brief: branch precert-dns01-1293 (#1293), round 2 of 3

Repo carlos/platform, branch `precert-dns01-1293`, commit named in the prompt.
Under review: the diff `origin/main...HEAD` (merge base d3266e8e).
Authorities on main: `internal/edge/certsync.go` (issuer gate, publishing
cache, mirror), `internal/edge/wildcard.go` (DNS-01 wildcards),
`internal/edge/certwarm.go` (HTTP-01 warm), `internal/edge/certsweep.go`,
`internal/domains/claims.go` and `claimcache.go`, AGENTS.md ("Stopping
rules", "The census").

You are an independent reviewer. Read the diff, then the code it reaches,
and check every claim in the comments against that code.

## The problem (amadan discussion #1293)

A production switch on 2026-11-19 moved a custom hostname's DNS to a
multi-edge CARLOS deployment. The home box (not the issuer) had no
certificate, refused every handshake with "acme: not available here"
for ~4 minutes, and was rolled back. Root cause: an attached alias that
does not point at the deployment yet is never published to
control/edges/, so the issuer never orders it until the home box's DNS
sweep stamps it "pointing" (5-7 min), and HTTP-01 could not succeed
before the switch anyway.

## The change

`internal/edge/precert.go`: with `CARLOS_DNS01_ZONES` set, the issuer
(only) lists the claims (domains/) through a ClaimCache every minute,
and for each proven, served claim whose host is in a listed zone, not
covered by a usable wildcard, and without a current published cert,
orders a certificate over DNS-01 through the existing DNS provider seam
and stores it under the host's autocert cache name through the
publishing cache (local disk, then control/certs/<host>). Renews ahead
of autocert's window. Caps: 5 orders/pass, 20/hour; backoff 1h per name,
12h on no-zone. A current local cert missing from the bucket is
republished instead of reordered. `wildcard.go`: the order is factored
into `dns01Order` + free `solveDNS01`, shared with wildcards; the account
key load-or-mint is serialized. `edge.go` wires it after the cert warm.
`hostenv` allows the variable.

## Fixed: do not re-argue

- Scope is operator-listed zones only (not "any zone the provider
  holds"), and the feature is off when the variable is unset.
- Only the issuer orders; non-issuers serve via the existing mirror.
- No console or CLI change in this branch.

## What to check

1. Correctness of serving: will a non-issuer edge (and the issuer
   itself, whose autocert HostPolicy refuses a name that is not yet a
   deployment host) actually serve the pre-issued cert for SNI = host,
   before and after the name points? Trace wrapGetCertificate, the
   mirror snapshot, syncLocal, autocert's cache format and key name.
2. Interaction with the existing machinery once the name points:
   certwarm (could it order HTTP-01 anyway, or duplicate), autocert
   renewal timers, certmirror backfill/ownsCertName, certsweep, the
   home box's cert_expires_at stamp. Any path that deletes, overwrites
   with something worse, or fights the pre-issued entry?
3. The refactor in wildcard.go: behaviour-preserving for wildcards
   (identifiers, CSR, challenge FQDN incl. delegation, log text,
   errNoZone wrapping, account key semantics)?
4. Trust boundary: can a tenant, member or app cause the issuer to
   order (or publish a TXT in the operator's zone for) a name the
   operator did not intend? Consider pending claims, claims written via
   the fleet store door, IDN/uppercase/trailing-dot hosts, a claim for
   the zone apex, hosts that are a suffix-trick of a zone, regional and
   instance catch-all claims. Route 53 IAM is scoped to
   `_acme-challenge.*` TXT records (infra/modules/region-host/main.tf).
5. Rate limits and cost: the per-pass/hourly caps, backoff, the claims
   listing cadence (issuer only), the publish repair path. Can anything
   loop orders against Let's Encrypt or write the bucket every pass?
6. Concurrency: shared account key with the wildcard manager, the
   mutex, the preIssuer's maps, the held-gate context.
7. Tests: does `TestPreIssueE2E` prove what it claims (the fake CA's
   new dns-01 mode really checks the TXT value)? Missing cases?
8. Census: `make census-card` lists unit `internal/edge/edge.go`
   `RunWithActivatorReady` (body) and re-pinned envelopes
   `internal/edge`, `internal/host`, `internal/hostenv`. The card is
   `docs/superpowers/notes/census-proposal-precert-dns01-1293.md`. Give a
   verdict for the unit and each envelope per AGENTS.md "Getting a
   change approved" step 4: reject if the change lets root open, run,
   query or follow anything it did not before from a path or input a
   tenant, an app or a box agent can create, write or name, or weakens a
   check root relies on. Note carlos-edge runs as user carlos, not root.

## Round 2

Earlier rounds: R1 by Astra (`CODEX-FINDINGS-R1.md`, NOT READY: two P1s,
one P2; census items all APPROVE). The fixes:

- R1 P1-1 (claims are not authorization): refused up front. A second
  required setting, `CARLOS_DNS01_ACCOUNTS` (account sqids), names whose
  claims may use the zones; claims of any other account never qualify,
  and with no account named the feature stays off.
- R1 P1-2 (same challenge name): `solveDNS01` takes a per-FQDN lock
  (`lockChallenge`, process-wide, context-aware) from publication through
  validation and cleanup, shared by the wildcard manager and the
  pre-issuer. `TestSameChallengeNameOrdersDoNotCollide` uses a
  replace-semantics provider and fails without the lock (checked).
- R1 P2 (starvation): a pass offers the least recently tried names first
  (`tried`); `TestPreIssueFailuresDoNotStarveOthers`.

First give one line per R1 P1 and P2: resolved, partly, or not. Carry
every unresolved or partly resolved finding forward at its current
severity, then add only new findings. The census card was re-proposed
for the new tip (unit claim updated); re-check the unit and the
`internal/edge`, `internal/host`, `internal/hostenv` envelopes.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the problem, the evidence
(file:line, verified), the failure scenario, a concrete fix and the
invariant or trust boundary it breaks (its fault family). Then the
census verdicts (unit + three envelopes, each APPROVE or REJECT with the
lines read). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites (targeted `go test -run` on
internal/edge is fine; leave GOCACHE unset).
