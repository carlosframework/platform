# UX / usability review: the Carloku operator (admin) dashboard

You are reviewing the operator side of the CARLOS console, as run on the
flagship Carloku (console.carloku.com). The operator is Paul, the founder:
one person running the business and the platform. Review it as a product
designer with an operator-tools and SaaS-metrics background. Read only; do
not edit any file.

Repo: /home/paulca/amadan.net/carlos/platform (Go server-rendered HTML).
Start with:

- internal/console/opdashboard.go and internal/console/templates/ops_dashboard.html (the /fleet dashboard)
- internal/console/templates/opshell.html, opparts.html (the operator shell and nav)
- the other operator pages: ops_people.html / ops_person.html (oppeople.go),
  ops_activity.html, ops_alerts.html, ops_alerts_history.html, ops_boxes.html,
  opeconomics.go / economicsview.go / economicspass.go, archpage.go,
  internal/console/jobs.go (the background job table)
- the attention box: attentionItems in opdashboard.go, alertnotify.go, alertpages.go
- docs/console-styleguide.md and docs/console-mockup-kit/ (house design rules)
- the server routes in internal/console/server.go, to see every operator page that exists

Screenshots of the live flagship dashboard: 1.png (top: the attention box
and the stat row) and 2.png (part of the background job table), in the same
directory as this brief.

## What Paul said (verbatim, lightly trimmed)

1. "I'm not sure that it shows me enough leading indicators."
2. "I'd like better insight on whether I'm going to make money on customers."
3. "There's nowhere to see a list of accounts and apps."
4. "I'm not able to quickly see what the app someone has shipped is ...
   there aren't links, and I don't have a good sense of the spend."
5. "When something needs attention, I'm never quite sure what to do."
   (Example: "Alert verify_unverified@<instance host> is firing on
   <box>. Metrics" — the only action offered is a Metrics link.)
6. Two background jobs show "Not run yet" indefinitely (Lifetime recovery,
   Outbound transfer report) and he can't tell whether that is a problem.

## What to produce

Ground every point in the code: cite file:line for what exists today, and
say what data the console already has (store tables, economics pass output,
billing sync, Stripe-derived fields, audit rows, host reports, S3 request
meter) versus what would need new collection. A recommendation that needs
data the platform does not record must say so.

1. **Verdict on each of Paul's six points**: is he right, what exactly is
   missing, and where it should live.
2. **Leading indicators**: which signals predict growth, churn, cost blowouts
   or incidents for a small PaaS (activation: signup → first deploy → second
   week deploy; trial/plan-grace accounts nearing conversion or lapse; usage
   approaching plan caps; deploy failure rate; wake latency; box headroom;
   per-account cost trend). For each: is the data already there, and how
   should it be shown (number, delta, sparkline, list).
3. **Unit economics per customer**: what a "will I make money on this
   customer" view needs (revenue vs attributable cost per account: compute,
   storage, S3 requests, egress, email, PDF/media, domains), what the
   existing Economics page already does, and the gaps.
4. **Accounts and apps directory**: the list views, columns, filters and
   sort, and the links that must exist (account → apps → live URL, latest
   build, custom domains, owner, plan, spend; app → its public URL).
5. **The attention box**: for each kind of item attentionItems can raise,
   is the next step obvious? Propose an item shape (what happened, why it
   matters, who is affected, the one action or runbook link, acknowledge or
   snooze). Say whether a scheduled agent triaging alerts every few hours is
   a good idea versus making the box itself actionable, and what an agent
   would need (an API or CLI read of the same items).
6. **Job table**: how "Not run yet" should read for a job that is gated off
   or idle by design versus one that is stuck.
7. **Anything else missing** for a one-person operator: e.g. a revenue line,
   failed payments, support signals, recent signups to say hello to,
   abuse signals, cost alarms.

Then a **prioritised list**: P1 (Paul cannot do his job without it), P2,
P3, each with an effort guess (S/M/L) and the files it touches. Keep it
concrete; no generic dashboard advice that is not tied to this code.
Do not include customer names or account names from the screenshots in
your findings beyond what is needed to describe the example.
