# First-run next steps (account "Getting started" checklist)

Status: rev 2.1 for Paul, 2026-11-08. Astra round 2 READY AFTER FIXES,
its two P2s applied (call 2). Astra round 1:
`CODEX-FINDINGS-first-run-next-steps.md` (NOT READY: P1 domain detection,
six P2s); accepted findings marked **(codex N)**, none declined. Slice 1 of "agent-first onboarding and
console parity" (order Paul approved 2026-11-08: first-run page, console
secrets, parity guard, MCP connector). Slice 0, agent login by link, is live
in v0.34.27 (`2026-11-07-agent-login-link-design.md`).

## Why

A new Carloku user (2026-11-07) signed in, approved his agent and landed in
his account with no sense of what to do next. Paul: "The Carloku account
should be very clear on what next steps are for him", and the steps should
"change with where he is". Paul's goal for the whole programme: a deployed
app with as little friction as possible.

Paul chose the checklist layout (option B) from mockups built in the real
console styles on 2026-11-08.

## What it is

A "Getting started" card at the top of the account's apps page
(`/a/<account>/`, template `apps.html`), above the apps list. It lists four
steps in order, ticks the ones that are already true of the account, opens
up the first step that isn't, and mutes the rest:

1. **Connect your agent or terminal.** Done when the person viewing has at
   least one live CLI token (`Store.CLITokens(address)`, unexpired, not
   revoked). Open state: how to connect (`carlos auth login --no-wait` for an
   agent; the link flow from slice 0), with a copyable prompt for an agent.
2. **Put your first app live.** Done when any app in the account has a
   running version (the same "deployed" fact the apps list already shows).
   Open state: a copyable prompt for the agent ("Deploy this app to
   {console}. Use the carlos CLI; my account is ready."), and "Create an app
   here instead" linking the existing create-app page.
3. **Add your app's secrets.** Not detected (see rev 2 below). Open
   state: secrets can be given to the agent (copyable prompt: "Set the
   secrets my app needs on {console}") or set with the CLI
   (`carlos secrets set`); there is no console editor until slice 2, so the
   step offers instructions, not a "set here" link (codex 7). Buttons:
   "Mark done" and "Skip".
4. **Use your own domain.** Not detected (see rev 2 below). Open state:
   link the existing domain page for owners (browser attach is owner-only)
   and the CLI command for everyone. Buttons: "Mark done" and "Skip".

The card hides itself, for good, once all four are done, marked done or
skipped (completion is remembered, call 5). "Hide" on the
card hides it for that person on that account, permanently, with a small
"Show getting started" link left in the page footer area to bring it back.

## Goals

- A new person always sees exactly one clear next thing to do, worded for
  someone driving an agent, with the agent prompt one tap from the clipboard.
- Steps 1 and 2 tick themselves from facts computed when the page renders.
  Steps 3 and 4 are ticked by the person (Mark done or Skip): Carloku can't
  tell cheaply or reliably when they are done (rev 2).
- Uses only existing console components (confirm-card, chips, code block,
  buttons); no new visual language. Works with JavaScript off (Copy is an
  enhancement; the prompt is selectable text).
- Cheap: no new S3 reads per page view beyond what the apps page already
  does (Paul's S3-cost rule).

## Non-goals

- Secrets UI (slice 2), the parity table and guard (slice 3), the MCP
  connector (slice 4).
- Per-app next steps on each app's page (option C), a guided wizard, email
  nudges, analytics on checklist use.
- Changing the agent login flow or the apps list itself.

## Anti-goals

- Nagging: the card never reappears after Hide or completion unless asked.
- Wrong ticks: a step must never show done when it isn't (e.g. a token
  that's expired, an app whose only version was retired).
- A slower apps page: the checklist must not add S3 round trips.

## Constraints

- Copy drafts go through the Luna copy pass (Paul's delegation for platform
  UI copy); house rules: no em or en dashes, brand from `{console}` (never a
  literal "Carloku"), no customer or tenant names.
- Per-person, per-account state for Hide and Skip lives in the console's
  database (small table or columns); no new bucket records.
- Census: if any changed code is in the root binary's scope, a cross-family
  approval on #280 (console code normally is not).
- Release like v0.34.27: console only, through the agent manager (8a3d302).

## Calls made after the builder check and Astra round 1 (mine)

1. **Steps 3 and 4 are person-ticked, not detected.** Astra round 1 showed
   that detecting them needs either new S3 reads or a derived fact kept in
   step with a dozen writers (config PUT, sync, env fork, relay and scan and
   mail credentials, storage and mail walks, removals, trash and purge), and
   that domain attach creates aliases the page's views don't carry
   **(codex 1, 2, 3)**. A wrong tick is worse than asking, so the person
   presses "Mark done" or "Skip". Both are stored per person per account.
2. **Step 2 is done when an app is affirmatively live,** decided by ONE
   predicate (one function, with guard tests) over data the apps page
   already loads, claiming "live", not "healthy" (the list has no
   process-liveness evidence) **(codex 4, R2)**. An app counts when its
   verdict is "ok" (never "unknown" or "attention": a remote instance that
   is starting or stopping keeps its version but reports "unknown") AND
   either (a) the "Observed versions" cell is non-empty
   (`Deployment.UniformVersion` set or `Deployment.Mixed`), or (b) it is a
   static route whose OWN channel has a valid, non-empty pointer in the
   already-loaded `AppView.Channels` (static routes carry no observed
   version; another channel or environment never satisfies it). Guard
   tests: a static-only site ticks; a sole remote instance in a transient
   state does not; a static route whose own channel is empty does not even
   when another channel is set.
3. **Step 1 counts person tokens only** (`Kind == ""`, not revoked, not
   expired); app and service tokens never tick it. A slice 0 agent login is
   a person token. Step 1 ticks in every account the person belongs to.
4. **Who sees it:** everyone who can see the account's apps page. Each
   action appears only if that viewer's role allows it (members can create
   apps and read settings; browser domain attach is owner-only), otherwise
   the step shows its text and the CLI or agent route.
5. **Completion is remembered** **(codex 5):** the first time a person's
   view shows all four steps done, skipped or marked done, a "completed"
   mark is stored for that person and account, and the card stays hidden
   even if a fact later changes (a token expires, an app is deleted).
   "Show getting started" clears that person's completed mark, skips and
   marks-done on that account, so the card shows the live state again.
6. **Preference handlers** **(codex 6):** Hide, Show, Skip and Mark done are
   POSTs under `/a/{sqid}/getting-started/...`, following `handleAppStar`
   (applist.go): session required, account membership checked, the person
   taken from the session (never the form), CSRF double-submit of the
   session token, Skip and Mark done accepted for steps 3 and 4 only.
   All state is in the console database, cleaned up with the account's
   existing soft-delete cleanup (ownership.go) and per-person on member
   removal.

## Left to the builder

Table/column shape for Hide and Skip, the exact "running version" predicate
(reuse whatever the apps list uses), where "Show getting started" sits, and
test structure. Facts that are expensive to compute (e.g. custom domains) may
reuse data the page already loads or a cached account view; if a fact can't
be had cheaply, say so in review rather than adding S3 reads.
