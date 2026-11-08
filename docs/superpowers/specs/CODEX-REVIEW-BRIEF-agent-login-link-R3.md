# Review brief: spec "Agent login by link", round 3 of 3

Repo carlos/platform, branch `design-agent-login-link`, commit: the commit
that adds this file.
Under review: `docs/superpowers/specs/2026-11-07-agent-login-link-design.md`.
Authorities: main's code (internal/console/authcli.go, emailsignin.go,
emailsignin_store.go, emailsignin_limits.go, stepup.go,
templates/cli_approve.html, the module-root auth.go) and
`docs/superpowers/specs/2026-10-21-console-email-signin-design.md`.

You are an independent reviewer. Read the document, then the code it
names, and check every claim against that code.

## Fixed: do not re-argue

- Paul's rulings R1 (approve by link after checking the code), R2 (email
  code in any browser with per-address limits), R3 (secrets: the person's
  choice, later slice), recorded in the spec's "Why". Report only
  mechanisms that fail to honour them, or that weaken a control the spec
  says it keeps.

## What to check

1. Device-code phishing after R1: with the typed code gone, do the kept
   controls (session, CSRF, step-up on Approve, issuance notice, deny,
   10-minute TTL, the page's "does your agent show this code?") still do
   what the spec claims? Is anything that today depends on typing (e.g.
   the wrong-code limiters as an oracle bound, the "describe before
   approve" step) silently lost? Is resolving the code on GET a new
   oracle or a CSRF-able state change?
2. R2 edges as specified (form address wins, any live challenge matches
   as one guess, limiter keying only when a live challenge exists): any
   enumeration oracle (timing, limiter behaviour, different replies), any
   way to burn or lock out someone else's challenge, any conflict with
   the email sign-in spec's flow-cookie reasons (throttle oracles, the
   double-click race).
3. The next= path: signed out at /auth/cli?code=X, sign in by email link or
   code or Keymail in another browser, land on the approval page. Does
   main's code (v0.34.21: sign-in redirects to /?next=, handleHome
   honours next) actually carry ?code= through safeNext, the challenge
   row's next, and the Keymail next cookie?
4. CLI `--no-wait` / `--wait`: is the pending-file design sound
   (permissions, stale/expired handling, wrong console), and does it fit
   how auth.go stores credentials today?
5. Anything the spec claims about current code that is false.

## Severity

- **P1**: unsafe, would not work, or contradicts the code. Blocks approval.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section, the problem, the
evidence (file:line, verified), the failure scenario, a concrete fix and
the invariant or trust boundary it breaks. End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.

## Round 3 (final)

Earlier rounds: `CODEX-FINDINGS-agent-login-link.md` (round 1) and
`CODEX-FINDINGS-agent-login-link-R2.md` (round 2), beside the spec.

Paul's decision after round 2 (stopping rule 2): R2 is WITHDRAWN. The
any-browser emailed CODE is cut; the emailed LINK (already any-browser) is
the cross-browser path; email sign-in itself is unchanged. Do not review
the cut design. Item 2 of "What to check" no longer applies.

First give one line per round-2 finding (P1 1-2, P2 3-5): resolved (by the
cut or a fix), partly, or not. Then check rev 3 for anything new, especially
that no text still relies on the cut feature and that the two-budget CLI
limiter (GET vs decision) is sound. This is the last round: a NOT READY
also says whether the P1s share one cause and whether refusing the case up
front or cutting the feature would remove them.
