## Findings

### P1

None found.

### P2

**1. The trusted stylesheet is mutable.** `internal/gate/card.go:8–14,34–36`

- **Problem:** `CardCSS` is an exported variable of type `template.CSS`. The three SVG marks are constants, but the stylesheet fails the brief’s compile-time constant requirement.
- **Failure scenario:** A future assignment from another package could replace the trusted CSS at runtime. The login and sign-in templates would use the replacement, while the pages rendered at initialisation would retain the original. No such assignment exists today.
- **Fix:** Keep the embedded string private and expose a `CardCSS()` accessor returning `template.CSS(cardCSS)`. If literal compile-time constancy is required, generate a typed string constant from the stylesheet.
- **Invariant:** Only fixed, repository-owned content may bypass contextual escaping.

**2. The shared-card regression test omits the password page.** `internal/edge/cardpages_test.go:14–40,57–69`

- **Problem:** `cardPages()` claims to cover every shared card but never renders `login.html`. The existing password test at `internal/gate/gate_test.go:84–119` checks the response and form without checking the shared stylesheet or mark.
- **Failure scenario:** Removing `{{cardCSS}}` or `{{mark}}` from `internal/gate/login.html:8–12` would leave both tests passing. The preview would also omit the only page with a password field.
- **Fix:** Render a password challenge through `gate.New().Admit` and include it in `cardPages()`. Include an error variant to exercise the alert styling.
- **Invariant:** Every page covered by the shared-card change must be represented in its regression test and preview.

### P3

None.

## Verification

The login form, sign-in conditions and pending retry script are byte-for-byte unchanged. Status handling, explicit response headers, HEAD handling and contextual escaping remain intact. The shared template’s direct initialisation dependencies are sound. No additional asset request or conflicting inline-style policy was found.

Calculated light/dark contrast ratios are 6.48/7.47 for muted text, 5.96/7.08 for error text and 3.45/3.84 for field borders. Focus outlines, narrow-screen padding, host wrapping and the no-script fallback are present.

I independently reproduced all three external-file digests, both envelope hashes and the census seal transition. The focused Go tests could not run because the sandbox blocked Go’s temporary build directory and the escalation request failed. Browser rendering at 320 px remains unverified.

## Census verdicts

Reviewed `d5d4a9987..fcd0d05fa916f886767816525f324301244596b1` against amadan’s `origin/main`.

| Unit or envelope | Verdict | Evidence |
|---|---|---|
| `internal/gate/login.html:external` | **Approve** | `login.html:8–21`, `page.go:10–13,29–40`. Existing embedded template and escaped fields retain their disposition. No new read. |
| `internal/gate/signin.html:external` | **Approve** | `signin.html:10–34`, `signin_page.go:16–19,41–56,79–85`. Link conditions and contextual escaping remain intact. No new read. |
| `internal/gate/card.css:external` | **Approve** | `card.css:1–55`, `card.go:8–14`. Static embedded stylesheet with no external resource reference. The new frozen `accepted-legacy` disposition is appropriate. |
| `internal/edge` envelope | **Approve** | `devboxfront.go:133–151`, `linkoffline.go:33–56`, `pending.go:88–160,255–270`, `plandisabled.go:28–60,80–102`. Rendering changes introduce no runtime authority or weaker refusal. |
| `internal/gate` envelope | **Approve** | `card.go:8–37`, `page.go:10–40`, `signin_page.go:16–85`. Repository-owned markup and embedded CSS introduce no tenant-controlled root input. No admission check changes. |

**READY AFTER FIXES**