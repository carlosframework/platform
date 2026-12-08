# App edge rules: copy record

Every user-facing string the app edge rules write (#1689): the
`carlos reserved` lines, the console's refusals the CLI relays, and the
audit rows the console writes. The gate is
`approved_edge_rules_copy_test.go` at the repo root. It reuses the moves
gate's parser, so the format is the moves record's: one table with
columns id, file, text and status.

Paul approved every row unedited in two copy reviews on 2026-12-04:
`~/amadan.net/carlos/copy-edge-reserved-rules/` (review
3qnaexnzmgahl2yjmywukzs6fi: the CLI lines and the validation refusals) and
`~/amadan.net/carlos/copy-edge-reserved-rules-2/` (review
loxubhnsvf3yf7lzysjgpd3h5u: the owner refusal, the unreadable-object
sentence and the audit rows). He approved ER-27 unedited on 2026-12-05 in
`~/amadan.net/carlos/copy-edge-reserved-rules-3/` (review
jgdzd2iepbr6dftslipceayqvq: the refusal of rules for an app on a fleet).
On 2026-12-08 he approved unedited, in
`~/amadan.net/carlos/copy-edge-ipstrip-1791/` (review
uw4umizx77jduisrsy4wjn7scq, #1791), the CDN opt-in: ER-1, ER-8, ER-24,
ER-25 and ER-27 rewritten to cover `-cdn-ip`, and ER-28 to ER-35 added.

The rules:

- The file cell names the file that speaks the text, then the
  copy-review id in brackets. That file carries the id as a comment on
  the string.
- In a Go file the text is one string literal, byte for byte, with its
  `{name}` words filled in at run time by a filler function.
- A table cell holds one line, so a row writes a line break as `\n` and a
  leading space as `\x20`.
- No em dashes. CLI lines are lower case.

| id | file | text | status |
|----|------|------|--------|
| ER-1 | reserved_cli.go (cli.reserved.usage) | usage: carlos reserved <show|set|clear> [flags]\n\n  show  -app <a>  the app's reserved headers, private paths and CDN setting\n  set   -app <a> [-header <name>]... [-path </prefix>]... [-cdn-ip on|off]\n                  replace what you name; the rest stays as it is\n  clear -app <a>  remove both lists and turn -cdn-ip off\n\n  -header <name>  a request header only the app's own callers may send,\n                  such as X-Internal-Token. End it with * to reserve every\n                  header that starts with it, such as X-Internal-*\n  -path </prefix> a path the app only answers for its own callers, such as\n                  /internal. Visitors get 404 for it and everything under it\n  -cdn-ip on|off  on passes CF-Connecting-IP and True-Client-IP from your\n                  CDN to the app. Turn it on only when every request comes\n                  through that CDN: anyone else can send these headers too.\n                  They only arrive on requests the CDN sends to the box that\n                  runs the app; a request another box passes on has none.\n                  Off by default, so the edge removes them\n\n  -account    <a>       account (sqid or name; default "ops")\n  -account-id <id>      account sqid, matched as a sqid ONLY\n  -console    <origin>  console to act through (default: the only logged-in one)\n\nSigned-in only (carlos auth login). The edge removes reserved headers from\nevery request to the app, including requests from the app's own processes,\nand answers 404 for private paths before the app sees them. It always\nremoves the headers a visitor could send to claim an address, such as\nX-Real-IP and Client-IP. Boxes pick a change up within about 6 minutes.\n | approved |
| ER-2 | reserved_cli.go (cli.reserved.show.headers) | reserved headers | approved |
| ER-3 | reserved_cli.go (cli.reserved.show.paths) | private paths | approved |
| ER-4 | reserved_cli.go (cli.reserved.show.none) | \x20\x20none | approved |
| ER-5 | reserved_cli.go (cli.reserved.pickup) | boxes pick a change up within about 6 minutes | approved |
| ER-6 | reserved_cli.go (cli.reserved.set.ok) | reserved headers and private paths saved for {app} | approved |
| ER-7 | reserved_cli.go (cli.reserved.clear.ok) | reserved headers and private paths removed for {app} | approved |
| ER-8 | reserved_cli.go (cli.reserved.set.nothing) | nothing to set: name at least one -header, -path or -cdn-ip | approved |
| ER-9 | reserved_cli.go (cli.reserved.set.busy) | someone else changed these lists while this ran. Run it again to apply yours on top. | approved |
| ER-10 | reserved_cli.go (cli.reserved.consoleTooOld) | this console does not know about reserved headers yet. It needs a newer carlos. | approved |
| ER-11 | internal/edgerules/edgerules.go (api.reserved.platformHeader) | {entry}: the platform sets this header itself, so an app cannot reserve it | approved |
| ER-12 | internal/edgerules/edgerules.go (api.reserved.framingHeader) | {entry}: requests need this header to work, so an app cannot reserve it | approved |
| ER-13 | internal/edgerules/edgerules.go (api.reserved.shortPrefix) | {entry}: a header ending in * needs at least 4 characters before the * | approved |
| ER-14 | internal/edgerules/edgerules.go (api.reserved.notHeader) | {entry}: not a header name (letters, digits and - only) | approved |
| ER-15 | internal/edgerules/edgerules.go (api.reserved.tooLong) | {entry}: longer than 128 characters | approved |
| ER-16 | internal/edgerules/edgerules.go (api.reserved.duplicate) | {entry}: listed twice | approved |
| ER-17 | internal/edgerules/edgerules.go (api.reserved.tooManyHeaders) | at most 32 reserved headers per app | approved |
| ER-18 | internal/edgerules/edgerules.go (api.reserved.tooManyPaths) | at most 16 private paths per app | approved |
| ER-19 | internal/edgerules/edgerules.go (api.reserved.pathSlash) | {entry}: a private path starts with / | approved |
| ER-20 | internal/edgerules/edgerules.go (api.reserved.pathRoot) | /: that would close the whole app to visitors | approved |
| ER-21 | internal/edgerules/edgerules.go (api.reserved.pathClean) | {entry}: write it as {clean} | approved |
| ER-22 | internal/console/apiedgerules.go (api.reserved.ownerOnly) | only an account owner can read or change an app's reserved headers and private paths | approved |
| ER-23 | reserved_cli.go (api.reserved.unreadable) | the saved lists for {app} can't be read. Run carlos reserved clear, then set them again. | approved |
| ER-24 | internal/console/apiedgerules.go (audit.reserved.set) | set reserved headers to {headers}, private paths to {paths} and CDN address headers to {cdn} (cli) | approved |
| ER-25 | internal/console/apiedgerules.go (audit.reserved.clear) | removed all reserved headers and private paths, and stopped passing CDN address headers (cli) | approved |
| ER-26 | internal/console/apiedgerules.go (audit.reserved.none) | none | approved |
| ER-27 | internal/console/apiedgerules.go (api.reserved.fleet) | {app} runs on a fleet, and reserved headers, private paths and CDN address headers don't work on fleets yet | approved |
| ER-28 | reserved_cli.go (cli.reserved.show.cdn) | CDN address headers | approved |
| ER-29 | reserved_cli.go (cli.reserved.show.cdnOn) | \x20\x20passed to the app | approved |
| ER-30 | reserved_cli.go (cli.reserved.show.cdnOff) | \x20\x20removed | approved |
| ER-31 | reserved_cli.go (cli.reserved.cdn.on) | {app} now gets CF-Connecting-IP and True-Client-IP from your CDN | approved |
| ER-32 | reserved_cli.go (cli.reserved.cdn.off) | the edge now removes CF-Connecting-IP and True-Client-IP for {app} | approved |
| ER-33 | reserved_cli.go (cli.reserved.cdn.consoleTooOld) | this console does not know about -cdn-ip yet. It needs a newer carlos. | approved |
| ER-34 | internal/console/apiedgerules.go (audit.reserved.cdnPassed) | passed | approved |
| ER-35 | internal/console/apiedgerules.go (audit.reserved.cdnRemoved) | removed | approved |
