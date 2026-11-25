Ruling: execution order T1, T2, T4 first, then T0's copy (needs Paul) gates T3, T5, T6 — T1/T2/T4 carry no user-facing copy — costs nothing if wrong, order only.
Ruling: T3 adds TestOpLegalLaterDPAEffectiveFloor (a later dpa with effective_at < published+35d is refused) — spec §3.1 mandates it — one extra test.
Ruling: country validation uses internal/console/countrynames.go countryNames keys — it is the console's ISO list; billingstripe's regex accepts any two letters — wrong if Paul wants a different list, trivial to change.
Task 0: deck copy-review/dpa-acceptance (94 strings) in review; mockups in ~/.cache/tmp/dpa-mock. Ruling: operator page has no mockup (operator area uses the rastrillo shell, not the console kit) — its strings are list-only — operator-only UI, low cost if layout needs a pass later.
Task 0: copy approved by Paul 2026-11-25, 94 rows unedited; deck docs/superpowers/plans/2026-11-25-dpa-acceptance-copy.md + approved_dpa_copy_test.go written, commit after T1. Ruling: no console guide page exists in docs/site; T7 creates docs/site/data-processing.md and adds it to nav.json — the deck's where for DPA-C94 says so — cheap to move. Ruling: parameterised rows are checked by named tests (TestDPAPaneCopy T5, TestDPAAcceptEmailCopy T5, TestDPARecordCopy T6, TestOpLegalCopy T3); those tasks must add them.
Task 1: implementer DONE_WITH_CONCERNS 163f5739 (concerns: full console suite too slow locally — observation, CI gate; store_gate.go NonApp classification needed by SQL census — accepted). Ruling: briefs carry the targeted-test rule (memory local-tests-ci-full) — full package locally is 30+ min. Task 1 review dispatched (sonnet).
Task 1 review: dispatched (sonnet, a22dc8d1). Task 2: dispatched (sonnet, a4f37797), BASE 69899870. Ruling: T1 review runs alongside T2's implementer — reviewer is read-only and T2 touches other files — if T1 needs fixes they land after T2 commits.
Task 1: minor (deferred): isUniqueViolation matches error strings (legal_store.go:131); check for a shared helper.
Task 1: minor (deferred): tests ignore PublishLegalDocument/SetLetterhead errors.
Task 1: minor (deferred): no test that AcceptDPA refuses a missing document/letterhead (FK pragma unchecked).
Ruling: Task 2 minor 1 (unbalanced elements) joins the fix — rendering must match what was checked, and the fix already walks every token — one extra check.
Ruling: Task 2 minor 3 (bidi/format chars in shortToken) joins the fix — one line.
Task 2: minor (deferred): error categories blurred (context.Canceled reads "connect failed"; unreachable "invalid url").
Ruling: dpaPending returns only versions strictly newer than dpaInForce's result — spec §3.2 says "a newer version is pending"; my earlier ruling's wording was imprecise — costs one test.
Task 4: minor (deferred): nested best.ID == accepted check in dpaInForce reads awkwardly.
Task 2: fix round 1 implementer DONE 6c88b72c; scoped re-review dispatched (opus). Task 2: minor (deferred): href with a Unicode format character is still accepted (display trickery only). Task 4: fix round 1 dispatched (resume a1fffac0), FIX_BASE 6c88b72c.
Task 2: minor (deferred): the ‮ href test case passes for the wrong reason (trailing </a).
Task 2: minor (deferred): agreementHref comment says Cf chars are stripped (they're percent-encoded); cosmetic.
Ruling: fetch error's {which} is the failing address — operator-only page, operator typed it — none.
Ruling: "Published data processing agreement version 1." lower-cases the kind mid-sentence — reads naturally — none.
Ruling: "text that isn't UTF-8" as a {what} fill and the extra SVG refusals — diagnostic fragments, not deck rows; tightening — none.
Task 3: minor (deferred): a letterhead logo can't be removed once set (saving without a file keeps it).
Ruling: operator POSTs run operatorOnly before body parsing and CSRF, as alertOperatorForm does (alertpages.go:474-486) — the house order "session → CSRF → owner" protects non-members from account disclosure and pending actions; for /fleet the plain 404 must come first, and nothing parks before CSRF either way — costs a reorder.
Ruling: Task 3 minor 1 (dpa page url must be https://) and minor 2 (CSRF test without step-up asserts nothing parked) join the fix — cheap and on the security boundary.
Task 3: minor (deferred): no cap on stashed form size (stepup.go:190); note in the stash comment.
Ruling: replace the url( denylist with an allowlist of CSS/SVG functions in attribute values (translate rotate scale matrix skewX skewY rgb rgba hsl hsla, and url(#local)) — a denylist of image functions keeps losing to new ones — may refuse an unusual but legitimate logo, which the operator can simplify.
Task 3: minor (deferred): url("'#a") passes svgFuncsOK (oplegal.go:721 TrimLeft eats mixed quotes) — same-origin fixed path only; fix: drop at most one quote then require '#'.
Task 5: minor (deferred): raw bidi characters in rune literals at dpapane.go:259 (Trojan Source scanners will flag) — use \u escapes. Recommend fixing before merge.
Task 5: minor (deferred): ErrDPAAlreadyInForce branch from AcceptDPA untested (race path).
Task 5: minor (deferred): record link dead until Task 6 (do not release between them).
Task 5: minor (deferred): rate-limit message lowercase and not from the deck (copies oplegal.go wording).
Task 5: minor (deferred): U+2028/U+2029 kept in single-line fields.
Task 6: minor (deferred): no-print class now also on console_header, so printing any console page hides the header (fits the ruling; wider than this page).
Task 6: minor (deferred): dpaShortDigest's short-input guard untested.
