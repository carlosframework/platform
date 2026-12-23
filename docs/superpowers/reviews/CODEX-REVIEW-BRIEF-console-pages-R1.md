# Review brief: console pages (branding slice 3), round 1 of 3

Repo carlos/platform, branch `console-brand-workspace`, commit 3d392d44e46dc05ab65c13f9a52fa07b6e7fe031.
Under review: the diff `origin/main...HEAD`, except the generated
`docs/console-mockup-kit/shell.html`. Authorities: AGENTS.md,
`docs/console-styleguide.md` on this branch.

You are an independent reviewer. Read the diff, then the code it touches,
and check every claim against that code.

## Fixed: do not re-argue

- Paul's rulings, made in session: the look (flat panels, square lamps,
  floating header, purple main button, eyes mark), the order and content of
  the pages, the four groups of the apps list, the ten tabs, and the wording
  of the approved strings. A second copy review of the remaining strings is
  open. Report only mechanisms that fail to honour them.
- Response time and a Performance tab are later work. App icons are the
  next change.
- The brand applies only with CARLOS_CONSOLE_THEME=carloku; the markup is
  shared with the neutral look.

## What to check

1. Honesty: `appstate.go`, `appstatewords.go`, `releasesnow.go` and
   `applist.go` must never say an app is running a version, responding, or
   "Everything looks good" when the readings are missing, stale, refused, late
   (the 1 second bound) or belong to another tenant of the same hostname.
   Look for a state that yields a confident sentence from no evidence, and
   for a healthy app called down (asleep, starting, replicas, static sites,
   sidecars, copies on another box or region).
2. `readCopies`: goroutine and context lifetime, races on shared views,
   panics, and whether the apps list or a page can now wait longer than
   before or issue more S3 requests per view.
3. Permissions: every action drawn (make live, promote, roll back, cancel,
   approve, Keep it, star, settings) is drawn for the people the POST
   accepts, still goes through the same doors and confirm pages, and carries
   its CSRF token. No approval, hold, hotfix or passkey information that the
   old pages showed was lost, and nothing is shown to a member who could not
   see it before.
4. The demo claim page and email-link page: the CSP hash matches for each
   theme and footer state; the email-link page went from default-src 'none'
   to the shared doorway page. Say whether that weakens anything real.
5. Removed code (`flow.go`, `apptraffic.go`, `releasesummary.go`,
   status and swap copy): anything still needed, dead CSS or JavaScript hooks
   left behind, live-refresh scripts whose elements are gone.
6. Accessibility and no-JavaScript use: one h1, labels, focus order with
   the row-covering link in the apps list, menus as details elements.
7. Tests that were weakened or deleted rather than updated.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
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

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
