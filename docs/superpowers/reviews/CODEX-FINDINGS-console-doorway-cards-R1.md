## P1

### 1. The new assets fail the existing template guard

**Evidence:** `internal/console/templates/door.html:15–16,21` introduces two `<link>` tags and an image `src`. `internal/console/icons_test.go:69–80,143–174` rejects both spellings in every template except three explicitly allowed files. `door.html` has no exception.

**Failure:** `TestConsoleTemplatesFetchNothingOffOrigin` will fail even though all three assets are same-origin. The test scans template source regardless of the configured theme.

**Fix:** Allow the three exact asset-backed tags specifically in `door.html`. Add negative cases covering external URLs, unexpected assets and additional URL-bearing attributes. Keep the existing restrictions on other templates.

**Invariant:** Every automatically fetched console resource must be demonstrably same-origin, and the test enforcing that rule must pass.

### 2. The branding test still requires the removed front-page eyebrow

**Evidence:** `internal/console/server_test.go:2995–3002` requires `🤖 Carloku`. The replacement front page in `internal/console/templates/home.html:1–13` removes that eyebrow. The new header at `internal/console/templates/door.html:21` renders the configured name without the emoji.

**Failure:** `TestConsoleNameBrandsThePages` will fail on its first expected string.

**Fix:** Remove the obsolete emoji expectation. Retain the configured header, title and account welcome assertions. Check the themed mark separately with the theme enabled.

**Invariant:** Branding tests must enforce the configured deployment name while allowing the approved removal of the old introduction.

## P2

### 3. Link approval identifies a deployment as an agent or terminal

**Evidence:** `internal/console/templates/cli_approve.html:4–9` labels `.Request.LinkName` as “Agent or terminal”. `internal/console/authstore.go:92–96` defines it as the requesting deployment’s self-reported name. The approved warning at `internal/console/links_copy.go:12–18` consistently describes a deployment.

**Failure:** Someone approving a deployment link sees contradictory descriptions of who is asking and what they are authorising.

**Fix:** Label this row “Deployment” in the link branch. Keep “Agent or terminal” in the ordinary login branch.

**Invariant:** An approval must accurately identify the requesting party and the authority being granted.

### 4. A long deployment name can overflow the narrow header

**Evidence:** `internal/console/server.go:1889–1893` accepts an arbitrary configured console name. `internal/console/templates/door.html:35–42` places it in an inline-flex link beside the profile control. The wrapping rule at lines 44–47 applies only inside the card.

**Failure:** At 320 px, an unbroken deployment name wider than the available header space can run into the profile control or extend beyond the viewport.

**Fix:** Constrain the brand link to its grid cell, allow the name to wrap anywhere, and keep the mark from shrinking. Verify with a long unbroken name and the profile menu open.

**Invariant:** Deployment configuration must not make navigation inaccessible or introduce horizontal scrolling.

### 5. The fallback code fields lack accessible labels

**Evidence:** `internal/console/templates/cli_approve.html:61–65` and `internal/console/templates/session_approve.html:32–35` provide a placeholder and surrounding prose without an associated label. The session page suppresses even the introductory instruction when `.Error` is present.

**Failure:** Someone navigating directly between form controls can encounter a field identified only by the example `XXXX-XXXX`, including after an unsuccessful attempt.

**Fix:** Give both inputs an `id` and an associated label. Reuse the existing instruction where appropriate or use the styleguide’s `.visually-hidden` label. Keep the label present in error states.

**Invariant:** Every input must have a meaningful accessible name independent of its placeholder.

## P3

### 6. The result card reverses the visible action order without changing keyboard order

**Evidence:** `internal/console/templates/session_decided.html:8–11` puts Settings before Home in the DOM. `internal/console/templates/door.html:93` uses `column-reverse`.

**Failure:** Keyboard focus reaches the lower button first and then moves upwards, contrary to the displayed order.

**Fix:** Put the primary action first in the markup and use `flex-direction: column`.

**Invariant:** Visual order and keyboard navigation should agree.

### 7. The new asset types lack serving tests

**Evidence:** `internal/console/door_test.go:87–91` checks URL presence. `internal/console/assets_test.go:192–223` exercises MIME types and immutable caching for CSS, JavaScript and a licence file, leaving the new types in `internal/console/assets.go:62–65` uncovered.

**Failure:** A future MIME-type regression could prevent the font from loading while the doorway tests remain green.

**Fix:** Add the SVG and WOFF2 assets to the existing static-resource test table.

**Invariant:** Embedded theme resources must be served with the expected content type, bytes and cache policy.

---

**Verification:** Reviewed `d5d4a9987..2e4501082` against the brief and its authorities. The form actions, methods, hidden fields and approval conditions are preserved. I found no additional regression in the message callers, demo claim CSP or theme validation. The two P1 failures follow directly from the existing assertions. The read-only sandbox blocked Go’s temporary build directory, and escalation requests failed, so I could not execute the focused tests or verify rendered browser layouts.

**NOT READY**