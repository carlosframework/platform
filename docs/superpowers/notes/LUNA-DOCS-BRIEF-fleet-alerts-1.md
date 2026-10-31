# Copy pass: fleet alerts Plan 1 docs (README alerting section and roll notes)

You are reviewing documentation prose for CARLOS, a hosting platform. This branch adds an alert engine with Slack, email and webhook connectors, a disk-full forecast, and the `/fleet/alerts` operator pages. The application strings were already approved in an earlier pass. This pass covers only the prose an operator reads in docs:

1. `README.md`: the sections this branch changed. Find them with `git diff c24e7a04b16ebafe305f662bdd19fd915e5ff8c5 -- README.md`.
2. `docs/superpowers/notes/roll-fleet-alerts-1.md`: the roll notes. Its readers are the operators rolling the release.
3. `docs/site/cli.md`: only the `engine-beat=` lines this branch added.

## House rules (Paul's)

- No em or en dashes used as dashes. Use a full stop and a new sentence, in lower case.
- Plain, direct, calm. No marketing tone and no filler. Lead with what the reader needs to do or know.
- Operator-facing, so technical words are fine. Undefined jargon is not.
- No tenant or customer names. Use neutral wording ("another operator's console", "one dev box").
- Don't change commands, code blocks, file paths, variable names, numbers or instance IDs. Prose only.
- Keep facts exactly as written. If a sentence looks factually wrong, flag it; don't rewrite the fact.

## What to return

1. A table `file | the exact current sentence or line | new | why`, with only the lines you change. Quote the current text exactly so it can be found and replaced.
2. A `## Flags` section with only facts you suspect are wrong, or anything Paul must decide. Keep it short.
