# Probe burst limit: copy deck

Every new user-facing string of the probe burst limit plan
(`2026-10-31-probe-burst-limit.md`). The gate is
`internal/console/approved_burst_copy_test.go`
(`TestBurstCopyDeckIsApprovedAndApplied`).

Approved 2026-10-31 by Paul in copy review (copy-review skill), all 12 rows unchanged from the draft. The text below is the approved text, verbatim.

The rules (the same as the Protection tab deck,
`2026-10-30-console-protection-tab-copy.md`):

- One table, columns `| id | where | old | new | checked by | status |`. A row
  is one line. A pipe inside a cell is written `\|`.
- `where` is a path relative to the repository root, then a short location
  note in parentheses. The gate searches the file named by the first token.
- `new` is the approved text, used verbatim by the task that writes it. `old`
  is `(new)` for a string that is new.
- `checked by` is `gate` (a plain string the gate finds literally in the
  file, once the owning task lists its id in `burstCopyBuilt`) or the name of
  the owning task's test, which the gate only checks exists.
- `status` is `pending`, then `approved` or `removed`. No pending row may
  reach code or a template.
- No em dashes in `new`. A full stop and a new sentence instead.
- Human text only. Error fragments, diagnostics, JSON keys and URLs are not
  rows.
- Placeholders in braces are filled at run time: `{code}` the refusal
  reference, `{app}` the app name.

| id | where | old | new | checked by | status |
| --- | --- | --- | --- | --- | --- |
| PB-C01 | internal/edge/burst_refusal.go (429 body) | (new) | Too many requests for pages that do not exist came from your network. Try again in a few minutes. Reference: {code} | gate | approved |
| PB-C02 | internal/console/protectiongroups.go (group name) | (new) | Bursts of probes from one address | gate | approved |
| PB-C03 | internal/console/templates/app_protection.html (switch heading) | (new) | Record only | gate | approved |
| PB-C04 | internal/console/templates/app_protection.html (switch explanation) | (new) | When this is on, protection records what it would have blocked on this app and blocks nothing. Use it if protection is stopping something real while you fix it. | gate | approved |
| PB-C05 | internal/console/templates/app_protection.html (turn on button) | (new) | Record only for this app | gate | approved |
| PB-C06 | internal/console/templates/app_protection.html (turn off button) | (new) | Let protection block again | gate | approved |
| PB-C07 | internal/console/templates/app_protection.html (notice while on) | (new) | Protection is recording only for this app. Nothing is blocked. | gate | approved |
| PB-C08 | internal/console/protectionsetting.go (flash, switch saved, on) | (new) | Protection now records only for this app. It takes effect within seconds. | gate | approved |
| PB-C09 | internal/console/protectionsetting.go (flash, switch saved, off) | (new) | Protection can block on this app again. It takes effect within seconds. | gate | approved |
| PB-C10 | protection_cmd.go (CLI help) | carlos protection [--account a] [--app x] [--record-only on|off]: show or set whether protection only records on this app | carlos protection [--account a] [--app x] [--record-only on|off] [--block-probes on|off]: show or set what protection does on this app | gate | approved |
| PB-C11 | protection_cmd.go (CLI result, on) | (new) | Protection records only on {app}. Nothing is blocked. | TestProtectionCmdSetsAndShows | approved |
| PB-C12 | protection_cmd.go (CLI result, off) | (new) | Protection can block on {app} again. | TestProtectionCmdSetsAndShows | approved |

PB-C13..C17 approved 2026-11-01 by Paul in copy review, unchanged from the draft.

| id | where | old | new | checked by | status |
| --- | --- | --- | --- | --- | --- |
| PB-C13 | internal/console/protectionsetting.go (Activity line, console, on) | (new) | set protection to record only for this app | gate | approved |
| PB-C14 | internal/console/protectionsetting.go (Activity line, console, off) | (new) | set protection to block again for this app | gate | approved |
| PB-C15 | internal/console/apierrors.go (Activity line, CLI/API, on) | (new) | set protection to record only | TestAPITelemetryProtectionAuditLine | approved |
| PB-C16 | internal/console/apierrors.go (Activity line, CLI/API, off) | (new) | set protection to block again | TestAPITelemetryProtectionAuditLine | approved |
| PB-C17 | protection_cmd.go (flag help for --record-only) | (new) | on \| off | gate | approved |

The block-probes switch (spec §5b). PB-C18..C24, and PB-C10's text as it now
stands, approved 2026-12-27 by Paul in copy review, unchanged from the draft.
PB-C24's sentence about admin pages was corrected after review, and Paul
approved the new one the same day.
The help for `--block-probes` is PB-C17's text.

| id | where | old | new | checked by | status |
| --- | --- | --- | --- | --- | --- |
| PB-C18 | protection_cmd.go (CLI result, block probes on) | (new) | Requests for software {app} doesn't run, such as WordPress and PHP pages, get a 404 and never reach it. | TestProtectionCmdBlockProbes | approved |
| PB-C19 | protection_cmd.go (CLI result, block probes off) | (new) | Requests for software {app} doesn't run, such as WordPress and PHP pages, are recorded and let through. | TestProtectionCmdBlockProbes | approved |
| PB-C20 | internal/console/apierrors.go (Activity line, CLI/API, block probes on) | (new) | set protection to block probes | TestAPITelemetryBlockProbesAuditLine | approved |
| PB-C21 | internal/console/apierrors.go (Activity line, CLI/API, block probes off) | (new) | set protection to let probes through | TestAPITelemetryBlockProbesAuditLine | approved |
| PB-C22 | docs/site/cli.md (carlos protection, first paragraph) | Show or set whether protection only records on this app. When this is on, protection records what it would have blocked on this app and blocks nothing. Use it if protection is stopping something real while you fix it. | With no switch, it shows what protection does on this app. With `--record-only on`, protection records what it would have blocked on this app and blocks nothing. Use it if protection is stopping something real while you fix it. | gate | approved |
| PB-C23 | docs/site/cli.md (carlos protection, second paragraph) | (new) | Scanners ask every site for software it may not have: WordPress and PHP pages, Java and CGI addresses, database dumps. Protection records these requests and lets them through, because it can't tell whether your app has such a page. If you know it doesn't, turn on `--block-probes`. They then get a 404 from the edge and never reach your app, on your own servers too. | gate | approved |
| PB-C24 | docs/site/cli.md (carlos protection, third paragraph) | (new) | Before you turn it on, see what it would block: `carlos logs --app <a> --stream edge --grep 'watch probe'`. If any of those are real pages of yours, or your app serves files ending in `.php`, `.sql`, `.db` or `.bak`, leave it off. It doesn't block admin pages such as `/admin` and `/admin/login`, unless they end in `.php`. While record only is on, nothing is blocked. | gate | approved |
