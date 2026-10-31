# Operator pages: copy record

Every new or changed user-facing string of the operator pages plan
(`2026-10-25-operator-pages.md`, spec `2026-10-25-console-ux-perf-design.md`,
Part 3). The gate is `approved_operator_pages_copy_test.go` at the repo root.
It reuses the moves gate's parser, so the format is the moves record's: one
table per heading, columns id, file, text, status.

Where the strings show. The pages are for the people who run the platform
and nobody else; a person without the operator role sees the missing-route
404. The bar and the rail (OPS-1 to OPS-19) are on every operator page. The
rail's labels (OPS-8 to OPS-15) are also each page's `<h1>`, so a page's
heading is not a separate row. The dashboard (OPS-20 to OPS-82) shows, top
to bottom: the page subhead, the needs-attention callout, the headline
numbers, the new-people chart, newest people, latest activity, boxes and
background jobs. People and accounts, Activity, Boxes and the moved pages
(OPS-103 to OPS-148) follow; the job names (OPS-83 to OPS-102 and OPS-149 to
OPS-153) are labels on the dashboard and Boxes job lists.

Strings that move unchanged from today's operator templates are not rows.
OPS-131 to OPS-136 are stored in audit rows at the time of the action, so a
later change to the text does not rewrite history.

Approved 2026-10-26 by delegation to Luna (`gpt-5.6-luna`, medium effort;
brief `LUNA-COPY-BRIEF-OPERATOR-PAGES.md`, review
`LUNA-COPY-REVIEW-OPERATOR-PAGES.md`). Luna changed 41 rows (its own count
line says 42; the table has 41), flagged 2 and left 110 alone. Its text is
applied verbatim, except as the controller ruled below. Luna flagged OPS-56
(`none`) and OPS-76 (`unknown`) as data values rather than human text.

Controller ruling 2026-10-26 (approved by delegation; controller ruling):
OPS-56 and OPS-76 are approved as they are. Five job labels went from Luna's
text to: OPS-92 "Temporary app expiry", OPS-95 "Plan switch for boxes",
OPS-96 "Run cleanup", OPS-98 "Connection relay" (the job runs the platform's
STUN and TURN relay for apps, not a mail relay), OPS-153 "Outbound transfer
report". Luna's other changes stand.

The rules:

- A row is `pending` until the Luna pass (Paul delegated plan copy to it) or
  Paul approves it. The approved edits are applied to the text here verbatim
  and the row becomes `approved`.
- No pending string reaches code or templates. The task that writes a row's
  text adds its id to `operatorPagesCopyBuilt` in the gate in the same
  commit, and from then on the gate fails unless the row is `approved` and
  its text is in the file it names.
- The file cell is a path relative to `internal/console/`, optionally with a
  note after the path in parentheses (the note names the job a label is for,
  or where the string shows). The gate searches the path. Where another page
  shows the same words, it carries them too, unchecked.
- In a Go file the text is one string literal, or one `fmt.Sprintf` format,
  equal to the row with a format verb where the row has a `<placeholder>`.
  No trailing newline inside the literal. In a template the fixed text
  between placeholders is present as written.
- No em dashes. A full stop and a new sentence instead, continuing in lower
  case.
- Human text only. Log lines, diagnostics, route patterns, rule and job
  identifiers, JSON keys and data values (box labels, load words from
  `fleet.json`) are not rows.
- Neutral names only (shop, example.com). The brand is `<brand>`.
- Ids are not renumbered.

Placeholders: `<n>` a whole number (of 2 or more where a singular row
exists); `<age>` a `humanAge` value such as `2 hours`; `<brand>` the
console's name; `<box>` a box's label; `<service>` a service's name; `<rule>`
an alert rule's name; `<job>` a background job's label from OPS-83 to OPS-102
or OPS-149 to OPS-153; `<kind>` an activity kind label (OPS-121 to OPS-125);
`<account>` an account's name; `<address>` an email address; `<name>` an
account's name; `<position>` a free tier position label.

## The shell

The bar and rail on every operator page.

| id | file | text | status |
|---|---|---|---|
| OPS-1 | templates/opshell.html | CARLOS operator | approved |
| OPS-2 | templates/opshell.html | Skip to content | approved |
| OPS-3 | templates/opshell.html | Menu | approved |
| OPS-4 | templates/opshell.html | Back | approved |
| OPS-5 | templates/opshell.html | Customer console | approved |
| OPS-6 | templates/opshell.html | Sign out | approved |
| OPS-7 | templates/opshell.html (the rail's aria-label) | Operator pages | approved |
| OPS-8 | opshell.go (the rail label; the page's h1 uses the same row) | Dashboard | approved |
| OPS-9 | opshell.go (the rail label; the page's h1 uses the same row) | People and accounts | approved |
| OPS-10 | opshell.go (the rail label; the page's h1 uses the same row) | Activity | approved |
| OPS-11 | opshell.go (the rail label; the page's h1 uses the same row) | Boxes | approved |
| OPS-12 | opshell.go (the rail label; the page's h1 uses the same row) | Metrics | approved |
| OPS-13 | opshell.go (the rail label; the page's h1 uses the same row) | Storage requests | approved |
| OPS-14 | opshell.go (the rail label; the page's h1 uses the same row) | Economics | approved |
| OPS-15 | opshell.go (the rail label; the page's h1 uses the same row) | Architecture | approved |
| OPS-16 | templates/ops_index.html | Choose a page. | approved |

## Shared parts

| id | file | text | status |
|---|---|---|---|
| OPS-17 | templates/opparts.html (the search form's screen-reader submit) | Search | approved |
| OPS-18 | templates/opparts.html | Clear the search | approved |
| OPS-19 | templates/opparts.html (the pagination's aria-label) | Pages | approved |

## Dashboard

| id | file | text | status |
|---|---|---|---|
| OPS-20 | templates/ops_dashboard.html | Who uses <brand>, what they do, and whether everything is running. | approved |
| OPS-21 | opdashboard.go | Everything is running. | approved |
| OPS-22 | opdashboard.go | 1 thing needs attention | approved |
| OPS-23 | opdashboard.go | <n> things need attention | approved |
| OPS-24 | opdashboard.go | Box <box> has stopped reporting. | approved |
| OPS-25 | opdashboard.go | The fleet summary is <age> old. Box readings may be out of date. | approved |
| OPS-26 | opdashboard.go | Could not read the fleet summary. | approved |
| OPS-27 | opdashboard.go | <service> is down. | approved |
| OPS-28 | opdashboard.go | Alert <rule> is firing on <box>. | approved |
| OPS-29 | opdashboard.go | 1 storage request is waiting for approval. | approved |
| OPS-30 | opdashboard.go | <n> storage requests are waiting for approval. | approved |
| OPS-31 | opdashboard.go | <job> failed on its last run. | approved |
| OPS-32 | templates/opparts.html (heading, and the link label on job items) | Background jobs | approved |
| OPS-33 | opdashboard.go | People | approved |
| OPS-34 | opdashboard.go | <n> active in the last 30 days | approved |
| OPS-35 | opdashboard.go | New people this week | approved |
| OPS-36 | opdashboard.go | New accounts this week | approved |
| OPS-37 | opdashboard.go | +<n> from last week | approved |
| OPS-38 | opdashboard.go | −<n> from last week | approved |
| OPS-39 | opdashboard.go | same as last week | approved |
| OPS-40 | opdashboard.go | Apps | approved |
| OPS-41 | opdashboard.go | +<n> this week | approved |
| OPS-42 | opdashboard.go | none new this week | approved |
| OPS-43 | opdashboard.go | Deploys today | approved |
| OPS-44 | opdashboard.go | across 1 app | approved |
| OPS-45 | opdashboard.go | across <n> apps | approved |
| OPS-46 | templates/ops_dashboard.html | New people, last 30 days | approved |
| OPS-47 | templates/ops_dashboard.html (the hidden table's caption) | New people each day, last 30 days | approved |
| OPS-48 | templates/ops_dashboard.html | Day | approved |
| OPS-49 | templates/ops_dashboard.html | New people | approved |
| OPS-50 | templates/ops_dashboard.html (the chart axis's last label; the first is the date, 2 Jan format) | Today | approved |
| OPS-51 | templates/ops_dashboard.html | Newest people | approved |
| OPS-52 | templates/ops_dashboard.html | All people | approved |
| OPS-53 | templates/ops_dashboard.html | Person | approved |
| OPS-54 | templates/ops_dashboard.html | Account | approved |
| OPS-55 | templates/ops_dashboard.html | Joined | approved |
| OPS-56 | templates/ops_dashboard.html (no account, no app; the People, Accounts and Activity pages reuse it) | none | approved |
| OPS-57 | templates/ops_dashboard.html | No one has signed up yet. | approved |
| OPS-58 | templates/ops_dashboard.html | Latest activity | approved |
| OPS-59 | templates/ops_dashboard.html | All activity | approved |
| OPS-60 | templates/ops_activity.html (the dashboard's Latest activity used it until fleet-activity-grouping) | When | approved |
| OPS-61 | templates/ops_dashboard.html (Activity reuses it) | Who | approved |
| OPS-62 | templates/ops_activity.html (the dashboard's Latest activity used it until fleet-activity-grouping) | What | approved |
| OPS-63 | templates/ops_dashboard.html (Activity reuses it) | App | approved |
| OPS-64 | templates/ops_dashboard.html | Nothing has happened yet. | approved |
| OPS-65 | templates/ops_dashboard.html | All boxes | approved |
| OPS-66 | templates/ops_dashboard.html | Box | approved |
| OPS-67 | templates/ops_dashboard.html | Status | approved |
| OPS-68 | templates/ops_dashboard.html | Region | approved |
| OPS-69 | templates/ops_dashboard.html | Load | approved |
| OPS-70 | templates/ops_dashboard.html (the dashboard's column; Boxes carries OPS-147) | Last report | approved |
| OPS-71 | templates/ops_dashboard.html | No box has published a reading yet. | approved |
| OPS-72 | opdashboard.go (status word) | Healthy | approved |
| OPS-73 | opdashboard.go (status word) | Busy | approved |
| OPS-74 | opdashboard.go (status word) | Silent | approved |
| OPS-75 | opdashboard.go (status word) | Stale | approved |
| OPS-76 | opdashboard.go (a box with no load word or region) | unknown | approved |
| OPS-77 | templates/opparts.html | Job | approved |
| OPS-78 | templates/opparts.html | Last ran | approved |
| OPS-79 | templates/opparts.html | Note | approved |
| OPS-80 | jobs.go (job status word) | OK | approved |
| OPS-81 | jobs.go (job status word) | Failed | approved |
| OPS-82 | jobs.go (job status word) | Not run yet | approved |

## Job names, first set

One label per background worker. The worker's name is in the file cell.

| id | file | text | status |
|---|---|---|---|
| OPS-83 | jobs.go (StartHostReports) | Host reports | approved |
| OPS-84 | jobs.go (StartAlertWatcher) | Alert checks | approved |
| OPS-85 | jobs.go (StartGeoipJobs) | Location data | approved |
| OPS-86 | jobs.go (PublishMovesConsole) | Move records | approved |
| OPS-87 | jobs.go (StartClaimRecoveryPass) | Claim recovery | approved |
| OPS-88 | jobs.go (StartEconomicsPass) | Economics | approved |
| OPS-89 | jobs.go (StartInfraPass) | Architecture | approved |
| OPS-90 | jobs.go (StartScanPass) | Virus scan | approved |
| OPS-91 | jobs.go (StartScanDrain) | Scan queue | approved |
| OPS-92 | jobs.go (StartExpiryPass) | Temporary app expiry | approved |
| OPS-93 | jobs.go (StartPlanLimitsPass) | Plan limits | approved |
| OPS-94 | jobs.go (StartPlanGracePass) | Plan grace | approved |
| OPS-95 | jobs.go (PublishPlansMarker) | Plan switch for boxes | approved |
| OPS-96 | jobs.go (StartRunSweep) | Run cleanup | approved |
| OPS-97 | jobs.go (StartSeedsPass) | Seed cleanup | approved |
| OPS-98 | jobs.go (StartRelay) | Connection relay | approved |
| OPS-99 | jobs.go (StartMailEventPush) | Email events | approved |
| OPS-100 | jobs.go (StartDoorKeyResign) | Door keys | approved |
| OPS-101 | jobs.go (ReportApexSquats) | Apex names | approved |
| OPS-102 | jobs.go (LogPlacementDiscrepancies) | Placement | approved |

## People and accounts

| id | file | text | status |
|---|---|---|---|
| OPS-103 | templates/ops_people.html | Everyone who has signed in and every account. | approved |
| OPS-104 | templates/ops_people.html (the seg-tabs label) | Show | approved |
| OPS-105 | templates/ops_people.html (the tab; the People tab reuses OPS-33) | Accounts | approved |
| OPS-106 | templates/ops_people.html | Search people by address | approved |
| OPS-107 | templates/ops_people.html | Search accounts by name or ID | approved |
| OPS-108 | templates/ops_people.html | Active today | approved |
| OPS-109 | templates/ops_people.html | Active in the last 7 days | approved |
| OPS-110 | templates/ops_people.html | Active in the last 30 days | approved |
| OPS-111 | templates/ops_people.html | Last seen | approved |
| OPS-112 | templates/ops_people.html (the column) | Accounts | approved |
| OPS-113 | templates/ops_people.html | not yet | approved |
| OPS-114 | templates/ops_people.html | Created | approved |
| OPS-115 | templates/ops_people.html | Plan | approved |
| OPS-116 | templates/ops_people.html | Members | approved |
| OPS-117 | templates/ops_people.html | No people match that search. | approved |
| OPS-118 | templates/ops_people.html | No accounts match that search. | approved |

## Activity

| id | file | text | status |
|---|---|---|---|
| OPS-119 | templates/ops_activity.html | All activity across every account, newest first. | approved |
| OPS-120 | templates/ops_activity.html | Filter by kind: <kind> | approved |
| OPS-121 | opactivity.go (activity kind) | Everything | approved |
| OPS-122 | opactivity.go (activity kind) | Deploys | approved |
| OPS-123 | opactivity.go (activity kind) | Sign-ins | approved |
| OPS-124 | opactivity.go (activity kind) | Accounts and invites | approved |
| OPS-125 | opactivity.go (activity kind) | Other changes | approved |
| OPS-126 | templates/ops_activity.html | Showing only <account>. | approved |
| OPS-127 | templates/ops_activity.html | Show all accounts | approved |
| OPS-128 | templates/ops_activity.html | Newest | approved |
| OPS-129 | templates/ops_activity.html | Older | approved |
| OPS-130 | templates/ops_activity.html | No activity matches these filters. | approved |

## Stored audit text

OPS-131 to OPS-136 are stored in audit rows at the time of the action, so a later change to the text does not rewrite history.

| id | file | text | status |
|---|---|---|---|
| OPS-131 | opaudit.go (stored in the audit row) | Signed in for the first time | approved |
| OPS-132 | opaudit.go (stored in the audit row) | Signed in | approved |
| OPS-133 | opaudit.go (stored in the audit row) | Invited <address> | approved |
| OPS-134 | opaudit.go (stored in the audit row) | Joined <account> by invitation | approved |
| OPS-135 | opaudit.go (stored in the audit row) | Created the account <name> | approved |
| OPS-136 | opaudit.go (stored in the audit row) | Deleted the account <name> | approved |

## Page subheads and the moved pages

| id | file | text | status |
|---|---|---|---|
| OPS-137 | templates/ops_boxes.html | Every box, its apps, and the platform's background jobs. | approved |
| OPS-138 | templates/store_approvals.html | Object storage requests waiting for a decision. | approved |
| OPS-139 | templates/metrics.html | How each box is doing and how quickly this console responds. | approved |
| OPS-140 | templates/economics.html | Platform costs and revenue. | approved |
| OPS-141 | templates/economics.html (the seg-tabs label) | Economics sections | approved |
| OPS-142 | templates/economics.html | Overview | approved |
| OPS-143 | templates/economics.html (the tab) | Accounts | approved |
| OPS-144 | templates/economics_accounts.html | Filter by free-tier position: <position> | approved |
| OPS-145 | templates/architecture.html | The deployment's parts and connections. | approved |
| OPS-146 | templates/ops_boxes.html (the Hosts table's meter column) | Memory | approved |
| OPS-147 | templates/ops_boxes.html | Last report | approved |
| OPS-148 | templates/ops_activity.html (the Activity filter line's name for a deleted account) | <account> (deleted) | approved |

## Job names, second set

Labels for the five workers registered since the first set was drawn (2026-10-26). If registerClaimWorkers names another worker when Task 7 starts, add a row the same way and send it through the Luna pass before Task 7 writes it.

| id | file | text | status |
|---|---|---|---|
| OPS-149 | jobs.go (StartBillingSyncPass) | Billing sync | approved |
| OPS-150 | jobs.go (StartLifetimesCutoverWatch) | Lifetime switch check | approved |
| OPS-151 | jobs.go (StartLifetimeRecoveryPass) | Lifetime recovery | approved |
| OPS-152 | jobs.go (StartIncarnationMigrationPass) | Incarnation migration | approved |
| OPS-153 | jobs.go (StartEgressReport) | Outbound transfer report | approved |

## Task 9 review fix

Controller ruling 2026-10-27 (approved by controller ruling): OPS-154
mirrors OPS-26. A one-string Luna check (`gpt-5.6-luna`) kept the text
as written. It shows in the dashboard's callout (linking to Boxes), in
place of the dashboard's Boxes rows, and in place of the Hosts table on
Boxes, whenever the box reports could not be listed or read.

| id | file | text | status |
|---|---|---|---|
| OPS-154 | opdashboard.go (the callout item; the dashboard's Boxes section and Boxes show the same line) | Could not read the box reports. | approved |
