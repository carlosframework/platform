# Review brief: branch precert-cname-1441 (#1441), round 2 of 3

Repo carlos/platform, branch `precert-cname-1441`, commit 776896ea7488ffcc1bf1619f83050201dad09a47.
Under review: the diff `origin/main...776896ea7488ffcc1bf1619f83050201dad09a47` (round 1 fixes: `1c62f8ed..776896ea7488ffcc1bf1619f83050201dad09a47`) (internal/edge/precert.go,
precert_cname_test.go, precert_test.go, wildcard.go; census card
docs/superpowers/notes/census-proposal-precert-cname-1441.md and its overlay).
Authorities: the #1293 pre-issuer on main (internal/edge/precert.go header
comment) and the delegated-wildcard scheme (internal/edge/wildcard.go
challengeFQDN; console gate internal/console/apidomains.go
delegationCNAMEDelegated).

You are an independent reviewer. Read the diff, then the code it touches,
and check every claim against that code.

## The change

Ask (#1441): a zone in CARLOS_DNS01_ZONES can be delegated to a DNS host the
deployment cannot write (ti.to at DNSimple), while the deployment's provider
(Route 53) holds a non-authoritative copy; the pre-issuer's TXT lands where
the CA never looks. Option 1 chosen by the coordinator: follow an
_acme-challenge CNAME into CARLOS_ACME_DELEGATION_ZONE, as wildcards do. No
DNSimple credential on the boxes.

Before each order, preIssueChallenge looks up _acme-challenge.<host>
(net.DefaultResolver.LookupCNAME): not found or the name itself -> direct,
as before; a CNAME to exactly _acme-challenge.<host>.<zone> -> TXT there;
any other CNAME, zone unset, over 253 bytes, or a lookup error other than
not-found -> refused before the CA (no account, no order), and the name
backs off an hour like any failed order.

## Fixed: do not re-argue

- Option 1 (CNAME into our delegation zone), not a per-zone provider.
- Only the fixed target _acme-challenge.<host>.<zone> is accepted; following
  an arbitrary CNAME target is deliberately out.
- Scope gates (CARLOS_DNS01_ZONES + CARLOS_DNS01_ACCOUNTS), the issuer
  election and the order bounds are unchanged from #1293.

## What to check

1. Regression for names that worked before (tito.io names in a zone the
   provider holds, no CNAME): does every realistic resolver answer for "no
   CNAME at _acme-challenge.<host>" (NXDOMAIN, NODATA, a name with only a
   stale TXT, Go's pure and cgo resolvers) land on the direct path, or can
   one turn into a refusal that stops a previously working pre-issue?
2. Can the DNS answer make this box write a TXT anywhere but the two locally
   built names, or let one tenant's name write into another's challenge?
   Collisions with a delegated wildcard's challenge for the same parent
   (lockChallenge keys by FQDN).
3. Resolver caching: a lookup made before the owner adds the CNAME (negative
   caching), and a CNAME removed later (renewal). Is the failure mode bounded
   and logged, and does HTTP-01 still cover once the name points?
4. acmeDelegationZone extraction: is newWildcardFromEnv's behaviour
   byte-for-byte the same (logging included)?
5. Tests: do they prove the delegated path through a real ACME exchange
   (fake CA following the CNAME), and fail when the delegated branch is
   removed?
6. Census: answer the card's review question (does any root read now open,
   run, query or follow a path or input a tenant, app or box agent can
   create, write or name?) per unit, APPROVE or REJECT, with lines read.

## Round 2

Earlier round: ASTRA-FINDINGS-R1.md and FABLE-FINDINGS-R1.md in this
directory. First give one line per P1 and P2 from round 1: resolved, partly,
or not. Carry forward anything unresolved at its severity, then add new
findings. The verdict covers everything outstanding.

Round 1 dispositions: Astra P1 (relative lookup) fixed, the lookup asks
`direct + "."`. Fable P2 (wildcard-synthesized CNAME) fixed with a random
sibling probe (wildcardSynthesized). Fable P3-2 same as Astra P1; P3-3 fixed
(log when no wildcard manager); P3-5 fixed (header comment, census basis).
Fable P3-4 (delegated same-parent collision test) is on the follow-up list.
The probe uses crypto/rand.Text because the census scanner classifies
rand.Read as a file read. Also check: can the probe ever turn an explicit
delegation into a direct order, or an explicit foreign CNAME into a direct
order?

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise
a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the problem, the evidence (file:line,
verified), the failure scenario, a concrete fix and the invariant or trust
boundary it breaks. Then the census verdict per unit. End with exactly one
verdict: **READY**, **READY AFTER FIXES** (no P1; listed P2s fixed without
another round), or **NOT READY** (P1s listed).

Do not edit files. Do not spawn reviewers or subagents of your own. Do not
run the full test suites; targeted `go test ./internal/edge/ -run ...` is
fine.
