# Review brief: branch restyle-signin-approval-screens-brand (console doorway cards), round 2 of 3

Repo carlos/platform, branch `restyle-signin-approval-screens-brand`, commit c1247448bd6828210040c9c538efdcc420730d52.
Under review: the diff `d5d4a9987..c1247448bd6828210040c9c538efdcc420730d52`.
Authorities: `docs/console-styleguide.md`,
`docs/superpowers/specs/2026-10-21-console-email-signin-design.md`,
`docs/superpowers/specs/2026-11-07-agent-login-link-design.md`,
`docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md`.

You are an independent reviewer. Read the diff, then the code it touches,
and check every claim against that code.

## Fixed: do not re-argue

- Paul's rulings, 2026-12-22, in session: sign-in and approval pages carry
  Carloku's full brand (parchment, navy, Geologica); dashboards stay quiet
  and are a later slice. The look itself is approved.
- The brand is a deployment setting; self-hosted consoles are neutral.
- The front page's old headline and intro are removed on purpose.

## What to check

1. No security behaviour changed: every form keeps its action, method,
   hidden fields (csrf, code, approval, next, address, nonce, t), button
   names and values, and the conditions under which Approve and Deny show.
2. Every warning and fact on the approval pages before the change is still
   there, and reads correctly where the markup moved it.
3. `message` branches on .Account: every caller, including operator pages
   and phone views (MobileView, MobileBack), still renders properly.
4. No page that changed is served under a Content-Security-Policy that
   blocks the new style, font or image; the demo claim page, which shares
   console_chrome.html, is unchanged.
5. The theme: an unknown value refuses start-up, and the neutral look
   carries no Carloku asset. Static types and caching for .svg and .woff2.
6. Accessibility and layout: contrast in both schemes, focus, the profile
   menu on narrow screens, 320 px width, long hosts, commands and labels.
7. The tests check what they say they do.

## Round 2

Earlier rounds: `docs/superpowers/reviews/CODEX-FINDINGS-console-doorway-cards-R1.md`.
First give one line per finding from round 1: resolved, partly, or not. The
fixes are the last non-brief commit. Finding 3 was fixed by dropping the
label (the name and its approved note stand alone) rather than adding a new
word, which would need a copy review. Then report only new findings.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the file, the problem, the evidence
(file:line, verified), the failure scenario, a concrete fix and the
invariant or trust boundary it breaks. End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
