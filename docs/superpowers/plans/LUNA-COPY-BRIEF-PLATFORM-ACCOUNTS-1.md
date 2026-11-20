You are the copy-review gate itself for a build. Do NOT run the copy-review skill or start any server. Read only; write nothing except your final answer.

Inputs (read them, in this worktree):
- docs/superpowers/plans/2026-11-19-platform-accounts-1-platform-layer.md: the section "## Copy table (pending copy review)" (every row is in scope) and Task 1's CLI mock-ups plus its "UX pass" note (the layouts the strings ship in).
- The shipped constants, to check the table matches the code: internal/console/platform_copy.go, platform_copy.go (repo root), accounts_plan_copy.go, internal/console/plancaps_copy.go, internal/console/domainbuy_copy.go, internal/console/billingpage_copy.go, and the platform sections of docs/site/cli.md.
- Context: docs/superpowers/specs/2026-11-19-platform-accounts-design.md (what a platform account and a customer account are).

Who reads this: a platform's developers and operators (e.g. a CMS that creates sites for its customers) using `carlos platform` and `carlos accounts platform`, platform-account owners receiving plan notices by email about their customers, and occasionally a customer who has claimed their account.

Scope: only text a person reads (CLI output and help, refusals that tell someone what to do, emails, docs). Exclude internal wrapped error fragments, log lines, JSON field names.

Rules: plain, calm, direct; say what happened and what to do next; no em dashes (use a full stop and a new sentence); no exclamation marks; curly quotes in prose copy; keep the repo's existing spelling; never name a real tenant (use neutral examples like shop, bakery, example.com); keep placeholders (%s, %d, {name}) exactly. Correct singular/plural where a count can be 1.

Known issues to resolve (give your fix):
1. delete.platform_has_customers renders "This account runs 1 customer accounts".
2. audit.revoke prints "1 credentials" for one credential.
3. The reused lapse email line says "unless you choose what stays", but platform staff cannot open the keep page for a customer account. Give platform-owner wording.
4. A deploy-role credential mint does not say which app the credential is for; the publish one names the customer. Make both clear.
5. audit.credential wording: publish names the customer "shop (bdf)", deploy names the app; check it reads consistently.
6. "--reason is required" / "--reason goes with --grant or --revoke": check tone.

Output: a Markdown table with columns ID | file/surface | approved text | changed? (yes/no) | note. One row per copy-table id. Then a section "Flags for Paul": only strings where a judgement is his (tone, product wording, anything you are unsure of), each with your recommendation. Then a section "Mismatches": any table row whose text differs from the shipped constant. No other prose.
