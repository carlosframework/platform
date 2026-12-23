# Console pages review — round 1

Reviewed commit `04560bc32191315512bb06acba0f63421dc639aa` against merge base `09ade19906352ef6894100eccc9a98f95846427c`, excluding the generated mockup shell as requested.

**2 P1, 10 P2 and 3 P3 findings.**

The focused Go test run was blocked by the read-only sandbox, and the escalation request failed. The test failure below is established directly from the committed assertion and template. An uncommitted change to that assertion appeared during review and is excluded from this verdict.

## P1

### 1. §7 — `TestLogsToolbar` fails on the new secondary buttons

**Evidence:** `internal/console/appnav_test.go:225–233`, `internal/console/templates/app_logs.html:50–53`.

The test examines every button in the toolbar and requires the literal substring `class="btn-sm"`. Follow and Pause now render `class="btn-sm btn-secondary"`. Neither satisfies the assertion.

**Failure scenario:** The ordinary console test suite reports two errors on the Logs toolbar, blocking the gate.

**Fix:** Check class membership by token, preserving the assertion that every toolbar button has `btn-sm`. Also assert that Follow and Pause have the intended secondary treatment.

**Fault family:** Executable tests must agree with the rendered component contract.

### 2. §1 — The heading can certify a version that no running copy serves

**Evidence:** `internal/console/appstate.go:103–110,131–145`, `internal/console/appstatewords.go:346–365`, `internal/console/view.go:723–726`, `internal/console/remoteinstances.go:315–320,527–530`, `internal/status/snapshot.go:922–928`, `internal/replicas/health.go:15–22`.

There are two independent ways to manufacture the same false result.

- Ordinary copies get their version from `RouteView.Version`. The local value is the registry install stamp. Remote rows take `RouteVersions` and discard the corresponding `RouteServing` value. The status contract explicitly says the install stamp can name a build nothing runs yet.
- Replicated instances get their running count from the hub, then attribute **every healthy copy** to `rt.Version`. The hub already supplies a version for each copy, which this code ignores.

**Failure scenario:** During an overlap deployment, v2 is installed while v1 still serves requests. Alternatively, two healthy replicas serve v1 and v2 respectively while the route says v2. The new heading can announce “All 2 live copies report v2.” A failed adoption can leave that assertion wrong after the rollout has stopped progressing.

This defeats the central purpose of the new heading and can give an operator false confirmation that a production change has landed.

**Fix:** Carry serving evidence separately from the installed version. For replicated instances, count versions from each healthy, identity-validated hub copy. Preserve an unknown-version count wherever serving evidence is unavailable. Use the same evidence for the heading, list, release steps and individual copy rows.

Add tests for installed-but-not-serving, failed adoption, mixed healthy replica versions and a healthy replica with no reported version.

**Fault family:** A running-version assertion requires evidence of the generation actually serving each counted copy.

## P2

### 3. §§1–2 — A late sweep can win the one-second timeout

**Evidence:** `internal/console/releasesnow.go:167–209`, `internal/console/metricsview.go:414–449,521–525`, `internal/console/server.go:4626–4638,4691–4695`.

`readCopies` selects between the result and `rctx.Done()` without recording when the result completed. A cold `LoadMetrics` sweep deliberately detaches from cancellation.

**Failure scenario:** The sweep finishes after 1.2 seconds. Versions and tags take 1.5 seconds, so the Releases handler calls the returned function after both channels are ready. Go may select the late result and render confident readings. Conversely, an on-time reading can be discarded if the caller collects it after the deadline.

**Fix:** Record completion time inside the worker, enforce the deadline against that time, and preferentially consume an already-completed, on-time result. Test both orderings with a controlled store and synchronization channels.

**Fault family:** The evidence deadline applies to completion of the reading, independently of when the page collects it.

### 4. §§1–2 — Losing a sweep also loses valid replica evidence and can turn replicas into ordinary instances

**Evidence:** `internal/console/releasesnow.go:191–207`, `internal/console/appstate.go:103–154`, `internal/console/replicaview.go:12–15,131–158,251–269`.

The worker obtains the hub snapshots before reading metrics. A metrics error or timeout discards both. Once `views[rt.Host]` is absent, `copyTally.add` falls through to ordinary-instance classification.

**Failure scenario:** The hub reports two assigned copies down. The older box report still says awake and has a version. A failed metrics sweep discards the hub's answer, leaving `rt.boxAwake` sufficient to count one running copy. A replicated instance can therefore change from two down to one up merely because an unrelated read failed.

Overview uses the hub result independently, so the pages can disagree.

**Fix:** Retain replica identity and hub results independently of metrics success. When a record is replicated and the hub is unavailable, count its assigned copies as unknown. Do not fall back to ordinary-instance evidence.

**Fault family:** The hub is the authority for replicated-copy health, including when another source fails.

### 5. §1 — The apps list can say “Everything looks good” with missing evidence

**Evidence:** `internal/console/applist.go:153–190,242–261`, `internal/console/server.go:6686–6701`, `internal/console/appstate.go:120–153`.

`judge` overwrites `summarize`'s unknown verdict whenever a sweep returned a non-nil slice and the tally contains no `Unknown`. It disregards `Starting`, missing version evidence and unknown domain readings. `Unseen` covers only `Unsampled`.

**Failure scenario:** An account has one provisioned instance still starting, with no reported version. The sweep succeeds but finds no unit. The tally records `Starting`, `judge` changes the verdict to `ok`, and `appsHead` declares everything good. A reporting process with no version produces a similar result.

A remote instance with no accepted report can enter the same path when `remoteRoute` classifies it as pending (`remoteinstances.go:555–558`).

**Fix:** Establish a shared completeness predicate for each app. Preserve uncertainty when deployment, version, provisioning or relevant domain evidence is incomplete. Require that predicate before the account-wide good heading.

**Fault family:** An affirmative account-wide verdict requires adequate evidence for every deployed app.

### 6. §1 — Static and service routes borrow the channel target as their observed version

**Evidence:** `internal/console/appstate.go:120–125`, `internal/console/appstatewords.go:335–340`, `internal/console/applist.go:212–214`, `internal/console/appstate_test.go:98`.

Every non-instance, non-sidecar route becomes `Served` before checking provisioning status. If the tally contains only such routes, the heading and list use the channel pointer.

**Failure scenario:** A static site is still being provisioned, or its new channel version has not yet been adopted. The heading announces that it is running the new version. A service route also gets described as a static site. The new test explicitly expects a version assertion from a static route that provides no version evidence.

**Fix:** Handle provisioning and failed states before classifying a route as served. Distinguish static from service routes. Show the channel's selection separately unless actual adoption evidence exists.

**Fault family:** Platform-served routes must establish readiness and adoption independently of the desired channel pointer.

### 7. §1 — Partial observations produce false statements about the remaining copies

**Evidence:** `internal/console/appstatewords.go:320–328,346–355`, `internal/console/appstate.go:391–405`.

The down heading says “The others still are” whenever more than one copy is up. The rolling heading says “The rest still report …” based on the number of distinct known versions. Neither checks whether all remaining copies supplied the claimed evidence.

**Failure scenario:** Four copies comprise two running, one down and one unknown. The heading claims the other three are responding. During a rollout, one v2, one v1 and one unknown similarly produce “The rest still report v1.”

The release-step count also adds sleeping copies to awake copies without explaining that distinction.

**Fix:** Emit universal statements only when the corresponding counts exhaust the denominator. Otherwise display the known counts and distinguish unknown, asleep and starting copies.

**Fault family:** Quantified statements must be supported by every member of the group they describe.

### 8. §2 — Apps and Releases now initiate a fleet-wide metrics sweep on a cold view

**Evidence:** `internal/console/applist.go:133–154`, `internal/console/releasesnow.go:182–195`, `internal/console/server.go:4126–4145,4626–4638`, `internal/console/metricsview.go:144–146,202–209,521–576,698–735,1081–1084`, `internal/console/testdata/perf-budgets.txt:92,107–112`.

Both screens now call `ownMetrics`, which can initiate discovery, up to 48 hourly object reads per box and an alerts sweep. Cache hits mitigate this, and the sweep is shared, but these screens previously had no such dependency.

**Failure scenario:** The first account-home request following an idle period waits up to an additional second. The detached sweep can continue using S3 for up to 15 seconds. The performance budget already records this cost for Overview and Running. Releases still has its previous six-call allowance for repeat views.

The account list additionally rebuilds the complete metrics host map once per app in `tallyCopies` (`appstate.go:53–59`).

**Fix:** Read a prepared, bounded summary on these screens, with an asynchronous refresh or an explicit unavailable state on a cache miss. Build the account's host index once. Add cold-cache call-count and delayed-store tests for both handlers.

**Fault family:** A summary screen must keep its latency and remote-read costs within its declared budget.

### 9. §3 — Pending-change controls do not match the POST permissions

**Evidence:** `internal/console/templates/pending.html:15–24,33–43`, `internal/console/pendinghandlers.go:733–749,817–840`, `internal/console/templates/app_releases.html:22`.

Both pending-change layouts always draw Confirm and Reject. Reject accepts only the proposer or an owner. Confirm requires an available deployment bucket and signing key.

**Failure scenario:** An ordinary member following the new “Review it” link sees Reject on another member's proposal and receives a 404 when pressing it. On a read-only console, Confirm is still offered and returns 503.

This mismatch predates the branch, but the new navigation now relies on that card as the destination for approval work.

**Fix:** Gate Reject on ownership or proposer identity. Gate Confirm on the same deployment availability as its handler. Keep the existing CSRF fields and server checks. Cover owner, proposer, unrelated member and read-only views.

**Fault family:** Action visibility must follow the authority of the receiving door.

### 10. §3 — The promotion menu offers moves the release ladder refuses

**Evidence:** `internal/console/releasesnow.go:35–40,253–260`, `internal/console/templates/app_releases.html:192–196`, `internal/release/ladder.go:69–101`, `internal/release/pipeline.go:293–302,327–355`, `internal/console/server_test.go:768–787`.

The new menu filters by role and channels already occupied. It does not apply the release-order rules.

**Failure scenario:** A fresh legacy build offers an owner “Make live” even though it must first enter edge. A version on edge can likewise offer stable, skipping beta. An existing channel outside an app-defined pipeline can appear as an ordinary destination despite requiring a hotfix.

The updated test explicitly requires all three legacy destinations for a fresh build.

**Fix:** Derive the highest observed rung or pipeline stage from the current channel views and filter actions using `PromotionAllowed` or `PipelinePromotionAllowed`. Preserve any existing unconditional canary handling. Update the test to check legal destinations at each stage.

**Fault family:** An ordinary promotion control must represent a move the ordinary promotion door can perform.

### 11. §§1, 3 — Releases can announce “Live now” during a hold or failed observation

**Evidence:** `internal/console/releasesview.go:30–35,46–51`, `internal/console/templates/app_releases.html:50–60,81–112`, `internal/console/releasesnow.go:60–71,135–140`, `internal/console/appstate.go:324–334`.

The green “Live now” lamp derives solely from channel membership. It ignores the hold, actual copy adoption and missing readings. Additionally, `nowRows` replaces the time string containing the remaining hold whenever `PromotedBy` is available. The Channels fold is absent for one-channel pipelines.

**Failure scenario:** A promotion selects v2 with a future bake deadline while every instance continues serving v1. The Versions panel shows a green “Live now” beside v2, and the prominent actor line loses the hold estimate. A failed live-pointer read can also fall through to “Live is up to date” when the copies have a known version.

**Fix:** Keep channel membership, hold status and observed adoption distinct in the view model. Retain the hold alongside the actor. Require affirmative adoption evidence before using a green live assertion, and suppress the up-to-date heading when its prerequisite reads failed.

**Fault family:** A selected or held version must remain distinguishable from a version available to users.

### 12. §§1, 5 — Sidecars become clickable public addresses

**Evidence:** `internal/console/appstate.go:79–83,418–435`, `internal/console/templates/app_overview.html:37–41`, `internal/console/server.go:4604–4606,6662–6671`, `internal/console/ladder.go:337–357`, `internal/provision/sidecar.go:28–32,92–96`.

The tally deliberately excludes workers when an app has ordinary routes. `liveCopies` includes them again, and the template creates an HTTPS link for every row. The heading's Open action also takes its destination from an apex selection that does not exclude sidecars.

**Failure scenario:** A worker-only app gets an Open button targeting its synthetic `.sidecar.internal` key. A mixed app can display a worker among its five live addresses, displacing a real web address. Sidecar names are explicitly reserved and never resolvable.

**Fix:** Use the same routability predicate for address selection and the live-copy list. Show workers as worker status rows without external links and omit Open when no routable address exists.

**Fault family:** A process identity is not evidence that a public web address exists.

## P3

### 13. §6 — Several app pages still emit two `h1` elements

**Evidence:** `internal/console/templates/appnav.html:7,11–13`, `internal/console/mobilenav.go:188–205`, `internal/console/templates/console_chrome.html:1105,1170–1171`.

Settings and tabs without a replacement heading emit separate desktop and mobile `h1` elements. The CSS normally hides one, but the document itself contains both.

**Failure scenario:** A reader using an unstyled document or a heading extractor encounters duplicate top-level headings.

**Fix:** Render one `h1` with responsive text spans and test the heading count across the app tabs.

**Fault family:** Each page has one semantic top-level heading.

### 14. §6 — The canary form's controls lack accessible labels

**Evidence:** `internal/console/templates/app_releases.html:161–170`.

The name input relies on a placeholder and the version selector has no label.

**Failure scenario:** A screen-reader user opening Test versions can encounter an unnamed selector and an input whose example is the only description of its purpose.

**Fix:** Add associated labels, visually hidden where appropriate.

**Fault family:** Every form control has a persistent accessible name.

### 15. §5 — Some removed display components left unused CSS and copy

**Evidence:** `internal/console/templates/console_chrome.html:750–754`, `internal/console/statuscopy.go:11–35`, `internal/console/appstatewords.go:187–190`.

The old version-list styles and summary-strip comment remain. Several status strings and the reporting-text helper have lost their production consumers. The new copy initializer also creates an unused `list.need.many` entry.

**Failure scenario:** Future copy and stylesheet maintenance can change definitions that no longer affect a rendered page.

**Fix:** Remove the unused selectors and definitions, retaining the observed-version label still used by `apps.html`.

**Fault family:** Shared styles and copy should correspond to live rendering paths.

## Other checks

- **Demo claim CSP.** The four theme/footer combinations are generated from the rendered style bytes, and the header and rendering paths use matching inputs (`demo_claim_page.go:29–57,93–115`). I found no mismatch by inspection. The tests cover the neutral footer variants and themed normal/refusal pages. Add the themed-with-footer combination to complete the matrix.
- **Email-link CSP.** There is a genuine reduction in defence in depth. `demo_claim_auth.go:475–483` removes the default resource restriction, and `templates/door.html:26–27` brings in the shared inline scripts. The token and nonce remain template-escaped, the form destination is fixed, framing and base changes are restricted, and the referrer policy excludes the token-bearing path. I found no direct disclosure through the current markup. Retaining a restrictive policy with explicit allowances for the required assets and scripts would preserve the previous protection.
- **Concurrency.** The result channel is buffered and the worker recovers its own panic. I found no direct race between reading the routes and decorating the release channels. The deadline and discarded-result problems are covered above.
- **Forms and navigation.** The new promote and rollback forms retain their CSRF fields and existing confirmation paths. Keep and star remain member actions, and Extend remains owner-only. The row-covering link leaves the subordinate controls independently reachable. The promotion menus work through native `details` elements without JavaScript.
- **Live refresh.** The analytics card retains its `data-live` container and the live handler renders the matching fragment (`templates/app_overview.html:65–68`, `analyticslive.go:197–215`). I found no orphaned refresh target.
- **Test coverage.** The deleted deployment-target and mixed-observation tests covered a distinction the replacement tests no longer adequately enforce. In particular, `appstate_test.go:98,120–131` accepts a static pointer as an observed version and checks replica counts without checking replica versions. The fixes above should restore those invariants in the new presentation.

No files were edited. No full test suite was run.

**NOT READY**