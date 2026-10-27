# Operator people detail: copy record

Every new user-facing string of the operator people detail change (branch
`operator-people-detail`): the person page at `/fleet/people/{address}`,
Activity's filter by person (`?who=`), and the readable "What" of audit
rows. The ids continue the OPS-n series of `2026-10-25-operator-pages-copy.md`
(OPS-1 to OPS-154). The gate is `approved_operator_pages_copy_test.go` at
the repo root, which reads both records. The format and the rules are that
record's: one table per heading, columns id, file, text, status; the file
cell is a path relative to `internal/console/`; in a Go file the text is one
string literal or one `fmt.Sprintf` format, with a format verb where the row
has a `<placeholder>`.

Where the strings show. The operator pages are for the people who run the
platform and nobody else. The audit row sentences (OPS-163 to OPS-177) also
show on the customer console's app Activity tab and the app overview's
Recent activity, in place of the raw text those rows stored.

Strings that already have an OPS row and show unchanged on the new page
(Joined, Last seen, Accounts, not yet, Account, Plan, Apps, Latest activity,
When, What, App, none) are not rows here.

Approved 2026-10-27 by delegation to Luna (`gpt-5.6-luna`, read-only, on
the house rules: no em dashes, plain, short, human text only). Luna changed
six rows (OPS-155, OPS-163, OPS-164, OPS-166, OPS-171, OPS-175) and left
sixteen alone. Its text is applied verbatim. OPS-171 is a whole sentence:
no tail is appended to it.

Placeholders: `<address>` an email address; `<command>` the command a run
ran, its words joined by spaces; `<version>` an app version; `<n>` a whole
number; `<signal>` a signal number; `<reason>` why a box interrupted or
refused a run, as the box recorded it; `<duration>` how long a run took,
such as `2m3s`; `<box>` a box's label; `<run>` one of OPS-165 to OPS-170 or OPS-172;
`<action>` an audit action name, such as `store-apply`; `<sentence>` one of
OPS-163 to OPS-175; `<requester>` the run package's line for a service's run; `<files>` and
`<name>` uploaded file names; `<detail>` the box's explanation of a result.

## The person page

| id | file | text | status |
|---|---|---|---|
| OPS-155 | templates/ops_person.html (the page subhead) | Their accounts and latest activity. | approved |
| OPS-156 | opperson.go (a stat label) | Apps created | approved |
| OPS-157 | templates/ops_person.html (the accounts column) | Role | approved |
| OPS-158 | templates/ops_person.html (no accounts) | Not a member of any account. | approved |
| OPS-159 | templates/ops_person.html (no activity) | No activity yet. | approved |
| OPS-160 | templates/ops_person.html (the link to Activity) | All their activity | approved |

## Activity, filtered to one person

| id | file | text | status |
|---|---|---|---|
| OPS-161 | templates/ops_activity.html | Showing only <address>. | approved |
| OPS-162 | templates/ops_activity.html (the link that drops the person filter) | Show all people | approved |

## What an audit row says

| id | file | text | status |
|---|---|---|---|
| OPS-163 | auditdetail.go (run-start) | Started <command> (<version>) | approved |
| OPS-164 | auditdetail.go (run-start, no version known) | Started <command> | approved |
| OPS-165 | auditdetail.go (run-end) | Run ended with exit code <n> | approved |
| OPS-166 | auditdetail.go (run-end) | Run stopped by signal <signal> | approved |
| OPS-167 | auditdetail.go (run-end) | Run timed out | approved |
| OPS-168 | auditdetail.go (run-end) | Run was cancelled | approved |
| OPS-169 | auditdetail.go (run-end) | Run was interrupted (<reason>) | approved |
| OPS-170 | auditdetail.go (run-end) | Run was refused (<reason>) | approved |
| OPS-171 | auditdetail.go (run-end) | No box picked up the run | approved |
| OPS-172 | auditdetail.go (run-end, no result recorded) | Run ended | approved |
| OPS-173 | auditdetail.go (run-end, when it started and ended) | <run> after <duration> | approved |
| OPS-174 | auditdetail.go (run-end, when a box ran it) | <run> on <box> | approved |
| OPS-175 | auditdetail.go (run-end, output cut off) | <run>. Its output was cut off | approved |
| OPS-176 | auditdetail.go (any other row that stored data, with the data below it) | Recorded <action> | approved |

## A service's run

A run a service started (a run credential, or a schedule) stores the
service's line beside its data, in the run package's words (`run by service
ci (scheduled)`, `run by service ci for <address> (as stated by the
service)`). The run-start and run-end sentences keep it after them.

Approved 2026-10-27 by a one-string Luna check (`gpt-5.6-luna`, same house
rules). Luna changed the drafted comma to a full stop, so the run package's
lower-case line stays exactly as approved; its text is applied verbatim.

| id | file | text | status |
|---|---|---|---|
| OPS-177 | auditdetail.go (a service's run-start or run-end) | <sentence>. <requester> | approved |

## Review fixes

Astra's review (round 1, READY AFTER FIXES) found that the sentences
dropped facts the stored rows showed, and that OPS-175 named a cause the
result does not establish: a run's output is also cut off when its upload
to storage fails. OPS-175 now states the cut-off alone. A run-start row
keeps the files the run uploaded (OPS-178, each OPS-179); a run-end row
keeps the box's own explanation (OPS-180), such as why an instance did not
wake; and a result with no exit code says so (OPS-181) rather than reading
as exit code 0.

Approved 2026-10-27 by a Luna check (`gpt-5.6-luna`, same house rules) of
the five rows. Luna kept all five as drafted.

| id | file | text | status |
|---|---|---|---|
| OPS-178 | auditdetail.go (run-start, files uploaded) | <sentence>. Uploaded <files> | approved |
| OPS-179 | auditdetail.go (one uploaded file; <files> is these joined by commas) | <name> (<n> bytes) | approved |
| OPS-180 | auditdetail.go (run-end, the box's explanation) | <run>. <detail> | approved |
| OPS-181 | auditdetail.go (run-end, no exit code recorded) | Run ended with no exit code recorded | approved |
