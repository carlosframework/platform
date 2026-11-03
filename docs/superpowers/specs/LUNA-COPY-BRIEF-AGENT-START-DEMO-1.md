# Copy pass brief: anonymous demo apps (branch agent-start-demo-1)

You are reviewing user-facing strings for a hosting platform's console API and operator docs. Paul, the owner, delegated this review to you. Apply his house rules and return improved strings.

The feature: anyone can ask their own AI coding agent (Claude Code, Codex, Cursor, often on a phone) to build a small app. The agent sends the app's Go source, with no account and no sign-in, to `POST /api/demo/apps`. The platform builds it on its side and runs it for 24 hours at a random address such as `bright-otter-42.example.com`, with its own small SQLite database. The agent gets a secret token to send updates and to poll a status URL. Claiming the demo by email comes in a later release (not available yet). The deck with every string, its key, kind and placeholders is `docs/superpowers/notes/copy-agent-start-demo-1.md`.

Three audiences:
- **API refusals and statuses** ("API refusal relayed to a person"). The agent reads them and usually passes them on to the person in its own words. That person may be non-technical: no jargon, no internals ("holding account", "fleet", "lease", "tarball" only where an agent must act on it), say what happened and what to do next. Where only the agent can act (archive format), it is fine to be precise for the agent.
- **Operator log lines**: read by the platform operator in logs. Lower case start, no full stop at the end, Go error style.
- **Operator docs** (README section for the platform operator): ordinary sentence case, full stops, plain and direct. Markdown table rows (`<br>` marks line breaks in the deck) keep their table structure.

## House rules

- Plain words, short sentences, no marketing tone, no exclamation marks.
- No em dashes or en dashes used as dashes. Where you would use one, end the sentence with a full stop and start a new sentence. In operator log lines the new sentence continues in lower case (Go error style: "could not provision the store. re-run `carlos store create` to resume").
- API refusals and statuses: sentence case, full stops, one to three short sentences.
- Keep every placeholder (`%s`, `%v`, `%d`) and their order. If one must move, say so in Flags.
- Leave environment variable names, paths, HTTP methods and paths, command lines, Go version numbers and module names exactly as they are.
- Do not name the product. Neutral examples only (`shop`, `example.com`); never a real customer.
- Human text only; anything else in the deck stays unchanged.

## Facts that must stay true

- A demo lives 24 hours from creation. Updates replace the running version but never extend expiry, and keep the database.
- No backups. If the server holding a demo's data is lost, the data is gone. Demos cannot be moved, copied or imported.
- Demos have no outbound network, email, file storage, schedules, sidecars or custom domains.
- Limits: source archive at most 5,000,000 bytes compressed, sent within 30 seconds, as a gzip tar; a per-address and a deployment-wide daily creation limit; a ceiling on demos alive at once (new ones are refused, existing ones are never removed to make room); one build at a time per demo and a cap on updates per demo; status polling is rate limited.
- When a demo update fails, either the previous version keeps running (DEMO-ROLLED-BACK) or, if there was no working version, nothing is live. The fix is another update with the same token.
- Claiming is not available yet in this release.
- The token is secret; strings must never suggest sharing it with anyone but the agent.

## Output

Do not edit any file. Answer with one markdown table, `| key | new | why |`, one row per deck row in deck order (repeat a key when the deck repeats it, adding the file:line in why), every row included, `unchanged` in why when you keep a string. Then a short **Flags** list for anything you could not fix within these rules (a fact you think is wrong, a placeholder that must move, a string that should be split). Nothing else.
