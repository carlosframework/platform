# Operator review and suspension, from the CLI

Status: APPROVED by Paul, 2026-12-23. Slice 1 is being built.
Covers discussions #2120 (suspend, take down, restore) and #2121 (review
list), plus the reads both need. #2122 (page checks) comes later.

This file is public. It names no real account, no detection rule and no
threshold. Those live in private operator settings.

## 1. What this is for

A platform agent should be able to see new accounts, judge them and respond,
using only `carlos` commands. Today an operator has to open a browser to look,
and has no way to act on an ordinary account.

Not goals: automatic takedowns by rule, page scanning, deleting anything,
collecting anything new about people such as sign-up IP addresses.

## 2. What main does today (0307a5b7a)

- `/fleet/people`, `/fleet/people/{address}` and `/fleet/activity` need a
  browser session (`operatorOnly`, `server.go`). No `/api/cli/` door reads the
  same data. The queries are already separate, in `opstore.go`.
- Boxes can already turn hosts off. When a paid plan lapses, the console lists
  hosts in the account's limits record (`plans.Record.Disabled`). The edge
  answers them with a neutral 503 page before its cache, and the activator
  never wakes them and stops them if they are running
  (`plandisabled.go`, `SetDisabledFor`).
- That list belongs to the lapse code, which clears it when somebody pays or is
  sponsored (`clearLapseOff`). An operator's decision must not live there.
- Boxes read the record every five minutes, or within seconds when the console
  bumps the control serial. Plan changes do not bump it.
- Every operator command needs a person. No service credential may reach
  `/api/cli/system/` (`systemDoors`, `svcroutes_test.go`).

## 3. Approaches

**How an account or app is switched off**

| | Trade-off |
|---|---|
| **A. Reuse the turned-off list (recommended)** | Released boxes already obey it, so this is a console-only change. Needs a plan catalogue on the deployment. |
| B. A new suspension record that boxes read | Works without plans, but needs a box release, a root-read census and a fleet-wide roll first. |
| C. Remove the routes | Fast, but restoring means rebuilding state, so it isn't a clean undo. |

With A, a deployment that has no plan catalogue refuses `suspend account` and
`takedown`, and says why. Suspending a person works everywhere.

**What the agent signs in with**

| | Trade-off |
|---|---|
| **A. A new service-credential role, `moderator` (recommended)** | Uses the existing mint, expiry, rotate and revoke. The console enforces its limits. |
| B. An agent address with the operator bit | No new role, but it gets every operator page and door. |

## 4. Slice 1: see

A new command group. Every command takes `--json`.

```
carlos operator people [--search <text>] [--domain <domain>] [--since 7d]
carlos operator person <address>
carlos operator account <sqid>
carlos operator activity [--who <address>] [--account <sqid>] [--kind <kind>] [--since 24h]
```

- `person` shows when they joined and were last seen, their accounts and roles,
  and each account's apps with hostnames and last deploy.
- `account` shows the same from the other side, with members and plan.
- `activity` is the operator feed, paged by a cursor.
- Doors are `GET /api/cli/operator/...`, outside `/api/cli/system/`. They admit
  the fleet operators the pages admit, and the `moderator` credential. Anyone
  else gets the bare 404.
- They read the database only, through the pages' own queries. Custom domains
  live in the bucket, so slice 1 shows each app's platform address and says
  that is what it is. Attaching a domain shows in the activity list.
- They never return IP addresses, tokens, settings, logs or app data. (The
  console does keep the last IP address each CLI token was used from. These
  commands leave it out.)
- **Text a customer chose is marked.** Anything a customer can choose (email
  addresses, app and account names, web addresses, credential names, activity
  details) sits under a key named `untrusted` in the JSON, and nothing outside
  that key is theirs. Unprintable characters are escaped, as `carlos system
  incidents` does. An IP address inside an activity detail is masked.
- An activity row carries its detail only for deploys, sign-ins, invitations,
  accounts, an app's lifecycle and its domains. Other details can hold a
  setting's value, so those rows show only the action's name. An app's creation
  is one of them, since its detail can name the default region (Paul,
  2026-12-24).

#1470 asks for a member's own activity export. That stays separate, but should
reuse this row shape.

## 5. Slice 2: respond

```
carlos operator suspend account <sqid>    --reason <text> [--evidence <text>]
carlos operator suspend person <address>  --reason <text> [--evidence <text>]
carlos operator takedown <sqid>/<app>     --reason <text> [--evidence <text>]
carlos operator restore <action-id>       --reason <text>
carlos operator actions [--open]
```

Each action is one row: target, reason, evidence, who, when, and who undid it.
It also writes an audit row. The account's own history says only that the
platform suspended it. The reason and evidence are for operators.

**Suspend an account**

- *Apps:* every host goes on an operator-owned turned-off list, merged with the
  lapse list when the record is published. Paying or being sponsored never
  clears it. The console bumps the serial, so boxes act in seconds. Later
  passes recompute the hosts, so a new one can't slip through.
- *Changes:* deploys, new apps, settings, runs and shells are refused, for
  people and service credentials alike. Reading still works, so an owner can
  see what happened.
- *Email and push:* paused with an operator reason that neither the owner nor
  the plan code can lift.
- *Object storage:* the app's storage keys are denied. Data stays.
- *Kept as they are:* data, settings, domains and credentials.

**Take down an app** is the same, limited to one app and its instances.

**Suspend a person** refuses their browser sessions and CLI tokens wherever a
token is resolved, and refuses new sign-ins. Nothing is deleted, so restore is
complete. Accounts they belong to keep working. The command lists the accounts
where they are the only member, so the operator can suspend those too.

**Answers to #2120's open questions**

- *Service credentials* stop at the same refusal and work again on restore.
- *Linked deployments and customer fleets:* we stop their public traffic at our
  edge. We can't stop a process on somebody else's machine, and the command
  says so. No customer machine is terminated.
- *Subscriptions* are not touched. The command says when there is one, and
  cancelling or refunding stays a person's decision.
- *Speed:* the command waits and reports which boxes have confirmed. The
  target is under a minute, measured on dev before release.

**Who may act:** owners of the ops account, and the `moderator` credential
within section 7. Reading alone needs only the operator bit.

**Telling the owner:** when a person acts, the owner is told unless they pass
`--hold-notice`. When the agent acts, the notice is always held, and only a
person can send it. The published terms say an owner is told first where
possible, or afterwards when it is urgent, so a held notice shows in
`operator actions` until it is sent or dropped.

## 6. Slice 3: triage

```
carlos operator flags [--state open|watching|closed]
carlos operator flags show <id>
carlos operator flags verdict <id> fine|watch|recommend-suspend --note <text>
carlos operator flags close <id> --note <text>
```

- **Rules are private.** An hourly pass evaluates rules from one sealed console
  setting. The code holds only the list of facts a rule may test (sign-up time,
  address domain, counts of accounts, apps, deploys and emails, and so on). It
  ships with no rules, so a deployment without the setting flags nobody. A bad
  setting is reported and leaves the last good rules running.
- **Only data the console already holds** is used.
- A flag opens once per person and rule. `fine` keeps it off the list until the
  facts behind it change.
- **Email:** open flags become a section in the existing daily alert digest,
  and nothing is sent when there are none. A rule marked urgent emails at once.
- A flag never acts on an account.
- Closed flags are deleted after 90 days. Suspension records stay with the
  activity log.

## 7. The agent's credential

A `moderator` service credential, minted only in the ops account, by an owner
of it. It expires after 90 days, can be revoked at once, and reaches the
`operator` doors and nothing else. No other role reaches those doors, `admin`
included.

These limits are enforced by the console, not by the agent's instructions. An
agent that has been talked into something still can't get past them.

| It may | It may not |
|---|---|
| Read people, accounts, activity and flags | Read app data, settings, logs or IP addresses |
| Record verdicts, mark accounts fine, close flags | Change rules or its own limit |
| Suspend or take down, with evidence, up to a daily limit | Act at all when no limit is set |
| Restore what it suspended itself | Restore what a person suspended |
| | Send a notice to an owner, or delete anything |

- **Daily limit:** one private setting covering accounts, people and apps
  together, over a rolling 24 hours. Restoring doesn't give any back.
- **Protected:** it can't act on the ops account, an operator or an account one
  belongs to, a paying or sponsored account, a platform account or its
  customers, or anything on a private protected list. It can still recommend.
- **Evidence is required:** the address of the page, what was there and when.
- **The console tells Paul**, not the agent: every action it takes emails the
  ops owners at once with the evidence and the exact restore command. If that
  email can't be queued, the action is refused.

Whether evidence is "clear harm" is a judgement the console can't make. The
limit, the protected list, the email and the undo are there for when the agent
gets it wrong.

This is the first service credential to reach deployment-wide operator data,
so it changes a standing rule in `svcroutes_test.go`. It needs Paul's explicit
yes, and AGENTS.md gets the limits above in the same branch.

## 8. The scheduled run (proposed after slice 3)

A daily agent run lists open flags, looks at each, records a verdict and
reports. It fetches public pages in a separate step that doesn't hold the
credential. Where it runs, how often and with what limit is a separate
proposal, so approving this design doesn't approve it.

## 9. Order and release

1. **See** ships alone. Console and CLI only. Then the first triage.
2. **Respond**, tested on dev with a throwaway account: suspend, confirm on
   every box, restore, confirm again.
3. **Triage**, then the scheduled-run proposal.

Each slice gets a plan, a review by Astra, a copy review and a dev check. Each
flagship release waits for Paul's go. No slice needs a new box release first.

## 10. Paul's decisions, 2026-12-23

1. The `moderator` credential and its limits (section 7): approved.
2. The privacy policy gets a line before slice 3 ships: yes. The wording goes
   through copy review, and publishing it waits for Paul. No new facts are
   collected, but flags, verdicts and suspension reasons are new records about
   a person, and the policy doesn't mention them.

## 11. Left to the builder

- Making the refusal of changes one gate rather than a check in each door, with
  a test that fails when a new door skips it.
- A command or shell already running when an account is suspended. Released boxes
  let it finish before they stop the app. Ending it at once needs a box change,
  which can follow in a later release.
- The storage denial: today's plan code denies writes only.
