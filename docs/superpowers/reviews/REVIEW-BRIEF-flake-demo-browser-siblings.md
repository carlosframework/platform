# Review brief: navigation waits in the sibling demo claim browser scripts, round 1 of 3

Repo carlos/platform, branch `flake-demo-browser-siblings`.
Under review: the diff `origin/main..flake-demo-browser-siblings` (base
365a79ca). Code changes, all test-only:

- `internal/console/testdata/demo_claim_browser.mjs`
- `internal/console/testdata/demo_claim_resume_browser.mjs`
- `internal/console/testdata/demo_claim_motion.mjs` (helper used only by
  `demo_claim_browser.mjs`; it now takes a `navigate` function)

This brief is the other file. No product code changed.
Authorities: `internal/console/static/demo_claim.js` (what the page does
on its own), the Go tests that drive the scripts
(`demo_claim_page_test.go` `TestDemoClaimBrowserHeadless`,
`demo_spent_token_test.go` `TestDemoSpentTokenBrowserHeadless`,
`demo_claim_ux_test.go` `TestDemoClaimUXHeadless*`,
`demo_claim_resume_browser_test.go` `TestDemoClaimSelectStepUpHeadless`),
and the merged fix for the third sibling, 365a79ca
(`demo_claim_kept_browser.mjs`, reviewed in
`FINDINGS-flake-demo-claim-browser.md`). This change is that review's P3.

You are an independent reviewer. Read this brief, then the code it
names, and check every claim against that code.

## The race

The scripts drive Chromium over CDP. After starting a navigation they
went straight into `until()`, which polls `Runtime.evaluate` every
100 ms. Two things go wrong:

1. A command that reaches the outgoing document while the next one
   commits can fail with CDP -32000 "Inspected target navigated or
   closed". That is the error main CI hit in the kept script on
   2026-11-19.
2. A condition the outgoing document already meets passes on the wrong
   page, and the assertions after it run against that page.

Measured locally with temporary logging (since removed; Chromium
151.0.7922.173, node v24.19.0): **`Page.navigate` and `Page.reload` both
answer before their navigation commits**, by 4 to 52 ms. So every
`Page.navigate` followed by `until()` polled across a commit, not only the
ones the P3 named.

Where the outgoing page already met the condition (the wrong-page case):

- `demo_claim_browser.mjs` UX scenes: every scene after the first
  navigates from the previous scene's `/demo/claim` (another server) to
  this one's. `until('readyState === "complete" && #claim')` is true on
  the previous page, so `dataset.state === scene.State` could be read
  from the previous scene.
- Both `Page.reload` calls (fast scene and `liveMotion`): the settled
  "claimed" condition is true before the reload.
- `demo_claim_resume_browser.mjs`: most navigations go from one
  `/demo/claim` with radios to another with the same radio condition
  (e.g. old line 164 to `?csp=before`).

## The navigation sequences

`Frame.url` in `Page.frameNavigated` has no fragment. `history.replaceState`
(the page's first line, which also turns `?replay=1` into `/demo/claim`)
does not commit a document. Server redirects do not commit. Form posts in
`#claim` are cancelled by the page and re-sent with
`HTMLFormElement.prototype.submit` after a paint and a 650 ms hold
(`demo_claim.js` lines 43-59).

### demo_claim_browser.mjs, token flow (`TestDemoClaimBrowserHeadless`, `TestDemoSpentTokenBrowserHeadless`)

1. `Page.navigate` to `/demo/claim#<token>`: commit `/demo/claim` (the
   shell). The shell POSTs the token with `fetch`, waits for its hold,
   then:
   - accepted: `location.replace("/demo/claim")`: second commit
     `/demo/claim`. Expect `[page, page]`.
   - refused (spent token, `expectedError`): error shown, no navigation.
     Expect `[page]`.
2. Email typed, Enter: page holds, posts `/demo/claim/prove`, 303, commit
   `/demo/claim` (code form). Expect `[page]`.
3. "Use a different address", Enter: same, commit `/demo/claim`. Expect
   `[page]`.
4. Code typed, Enter: the test's own submit listener records the
   submission. Before this change the page still posted the code 650 ms
   later (the listener's `preventDefault` does not stop
   `prototype.submit`), racing the script's last six reads. Now the same
   evaluate stubs `HTMLFormElement.prototype.submit`, as the UX scenes
   already do (line 238), so nothing navigates. Nothing on the Go side
   reads that post: `TestDemoClaimBrowserHeadless` checks the intent
   exchange count, leaks, the sent mail and that no operation exists.

### demo_claim_browser.mjs, UX scenes (`TestDemoClaimUXHeadless*`)

- Each scene: `Page.navigate` to `<origin>/demo/claim[#refused-token]`:
  one commit `<origin>/demo/claim`. The fragment scenes (expired, kept,
  taken-down, invalid) are refused tokens, so the shell stays.
- email/code/one/many: `prototype.submit` is already stubbed (line 238);
  no navigation.
- fast: `Page.reload`: commit `<origin>/demo/claim`.
- `liveMotion`: `Page.navigate` to `?replay=1`: commit `/demo/claim?replay=1`;
  then `Page.reload`: commit `/demo/claim` (replaceState changed the URL).
- motion (`demo_claim_motion.mjs`): `Page.navigate` to `about:blank`
  (commit `about:blank`), then to the scene URL (commit it). Both now go
  through `navigate`.

### demo_claim_resume_browser.mjs (`TestDemoClaimSelectStepUpHeadless`)

- 18 `Page.navigate` calls, none with a fragment, none to a page that
  navigates itself (the `testProgress` pages poll `/demo/claim/status`
  with `fetch`). Each commits exactly its URL. All now go through
  `navigate(url)`.
- `?csp=before`, choose and `requestSubmit`: after the hold the page
  posts `/demo/claim/select`, the server answers with a redirect to the
  fake Keymail on another port, and the edited CSP `form-action` blocks
  that redirect. Measured: no document commits. The script waits for the
  CSP log entry (no CDP commands), then reads `location.origin`. New
  assertion: no commit since the post started, so that read is on the
  `?csp=before` page.
- Line 221 (was 194), submit with the test's `preventDefault`, then
  check the button stays disabled: same as token step 4. The page would
  have posted `/demo/claim/select` 650 ms later. If the script had been
  slow, that post would have run the whole Keymail round trip and
  chosen the account before the real choice below. Now stubbed;
  `Page.navigate` on the next line gives a fresh document.
- Lines 227-234 (was 198-201), the real choice. Two clicks on the
  button; the second is swallowed by the page's `submitted` guard. Then:
  hold, POST `/demo/claim/select`, 303 to Keymail `/oauth/authorize`,
  303 to `/auth/stepup/callback`, 303 to `/demo/claim`: **commit 1**,
  the resumed first paint (progress view with
  `form[data-auto-submit]`). Its script calls `requestSubmit`: hold,
  POST `/demo/claim/select`, 303 to `/demo/claim`: **commit 2**, the
  progress view that polls. Expect
  `[target/demo/claim, target/demo/claim]`. Measured: two commits,
  roughly 0.7 s apart, matching the two holds.

## The fix

Same helper as the kept script (365a79ca), copied into each script
because each has its own CDP plumbing (`call`, `evaluate`, `until` are
already per-script copies):

- `commits`: every main-frame `Page.frameNavigated` URL for our session.
- `committed(since, urls)`: waits, sending no CDP commands, until
  `urls.length` commits have arrived after `since` (150 × 100 ms, as
  `until()`), then `deepEqual`s them against `urls`.
- New `navigate(url, urls = [url])`: records `since`, sends
  `Page.navigate`, then `committed`. The reloads and the actions that
  navigate (Enter, button clicks) use `since` and `committed` inline.

The existing `until()` calls stay, for DOM readiness after the commit.
No assertion was removed or loosened. Added: each step's exact commit
sequence, and "the CSP-blocked post committed nothing". There are no
new sleeps and no retries.

## Tests run (docs-t1, shared and busy)

Commands and results:

```
go test ./internal/console -run 'TestDemoClaimBrowserHeadless$|TestDemoSpentTokenBrowserHeadless$|TestDemoClaimUXHeadless|TestDemoClaimSelectStepUpHeadless$' -count=1 -v -timeout 25m
go test ./internal/console -run 'TestDemoClaimBrowserHeadless$|TestDemoSpentTokenBrowserHeadless$|TestDemoClaimUXHeadless$|TestDemoClaimUXHeadlessFast390$|TestDemoClaimUXHeadlessMotion1280Dark$|TestDemoClaimSelectStepUpHeadless$' -count=5 -v -timeout 30m
```

- First command: 10/10 `--- PASS` (all four Motion variants, both Fast,
  the quick UX scenes, token, spent token, step-up), `ok ... 211.770s`.
- Second: 5/5 `--- PASS` for each of the six tests (30 runs),
  `ok ... 882.054s`.

Like the kept script, the -32000 never reproduced locally; this
Chromium answered commands across these navigations. The fix is for the
invariant, not a local repro.

## What to check

1. After every navigation the scripts start or expect, is there any CDP
   command between the start and the last expected commit? Check
   especially the token flow, the UX scene loop, both reloads,
   `checkClaimMotion`, and the resume chain at lines 227-234.
2. Is any navigation left that still goes straight to `until()` or
   `evaluate()`? Search for `Page.navigate`, `Page.reload`, `key('Enter'`,
   `requestSubmit`, `.click()` on submit buttons, and `location.`.
3. Are the expected sequences right? In particular: two commits for the
   resume chain (no intermediate document from the Keymail and callback
   redirects), one commit for the refused-token scenes, `about:blank`
   for the motion helper, `/demo/claim` (not `?replay=1`) after the
   `liveMotion` reload.
4. Stubbing `HTMLFormElement.prototype.submit` in token step 4 and resume
   line 221: does it weaken anything either test proved? Both tests'
   listeners already called `preventDefault`, so the post was never what
   they meant to send. Does the Go side depend on that post anywhere?
5. The new `commits.slice(blocked)` assertion after the CSP block: could
   Chromium commit an error page for a `form-action` redirect block, now
   or later, and make this a new flake?
6. The strict `deepEqual` turns any unexpected commit (bfcache restore,
   a late event from an earlier step) into a failure. Is a strict
   sequence right for these flows?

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
(file:line, verified), the failure scenario and a concrete fix. End with
exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites. If you run anything, run only
`go test ./internal/console -run 'TestDemoClaimBrowserHeadless$|TestDemoClaimSelectStepUpHeadless$' -v`.
