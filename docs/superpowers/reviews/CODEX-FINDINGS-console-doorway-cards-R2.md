## Round 1 findings

1. **Resolved.** The three exact asset tags are allowed once in `door.html`, with negative cases (`internal/console/icons_test.go:144–180,208–212`).
2. **Resolved.** The branding test follows the replacement header and retains the configured name assertions (`internal/console/server_test.go:2995–3008`).
3. **Resolved.** The deployment name and its approved warning stand alone (`internal/console/templates/cli_approve.html:4–8`).
4. **Resolved.** The header allows the name to wrap and prevents the mark from shrinking (`internal/console/templates/door.html:37–43`).
5. **Resolved.** Both fallback inputs have associated labels, including after an error (`internal/console/templates/cli_approve.html:60–62`, `session_approve.html:32–34`).
6. **Resolved.** Home precedes Settings in both markup and visual order (`internal/console/templates/session_decided.html:8–11`, `door.html:95`).
7. **Resolved.** The static-resource test covers both new types, their bytes and cache headers (`internal/console/assets_test.go:192–224`).

## P1

None.

## P2

### 1. Branded pages send sign-in tokens and approval codes with static requests

**Evidence:** `internal/console/templates/door.html:15–21` introduces automatic same-origin resource requests. `internal/console/securityheaders.go:9` sets `strict-origin-when-cross-origin`, which preserves the full referring URL for same-origin requests. `internal/console/emailsignin.go:359–362,384–389` renders the confirmation page with `t` still in the URL. The approval handlers likewise read `code` from the URL (`authcli.go:1163–1172`, `sessionapprove.go:242–251`).

**Failure:** Opening a confirmation link with an empty browser cache sends its still-live token in the `Referer` header of static requests. A proxy recording those headers can retain the token alongside an unrelated asset request. The previous inline-only page generated no such requests.

**Fix:** Set `Referrer-Policy: strict-origin` on the affected doorway responses before rendering. Add a regression test covering confirmation and approval responses, preserving the existing origin checks on form submission.

**Invariant:** Rendering a sign-in or approval page must not propagate its credentials into unrelated resource requests.

### 2. The off-origin guard misses the new font-loading declaration

**Evidence:** `internal/console/templates/door.html:110–113` loads the font through a quoted CSS `url()`. `internal/console/icons_test.go:185–198` checks only `url(http` and `url(//`. The new allowance and negative cases at lines 144–180 cover HTML tags. `internal/console/door_test.go:89–93` checks URL presence anywhere in the document, which the preload already satisfies.

**Failure:** Replacing the font-face source with a quoted external URL while retaining the preload passes both checks. I verified this against the guard's source matching rules.

**Fix:** Allow the exact embedded font declaration once, then reject other CSS URL references in `door.html`. Add negative cases for quoted absolute and protocol-relative font sources. Check the rendered font-face declaration independently of the preload.

**Invariant:** Every automatically fetched console resource, including the CSS font source, must be demonstrably same-origin.

### 3. Long account names can conceal the identity of the link target

**Evidence:** `internal/console/templates/door.html:44–48,68–70,97–101` constrains the picker to the card width. `internal/console/templates/cli_approve.html:19–24` uses a native single-line select. `internal/console/links_copy.go:130–132` places the distinguishing account ID after the name. `internal/domains/slugname.go:5–9` permits 63-character names and explicitly permits duplicates.

**Failure:** At 320 px, the picker has approximately 246 px before its own padding and arrow. Two accounts with the same long name can display identically because their distinguishing IDs fall beyond the visible portion. The approver cannot reliably verify the selected destination before granting publishing authority.

**Fix:** Keep the account ID visible at the start of each option, or use wrapping, labelled radio choices that preserve the existing `account` field and values. Verify with two identical 63-character names and different IDs.

**Invariant:** A person granting authority must be able to distinguish the account receiving it.

## P3

### 4. The code field's intended font size loses the CSS cascade

**Evidence:** `internal/console/templates/door.html:68–73`. The general field selector has specificity `(0,2,2)`. The later `.door-card form .door-code` selector has specificity `(0,2,1)`.

**Failure:** Code inputs receive `1rem` instead of the declared `1.35rem`, reducing the intended emphasis.

**Fix:** Use `.door-card form input.door-code` or lower the general selector's specificity with `:where()`.

**Invariant:** The dedicated code-field styling should take effect consistently.

---

**Verification:** Reviewed `d5d4a9987..c1247448b` against the brief and its authorities. Form actions, methods, hidden fields, decision conditions and approval warnings are preserved. I found no further regression in message callers, demo claim CSP, theme validation or asset serving. Changed Go files pass `gofmt`. The read-only sandbox prevented focused Go tests from creating their work directory, and escalation requests failed. Browser layouts remain unverified.

**READY AFTER FIXES**