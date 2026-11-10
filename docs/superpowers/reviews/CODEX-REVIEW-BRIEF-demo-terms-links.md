# Review brief: demo terms links, round 1 of 3

Repo carlos/platform, branch demo-terms-links. Base origin/main 6c2c167afa9db90137bc405408523b50137f1596 (amadan.net remote). Under review: the final local diff and new source/test files in this worktree. No earlier review rounds. Read AGENTS.md and /home/paulca/.cache/demo-terms-apply/ASTRA-BRIEF.md. No push, merge, release, deploy, live console, external messages or other checkout. Do not write files; report via stdout. Do not spawn any agents. Do not run full suites. This is the local independent review before the coordinator pushes; #280 posting is deferred by the local-only scope.

Authorities: the user's ASTRA-BRIEF; merged docs/superpowers/specs/2026-11-02-agent-start-demo-design.md, relevant banner/claim sections of docs/superpowers/plans/2026-11-04-agent-start-demo-2-edge-protections.md and 2026-11-04-agent-start-demo-3-claim.md. Existing implementation is the baseline.

## Fixed

- Approved strings Demo terms, Report abuse: {abuse address}, all nine alerts are verbatim. Alert switches/thresholds/recipients unchanged.
- Optional configuration; unset/invalid means no new items and unchanged rendered HTML.
- No real deployment values or infrastructure changes. Core remains deployment-neutral.
- Independent footer items, only claim template and its existing shared states. No new auth/claim authority.

## Check

1. Validate and trace edge CARLOS_DEMO_TERMS_URL from startup through proxy and HTML escaping; absolute HTTPS, no userinfo, invalid ignored and one startup log without revealing raw values. Narrow layout and CSP remain safe.
2. Console CARLOS_DEMO_TERMS_URL / CARLOS_DEMO_ABUSE_ADDRESS configuration, independent omission, email validation and mailto escaping, no URL/HTML injection, exact approved copy, CSP hash matches conditional styles; old page bytes when no footer. Trace kept/status/error paths sharing the existing template; don't widen to other templates.
3. Nine alert strings unchanged, test pins all nine, approved date comment only.
4. TDD/baseline fixtures and test coverage meaningful, no accidental unrelated edits.
5. Census: read docs/superpowers/notes/census-proposal-demo-terms-links.md and claims, overlay, chain. Give explicit approval/rejection per changed unit (banner.css external, transformDemoHTMLResponse, Edge.demoProxy) and both envelopes (internal/edge and internal/edge/demo_assets), with file:line evidence. Read every changed production function within these envelopes and its calls, including newEdge, demoTermsURLFromEnv, validDemoTermsURL and injection helpers. Reject if root can newly open/run/query/follow tenant/app/agent-named state, any safety check is weakened, disposition changes improperly or evidence is insufficient.

## Severity and budget

P1: unsafe, fails compilation/tests or does not work; blocks merge. State scenario and file:line evidence. P2: wrong/missing; fixed without reopening review (census/security changes still checked within same round). P3: clarity/polish, follow-up only. Stop at first round without P1. Max 3 rounds; no fourth without Paul. Name invariant/trust-boundary fault family for each finding. No third fix after two rounds in same fault family.

## Output

Rank findings P1/P2/P3 with evidence and concrete fix. Explicit census unit/envelope verdicts. End exactly with READY (no P1/P2), READY AFTER FIXES (P2 only), or NOT READY (P1). Do not edit files or spawn reviewers/subagents. Do not run full test suites.
