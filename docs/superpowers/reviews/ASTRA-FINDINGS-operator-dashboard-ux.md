# Carloku operator dashboard — UX review

**The dashboard tells you that Carloku exists, how much activity there is, and whether parts of it are working. It does a poor job of telling you where the business is going, which customers need your attention, and what to do next.**

The encouraging finding is how much of the underlying data already exists. In particular, Billing is substantially further along than the dashboard suggests. The biggest opportunity is to connect information that the console currently presents on separate pages.

I would make three changes first.

1. Make every attention item explain the problem and offer a next step.
2. Give every account and app a permanent operator page, linked from everywhere it appears.
3. Put customer profitability, activation and retention on the dashboard, backed by the existing Billing and Economics work.

There is also a significant problem with how the Economics model accounts for S3 requests, which I would address before relying on its margins for pricing decisions.

## Scope of this review

I reviewed both supplied screenshots and the implementation on amadan's locally available `origin/main`, revision `2552d7299`, dated 12 December 2026. The working checkout is 424 commits behind that revision and predates several features visible in the screenshots, including the billing tile and the restore-verification alerts.

All line references below refer to that newer revision. Paths are relative to `internal/console/` unless otherwise specified. I have distinguished what the code supports from what the screenshots establish about the running deployment. I made no changes and did not access production.

---

## 1. Verdict on your six observations

| Your observation | Verdict | What I would change |
|---|---|---|
| There aren't enough leading indicators | **Yes** | Replace the emphasis on lifetime totals with activation, repeat use, revenue at risk, cost growth and capacity. |
| Will I make money on customers? | **Partially answered already** | Billing has historical per-account margins. Add a forward-looking estimate, cost breakdown and loss-making account list. |
| There's nowhere to see accounts and apps | **Accounts are buried. The app directory is missing.** | Give Accounts and Apps first-class navigation and their own detail pages. |
| I can't quickly see what someone shipped or their spend | **Yes** | Link activity to the actual app, its public addresses, releases, usage and account economics. |
| I don't know what to do when something needs attention | **Yes, and the platform already knows much of the answer** | Reuse the alert notification explanations, add incident context and give each item an explicit action. |
| Two jobs say “Not run yet” indefinitely | **Yes, the display is ambiguous** | Show why each job is waiting, when it last checked, and whether it is overdue. |

The distinction on the second and third points matters. There is useful functionality that you have effectively been unable to discover through the dashboard. That is a product problem in itself.

---

## 2. What the dashboard should be for

You have two jobs when you open this page.

- **Running the platform.** Is anything broken, about to break, or waiting for me?
- **Running the business.** Are people getting value, coming back, paying, and costing less than they pay?

The current dashboard gives both jobs some space, but neither a complete answer.

The six headline figures are People, New people this week, New accounts this week, Apps, Deploys today and Paying accounts. The first five come from `opdashboard.go:196–217`. The sixth is appended when billing is enabled at `opdashboard.go:421–430`.

In the screenshot, **54 people** is the most visually prominent figure. **7 paying accounts** is the last figure in the row.

For a founder running a small PaaS, I would reverse that emphasis.

### Suggested dashboard order

| Section | Contents |
|---|---|
| **Needs attention** | Incidents, urgent customer problems, decisions awaiting you |
| **Business** | Monthly recurring revenue, paying accounts, estimated contribution, revenue at risk |
| **Adoption** | New accounts, first deployments, second-week deployments, accounts approaching limits |
| **Customers to look at** | New signups without a deployment, expensive free accounts, falling margins, failed renewals |
| **Recently shipped** | App, account, person, release, public address, when deployed |
| **Platform health** | Capacity, deploy problems, wake performance, backup coverage, job exceptions |
| **More detail** | Links to the complete activity feed, boxes, background jobs and other operator pages |

Keep the full tables on their respective pages. Currently the dashboard renders both the boxes and the entire background job table, which are also available on Boxes (`templates/ops_dashboard.html:66–67`, `templates/ops_boxes.html:85–125`).

The second screenshot illustrates the consequence. A large amount of screen space is devoted to reassuring you that individual maintenance routines have completed. A short summary such as **“28 jobs healthy · 2 idle · View jobs”** would be much more useful.

The numbers in that example are illustrative.

### Keep the existing visual language

The dark theme, compact tables, status pills and clear typography are appropriate. I wouldn't undertake a visual redesign.

There is one distinction worth observing when implementing this. The console styleguide explicitly excludes the operator console (`docs/console-styleguide.md:3–8`). The operator shell already uses Rastrillo and `ops.css` (`templates/opshell.html:17–22`), with reusable list, search, pagination, status and stat components in `templates/opparts.html`.

Use those components and the real operator shell for this work.

---

## 3. Leading indicators

### What is misleading about the existing figures

**Deploys today** counts `promote` and `rollback` audit actions (`opstore.go:56–79`).

That means a day spent repeatedly rolling back a troublesome app can look like a particularly successful day of customer engagement.

**Active people** includes people who were recently seen or signed in (`opstore.go:65–71`). That tells you about console engagement. Someone with an app serving thousands of requests and no reason to visit the console could be a very satisfied customer.

**Apps** counts live database records, including apps that have yet to be deployed (`opstore.go:74`).

The current Billing funnel is useful, but it counts all live accounts, accounts with an app, accounts active in the last 30 days, and paying accounts. It does not follow a particular group of signups through successive milestones (`opbilling_store.go:12–31`, `opbilling_overview.go:488–503`).

I would keep these figures available, with clearer labels, and add the following.

### Recommended indicators

**Data availability**

- **Available** means the existing records support the calculation.
- **Partial** means a useful approximation exists, with specific limitations.
- **New collection** means the proposed figure needs additional instrumentation or history.

| Indicator | What to show | Data availability |
|---|---|---|
| **First deployment** | Accounts that first promoted a build within seven days of joining. Show `N of M`, comparison with the previous cohort and a short trend. | **Available as a proxy.** Join `accounts.created_at` to the earliest `promote` in `audit`. A confirmed successful deployment requires stronger evidence. `opstore.go:72–79,160–174`. |
| **Second-week deployment** | Of accounts that deployed in their first week, how many promoted again on days 8–14? Show the count and proportion. | **Available as a proxy.** Same audit records, grouped by account and time. |
| **Time to first deployment** | Median time from account creation to first promotion, plus a list still waiting after 24 hours. | **Available.** Creation and audit timestamps exist. `store.go:218–237`. |
| **Accounts serving traffic** | Accounts with requests in the past seven days, change against the previous seven, and previously active accounts that went quiet. | **Available.** Edge usage records carry account, app, requests and bytes. `internal/usage/edge.go:15–25`. |
| **Conversion** | Accounts making their first subscription payment within 30 days of signup. Show a cohort trend. | **Available.** Match account creation to subscription payment history. `billingpayments_store.go:19–43`, `billingrevenue.go:17–48`. |
| **Trial or grace ending** | Accounts with a deadline in the next seven days, ordered by deadline, with the consequence and owner. | **Partial.** Plan grace deadlines exist. Stripe subscription status and period end exist. Verify or collect an explicit trial end before presenting a trial countdown. `plangrace_store.go:10–24`, `billingrevenue.go:31–47`. |
| **Approaching plan limits** | Accounts over 80%, over limit, and at ceiling. Name the resource, amount used, limit and reset date. | **Available.** The hourly measurement and nearest-cap calculation already exist. `billingusage.go:10–29`, `opbilling_store.go:34–73`, `plangrace.go:34–42`. |
| **Revenue at risk** | Monthly value of failing renewals and scheduled cancellations, with separate account lists. | **Available.** Billing already identifies both conditions. `billingrevenue.go:156–190`. |
| **Deploy failure rate** | Failed deployment attempts divided by total attempts, seven-day trend, affected apps. | **Partial.** Current rollout reports have attempt, held build and reason. A reliable historical denominator and outcome require new event collection. `apiinstances.go:827–845`, `replicadeploy.go:30–70`. |
| **Wake latency** | Median and p95 wake time, timeout count, slowest affected apps, previous-week comparison. | **Partial.** The activator measures total wake and application spawn time. Aggregate these into durable metrics. `internal/activator/activator.go:2524–2540,2605–2617`. |
| **Box headroom** | Worst available memory and disk, busy boxes, and a short trend by region. | **Available for current readings.** Host reports contain memory, load and free disk. Historical capacity trends need corresponding rollups or retained samples. `templates/ops_boxes.html:90–114`. |
| **Customer cost growth** | Largest absolute increase in estimated cost over comparable seven-day periods, with the main cause. | **Partial.** Daily usage exists. A comparable historical cost series and consistent pricing basis need additional aggregation. `economicspass.go:324–352`, `economicsview.go:244–268`. |
| **Backup coverage** | Instances never tested, failed restore tests, and tests overdue, linked to Backups. | **Available.** The operator Backups page already presents most of this. `fleetbackups_page.go:44–79`. |

### The most important growth metric

If I could add only one chart, it would be **what happened to each week's new accounts**.

An illustrative version would look like this.

| Signup week | Joined | Deployed in week 1 | Deployed again in week 2 | Paid within 30 days |
|---|---:|---:|---:|---:|
| Five weeks ago | 8 | 6 | 4 | 2 |
| Four weeks ago | 5 | 3 | 2 | Still measuring |
| Three weeks ago | 7 | 5 | 3 | Still measuring |
| Two weeks ago | 4 | 3 | Still measuring | Still measuring |
| Last week | 6 | Still measuring | Still measuring | Still measuring |

At Carloku's current scale, the numerator and denominator matter more than a percentage with a decimal point. One customer can materially change the result.

Exclude internal, house and demo accounts from the commercial funnel, while retaining a way to inspect them. The billing code already distinguishes paying, free, sponsored, house and internal accounts (`billingrevenue.go:99–136`). App lifecycle records identify demo and temporary apps (`tempstore.go:23–44`).

I would also add a second retention measure based on serving traffic. A useful, finished application may need very few subsequent deployments.

### A detail that deserves fixing

The dashboard's Boxes table labels a percentage **Load**. The percentage is actually calculated by `memUsedPercent` (`opdashboard.go:315`, `templates/ops_dashboard.html:78–80`).

Meanwhile, both busy and critical fleet load conditions receive the word “Busy”, distinguished by colour (`opdashboard.go:268–277`).

Call the percentage **Memory used**, display **Critical** explicitly, and show disk headroom alongside it. The status should remain understandable without colour.

---

## 4. Will I make money on this customer?

This is the most important business question in the brief, and the answer is more developed in the code than you might reasonably expect from using the dashboard.

### What Carloku already provides

There are effectively two different financial products in the operator console.

| | Billing | Economics |
|---|---|---|
| Primary question | What are customers paying, and what are we earning? | What does the platform cost to operate under different assumptions? |
| Revenue | Stripe-derived subscription and payment records | Hypothetical pricing scenarios |
| Costs | Economics estimates and scoped platform bills | Metered usage, allocation and rate cards |
| Account view | Last complete month's earnings, costs and margin | Meter quantities, modelled cost, would-be revenue, scenario margin |
| Periods | Daily snapshots and monthly billing history | Month to date, last month, last seven days |

The relevant existing pages are:

- [https://console.carloku.com/fleet/billing](https://console.carloku.com/fleet/billing)
- [https://console.carloku.com/fleet/billing/accounts](https://console.carloku.com/fleet/billing/accounts)
- [https://console.carloku.com/fleet/billing/payments](https://console.carloku.com/fleet/billing/payments)
- [https://console.carloku.com/fleet/economics](https://console.carloku.com/fleet/economics)
- [https://console.carloku.com/fleet/economics/accounts](https://console.carloku.com/fleet/economics/accounts)

Billing already has ARR, MRR, money received, paying accounts, failing renewals, cancellations, an ARR history, payment history and free accounts close to their limits (`opbilling_overview.go:19–30,514–610`).

Its Accounts page already supports sorting by earnings, costs, margin, signup date and proximity to a limit (`opbilling.go:74–92`). It shows accounts in groups and calculates last month's earned revenue and estimated margin (`opbilling.go:115–125,199–217`).

This is a good starting point.

### How the existing per-account margin works

The code currently calculates:

- Recurring earnings from daily subscription snapshots, prorating annual revenue over the month.
- One-off payments less refunds, excluding tax.
- Estimated account costs from Economics, converted to euros.
- Margin as earned revenue minus the estimated cost.

See `opbilling_money.go:338–373,375–471`.

It also correctly refuses to show earnings and margins when daily history does not cover the whole month. The economics completeness check protects against degraded reads, missing days and fallback scenarios (`opbilling_money.go:22–30`).

Keep those safeguards.

The gap is that this answers a retrospective question. You want to know whether a customer who has just signed up, deployed an application and started using resources is likely to become profitable.

Waiting until the end of their first complete calendar month is too late.

### What I would put on the account page

**An illustrative account economics panel**

| | Last complete month | Current monthly estimate |
|---|---:|---:|
| Recurring revenue | €20.00 | €20.00 |
| One-off revenue | €12.00 | — |
| Compute | €3.40 | €5.10 |
| Storage | €0.80 | €1.10 |
| Object storage requests | Unknown | Unknown |
| Internet transfer | €1.20 | €2.90 |
| Email | €0.30 | €0.60 |
| PDF and media | €0.10 | €0.20 |
| Payment fees | €0.75 | €0.75 |
| **Known recurring costs** | **€6.55** | **€10.65** |
| **Recurring contribution before unmeasured costs** | **€13.45** | **€9.35** |

*Illustrative figures only. One-off revenue and its associated costs should be reconciled separately.*

Underneath the table:

> **This account's estimated monthly cost has increased by €4.10.** Compute and outbound traffic explain most of the increase. At the current plan price there is €9.35 left before unmeasured and shared costs.

Then show which apps and resources account for that increase.

This gives you a concrete pricing decision. You can see whether the account comfortably fits its plan, is approaching break-even, or needs attention.

### What can actually be attributed today?

| Cost category | Existing data | What is missing |
|---|---|---|
| **Compute** | CPU core-hours, memory GB-hours, instance-hours and per-box account allocation. The model distributes box and EBS cost according to CPU, memory or a blend. `economicspass.go:470–475`, `internal/economics/compute.go:29–65`. | Expose the calculation by account and app. Keep unused box capacity separate. Show the cost of the next capacity increase separately from allocated cost. |
| **Storage** | Daily app-level deployment-bucket and tenant-store bytes. `internal/usage/storage.go:3–20`, `economicspass.go:628–645`. | Surface unswept stores and distinguish measured storage from incomplete coverage. Add any separately billed backup, replication or storage-class costs that the current model misses. |
| **S3 requests** | SDK request attempts by operation and key class, plus console request and job counters. `internal/s3meter/meter.go:1–22,41–71`, `perfs3.go:11–39`. | Durable per-account and per-app operation counts, split by billable request class. Reconcile direct tenant-store access and shared platform requests. |
| **Egress** | Account and app request counts, outbound bytes, and the subset served across regions. `internal/usage/edge.go:15–25`, `economicspass.go:532–549`. | Expose effective rate and customer contribution to regional transfer cost. Preserve the existing distinction between customer egress and absorbed backhaul. |
| **Email** | Daily per-sender, app and account sends, deliveries, bounces, complaints and rejects. `store.go:305–315`. | Apply a provider cost model and capture separately billed components where needed. |
| **PDF** | Account, app, render outcome, duration, input and output bytes. `store.go:382–397`. | Derive a cost per render or worker-second, calibrated against actual worker costs. |
| **Media** | Settled weighted allowance minutes and workload weights. `internal/mediajobs/metering.go:12–23,79–81`. | Translate allowances or actual worker consumption into infrastructure cost. |
| **Domains** | Purchases, customer amount, currency, registration, expiry and renewal state. The registrar is consulted at quote time. `domainstore.go:221–250`, `domainbuy.go:60–80`. | Retain actual wholesale registration and renewal costs against each transaction. The customer purchase amount cannot establish the domain margin. |
| **Payment processing** | Payment records include fees, settlement currency, tax, account and transaction references. `billingpayments_store.go:19–43`. | Attribute matched fees in the customer contribution calculation. Display unmatched fees separately. |

Do not double-count PDF and media worker costs if the same worker compute has already been allocated elsewhere.

### A significant problem with S3 request costing

This deserves its own finding.

The Economics page explicitly presents a line called **S3 requests**, calculated from `requests_1k` (`templates/economics.html:163–177`).

However, the sweep populates that meter from the edge HTTP request count:

```go
mm[usage.MeterRequests1k] += float64(row.Requests) / 1000
```

`economicspass.go:532–540`

The account pricing model then multiplies this count by the request rate (`internal/economics/compute.go:98–103`). The default rate card describes the rate as a PUT-heavy S3 request blend (`internal/economics/scenario.go:131–145`).

These are different quantities.

An application serving a million cached HTTP requests might make very few S3 requests. A low-traffic application performing constant object-store operations might generate substantial S3 costs.

Meanwhile, the actual S3 meter counts SDK attempts, including retries, by operation and class. The console and host periodically log those counts (`cmd/console/main.go:394–395`, `internal/host/logloops.go:28–29`). The job table has another useful view of console-side S3 requests. None of those counters currently gives Economics a complete per-customer S3 request ledger.

**I would correct this before treating a customer's displayed margin as reliable.**

The immediate fix is to identify the existing request charge honestly as an HTTP-request-based estimate, or remove it from the S3 calculation and mark S3 request cost as unmeasured. The longer-term fix is proper attribution of billable S3 operations.

### There is a second, subtler coverage issue

`economicspass.go:331–351` counts a day as covered when at least one valid source exists for that day. It can be a metrics rollup, an edge day or a storage sweep.

That is useful for overall coverage, but it cannot establish that every meter for every customer was present. A valid metrics report from one box can coexist with missing data from another.

The customer economics page should report coverage by cost category, with explicit **Unknown**, **Incomplete** and **Estimated** states.

### Keep three financial figures distinct

1. **Customer contribution** — earned revenue less attributable infrastructure and payment costs.
2. **Customer contribution after shared costs** — an explicitly labelled allocation of idle capacity, shared services and other overhead, if you want to examine that.
3. **Platform cash after costs** — settled receipts less fees, refunds and the scoped platform bill.

The existing Economics implementation already maintains idle box costs separately (`economicsview.go:539–565`). Billing already has a separate platform cost calculation (`opbilling_money.go:47–68`).

Preserve that distinction. A customer can cover the additional cost of serving them while the platform as a whole remains unprofitable.

### Forecasting

For a new account I would show:

- Its current recurring plan value.
- Estimated monthly infrastructure cost at its recent usage rate.
- The difference, in euros and as a percentage where revenue is positive.
- The most expensive resource.
- How many days of usage informed the estimate.

Use complete days, show a low-confidence state for very new accounts, and avoid extrapolating one-off events such as a domain purchase or an initial bulk import as recurring activity.

The platform already writes durable month-to-date meter statements (`internal/usage/statement.go:14–26`). Build a daily cost history from the underlying usage records and retain the rate-card version used for each estimate. Otherwise, changing a pricing assumption can look like a change in customer behaviour.

Do this work in the background. The billing sync was specifically introduced to remove expensive Economics reads from page requests, with a cold flagship read previously costing around 1,300 bucket requests (`opbilling_sync.go:14–36`).

---

## 5. Accounts and apps

### What exists today

There is a general accounts list here:

[https://console.carloku.com/fleet/people?show=accounts](https://console.carloku.com/fleet/people?show=accounts)

It is the second tab under **People and accounts**. It supports searching by account name or ID (`oppeople.go:82–99`) and lists creation date, plan, apps and members (`templates/ops_people.html:14–22`).

What happens when you click an account is the real problem.

| Starting point | Where the account link goes |
|---|---|
| People and accounts | Filtered activity |
| Person detail | Filtered activity |
| Billing accounts | Filtered activity |
| Activity | Filtered activity |
| Economics accounts | Account name displayed as text |

References: `templates/ops_people.html:21`, `templates/ops_person.html:19,29`, `opbilling_overview.go:223–227`, `templates/ops_activity.html:22–32`, `templates/economics_accounts.html:96–108`.

The account has no real destination.

There is also an Apps table on Boxes, but this uses the publicly named, opted-in fleet entries. It explicitly reports additional unnamed apps (`templates/ops_boxes.html:49–68`). It cannot serve as the operator's complete app inventory.

Architecture is useful for understanding infrastructure and request paths (`archpage.go:1–13`). Metrics and `carlos status --instances` help identify live resource consumption. Sleeping instances can be absent from the latter by design (`apistatusinstances.go:34–56`).

None is a substitute for an app directory.

### Proposed navigation

I would make the following destinations independently discoverable in the existing operator rail.

- Dashboard
- **Accounts**
- **Apps**
- People
- Activity
- Billing
- Economics
- Boxes
- Metrics
- Alerts
- Backups
- Protection
- Storage requests
- Architecture
- Legal

The navigation is already centralised in `opshell.go:34–49`, and rendered by `templates/opshell.html:43–48`. Route registration has moved from `server.go:2171–2174` into `routedecls.go:114–203`.

### Accounts directory

Proposed route: `/fleet/accounts`

| Column | Contents |
|---|---|
| Account | Name, smaller stable ID, linked to account detail |
| Owner | Address linked to person detail, with additional owners indicated |
| Plan | Plan, packs, free, sponsored, house or internal |
| Apps | Deployed / total, linked to this account's apps |
| Last deployment | Relative time, exact time available |
| Monthly revenue | Current recurring value |
| Estimated monthly cost | Recent cost estimate, with coverage |
| Contribution | Revenue less estimated attributable cost |
| Attention | Payment, grace, capacity or operational problems |

**Filters:** paying, free, sponsored, house, internal, no deployments, approaching a limit, in grace, failing payment, cancelling, negative contribution.

**Sorts:** newest, last deployment, highest cost, fastest cost increase, lowest contribution, next deadline.

**Search:** account name, ID, owner address, app name and hostname.

Make **lowest contribution** particularly easy to select. The existing Billing margin sort is highest first (`opbilling.go:214–245`), meaning the customers most likely to require intervention are at the bottom.

The existing account query already joins the accounts, plans, apps and memberships tables (`opstore.go:114–136`). Memberships hold the owner role (`store.go:226–246`). Billing facts supply the payment and plan information.

The additional work is predominantly joining data and making it navigable.

### Account detail

Proposed route: `/fleet/accounts/{sqid}`

This should become the page you open whenever you want to understand a customer.

**Header**

Account name, stable ID, owner addresses, joined date, plan, payment state, next renewal or lapse.

**Business summary**

Monthly recurring value, last month's earnings, estimated current costs, contribution, trend and closest plan limit.

**Apps**

Every app, including undeployed and sleeping apps, with its live address, region, last release and attributable usage.

**Further sections**

- Recent activity.
- Domains and upcoming renewals.
- Payments and refunds.
- Resource limits and grace deadlines.
- Open incidents.
- Members and roles.

Use the account ID for joins. Display names are explicitly non-unique (`store.go:226–237`).

### Apps directory

Proposed route: `/fleet/apps`

| Column | Contents |
|---|---|
| App | Name linked to app detail |
| Account | Linked account |
| Public address | Clickable canonical hostname, with additional domains indicated |
| State | Serving, sleeping, deploying, held, undeployed or unknown |
| Release | Currently serving build and latest shipped build if different |
| Last deployment | Time and actor |
| Region | Region or fleet |
| Usage | Recent requests and outbound transfer |
| Cost | Attributable cost where known |

**Filters:** account, plan, region, recently shipped, never deployed, deployment held, inactive, high traffic, high cost, temporary, expiry approaching.

**Sorts:** latest deployment, newest app, most requests, largest storage, highest cost.

Some of the underlying data is already neatly represented in existing customer-facing structures:

- App URL, deployment verdict, region and expiry — `server.go:2914–2932`.
- Routes, domains and channels — `view.go:32–45`.
- Release version, build time, kind and description — `view.go:483–500`.
- Public hostname, channel, observed version and status — `overview.go:303–331`.
- Temporary, linked, demo and deleted app states — `tempstore.go:23–44`.
- Per-instance traffic, where usage attribution is active — `apiusage.go:20–32,59–83`.

The operator view should reuse the underlying reads and calculations, with its own operator-only access checks.

Avoid making hundreds of individual bucket calls when listing apps. Use a background inventory or batched snapshot for the directory, and load the more expensive details on the individual app page.

### App detail and public links

Proposed route: `/fleet/accounts/{sqid}/apps/{app}`

The first line should give you the information you wanted when you saw a deploy in Activity.

> **example-app** · Example account · Hosted  
> **Open live app ↗** · View domains · View releases · View activity

Then show:

- Release description, build kind, build time and deployed version.
- Latest shipped build and the person who shipped it.
- Public hostnames and custom domains, including certificate state.
- Instances, region, channel and deployment status.
- Traffic, storage, compute and estimated cost.
- Relevant incidents and recent deployment problems.

There is an important distinction between **latest shipped**, **promoted** and **actually serving**. The existing `DeploymentStatus` explicitly distinguishes observed route versions from channel pointers (`deploymentstatus.go:11–38`). Keep that distinction visible, including mixed or unknown versions.

For a sleeping app, opening its public URL may wake it. Make that a deliberate click. There is no need to probe every customer app when rendering the directory.

For an undeployed, private or unavailable app, explain why there is no public link.

### Fix the activity feed as part of this

Today the dashboard groups activity by person, and compresses the app column to a string containing the most recent app and the count of other apps (`opactivity_group.go:198–208,234–259`).

The template renders that string as plain text (`templates/ops_dashboard.html:58–61`).

Preserve the account and app identifiers through that grouping so it can produce a real link. The recent app can belong to a different account from the person's latest activity, so deriving the target from the latest row alone would be unreliable.

I would also add a dedicated **Recently shipped** list. The most recent deployment by each app is more useful for discovering customer work than the most recent action by each person.

All of these pages should remain read-only operator views. Seeing that an app exists should not confer customer membership, access to credentials, or permission to operate it.

---

## 6. The attention box

**This is the first thing I would fix.**

The screenshot shows a large amber warning containing a machine-readable identifier and a link labelled Metrics. It tells you something is wrong but makes you responsible for knowing the alerting implementation well enough to interpret it.

The code already contains a much better explanation.

### The specific alert in your screenshot

`verify_unverified` means a nightly restore test could not run for an instance's copy for three consecutive nights (`alertpages.go:193–200`).

The alerting package already has a title, an explanation of the consequence and advice about what to do (`internal/alerting/ruletext.go:79–83`).

It even has a dictionary of specific reasons, including an instance moving, an assignment missing, storage being unavailable or the nightly run running out of time (`internal/alerting/ruletext.go:127–144`).

The notification engine knows how to decode and include those reasons (`alertengine_pass.go:456–472`).

The dashboard discards nearly all of that context. Its `FiringAlert` contains only the box, rule and start time (`alertnow.go:18–22`). The attention builder then produces the generic line seen in your screenshot (`opdashboard.go:121–125`).

### What I would show instead

For the supplied example, assuming no additional reason is available:

> **Restore test hasn't run for three nights** · Warning  
>  
> One instance's backup could not be tested. The live application is unaffected, but we don't know whether its backup would restore successfully.  
>  
> **Affected:** [App] · [Account] · [Instance]  
> **Reason:** Not available from the latest report  
>  
> **Review restore test** · Acknowledge · Snooze until tomorrow

When the reason is known, make the advice specific.

| Reported reason | Recommended explanation and action |
|---|---|
| Instance moving or recreated | The next scheduled test may clear this. Check whether the move has finished. |
| Nightly run ran out of time | Review restore-test coverage and capacity for this box. |
| Nothing replicated | Check the instance's backup and replication state. |
| No test assignment | Review the instance's restore-test assignment. |
| Storage unavailable | Review storage availability and affected backups. |
| Restore error | Investigate the failed restore and follow the recovery runbook. |

The screenshot alone cannot tell us which of those reasons applies.

The existing Backups page already has restore-test coverage, boxes requiring attention, missing records and failed tests (`fleetbackups_page.go:44–79`). Make that the natural destination for this alert, with an incident-specific view and the affected instance selected.

There is also a useful existing deep-link mechanism in alert history. A link can address a particular incident even if it is older than the most recent displayed incidents (`alertpages.go:968–995`, `templates/ops_alerts_history.html:15–23`). Notifications already construct that link (`alertnotify.go:976`).

### Review of every current attention item

The complete set is defined in `opdashboard.go:94–155`.

| Item | Current experience | Recommended primary action |
|---|---|---|
| **Box stopped reporting** | Names the box and links to its row. Reasonably good starting point. | **Inspect box.** Add last heartbeat, region, affected instances and the first diagnostic step. |
| **Box reports unreadable or incomplete** | Same generic message for a partial read and a complete failure. | **Review missing reports.** Explain which reports are unavailable, when they were last read, and whether the rest of the fleet is visible. |
| **Fleet summary unreadable** | No link at all. | **Check fleet reporting.** Show the last successful read and the relevant reporting job or diagnostic page. |
| **Fleet summary stale** | Reports the age and links to Boxes. | **Inspect status publisher.** Show expected frequency, last good publication and which data is now unreliable. |
| **Service down** | Names the service and links to Boxes, whose service section displays another status word. | **Investigate service.** Show the affected capability, duration, available diagnostics and recovery runbook. |
| **Firing alert** | Raw rule name and a general Metrics link. | **Review incident.** Use the alert's title, consequence, reason, severity, affected resource and rule-specific recovery guidance. |
| **Storage approval waiting** | Count and a link to the approval queue. This is the closest to a complete action. | **Review request.** Add the account, oldest waiting time and application reason. |
| **Background job failed** | Job name and a link to the top of the jobs table. | **Inspect failed run.** Link directly to the job, show the error, last success, next retry and consequence. |

Storage applications already carry the applicant, application time and note (`internal/objstore/entitlement.go:44–56`). The dashboard currently reduces the applications to a count (`opboxes.go:52–66`).

### The common item structure

Every item should answer six questions:

1. **What happened?** A plain-language title.
2. **Why does it matter?** Customer impact, financial impact or loss of visibility.
3. **Who is affected?** Account, app, instance, service or box.
4. **How long has it been happening?** First seen and latest observation.
5. **What should I do?** One primary action, with a runbook when necessary.
6. **Have I dealt with it?** Acknowledgement, snooze or resolved state.

The current data structure is limited to five strings for constructing a sentence and link (`opdashboard.go:54–57`). I would replace it with a structured item carrying a stable identity, severity, resource identifiers, timestamps, explanation and action.

For alert-derived items, extend the existing alert projection. Incident records already have IDs, severity, opening time, affected members and notification state (`alertstore.go:267–279`).

### Two additional problems with the current callout

#### It can say everything is running when the console doesn't know

The empty state says **“Everything is running.”** (`opdashboard.go:40,377–386`).

An unknown alert projection produces no alert items. A failed storage queue read is logged and can leave the pending count unavailable (`opdashboard.go:483–491`). A fleet summary that has never been published is deliberately excluded from attention.

That means an empty list is insufficient evidence for the current reassurance.

I would use three distinct states:

- **No problems detected** — all expected checks are current.
- **Some checks are unavailable** — explain which sources are missing or stale.
- **Needs attention** — specific actionable findings.

Architecture already follows a useful pattern of independently degrading each data source and telling the operator what could not be read (`archpage.go:10–13`).

#### Severity is too coarse

Only a down service makes the callout negative. Every other condition is a warning (`opdashboard.go:147–154`).

A failed restore test, an impending capacity problem and a routine storage application should not receive identical prominence.

There is also a coverage gap. `feedAlertsNow` excludes console-generated rules from the dashboard's alert projection (`alertengine_pass.go:646–673`). These include certificate expiry, broken alert delivery, seal-key problems, an unarmed mailer and unhealthy copies (`alertsignals.go:893–896`).

Some conditions are separately reconstructed by the dashboard. Others have no equivalent attention item.

Build the operator inbox from the complete applicable incident set and deduplicate conditions reported elsewhere.

### Acknowledge and snooze

There is already a notification snooze mechanism. It tracks the affected subject while suppressing notifications (`alertengine.go:251–256`, `alertnotify.go:959–964`).

Reuse its semantics.

- **Acknowledge** records that you have seen the incident.
- **Snooze** postpones reminders until a specified time.
- **Resolve** follows the actual condition clearing.
- A materially worsening condition should regain prominence.

Acknowledgement needs new persisted operator state. Existing notification delivery is insufficient evidence that a person has read and understood the alert.

### Should a scheduled agent triage the alerts?

**Yes, as a second step. Fix the attention box first.**

A scheduled agent could be particularly helpful for a one-person operation. Every few hours it could:

- Group related incidents into one explanation.
- Identify alerts that cleared without intervention.
- Flag a warning that has been open for several days.
- Connect a deployment to a subsequent failure.
- Notice trends across backup coverage, costs and capacity.
- Produce a short daily summary of work requiring your judgement.

A scheduled agent should never become the only way to understand an urgent incident. Existing immediate alert delivery should remain in place.

I would first expose the exact same structured attention data through an operator-only read API and CLI command, for example:

```text
carlos system attention --json
carlos system attention --since 6h
carlos system attention show <id>
```

These are proposed commands.

The existing Backups implementation provides a good precedent. Its operator page and CLI JSON are generated from the same view (`fleetbackups_page.go:1–5`). The status-instances API provides an operator-only authentication precedent (`apistatusinstances.go:20–32`).

The agent would need stable IDs, severity, timestamped evidence, affected resources, change history, human-readable guidance and deep links. It should initially have read-only access. Automatic acknowledgement, snoozing, remediation and customer communication are separate authority decisions.

---

## 7. Background jobs

The two “Not run yet” rows in the screenshot are an excellent example of an internal implementation detail leaking into the operator experience.

The job registry has three possible outcomes:

```go
JobNotRun
JobOK
JobFailed
```

It lives in memory and resets when the console restarts (`jobs.go:19–40`).

It already tracks whether a job is running and when it started, but those facts are private to the registry entry and omitted from the public `JobStatus` snapshot (`jobs.go:52–71,277–295`).

A job that has never completed, a job that is waiting for its feature to be enabled, and a job currently running for the first time can therefore look identical.

### Lifetime recovery

The recovery worker checks immediately and then every 60 seconds. It only records a run when the lifetime operation is admitted and the cutover state is on.

See `lifetimes_recovery.go:23–47` and `lifetimes_cutover.go:429–465`.

When the gate is off, the loop can continue indefinitely without entering `jobs.Run`.

There is a separate lifetime switch check, which explains how one row can be healthy while the recovery row has never completed.

**Recommended display when the gate is deliberately off**

> **Lifetime recovery** · Waiting  
> Instance lifetime recovery is switched off. Checked 34 seconds ago. No action needed.

**Recommended display when admission is unexpectedly failing**

> **Lifetime recovery** · Blocked  
> Recovery could not obtain permission to process pending operations. Last successful check 12 minutes ago.  
> **Inspect recovery status**

These are illustrative states. The present job snapshot does not contain enough information to determine which applies on the flagship.

An enabled recovery pass with no pending work should report a successful run with zero items recovered. The pass already queries pending retirements, allocations and migrations (`lifetimes_recovery.go:54–100`).

### Outbound transfer report

The name is misleading.

This worker checks whether an outbound network permission now includes an address held by a fleet box. It has nothing to do with the quantity or cost of customer bandwidth (`egressfleet.go:253–259`).

It checks whether work is due every 30 seconds. A full pass is triggered by an address-generation change or its roughly half-hour backstop, subject to there being relevant permissions or findings to inspect.

With no live allowances, unreadable policies or previous findings, it can legitimately wait indefinitely (`egressfleet.go:378–457`).

I would rename the job **Outbound address checks**.

**Recommended idle display**

> **Outbound address checks** · Idle  
> No outbound address permissions to check. Last checked 18 seconds ago.

If permissions exist:

> **Outbound address checks** · Healthy  
> Checked 12 permissions. Runs when box addresses change or after about 30 minutes.

Again, the supplied screenshot cannot establish the actual reason for waiting.

### Recommended job states

| State | Meaning | Dashboard attention? |
|---|---|---|
| Healthy | Last expected run completed successfully | No |
| Running | A run is in progress within its expected duration | No |
| Idle | The worker checked and found no work | No |
| Waiting | A known prerequisite is deliberately inactive | No |
| Disabled | The feature is explicitly disabled | Usually hidden |
| Starting | The console has recently restarted | No, within startup allowance |
| Blocked | Work is expected but a prerequisite is unexpectedly preventing it | Yes |
| Overdue | A scheduled check or run missed its expected deadline | Yes |
| Failed | The last attempted run failed | Yes |
| Unknown | The console cannot determine the worker's condition | When persistent |

The important implementation change is to record **the last time the worker checked whether it should run**, separately from **the last time it actually performed work**.

Each job needs its own scheduling expectations. The registry includes periodic workers, event-driven workers and even request-triggered jobs (`jobs.go:297–350`). A universal rule such as “hasn't run in an hour” would create false alarms.

### Improve the table itself

The current columns are Job, Status, Last ran, S3 requests, Average S3 requests and Note (`templates/opparts.html:92–103`).

I would change the default view to:

| Job | Status | Last checked | Last success | Next expected | Detail |
|---|---|---|---|---|---|

Move request totals, average requests, duration and error history into an expandable detail or a **Job costs** view.

The screenshot has an unformatted five-digit request count beside a job, without indicating visibly that the count is cumulative since the console started. The registry establishes exactly that scope (`jobs.go:47–60`).

For cost investigation, requests per hour and change against the previous day would be considerably more informative. They require retained counter snapshots.

Also replace “0m ago” with “Just now” or a seconds-level reading for frequent workers.

---

## 8. Other things I would want as a one-person operator

### A. A revenue line on the dashboard

The existing paying-account tile already contains ARR beneath its count (`opdashboard.go:219–252`).

I would promote recurring revenue into its own headline, alongside a small trend and a month-on-month change. Use the existing daily ARR snapshots and completeness rules (`opbilling_overview.go:614–635`).

Include two separate figures:

- Monthly recurring revenue.
- Estimated monthly customer contribution.

That gives you a quick sense of whether growth is improving the business.

### B. A customer follow-up list

The current Newest people section shows the five most recent people and their app counts (`opdashboard.go:436–440`, `templates/ops_dashboard.html:46–54`).

I would turn this into **People you might want to contact**.

| Signal | Suggested follow-up |
|---|---|
| Joined yesterday, no app | Offer help getting started |
| Created an app, never promoted | Check whether deployment was confusing |
| First deployment completed | See what they shipped and say hello |
| Repeated rollbacks or held deployment | Investigate a possible support problem |
| Approaching a plan limit | Understand what they need next |
| Previously active, now no traffic | Check for a service problem or departure |
| Payment failing | Review the billing issue before the account lapses |

Most of this can be derived from existing audit, account, billing and usage records.

A small additional table could record when you last contacted someone and whether they need a follow-up. I would keep this lightweight. There is no need to build a full CRM to avoid contacting the same person twice.

### C. Failed payments and cancellations

Billing already has a Needs attention figure covering failing renewals and pending cancellations (`opbilling_copy.go:80–82`, `billingrevenue.go:182–190`).

Bring these onto `/fleet` as separate lists with renewal dates, affected recurring revenue and links to account detail.

A cancellation is an opportunity to understand why someone is leaving. A payment failure may be an involuntary interruption. They merit different actions.

There is also an existing `billing_problems` table with reasons, opening time, closure state and notes (`billingstore.go:109–120`). Include unresolved problems that require operator intervention.

### D. Cost alarms

I would add three types of cost warning:

- An account's estimated recurring cost has overtaken its recurring revenue.
- An account's cost has increased materially against its recent baseline.
- Whole-platform spending is rising faster than recurring revenue.

Make thresholds configurable and require both a material absolute increase and a meaningful proportional increase. A change from one cent to three cents should not consume your attention.

For free and sponsored accounts, use a spending threshold rather than a margin percentage.

### E. Abuse signals

The Protection page already aggregates requests recorded and blocked by app and account (`protectionview.go:272–316`). Email records already include bounce, complaint and reject counts (`store.go:305–315`).

Bring significant changes into a small abuse section:

- Unusual outbound email volume.
- Elevated complaint or bounce rates with sufficient sample size.
- Sudden growth in outbound traffic.
- Large increases in blocked requests.
- Expensive resource use from a newly created account.

These are investigation prompts. A customer receiving unwanted traffic may be the victim of abuse.

### F. Monitoring the monitoring

For a one-person platform, knowing whether the alert system itself is working is particularly valuable.

Show the last successful alert evaluation, availability of notification delivery, freshness of billing inputs, freshness of fleet reports and completeness of usage data.

The alert engine already has dedicated rules for broken delivery and other console-side failures (`alertsignals.go:893–896`). The information simply needs to reach the dashboard.

---

## 9. Prioritised implementation list

Effort estimates assume one experienced engineer familiar with the codebase, including appropriate tests and review. **S** is roughly one to two days, **M** three to five days, **L** one to two weeks or more. These are planning estimates, with instrumentation and historical data work carrying the most uncertainty.

### P1 — Needed to operate Carloku confidently

| Order | Change | Effort | Main files |
|---|---|---:|---|
| 1 | **Make alerts understandable and actionable.** Reuse notification explanations, severity, reasons, timestamps and incident links. Give restore alerts a proper destination. | M | `opdashboard.go`, `alertnow.go`, `alertengine_pass.go`, `alertnotify.go`, `templates/ops_dashboard.html`, `templates/ops_alerts_history.html` |
| 2 | **Stop giving false reassurance.** Distinguish incomplete checks from a healthy platform. Bring missing console-side incidents into the inbox. | M | `opdashboard.go`, `opboxes.go`, `alertsignals.go`, `alertengine_pass.go` |
| 3 | **Correct the S3 costing claim.** Separate HTTP traffic estimates from actual S3 requests. Surface unmeasured cost and coverage explicitly. | M | `economicspass.go`, `economicsview.go`, `templates/economics.html`, `templates/economics_accounts.html`, `internal/economics/compute.go`, `opbilling_money.go` |
| 4 | **Give accounts a real operator page.** Promote the existing list into the rail and connect people, activity, app ownership, billing and historical margin. | M–L | `opshell.go`, `routedecls.go`, `opstore.go`, `oppeople.go`, `opbilling_overview.go`, new `opaccounts.go` and templates |
| 5 | **Build the app directory and app detail.** Include public links, domains, releases, owners and usage. Link existing activity rows. | L | `opactivity_group.go`, `opactivity.go`, `view.go`, `overview.go`, `deploymentstatus.go`, `routedecls.go`, new `opapps.go` and templates |
| 6 | **Explain job states.** Record why workers skip, distinguish last check from last run and identify overdue jobs. | M | `jobs.go`, `claim_workers.go`, `lifetimes_recovery.go`, `lifetimes_cutover.go`, `egressfleet.go`, `templates/opparts.html` |
| 7 | **Show the customers losing money.** Reuse last month's Billing figures, add lowest-margin sorting, cost details and revenue-at-risk links. | M | `opbilling.go`, `opbilling_money.go`, `opbilling_overview.go`, `opdashboard.go`, account detail templates |

### P2 — Needed to anticipate problems and grow the business

| Order | Change | Effort | Main files |
|---|---|---:|---|
| 8 | Activation and second-week deployment cohorts, with lists of accounts that stalled. | M | `opstore.go`, `opbilling_store.go`, `opdashboard.go`, `templates/ops_dashboard.html` |
| 9 | Reorder the dashboard around recurring revenue, adoption, customer follow-up and exceptions. Remove the full job table from the home page. | M | `opdashboard.go`, `opparts.go`, `templates/ops_dashboard.html`, `static/ops.css` |
| 10 | Surface grace deadlines, renewals, cancellations and accounts approaching limits. | M | `plangrace_store.go`, `billingusage.go`, `billingrevenue.go`, `opbilling_store.go`, `opdashboard.go` |
| 11 | Daily account cost history, current monthly forecast and cost-growth warnings. | L | `economicspass.go`, `economicsview.go`, `opbilling_sync.go`, `opbilling_money.go`, `internal/usage/` |
| 12 | Attribute email, PDF, media, payment and domain costs. | L | `store.go`, `billingpayments_store.go`, `domainstore.go`, `economicspass.go`, `internal/mediajobs/metering.go`, `internal/economics/` |
| 13 | Durable S3 operation counts with account attribution and shared-overhead reconciliation. | L | `internal/s3meter/`, `internal/s3compat/`, `internal/host/logloops.go`, `cmd/console/main.go`, `economicspass.go` |
| 14 | Capacity and backup coverage summary, including explicit critical states and stale readings. | S–M | `opdashboard.go`, `opboxes.go`, `fleetbackups_page.go`, `templates/ops_dashboard.html` |
| 15 | Durable deployment outcomes, wake latency and timeout metrics. | L | `apiinstances.go`, deployment handlers, `internal/activator/`, `internal/metrics/`, `internal/status/` |
| 16 | Operator acknowledgement, snooze and a shared attention API/CLI. | M–L | `alertstore.go`, `alertpages.go`, `opdashboard.go`, `routedecls.go`, CLI dispatch and `docs/site/cli.md` |

### P3 — Valuable once the foundations are working

| Change | Effort | Main files |
|---|---:|---|
| Scheduled read-only agent producing an incident digest and identifying recurring problems. | M | Attention API and CLI, external scheduled agent |
| Lightweight customer contact and follow-up history. | M | `opstore.go`, `opperson.go`, account and person templates |
| Abuse trend summaries across email, traffic and protection. | M | `protectionview.go`, mail store queries, `opdashboard.go` |
| Job-cost trends and expensive background work by operation. | M | `jobs.go`, `perfspeed.go`, `internal/s3meter/`, job templates |
| Capacity and pricing simulations tied to individual customer growth. | L | `economicsview.go`, `internal/economics/`, `templates/economics.html` |

Changes to shared metering, billing and host-side collection will also require the repository's applicable independent review and census checks. The presentation-only work can be delivered separately.

---

## 10. What I would ship first

I would start with a small, visible release that improves what you can do the next morning.

1. Translate the restore alert into a human explanation and link to the incident and backup information.
2. Give the two ambiguous jobs meaningful waiting states.
3. Put Accounts directly in the navigation.
4. Make the Apps headline clickable and provide the first searchable directory with account, hostname, release and deployment status.
5. Bring Billing's recurring revenue, failing renewals and lowest historical margins onto the dashboard, with the costing limitation made explicit.

The next release would add the connected customer detail pages, activation cohorts and forward-looking economics.

**The test of the finished dashboard is whether you can open it in the morning and answer five questions in a minute.**

- Is anything broken, and what do I need to do?
- Who signed up, and did they manage to deploy?
- What interesting things have people shipped?
- Which customers are becoming expensive or are about to leave?
- Is Carloku becoming a better business as it grows?

Most of the information required to answer those questions is already somewhere inside Carloku. The work is to bring it together, make the gaps in measurement explicit, and give every important observation somewhere useful to lead.