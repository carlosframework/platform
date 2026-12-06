# Review brief: #1722 branch path-maps-1722 (whole branch, with Task 1 round 2 and the census), round 2 of 3

Repo carlos/platform, branch `path-maps-1722`, commit ab45586ccf6da367ef78bf798e3447213d3287bf.
Under review: the diff `origin/main...ab45586ccf6da367ef78bf798e3447213d3287bf` (merge base ada7f8d3a).
Plan: `docs/superpowers/plans/2026-12-06-path-maps-1722.md` (Tasks 1-4).
Authorities, merged on main: `docs/superpowers/specs/2026-10-29-fleet-public-routes-design.md`,
`docs/superpowers/specs/2026-11-19-path-routes-across-boxes-design.md`,
`docs/superpowers/specs/2026-09-02-path-based-routing-design.md`.

You are an independent reviewer. Read the plan, then the diff, then the code it
touches, and check every claim against that code.

## Fixed: do not re-argue

- Paul's rulings, 2026-12-06 (#1722): (1) the hub applies a fleet forward
  host's path map to hub-local targets, lifting the fleet public routes
  non-goal; (2) `carlos domains paths` writes the whole map (--set builds
  the whole map, --file, --clear), reversing the old read-only note; (3) a
  person writing a map must be an account owner; service credentials keep
  the door's Publish/Instance rule. The passkey approval is a later branch.
- Round 1 P1-6 (the response LRU can serve a remapped prefix's old target)
  is pre-existing for every same-box path route and is tracked as
  discussion #1733, not fixed here.
- Round 1 P1-2 (a stale or double-slash hub-rendered login form sends its
  password down the tunnel): declined with this reason. The password then
  reaches only the fleet edge's gate, our own edge code on a box of the same
  account. The fleet edge either judges it against the forward app's own
  gate hash (a wrong password, no cookie) or answers its ungated-route 404.
  It never proxies a login POST body to an app (edge.go, the ungated-route
  refusal, on the fleet box). Raise it again only with evidence that the
  password reaches an app, a log, or another account.

## Round 2

Earlier round: `docs/superpowers/reviews/ASTRA-FINDINGS-path-maps-1722-task1-R1.md`
(Task 1 only). First give one line per P1 and P2 from round 1: resolved,
partly, or not. Fix commit: 8692e84fb, plus the census commits after it.
Carry every unresolved or partly resolved finding forward at its current
severity, then add new findings for the whole branch.

## What to check

1. Round 1's P1-1, 3, 4, 5, 7, 8, 9 and P2-1 to P2-3 against the fix commit:
   `fleetForwardEntry`, `isFleetForwardFront`, `edgeReservedSegment`,
   `multipartBody` and the kept-body rule, `gate.StripCookie` in
   ServeHTTP, `fleetForwardPathRow` in the edges file, the census
   inventory and overlay.
2. Task 2 (`internal/console/apidomains.go` handleAPIDomainPaths): the
   owner rule for PrincipalUser; that service credentials are unchanged;
   refusal order against the family's 404 neutrality.
3. Task 3 (`domains_cli.go`, `apimode.go`): wholesale semantics (no
   merge), --clear sends `{"paths": {}}`, mutual exclusion, duplicate
   refusal in --set and --file, read-back after the write.
4. Task 4 (`internal/console/accountdomainspage.go`,
   `templates/account_domain.html`): the section's data comes from the
   claims already loaded for the page; nothing beyond what a member may
   read; template escaping.
5. The census (Plan 14 root reads): the card is
   `docs/superpowers/notes/census-proposal-path-maps-1722.md`. Give a
   verdict, approve or reject, for every unit and every re-pinned envelope
   it lists, using the card's review question: does any root read now
   open, run, query or follow a path or input a tenant, an app or a box
   agent can create, write or name, or is a check weakened? Cite the lines
   you read.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3, then the census verdicts. Each finding gives
the problem, the evidence (file:line, verified), the failure scenario, a
concrete fix and the invariant or trust boundary it breaks. End with
exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites; targeted `go test -run` is
fine (leave GOCACHE unset).
