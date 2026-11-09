# Security mitigation implementation review

Repo carlos/platform, branch `security-review-mitigations`. Base: fd6d39ec471637ddb460ea7b05bb971d95c476a5 (amadan main at branch creation). Review the committed branch diff against that base and the exact tip supplied by the author.

Original system audit: GLM 5.3 and Mistral Large 4, round 1, no P1; no broad audit reopened. This is the first implementation/security check for the P2 fixes, inside the stopping-rule budget. No earlier implementation findings. Maximum three rounds total; stop at the first no-P1 round, apply P2 without reopening broad review, carry P3 as follow-up. The same fault family in two rounds stops fixes and requires Paul's choice.

Fixed user ruling: legacy flat tenants are Paul's trusted apps. Do not demand migration or UID redesign for those tenants. New-tenant layout policy and gVisor rollout are investigated separately; this diff does not claim to enforce that policy or deploy production changes. Static-site security headers are an unsupported product capability, tracked in discussion #771; no carloku-specific edge workaround.

Review:
- go.mod/go.sum update compress to v1.20.2 and x/net to v0.62.0, including only required transitive minimums. Check compatibility with platform/root paths.
- Malformed zstd regression tests traverse archive Extract/Verify and rootfsimage OpenLayout. The malformed frame must actually reach the decoder: tests were watched panic on v1.18.0 and pass on v1.20.2. Inspect the framing, cleanup assertions and input validation.
- Console headers before redirect/admission: CSP frame-ancestors none, object-src none, base-uri self; XFO DENY; nosniff; strict-origin-when-cross-origin; host-only HSTS max-age 86400 only for an HTTPS configured origin. No default/script-src restriction, no includeSubDomains/preload, no tenant-edge policy, no version-header removal. Check legitimate console flows and response variants, including TLS termination and plain HTTP development. Security headers must not reorder authentication, CSRF, owner or freshness gates.
- Scope: production edits are console-only plus dependency versions; root consumer tests added. Check root-read census output supplied by author; every newly changed root/security/storage behavior needs this independent approval.

P1: unsafe/broken, with failure scenario and verified file:line. P2: wrong/missing, fix without restarting review. P3: polish, follow-up only. Name invariant/trust boundary (fault family) per finding. Do not inflate severity to keep review open.

Return ranked findings with concrete fix and checked evidence, then exactly READY (no P1/P2), READY AFTER FIXES (no P1), or NOT READY (P1). This is code review, not deployment approval. Do not edit, spawn agents, access production, or run full tests. At most 35 read/search operations.

## Final implementation and census check (round 3 of 3 total)

History is not reset: round 1 was the coordinated GLM/Mistral system audit (no P1); round 2 comprised the bounded Opus implementation check of dependencies/console headers (READY, four P3s) and the targeted layout-policy check (P1: new binary residents start flat despite nested intent; P2: readiness implicitly downgrades new mints). This is the first layout fix. Check the new root/security behavior and complete census, without reopening the original broad audit or the already approved dependency/header scope. No fourth round without Paul. If the new layout fix produces another P1 in the same isolation fault family, stop further fixes and give the three choices in AGENTS.md.

Additional changes: replica assignments projected Stateless are minted nested on nested deployments; floor-capable activator-armed nested-default boxes mint nested while readiness is pending and the existing wake gate still refuses; a never-served stateless binary resident at flat/foreign paths refuses launch unless flat was explicitly chosen. Existing served/good-version residents, hibernating rows, explicit flat choices and external routes retain their prior behavior. No gVisor rollout change. The new refusal reuses ErrFenced without new user copy.

Inspect all production call paths (Start, generation/staged start, resident migration), source of ServingVersion/GoodVersion exemptions, and timing/source of FlatLayoutChosen. Validate that ordinary member-created copies cannot use an unguarded route or a premature served marker, and that explicit flat and trusted legacy remain operable. Review the full named census proposal in docs/superpowers/notes/census-proposal-security-review-mitigations.md, overlay and chain; give an explicit verdict for every changed/new unit and all four envelopes, including the helpers covered by envelopes.

P3 follow-up list from round 2 (not reopened): PDF interim-response filtering can lose default headers; add route-specific header-precedence coverage; strengthen decoder-error/spool-cleanup assertions; expand ServeHTTP's doc comment. The malformed decoder tests were watched fail on old compress and pass on the update. Parent validation of the full changed set uses short disk TMPDIR to avoid fixture socket-length limits. A pre-existing rootfs-worker temp cleanup race is tracked separately; do not misreport a failed run as green.

## Authorized fourth review: central guard and final census

Paul explicitly selected “Central guard + one fourth review (Recommended)” after the R3 failure and budget stop were explained. This authorizes exactly one fourth Opus review, not a fifth or a new broad audit. R3 is NOT READY: the two wrapper checks missed Service.doWake -> doStatelessWake -> startPinnedAt -> SplitBackend.StartStaged -> ExecBackend.StartStaged -> spawnChildFrom. Its individual census approvals did not clear that P1. Blocker and approval are recorded in discussion #773; R3 census verdict is recorded on #280.

The fix now calls the same predicate only in spawnChildFrom, after pathsFor and before placement/live-link/token/env/control preparation or exec. Start/startGenFrom duplicate checks are removed. No predicate, legacy exemption, gVisor gate or ErrFenced copy change. New regression uses real release.Pass to seed stateless on a flat row and the Service resident tick, through SplitBackend into real ExecBackend.StartStaged; it checks the captured ErrFenced, no process/entry and no launch artifacts. It was watched fail before the move and pass after. Direct staged flat/foreign, served/good-version and explicit-flat cases are also covered. An existing argument-projection test now explicitly chooses flat instead of relying on an unset callback.

Merged main is b1bf1e02ba6c3071456a53912b491ab86b9a819d; final diff supplied by author is against that merged base. Root census has been regenerated over it. Name-class census fingerprint for RouteFor is updated: only local path layout changes, exact names/owners remain unchanged; no new name class.

CI of the previous tip also exposed independent test-fixture state carry-over. haBackendEmptyIndex now resets the pending obligation set for its fresh fake storage endpoint (RestartObligationsForTest), preserving ProcessStateForTest cleanup. A red/green regression and existing same-store restart/owed-marker tests pass. This is test-only, not a lease runtime change. Review that it does not mask same-store persistence semantics. Full new-tip CI remains mandatory.

Check the actual shared sink and all callers, unchanged source/trust of served-marker exemptions and explicit flat choice, and all named census units/envelopes at the supplied exact tip. The census question remains separate from isolation correctness. No fresh broad audit; existing P3s stay follow-ups. Return READY / READY AFTER FIXES / NOT READY with evidence. A further blocking finding stops work; no fifth review is authorized.

### Fourth-review disposition and requested P2 completion

Opus at 4fb2910820422cb1eec7c1669e520b7f19f8025b returned READY AFTER FIXES: R3 isolation P1 closed, every census unit/envelope approved, one availability P2. The author applied the exact requested return `launchRefused{ErrFenced}` at the pre-exec refusal, preserving predicate and user text. A real Service regression now proves StopUncertain is false; Linux external tests use the actual layout.Pass.Converge and real Service fence to verify migration when the required DB exists. Those tests failed with plain ErrFenced and passed with launchRefused. The named census is regenerated; read sources/dispositions are unchanged.

No optional-database/root-storage behavior was added. A no-DB regression confirms that case still refuses safely, and the comment no longer promises automatic migration. Supported no-DB/foreign recovery is explicitly tracked as #774, the reviewer-permitted known residual. No fifth review was opened. Final-tip CI remains the merge gate.
