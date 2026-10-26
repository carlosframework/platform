# `carlos db` region forward: copy record

Every user-facing string the db region forward plans write (spec
`2026-10-22-db-region-forward-design.md` §10): console refusals, the CLI's
sentences, the audit details and the docs prose. The gate is
`approved_db_forward_copy_test.go` at the repo root. It reuses the moves
gate's parser, so the format is the moves record's: one table per heading,
columns id, file, text, status.

The rules:

- A row is `pending` until Paul approves it in the copy review (the
  `copy-review` skill). His edits are applied to the text here verbatim and
  the row becomes `approved`.
- No pending string reaches code or docs. The task that writes a row's
  text adds its id to `dbForwardCopyBuilt` in the gate in the same commit,
  and from then on the gate fails unless the row is `approved` and its
  text is in the file it names.
- In a Go file the text is one string literal, or one `fmt.Sprintf`,
  `fmt.Errorf` or `errors.New` format, equal to the row with a format verb
  where the row has a `<placeholder>`. No trailing newline inside the
  literal.
- A table cell holds one line, so a row's text writes a paragraph break as
  `\n\n`. In `docs/site/cli.md` each paragraph of a row is one line.
- No em dashes. A full stop and a new sentence instead, continuing in lower
  case. Docs prose keeps the CLI page's sentence case.
- Ids are not renumbered. DBF-17 to DBF-20, DBF-23 and DBF-24 are plan 3's
  pull rows; DBF-25 to DBF-29 stay free.

Placeholders: `<host>` the instance's hostname; `<region>` a placement code
such as uk; `<size>` and `<cap>` byte sizes as the CLI prints them; `<n>` a
count of bytes; `<sha>` the first 16 hex digits of a SHA-256; `<time>` an
RFC 3339 time; `<place>` the region as the console labels it, such as
London (UK), or `region <code>` from an older console (region labels,
2026-10-26).

Region labels (2026-10-26): the CLI rows DBF-3, 4, 5, 8, 11, 12, 13, 17, 18,
24 and 32 took `<place>` where they had `region <region>` (region labels copy
rows RC-21 to RC-31, in that order), and DBF-33 is new (RC-32), all approved
by Luna under Paul's delegation (`LUNA-COPY-REVIEW-REGION-LABELS-2.md`).

## Console (plan 2)

| id | file | text | status |
|---|---|---|---|
| DBF-1 | internal/console/apidbforward.go | <host> keeps its data in region <region>. no server in that region can read databases yet, so carlos db cannot read it for now. | approved |
| DBF-2 | internal/console/apidbforward.go | <host> keeps its data in region <region>. no server in that region is answering right now. try again in a few minutes. | approved |
| DBF-9 | internal/console/apidbforward.go | too many database reads are already running. wait a minute and try again. | approved |
| DBF-10 | internal/console/apidbforward.go | <host> is moving between regions. read its database once the move has finished. | approved |
| DBF-14 | internal/console/apidbforward.go | <host> keeps its data in region <region>. this version of carlos cannot read it from there. run carlos update, then try again. | approved |
| DBF-21 | internal/console/apidbforward.go | forwarded a database query to region <region>. the query was <n> bytes, sha256 <sha> (cli) | approved |
| DBF-22 | internal/console/apidbforward.go | forwarded a database query to region <region>, as of <time>. the query was <n> bytes, sha256 <sha> (cli) | approved |

## CLI (plan 2)

| id | file | text | status |
|---|---|---|---|
| DBF-3 | dbforward.go | no server in <place> started the read within 60 seconds. try again in a few minutes. | approved |
| DBF-4 | dbforward.go | the database for <host> is <size> once restored. carlos db can query at most <cap> in <place>. | approved |
| DBF-5 | dbforward.go | the server in <place> does not have room to restore <host>'s database right now. try again later. | approved |
| DBF-6 | dbforward.go | the result was cut off at 64 MB. narrow the query with WHERE or LIMIT and run it again. | approved |
| DBF-7 | dbforward.go | the query ran for 5 minutes and was stopped. narrow it and run it again. | approved |
| DBF-8 | dbforward.go | <host> keeps its data in <place>. carlos db pull cannot fetch a copy from there yet. carlos db query can read it. | approved |
| DBF-11 | dbforward.go | reading a copy of <host>'s database in <place>. | approved |
| DBF-12 | dbforward.go | the read of <host>'s database in <place> did not finish, so nothing was printed. try again. | approved |
| DBF-13 | dbforward.go | the answer from <place> was invalid, so carlos db printed nothing. try again. | approved |
| DBF-15 | dbforward.go | <host> changed while the read was waiting. try again. | approved |
| DBF-16 | dbforward.go | <host> is moving between regions. read its database once the move has finished. | approved |
| DBF-32 | dbforward.go | this query cannot be sent to <place>, because it contains invalid UTF-8 or the replacement character U+FFFD. fix the query and run it again. | approved |
| DBF-33 | dbforward.go | <host> is moving from <place> to <place>. read its database once the move has finished. | approved |

## Pull (plan 3)

Approved by Luna on 2026-10-23: DBF-18, DBF-19, DBF-20 and DBF-24 as drafted, DBF-17 and DBF-23 rewritten.
DBF-23 replaces DBF-30 on the CLI page; DBF-30 stays here, approved, and leaves the built list.

| id | file | text | status |
|---|---|---|---|
| DBF-17 | dbforward.go | the database for <host> has <size> of files to fetch. carlos db pull can fetch at most <cap> from <place>. | approved |
| DBF-18 | dbforward.go | fetching a copy of <host>'s database from <place>. | approved |
| DBF-19 | internal/console/apidbforward.go | forwarded a database pull to region <region> (cli) | approved |
| DBF-20 | internal/console/apidbforward.go | forwarded a database pull to region <region>, as of <time> (cli) | approved |
| DBF-23 | docs/site/cli.md | If the app has more than one instance, name one with `--instance`. Only instances that sleep have a database copy. An instance on your own fleet or in a pool cannot be read this way, and the command says which.\n\nWhen an instance keeps its data in a different region from the console's, `carlos db query` runs in that region. A server there restores the copy, runs your query and sends back only the rows. `carlos db pull` fetches the copy's files from there and restores them on your machine. Both are encrypted for your terminal on the way, so nothing in between can read them, and nothing is printed or saved until all of it has arrived and been checked. In that region, a query's copy can be at most 2 GB once restored, the query runs for at most 5 minutes, and the rows can total at most 64 MB. A pull can fetch at most 2 GB. | approved |
| DBF-24 | dbforward.go | the server in <place> does not have room to prepare a copy of <host>'s database right now. try again later. | approved |

## Docs

| id | file | text | status |
|---|---|---|---|
| DBF-30 | docs/site/cli.md | If the app has more than one instance, name one with `--instance`. Only sleeping instances have a database copy. An instance on your own fleet or in a pool cannot be read this way, and the command says which.\n\nWhen an instance keeps its data in a different region from the console's, `carlos db query` runs in that region. A server there restores the copy, runs your query and sends back only the rows. The rows are encrypted for your terminal on the way, so nothing in between can read them, and nothing is printed until all of them have arrived and been checked. In that region, the copy can be at most 2 GB once restored, the query runs for at most 5 minutes, and the rows can total at most 64 MB. `carlos db pull` cannot fetch a copy from another region yet. | approved |
| DBF-31 | docs/site/cli.md | `carlos system db-worker` runs on platform boxes only. systemd starts it for each forwarded database query. You never run it yourself. | approved |

Label case (2026-10-26): `<place>` shows its code in upper case, "London
(UK)", by Paul's direct ruling (branch label-case-running-tile). The code
stays lower case wherever it is a value (`--region uk`, JSON `region`).
