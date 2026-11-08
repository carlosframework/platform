Ruling: build on design-agent-login-link (spec + plan + code one branch, squash at merge) — one page for Paul — cost if wrong: none, squash collapses it.
Ruling: implementers Sonnet (T1, T3, T4) / Opus (T2, security gate + template); task reviews Opus for T1/T2 (security gate), Sonnet for T3/T4; final review Astra (cross-family, also census) — cost if wrong: extra review spend only.
Task 1: minor (deferred): test doesn't pin budget-before-step-up ordering (use postForm for approve past budget)
Task 1: minor (deferred): test doesn't compare past-budget 429 body for wrong vs valid code
Task 1: minor (deferred): spec-accepted trade-off: spent IP budget on shared NAT can block Deny/Approve for a window
Task 1: minor (deferred): unused receiver on cliBudgetOpen/cliBudgetSpend (signature mandated)
Ruling: Task 2 banner uses new key cli.signin_prompt; home.cli_prompt is pinned to approved copy by a test, retire it in Task 5 after copy review — cost if wrong: one dead copy key until T5
Ruling: location line renders the country NAME (countryName, analyticsdisplay.go) with the subdivision code in brackets, e.g. "United Kingdom (GB-ENG)", instead of "GB-ENG, GB" — spec says "country and subdivision as handleAPIGeo gives them"; names serve the person checking "is that where I am" — cost if wrong: one formatting change at copy review
Task 2: minor (deferred): GeoLite2 attribution is a long sentence on the From line; consider own small line; add rel="noreferrer" on the attribution link
Task 2: minor (deferred): lede states the self-reported label as fact; raise at copy review
Task 2: minor (deferred): 429 text duplicated at GET and POST; share a helper/copy key so bodies can't drift
Task 2: minor (deferred): no GET test for an expired code
Task 2: minor (deferred): legacy em dashes in cli_approve.html text + old "No login is waiting" error; Task 5 copy review
Ruling: cli.settings_link ('agents and terminals') belongs on the APPROVAL page's revoke sentence (spec §5 'Settings: command-line access becomes agents and terminals'), not the decided page; decided page keeps only Open your apps — cost if wrong: one link placement
Task 3: minor (deferred): new test splits TestCLILoginDeny from its comment; move it
Task 3: minor (deferred): no test for denied page or hostile-label escaping
Task 3: minor (deferred): approved page dropped 30-day expiry / Keymail note / revoke link (copy review to confirm); Days unused there
Task 3: minor (deferred): label read on deny is unused work
Task 4: minor (deferred): approved-then-store-failure keeps file (retry gets unknown, clears later); confusing error
Task 4: minor (deferred): package-level loginWaitCap would race if --wait tests go parallel; loginDeadline maybe dead on --wait path; first sleep can overshoot expiry by one interval
Ruling: decline Luna's emptyOrDash row ("—" → "Not available"): emptyOrDash is a shared template helper used across many console pages, out of this branch's scope — cost if wrong: one dash left on the approval page's empty fields
