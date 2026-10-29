# Regional domains (#447): copy record

Every person-facing string the regional domains plan writes (spec
`docs/superpowers/specs/2026-10-28-regional-domains-447-design.md`, plan
`docs/superpowers/plans/2026-10-28-regional-domains-447.md`): the CLI help
and output of `carlos domains placements`, the refusals a member sees from
the placements door and the doors it changes, the operator lines of the
release floor and `carlos add`, and the CLI page section. Diagnostics, log
lines and JSON keys (the GET's `reason` values among them) are not copy and
are not here.

The rules:

- Approval: every row is `approved`. approved by: Luna pass 3, 2026-10-29,
  Paul's delegation for large decks (`LUNA-COPY-REVIEW-REGIONAL-DOMAINS.md`,
  pass 3, applied verbatim). A row that changes now goes back through the
  review.
- RD-46 came after that pass (whole-branch review R1 P2-2: the state
  detail of a regional domain on the domain list, the per-host GET and the
  settings page). It had its own single-row Luna pass and is `approved`
  (approved by Luna, 2026-10-29, single-row pass after the whole-branch
  review; applied verbatim; `LUNA-COPY-REVIEW-REGIONAL-DOMAINS.md`).
- Every row started `draft`. The implementing tasks write the draft text
  into code so the branch works end to end. The copy task (plan Task 11)
  runs the review: a Luna pass on Paul's house rules, then Paul's approval
  (or his delegation to Luna, as for the region labels deck). Approved text
  replaces the draft here verbatim, the row becomes `approved`, and the copy
  task swaps it into the file the row names. The gate
  `approved_regional_domains_copy_test.go` (added by Task 11) then fails
  unless every row is approved and its text is in its file.
- No em dashes. A full stop and a new sentence instead, continuing in lower
  case in CLI and console strings. Docs prose keeps the CLI page's sentence
  case.
- Neutral names only in examples: shop, example.com, example.net.
- In a Go file a row is one string literal, or one `fmt.Sprintf`,
  `fmt.Errorf` or `errors.New` format, with a format verb where the row has
  a `<placeholder>`. A row inside a multi-line usage block is matched with
  whitespace collapsed (runs of spaces and newlines read as one space).
- A table cell is one line; a paragraph break is written `\n\n`. In
  `docs/site/cli.md` each paragraph of a row is one line.
- Ids are never renumbered.

Placeholders: `<host>` the domain; `<instance>` an instance hostname;
`<region>` a region as the member named it; `<route>` the route a single
domain points at; `<box>` a server's label; `<release>` a release tag;
`<floor>` the regional floor, as `v0.31.0`; `<channel>` a system channel;
`<target>` a release a system update or rollback would move to; `<n>` a
count.

## CLI help (domains_cli.go)

| id | file | text | status |
|---|---|---|---|
| RD-1 | domains_cli.go (a fragment of the usage text); the synopsis is syntax, not copy, so it carries no full stop (controller ruling) | placements --app <a> [--set <region>=<instance>]... [--wildcard] [--catchall] [flags] <hostname> without --set, shows which instance serves the hostname in each region, whether it is ready, and the addresses to point DNS at. with --set, makes the hostname a regional domain. each region serves it from the instance named for it, and a request is never sent to another region. give the whole set every time. --wildcard and --catchall take effect only when the domain is created. | approved |
| RD-2 | domains_cli.go | give the region and the instance that serves the hostname there, as region=instance. repeat this for each region | approved |
| RD-3 | domains_cli.go | use one wildcard certificate for the domain. set it only when the domain is created. it needs a CNAME. the message says which CNAME is missing | approved |
| RD-4 | domains_cli.go | also serve every one-label name under the domain from the same instances. set it only when the domain is created. it requires --wildcard | approved |

## CLI output (domains_cli.go)

| id | file | text | status |
|---|---|---|---|
| RD-5 | domains_cli.go | REGION\tINSTANCE\tREADY\tADDRESSES | approved |
| RD-6 | domains_cli.go | <host> is a regional domain. each region serves it from its own instance. | approved |
| RD-7 | domains_cli.go | <host> is served from <route>. | approved |
| RD-8 | domains_cli.go | point DNS for <host> at the addresses of the ready regions, with latency-based routing. | approved |
| RD-9 | domains_cli.go | no server in this region serves <instance> yet. | approved |
| RD-10 | domains_cli.go | the servers here run a release too old for regional domains. | approved |
| RD-11 | domains_cli.go | no fixed address is published for this region. | approved |
| RD-12 | domains_cli.go | not every server has reported. try again in a few minutes. | approved |
| RD-13 | domains_cli.go | the domain was just created. wait for every server to report. this takes up to five minutes. | approved |
| RD-14 | domains_cli.go | another route already uses this hostname, so no region is ready. | approved |
| RD-15 | domains_cli.go | <host> now serves from one instance in each of <n> regions. | approved |
| RD-16 | apimode.go | this console does not support regional domains yet. | approved |
| RD-42 | domains_cli.go | write each --set as region=instance, like uk=shop-uk.example.net | approved |
| RD-43 | apimode.go | prove you control <host> first. add this TXT record, then run the same command again. | approved |

## Console refusals a member sees

| id | file | text | status |
|---|---|---|---|
| RD-17 | internal/console/apiplacements.go | give between one and eight placements, one per region. | approved |
| RD-18 | internal/console/apiplacements.go | <region> is named twice. give one instance per region. | approved |
| RD-19 | internal/console/apiplacements.go | <instance> is named for two regions. give a different instance in each region. | approved |
| RD-20 | internal/console/apiplacements.go | <instance> is not an instance of this app in <region>. | approved |
| RD-21 | internal/console/apiplacements.go | <host> is already attached to this app as an ordinary domain. detach it first, then set its placements to attach it again as a regional domain. | approved |
| RD-22 | internal/console/apiplacements.go | could not check every server just now. try again in a few minutes. | approved |
| RD-23 | internal/console/apiplacements.go | <box> runs <release>, which cannot serve regional domains. try again when every server runs <floor> or later. | approved |
| RD-24 | internal/console/apiplacements.go | the placements changed while this request ran. try again. | approved |
| RD-25 | internal/console/apiplacements.go | regional domains are not available on this console yet. | approved |
| RD-26 | internal/domains/claims.go | this is a regional domain. carlos domains placements is the only way to change where it is served, and its wildcard and catch-all settings are fixed when it is created. to change those, detach it first, then set its placements again. | approved |
| RD-27 | internal/console/apex.go | <host> is a regional domain, so it cannot also be an instance's hostname. choose another name. | approved |
| RD-28 | internal/console/apidomains.go | a catch-all on <host> would cover a regional domain under it, so it cannot be turned on. | approved |
| RD-29 | internal/console/domaincatchall.go | an instance catch-all cannot cover a regional domain. | approved |
| RD-40 | internal/console/apiplacements.go | given a regional domain | approved |
| RD-41 | internal/console/apiplacements.go | <box> does not say which release it runs. try again when every server runs <floor> or later. | approved |
| RD-44 | internal/console/apiplacements.go | <host> is a regional domain. carlos domains placements shows the addresses to point DNS at for each region. | approved |
| RD-45 | internal/console/apiplacements.go | servers on the <channel> channel are moving to <release>, which cannot serve regional domains. try again when they move to <floor> or later. | approved |
| RD-46 | internal/console/apiplacements.go | a regional domain is ready region by region. carlos domains placements shows whether each region is ready. | approved |

## Release floor (operators: internal/release, internal/console, system.go)

| id | file | text | status |
|---|---|---|---|
| RD-30 | internal/console/regionalfloor.go | <channel> runs <release>. this deployment has a regional domain, so it must run <floor> or later. <target> is not one. to move the channel there anyway, pass --allow-below-regional-floor | approved |
| RD-31 | internal/console/regionalfloor.go | moving to <target> below <floor> on <channel> with --allow-below-regional-floor: servers on that channel cannot read regional domains and stop serving them | approved |
| RD-32 | internal/release/layoutintent.go | allow a release below <floor> while regional domains exist. servers running that release stop serving them | approved |

## carlos add (operators, cli.go)

| id | file | text | status |
|---|---|---|---|
| RD-33 | cli.go | <host> belongs to a regional domain, so it cannot be a route here. detach the domain first. | approved |
| RD-34 | cli.go | could not read the domain claim for <host>, so the regional domain check was skipped. | approved |

## CLI page (docs/site/cli.md)

| id | file | text | status |
|---|---|---|---|
| RD-35 | docs/site/cli.md | One domain, one instance per region | approved |
| RD-36 | docs/site/cli.md | A regional domain is served in each region by that region's own instance of the app. A request that reaches a server in one region is answered there and never sent to another region. If that region's instance is not running, the request gets a 503. | approved |
| RD-37 | docs/site/cli.md | `--set` gives the whole set each time, one `region=instance` per region. Without `--set`, the command shows each region's instance, whether it is ready, and the addresses where its servers answer. Once every region you named is ready, point DNS for the domain at those addresses with latency-based routing. | approved |
| RD-38 | docs/site/cli.md | A regional domain has to be new. A hostname already attached as an ordinary domain is refused, and so is one that a catch-all already covers. To make an attached hostname regional, detach it first, then set its placements again. `--wildcard` and `--catchall` are set when the domain is created and cannot be changed afterwards. To change them, detach it first, then set its placements again. | approved |
| RD-39 | docs/site/cli.md | Each instance stays separate, with its own data, backups and hostname. Path prefixes, static sites and fleet placements are not supported on a regional domain. | approved |
