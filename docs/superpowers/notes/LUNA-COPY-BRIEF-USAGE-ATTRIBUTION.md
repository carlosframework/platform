# Copy review brief: usage attribution across boxes (#390)

Paul delegates copy review for platform CLI, console and docs copy to you. You
are the copy editor; your edits will be applied as approved copy.

## What changed

Until now `carlos status --instances` and the console's usage statements
decided whose a box's CPU and memory readings were by looking only at the
console's own box. An instance on any other box was filed under the
platform. Now each reading belongs to the account and app its instance
record names, on any box. A reading that nothing can be shown to belong to
(no instance record, no box report naming its owner) is shown as
unattributed and is counted against no account, the platform's included.

## The strings (draft text is yours to change; ids are fixed)

Readers: platform operators. `carlos status --instances` is operator-only
and lists every awake instance on every box, one row per instance, columns
BOX REGION HOST ACCOUNT APP CPU MEM.

- UA-1, the APP cell of an instance whose owner cannot be established (the
  ACCOUNT cell prints `-`). It sits beside the existing `(platform)` cell,
  which marks the platform's own services. Draft: `(unattributed)`
- UA-2, a note printed in muted text under the table, only when at least one
  UA-1 row is present. The existing note above it reads `(awake instances
  only — a hibernating instance has no process to measure)` (older copy, not
  in scope). Draft: `(unattributed: no record or box report says whose this
  instance is, so its usage counts against no account)`
- UA-3, the console's refusal to `carlos status --instances` when it could not
  read the instance records (transient; retrying usually works). The CLI
  prints it after `status --instances: `. Draft: `could not read the instance
  records. Try again.`
- UA-4, a warning banner on the operator-only economics page when the
  instance records could not be read; `%v` is a Go error string. Draft:
  `instance records: %v; no instance's usage is attributed to an account this
  sweep`
- UA-5, a docs paragraph in docs/site/cli.md, `--instances` section, after a
  paragraph about who may call it. Draft:

  > A sleeping instance has no process and so no reading, so it does not
  > appear, and a note under the table says so. Each reading belongs to the
  > account and app its instance record names, on whichever box the instance
  > runs. An instance that no record or box report accounts for shows as
  > `(unattributed)`, and its usage counts against no account, the
  > platform's included.

## House rules (Paul's, all binding)

- No em dashes, ever. Use a full stop and a new sentence; in CLI and API
  error strings the new sentence continues in lower case (`could not provision
  the store. re-run ...`).
- Plain words. No jargon a reader would not know. Short.
- Human text only. If a string is not human text, flag it rather than edit it.
- Neutral names only (shop, example.com). Never a tenant's name.
- Keep every placeholder exactly (`%v`) and keep UA-1's parentheses (it sits
  beside `(platform)`).
- Do not change the facts a string states. If a fact looks wrong or two rows
  disagree, flag it.

## Output

Markdown, in this shape:

1. A table of changes only: `id | current | new | why` (a few words in why).
2. A list of flagged rows: `id | problem`.
3. One line of counts: changed, flagged, left alone.
