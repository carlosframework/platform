# Review brief: branch app-door-pages, round 1 of 3, with its census approval

Repo carlos/platform, branch `app-door-pages`, commit fcd0d05fa916f886767816525f324301244596b1.
Under review: the diff `d5d4a9987..fcd0d05fa916f886767816525f324301244596b1`, and the census card
`docs/superpowers/notes/census-proposal-app-door-pages.md`.
Authorities: `docs/superpowers/specs/2026-09-07-password-gate-design.md`,
`docs/superpowers/specs/2026-12-07-signin-gate-design.md`, AGENTS.md
"The census".

You are an independent reviewer. Read the diff, then the code it touches,
and check every claim against that code.

## Fixed: do not re-argue

- Paul's rulings, 2026-12-22, in session: every internal and external screen
  moves to consistent cards; pages in front of customers' apps stay neutral.
- The visible text is approved copy and does not change here.

## What to check

1. Behaviour is unchanged: status codes, headers, the login form's action,
   method and fields, the sign-in link's conditions, HEAD, and the pending
   page's retry script and its element ids.
2. Nothing from a request reaches a page unescaped, and CardCSS and the
   marks are compile-time constants of our own.
3. No page now needs a second request, and none is served under a
   Content-Security-Policy that blocks its inline style.
4. Contrast in both schemes, focus, long hosts, 320 px width, no-script.
5. Initialisation order: disabledPage, linkOfflinePage and
   devboxPrivatePage render at package init from answerTemplate.
6. The census: a verdict for every unit and every re-pinned envelope on the
   card, citing the lines read. Reject if root could open, run, query or
   follow anything it did not before from a path or input a tenant, an app
   or a box agent can create, write or name, or if a check is weakened.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3, each with the file, the problem, the evidence
(file:line, verified), the failure scenario, a concrete fix and the
invariant it breaks. Then the census verdicts, one line per unit and
envelope: approve or reject. End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
