# Copy pass: console secrets (slice 2)

You are the copy-review gate itself for this set. Paul delegated copy review to you on 2026-10-25; your verdicts ARE the review. Do NOT run the copy-review skill or start any server. You are writing a review report into a scratch file.

## What to review
1. Every string field of `envPageCopy` in `internal/console/envcopy.go` (the app settings Environments section: intro, cards, edit and add rows, save bar, refusals, the "After you save" outcome). The approved mockup `docs/superpowers/specs/2026-11-08-console-secrets-mockup-v3.html` (from line ~1220) shows where they render and is the visual and tonal reference; its text was seen by Paul.
2. The new CLI notice consts in `appconfig_cli.go`: `restartCopySelf`, `restartCopyYoursSidecar`, `restartCopyAsleep`, `restartCopyStarting`, `restartCopyUnseen` (printed after `carlos env set` / `carlos secrets set`, each line prefixed `note:`; they sit beside the older, already-approved consts above them, which are NOT under review).
3. The three or four default refusal texts inside `internal/console/configseal.js` (the page overrides them through data-msg-* from envPageCopy; the defaults should read the same).

## House rules (Paul's)
- No em dashes (U+2014) and no en dashes (U+2013). Use a full stop and a new sentence; in CLI and error-fragment strings the continuation stays lower case.
- Plain words, short sentences, no jargon a person running a small app wouldn't know (no "bundle", "route", "envelope", "registry", "CAS" in page copy; "environment", "setting", "secret", "copy of your app"/host name are fine). CLI notices may say "carlos".
- The console's brand is written `{console}` (filled in at render: Carloku on the flagship). Never write "Carloku" or "CARLOS" literally in page copy; use `{console}` where the brand is needed.
- Every outcome line is an expectation, never a claim of something observed: "restarts with the new settings by itself", not "restarted".
- Never claim absence: no "unused", no "nothing uses this"; say "nothing on this box uses it" only where the code says so, and keep the line that copies on other boxes may not be listed.
- Keep placeholders (`{hosts}`, `{name}`, `{env}`, `{console}`, `%s` etc.) exactly, same count and order. Keep machine fragments (commands like `carlos restart --host`, var names) as they are.
- Secrets: say they are sealed in the browser and can be replaced, never read back.
- No exclamation marks, no "please" in refusals, no "oops".

## Output
Write `$TMPDIR/console-secrets-luna.md` (the path will be given) with one table: `| key | current | new | why |`, one row per string you change (unchanged strings omitted), then a "Flags" list for anything you are unsure of (a fact you can't check, an unclear placeholder). Change nothing else. Do not edit any repo file.
