# Review brief: branch app-tls-cert, round 1 of 3

Repo carlos/platform, branch `app-tls-cert`, commit 966c9cb8070af380defcba9765768693f1801fb5.
Under review: the diff `6d96254b46a423ccc8e6dcb19efcc3d89b11b2e7..966c9cb8070af380defcba9765768693f1801fb5`, and its spec
`docs/superpowers/specs/2026-12-22-app-tls-cert-design.md`.
Authorities: `AGENTS.md`; the capability rules in `internal/caps` (doc
comments) and README.md "App capabilities"; the census card
`docs/superpowers/notes/census-proposal-app-tls-cert.md`.

You are an independent reviewer. Read the document, then the code it
names, and check every claim against that code.

## Fixed: do not re-argue

- Paul's ruling, 2026-12-22 (#2082): the app gets its own hostname's
  certificate AND private key, in a folder only it can read, on an
  operator's grant as well as its own declaration. The alternative, the edge
  terminating TLS for raw ports, was offered and not chosen. Report only
  mechanisms that fail to honour this.
- The first user is keymail's mailhost, merged and switched off until this is
  on the flagship.
- README and CLI wording goes to Paul separately and is not on the branch yet.

## What to check

1. Root's side: `caps.makeTLSDir`, `Converge`, the drop-in and the tmpfiles
   line. Can uid carlos, an app or a tenant make root create, chown, chmod or
   bind anything other than `/etc/carlos/tls/<own host>`? Consider symlinks,
   races, odd host names, and `%i` expansion.
2. Who can read a published key besides root, the agent and that app's unit.
   Walk every unit in `internal/host/units` and every rendered template that
   runs tenant code, including those that run as uid carlos, and the
   non-tenant services in group carlos.
3. `domains.ExactHostCert`: can it ever return a wildcard's key, an account's
   imported certificate, or a key shared with another name? What names can
   the ACME cache directory hold?
4. The agent loop `internal/host/apptls.go`: grant, renewal, revocation,
   route removal, a damaged grants column, an unreadable registry, a crash
   mid-write. Is any key left readable by an app after its grant goes?
5. Order and failure: first grant, version change, rollback and restore of
   the drop-ins, a box updated in place whose old agent and new root (or the
   reverse) run for a while, and a box where /etc/carlos/tls is missing.
   Does the edge unit always start?
6. An unchanged route's rendered bytes and unit state must be the same as
   before this branch.
7. Do the tests fail if the property they name is broken?

## The census

Give a verdict, approve or reject, for every unit and every re-pinned
envelope in the card, citing the lines you read. Reject if the change lets
root open, run, query or follow anything it did not before from a path or
input a tenant, an app or a box agent can create, write or name; if it
weakens a check, refusal, validation, argument or environment root relies
on; if a new disposition is wrong for the unit's reads; or if the diff
cannot settle it.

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
