# Copy review brief: usage attribution across boxes (#390), second pass

Paul delegates copy review for platform CLI, console and docs copy to you. You
are the copy editor; your edits will be applied as approved copy. Your first
pass is `docs/superpowers/notes/LUNA-COPY-REVIEW-USAGE-ATTRIBUTION.md`. A code
review then changed the facts, so two of those strings changed and one is new.
UA-1 `(unattributed)` stands. UA-3 and UA-4 were dropped.

## The new facts

A box's CPU and memory reading of an instance now belongs to an account only
on evidence that holds for the whole time the reading covers:

- the instance's hostname is under that account's own platform domain
  (`<name>.<account>.<apps domain>`, for example `shop.bdx.oncarlos.com`;
  only that account can ever hold such a name), or
- the box recorded the owner with the reading itself (live readings only).

Instance records and box reports no longer decide it: they say who holds a
hostname now, not who ran it last week. An instance with neither, such as an
instance an operator put on a custom domain, is unattributed and its usage
counts against no account, the platform's included.

## The strings (draft text is yours to change; ids are fixed)

- UA-2, a muted note printed under the `carlos status --instances` table,
  only when at least one row's APP reads `(unattributed)`. Draft:
  `(unattributed: neither its box nor its hostname shows whose instance this
  is, so its usage counts against no account)`
- UA-5, the docs paragraph in docs/site/cli.md, `--instances` section (your
  first-pass text, with the facts corrected). Draft:

  > A sleeping instance has no process or reading, so it does not appear. A
  > note under the table explains this. Each reading belongs to the account
  > whose platform domain the instance's hostname is under
  > (`<name>.<account>.<apps domain>`), wherever the instance runs, or to the
  > owner its box recorded with the reading. An instance with neither, such as
  > one on a custom domain, appears as `(unattributed)`. Its usage counts
  > against no account, including the platform.

- UA-6, new, docs/site/plans.md, a sentence after "The figures come from what
  the console already records: its own app list, the monthly usage
  statements, the daily storage sweep and the mail counts. A cap whose limit
  is 0 is skipped." Readers: account owners and operators. Draft:
  `Awake hours count the instances on the account's own platform domain, on
  every server. An instance on a custom domain is not counted, because nothing
  records whose it was in each hour.`

## House rules (Paul's, all binding)

- No em dashes, ever. Use a full stop and a new sentence; in CLI strings the
  new sentence continues in lower case.
- Plain words. No jargon a reader would not know. Short.
- Neutral names only (shop, example.com). Never a tenant's name. (The `bdx`
  above is an example sqid and must not appear in your output.)
- Keep UA-2's parentheses and the literal `(unattributed)` and
  `<name>.<account>.<apps domain>`.
- Do not change the facts. If a fact looks wrong or two rows disagree, flag it.

## Output

1. A table of changes only: `id | current | new | why`.
2. A list of flagged rows: `id | problem`.
3. One line of counts: changed, flagged, left alone.
