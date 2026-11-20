# Review brief: domain registration Plan 2a (domains at the account level), round 3 of 3

Repo carlos/platform, branch `plan-domains-2b`, commit named in the reviewer's prompt.
Under review: `docs/superpowers/plans/2026-11-19-domain-registration-2a-account-domains.md`.
Authorities: `docs/superpowers/specs/2026-11-01-domain-registration-design.md`
(revision 4, approved, merged 0b3098c; §11 is what this plan builds), Plan 1
`docs/superpowers/plans/2026-11-01-domain-registration-1-buy.md` (merged
20c867c), `AGENTS.md`. Do not review against unmerged branches; if this work
needs one, say so as a P1 and stop.

You are an independent reviewer. Read the plan, then the code it names, and
check every claim against that code. You are reading it as the builder: an
engineer who has not seen this codebase will implement each task from its
text alone.

## Fixed: do not re-argue

- Paul's rulings R1-R12 in the spec (§3, §11.2) and the builder-check calls
  B1-B4, C1-C3 (§10, §11.10). Report only mechanisms that fail to honour them.
- The split of Plan 2 into 2a (this) and 2b (reconcile, apex reconverge,
  alerts), and transfers in coming after Plan 3.
- **Paul's cut after round 2 (2026-11-19, stopping rule 2):** (a) buying
  is off while `CARLOS_HOST_CLAIM` is on, so no purchase path runs against
  an armed gate; (b) addresses under a bought domain other than apex and
  `www` move to Plan 4; (c) pointing is a door beside the existing app
  attach door, gated exactly as it is, writing the canonical zone set and
  then calling the same `attachDomain`. The attach door's existing
  destination admission, claim refusals, pending-proof and retry behaviour,
  and any race it has today with app purge, are out of scope: report a
  pointing finding only where pointing is weaker than the attach door
  itself or where its own two added steps (the registration/live-purchase
  check and the canonical `SetManaged`) are wrong. Existing attach-door
  defects you notice go in a P3 follow-up list.
- The host lifecycle claim work is shelved (`CARLOS_HOST_CLAIM` inert in
  production); the SQL gate and `claimAppMutation` paths must still compile
  and stay correct, but are not the production path.

## What to check

1. The plan's storage finding: purchases, registrations and contacts are
   already in console.db, and only the gate (`store_gate.go:231`), the
   per-app mutation (`domainbuy.go:414`) and the doors are app-bound. Is
   anything else app-bound that the plan misses?
2. R12: editing a saved contact must never change a registration. Check the
   plan's rule against `internal/registrar/openprovider/client.go:136-155`
   and every path that calls `EnsureContact` or reads `domain_contacts`.
3. Task 4: optional app and "app gone" handling in the purchase state
   machine. Can any path now take money without a registration, register
   without an authorised payment, or attach to an app the account no longer
   has? Is `purchaseMutation` with an empty app safe?
4. Task 6: releasing a purged app's claims (`lifetimes_purge.go`), and the
   account-deletion refusal. Is the purge change correct and retryable, does
   it touch claims it should not (platform names, aliases, catch-alls,
   another app's), and is every account-deletion door covered?
5. Task 7: moving a claim between apps of one account; never touching
   another account's claim; ordering of SetManaged and attach; the
   per-account mutex.
6. Task 9 and 10: owner and CSRF gates, neutral 404s, the old-URL
   redirects, and the route registers (would a census test fail?).
7. Task right-sizing, interface consistency between tasks, and whether each
   step lets the builder write exactly one reasonable thing.

## Round 3 (the last)

Earlier rounds: round 1, Astra, on d6352683:
`docs/superpowers/reviews/CODEX-FINDINGS-domains-plan-2a.md` (9 P1, 5 P2);
round 2, Astra, on 6108a068: `CODEX-FINDINGS-domains-plan-2a-R2.md` (4 P1,
3 P2, three repeated families, Paul's cut above). The plan marks changes
**(r1 N)** and **(r2 N)**.

First give one line per P1 and P2 from round 2 (and any round 1 item round 2
called partly): resolved, partly, cut, or not.
Carry every unresolved or partly resolved finding forward at its current
severity, then add new findings. The verdict covers everything outstanding,
earlier rounds included.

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

In round 3, a NOT READY also says whether the P1s share one cause, and
whether refusing the case up front or cutting the feature would remove them.


Findings ranked P1, P2, P3. Each gives the section or task, the problem,
the evidence (file:line, verified), the failure scenario, a concrete
fix and the invariant or trust boundary it breaks (that is its fault
family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
