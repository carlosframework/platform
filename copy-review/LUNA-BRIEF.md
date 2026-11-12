# Copy pass: account subdomains (CLI and console strings)

You are reviewing 34 user-facing strings in `copy-review/strings.json` for the CARLOS platform: a new operator command `carlos accounts subdomain set|remove|show|inventory`, its refusals, refusals at the doors that add hosts, and three console labels. Each entry has `text` and `context`. Feature: an operator gives an account a readable subdomain, so its apps answer at `<app>.<name>.<apps-domain>` beside `<app>.<sqid>.<apps-domain>`; the name URL becomes the one the platform shows.

House rules (Paul's):
- No em dashes. Use a full stop and a new sentence. CLI continuations after a full stop stay lower case, matching Go errors and this CLI (example approved: "--reason is required when you change a plan", "the boxes do not have this change yet. it is retried every minute").
- Plain words, short. Say what happened and what to do next. No jargon the operator would not use (avoid "namespace", "claim", "sqid-shaped"; "sqid" itself is known to operators).
- Console labels are Title case single words or short phrases, state first.
- Keep every %s / %q placeholder, in the same order and count. Keep backticked commands exact.
- Neutral: never name a tenant.

Answer as a Markdown table: `id | new text (or "keep") | why`, then a short list of FLAGS: anything where a placeholder is unclear, a fact in the context conflicts with the text, or Paul should decide. Do not edit files.
