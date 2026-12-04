# Interactive sessions: a passkey approval per session (#1678, part 1)

Status: rev 5 (round 4 fixes; review complete), 2026-12-03. Asked for by Tito (Paul's ask, relayed by
carlos-infrastructure-e7). Part 2, concurrent sessions one per person, has
its own spec and branch.

Review history: round 1 (Astra `ASTRA-FINDINGS-INTERACTIVE-PASSKEY-R1.md`,
Fable `FABLE-FINDINGS-INTERACTIVE-PASSKEY-R1.md`), both NOT READY. Rev 2
answers every P1 and P2; §14 maps each finding to its fix.

## 1. Why

`carlos apps set <app> --interactive on|off` is all or nothing. With it on,
anyone holding a member CLI credential for the app can open `carlos console`
or `carlos run -it` on production, with full read and write on everything
the instance reaches. For tito-classic that is the whole production Classic
database. A CLI credential lives about 90 days and sits on a laptop, so a
stolen one is a production shell. With it off, staff who need a console now
and then (a support task) cannot get one. Switching it on and off around each
use is manual, racy and leaves no per-session approval trail.

What this does not close: the non-interactive run door (`carlos run`
without `-it`, `apiruns.go`) admits any member credential with no setting
and no gesture, so a stolen credential can still run a one-shot command
such as `bin/rails runner`. Gating it is a separate decision (asked of
Paul, 2026-12-03); until then the release notes say so plainly.

Classic leaves Kubernetes the weekend of 2026-12-12; after that `carlos
console` is the only way to a Classic Rails console. That is the
switch-on date (AGENTS.md stopping rule 5): it is on by default the moment
a console runs the release.

## 2. What changes, in one paragraph

With interactive sessions on, each `carlos console` / `carlos run -it`
session needs the person who opens it to approve it in the console with a
passkey gesture made for that session, through a link and code the CLI
prints, the way `carlos auth login` is approved. The CLI credential alone
opens nothing. **This is the default** (Paul's ruling, 2026-12-03): every
app that has interactive sessions on gets the approval step after the
upgrade, unless an owner turns it off with `--interactive-passkey off`,
which itself needs that owner's passkey. An app can also require a second
owner's approval, and can cap a session's length. Every request, approval,
denial, expiry, start and end is in the app's activity log.

## 3. Goals, non-goals, anti-goals

Goals
- G1. A member CLI credential, however obtained, cannot open a session on a
  gated app, or loosen the gate, without a passkey gesture made for that
  purpose.
- G2. One gesture approves one thing. A gesture, a code or an approval
  cannot be reused for a second session, another instance, another command
  or another CLI connection.
- G3. Nobody can approve a session someone else asked for, except as the
  second-owner approval, which is in addition to, never instead of, the
  requester's own.
- G4. Owner approval on demand, per app.
- G5. A per-app session time limit.
- G6. An audit trail per session: who asked, who approved and when, which
  instance, which command, start, end, duration.
- G7. `--interactive off` and the door's existing refusals behave exactly as
  today; with `--interactive-passkey off` a session opens exactly as today
  (subject only to the limit, if one is set).
- G8. Service credentials stay refused at the mux, as now.

Non-goals
- Concurrent sessions (part 2).
- `carlos console --box` (follow-up list).
- Console-native WebAuthn. The console's passkey is Keymail's
  (stepup.go: identity lives in one place).
- The non-interactive run door (§1), pending Paul's decision.

Anti-goals (a failure even if it works)
- A gated app that an old CLI silently hangs on, or that fails with a
  message that does not say what changed.
- An approval that a browser session alone, with no gesture made for it,
  can give.
- A code that tells a non-requester anything (account, app, instance)
  about a session.
- Owner approval that the requester can satisfy themself.
- A setting that an unrelated write by an older binary silently loosens.

## 4. Today (what this builds on)

- Session door: `GET /api/cli/apps/{account}/{app}/instances/{host}/interactive`,
  a WebSocket (`internal/console/apiinteractive.go`). Refusals before the
  upgrade are JSON; after it the CLI's first frame is an `Open`
  (`internal/interactive`), then the console resolves the console process,
  mints the session id, admits (grant, record CAS, `interactive-start`
  row), sends `Status{waiting}`, and splices the box in.
- Setting: `appconfig.GetInteractive`, a bool in the app's default config
  bundle (`config.json`), written by `PUT /api/cli/apps/{account}/{app}/interactive`
  (`apiinteractivesetting.go`). Turning it on is owner-only; any member may
  turn it off. The box reads it too.
- Passkey step-up (`stepup.go`): a gated POST with no fresh step-up is
  parked server-side (`pending_actions`: session-bound, single use, burned
  on take), the browser goes to Keymail with `prompt=login` and PKCE,
  Keymail asserts with user verification required and returns `auth_time`,
  the callback checks the address, records `step_ups` and **replays the
  parked POST** through the router with `stepUpReplayKey` set
  (`resume`, `stepUpReplay`). A session that signed in by email re-confirms
  by email, which also ends in `resume` (`emailsignin.go`).
- Device approval (`authcli.go`): user code, `/auth/cli?code=` page that
  only describes, POST approve/deny with CSRF, step-up on approve only, a
  lookup budget and a guess budget per address and per IP; the CLI polls
  `POST /auth/cli/poll` with a device code.
- The box enforces an idle hangup (30 min) and a hard maximum
  (`interactive.MaxDuration`, 6 h); the console's splice has its own limit
  timer (`interactivehub.go`), and the box ends the process with reason
  `limit` on the console's End (`host/interactive.go`). The box sets
  `Started` on the End it sends.

## 5. Approaches

A. **Approve inside the open WebSocket (chosen).** The CLI dials the door
   as today; the console holds the connection, creates a pending approval,
   sends the link and code as a status frame, and admits only when it is
   approved. The approval lives and dies with that one connection, so it
   cannot be carried to another instance, command or CLI. Only the door
   changes; the grant, the record and the box do not.

B. Approve first, then open: a REST door issues an approval ticket the CLI
   redeems on the WebSocket. Two doors and a bearer ticket that lives
   outside any connection. More to attack for nothing gained.

C. Carry the approval to the box (signed into the grant, checked on the
   box). Needs a box roll and a new root-scope check; the console already
   decides admission alone. Rejected.

Proof of the gesture: the approval is accepted only on the **step-up
replay of the POST that was parked for it** (Fable R1 P1-1). Rejected
alternative: comparing `auth_time` with the request's creation time and
tracking spent gestures (rev 1). It compares two clocks, races between
check and CAS, and any later step-up for another action would satisfy it.

## 6. Settings

### 6.1 What and where

Three new per-app settings beside `interactive`:

| Setting | CLI | Default (no row) |
|---|---|---|
| passkey approval | `--interactive-passkey on\|off` | **on** |
| owner approval | `--interactive-owner-approval on\|off` | off |
| session limit | `--interactive-limit <duration>\|none` | none (the 6 h maximum) |

Stored in the **console database**, table `interactive_policies`
(lifetime, passkey_off, owner_approval, limit_seconds, updated_at,
updated_by), keyed by the app's **`apps.lifetime`** (the durable id
`insertAppRow` mints for every app row; a purge and recreate mints anew;
`app_stars` is keyed the same way), not by account and name (Astra R4
P2-1, Fable R4 P2-1, P2-2). It is not in `config.json`: the console is its
only reader, and no older binary writes this table, so no unrelated write
by an old CLI in bucket mode or a console rolled back and forward can drop
a field (Astra R1 P1-5, Fable R1 P2-3). No row means the defaults, so a
missing or lost row is gated.

The policy and its pending approvals belong to the app's lifetime:
- **Keyed by lifetime, every removal path is covered.** Purge, a linked
  app's delete, a claim-mode purge, demo expiry, a demo claim transfer and
  an account reap all delete or replace the app row; whatever name a later
  app takes, it has a new lifetime and so starts at the defaults, with no
  approval that can apply to it. `forgetAppTx` deletes the dead lifetime's
  policy row and cancels its approvals; the sweep prunes policy rows and
  cancels approvals whose lifetime no longer names an app row, for the
  paths that do not run `forgetAppTx`. A test per removal path the builder
  finds (at least the six above) checks the next app of that name starts at
  the defaults.
- **Trash and restore** (Astra R3 P1-1, Fable R3 P2-4). Trash keeps the row
  and its lifetime, so the policy survives restore; the trash paths
  (`TrashAppRow`, `MarkClaimAppRetired`, and any other the builder finds)
  cancel the app's live approvals. Deleting the policy on trash would let
  an owner's CLI credential drop owner approval and the limit by trashing
  and restoring, with no passkey. A test trashes and restores an app with
  owner approval and a limit and checks both survive.
- **Rename and move** keep the app row's lifetime, so the policy follows
  with no copy; their transactions cancel live approvals (the CLIs get
  `approval-revoked`). A test renames and moves an app with owner approval
  and a limit set, checks both arrive and the old name is back at the
  defaults, and pins that rename and move keep `apps.lifetime` (if either
  re-inserts the row, it carries the lifetime across, as the store's table
  rebuild does).
- **Approvals record the lifetime** captured when the request resolves the
  app. Creating an approval runs under the app's name lock
  (`lockAppNames`, for serialization) and re-checks, in its transaction,
  that the name still resolves to that lifetime and the row is not trashed;
  applying a settings approval and consuming a session approval re-check
  the same. The lock alone does not cover trash (a single UPDATE that does
  not take it), so the in-transaction check is the guard. A request that
  resolved app A and paused while A was purged and its name reused cannot
  insert or apply anything against the new app; tests delay the insert
  across a purge and recreate, and restart the console between creating a
  settings approval and applying it (the lifetime is durable, so a valid
  approval still applies).

`interactive` itself stays where it is (`config.json`), because the box
reads it.

### 6.2 Valid combinations

- Owner approval on needs passkey approval on: owner approval is a second
  passkey approval, after the requester's. Turning owner approval on with
  passkey off, or passkey off with owner approval on, is refused with a
  sentence (Astra R1 P2-7).
- Owner approval on needs at least two owners in the account; refused
  otherwise. If the account later drops to one owner, the door refuses
  new sessions at once with a sentence saying why (not a 10-minute wait).
- The limit applies whenever interactive sessions are on, gated or not.
  Range 5 minutes to 6 hours, whole minutes; above 6 hours refused.
- Settings apply only while `interactive` is on. **No off/on cycle can
  bring back an ungated app on a credential alone** (Paul's ruling B,
  2026-12-03; Fable R2 P2-1, R3 P2-1, Astra R3 P2-3; the invariant
  enforced in one place, `setInteractiveWithPolicy`, under the app's
  name lock):
  - every PUT that sets `interactive`, **on or off**, first clears
    `passkey_off` in the console DB, durably, and only then writes
    `config.json`. Interactive can go off by routes that never reach this
    PUT (an older binary rewriting the bundle, a lost bundle), so the
    reset is also on the **on** edge: turning interactive on always
    starts gated. A failed or unanswered bucket write leaves the stricter
    policy in place, and the response says what landed;
  - tightenings (owner approval on, a limit) are accepted while
    `interactive` is off and kept for when it is on;
  - a passkey-off loosening is refused while `interactive` is off, and
    turning `interactive` off cancels live settings approvals of the app;
    applying a settings approval re-checks that `interactive` is on;
  - owner approval and the limit are kept across off and on, because
    clearing them would loosen the app on a member's request (turning off
    is open to any member).
  An owner who wants an app ungated turns interactive on, then asks for
  `--interactive-passkey off` and approves it with their passkey. The CLI
  says what was reset each time. Tests: off then on resets; bucket write
  failing after the DB reset leaves it reset; a pending passkey-off
  approval is cancelled by off and refused while off.

### 6.3 Who may change what

- **Tightening** (passkey on, owner approval on, lowering or setting a
  limit): any member, by the existing PUT, as today's "any member may turn
  it off".
- **Loosening** (passkey off, owner approval off, raising or removing the
  limit): an owner, **with a passkey approval of that change** (Astra R1
  P1-1, Fable R1 P1-2). The PUT does not apply a loosening. It creates an
  approval of kind `setting` holding the exact change (§7.3), answers
  `202` with `{url, code, poll, expires}`, and the CLI prints the link and
  code and polls until it is approved, denied or expired. The owner
  approves on the same approve page, by the same replayed-step-up rule
  (§7.4); the console applies the change at approval time, as one
  transaction with the approval's transition, after re-checking that the
  approver is still an owner. The CLI then prints the resulting state.
- A PUT that mixes tightening and loosening is a loosening.
- The PUT body grows optional `passkey`, `owner_approval`, `limit_seconds`
  fields beside `interactive` (each a pointer: absent = leave alone;
  `interactive` itself becomes optional, at least one field required). The
  strict reader keeps refusing unknown keys, so an old console refuses a
  new CLI's new fields loudly. **A body may not combine `interactive` with
  the new fields** (they live in two stores, so one approval could not
  apply both atomically; Astra R2 P2-4): refused with a sentence. The CLI,
  given both, makes two calls: **`--interactive on` first, then the
  policy call** (with its approval, if it loosens), so the on-edge reset
  of §6.2 cannot undo the policy just set (Astra R4 P2-2, Fable R4 P2-5);
  `--interactive off` with any policy flag sends the policy call first,
  then off. `--interactive off --interactive-passkey off` is refused by
  the CLI before any request (it would be reset at once). It reports each
  call's result, and a test checks the final policy for each combination
  on an app initially on and initially off.
- When a settings approval lands, the approve transaction re-runs the
  §6.2 rules against the policy row **as it is now** (a tightening may
  have landed meanwhile) and refuses with a sentence if the result would
  break them; the approval goes to `cancelled` (Fable R2 P2-5).
- One live settings approval per app; a second loosening PUT while one is
  live is refused with a sentence naming who asked and when it expires.
- The CLI cancels its settings approval on Ctrl-C (`DELETE` on the poll
  door, same caller check); an approval whose CLI died without cancelling
  stays approvable until it expires, which is accepted: approving it
  still takes the owner's own gesture.
- The poll door: `GET /api/cli/apps/{account}/{app}/interactive/approvals/{id}`,
  person-only like the PUT, answering only to the credential that created
  the approval (`cli_token_hash`), with the same 404 for anyone else. The
  id is a 32-byte random value, stored hashed.

### 6.4 What the CLI says

`carlos apps set` output after any change states the resulting policy in
full, e.g. `Interactive sessions are on for tito-classic. Each session needs
a passkey approval in the console.` (copy to Luna review; §12).
`carlos apps show` (or wherever the CLI prints `interactive` today; the
builder finds it) shows all four. The first `carlos apps set --interactive
on` after the upgrade on an app that was already on also says the approval
is now required by default and how an owner turns it off. Re-running
`--interactive on` on an app an owner made ungated re-gates it (§6.2), and
says so; deploy scripts that repeat the command should know (release
notes, Fable R4 P3).

## 7. The session flow

### 7.1 CLI side

1. The CLI sends `Open` with a new field `"approve": 1` ("I can show an
   approval prompt"). Old consoles ignore it (non-strict decode). The
   console strips it before re-marshalling the Open to the box (Fable R1
   P3), though the box decodes non-strictly anyway.
2. On `Status{state: "approval", url: string, code: string, expires: RFC
   3339 time}` the CLI prints, to stderr, the instance, the link (which
   carries the code as `?code=`) and the code itself to compare:

   ```
   tito-classic-1 needs your approval to open this session.
   Open https://console.example/sessions/approve?code=WXYZ-2345
   and check it shows WXYZ-2345. Waiting up to 10 minutes. Ctrl-C cancels.
   ```

   It keeps sending keepalives (every 15 s, as it does while waiting for a
   box). It does not open a browser itself, as `carlos auth login` does
   not.
3. On `Status{state: "owner-approval", url, expires}` it prints that the
   session now waits for another owner of the account, with the link to
   send them.
4. Then `waiting`, `starting`, `started` as today.
5. New End refusals, each with its sentence in `Detail` so an old CLI
   prints it too: `approval-denied`, `approval-expired`, `approval-needed`
   (old CLI), `approval-unavailable` (Keymail cannot step up),
   `approval-limit` (too many pending, §7.2), `approval-revoked` (authority
   gone during the wait, §7.2). Exit status 2, as for every console refusal
   with a sentence.

An old CLI (no `approve` in its Open) on a gated app gets
`End{reason: refused, refused: "approval-needed", detail: ...}`:
"interactive sessions on tito-classic need a passkey approval for each
session. Update the carlos CLI (carlos update), or ask an owner to turn
approvals off with carlos apps set tito-classic --interactive-passkey off."
An old CLI prints a refusal's Detail and exits 2 (`sessionRefusal`), so
this is never a hang. `carlos run -it` already needs a terminal
(`sessionNeedsTerminalMsg`), so there is no unattended automation on this
door; the release notes say so anyway.

### 7.2 Console side (the door)

Order, after the `Open` passes `Check`:

1. `resolveConsole` as today (the approve page shows the resolved command).
2. Read the policy (one console DB read). Passkey off: skip to step 8.
3. Open has no `approve`: refuse `approval-needed`, with an
   `interactive-refused` row.
4. Owner approval on and fewer than two owners now: refuse with a sentence.
5. Pending cap: at most one live approval per requester per instance and
   three per requester in all (live = `pending` or `owner-pending`, not
   expired, and of this console process's `console_boot`; Fable R2 P2-7).
   Over the cap: refuse `approval-limit` (Fable R1 P2-5). At console start,
   every live session approval of another boot is marked `cancelled` (its
   door died with that process); settings approvals have no door and are
   untouched.
6. Create the session approval (§7.3), send `Status{approval}`, write an
   `interactive-approval-requested` row. Wait:
   - **one reader for the connection's life** (Fable R2 P2-6): the
     goroutine that today starts in `awaitBox` starts here instead, before
     the approval wait, and the same `cliLeg` is handed to `awaitBox` and
     then the splice; no second reader ever runs. Its read deadline is
     `interactive.KeepaliveLost` (45 s), refreshed on every frame, from
     the start of the approval wait to the end of the session (the CLI
     sends a keepalive every 15 s throughout, including the box wait), so
     a CLI that vanishes without a FIN cancels its approval within 45 s
     (Fable R1 P2-2) and a slow box pickup is not cut off. On the
     passkey-off path the reader and deadline behave exactly as today;
   - keepalives answered; any other frame dropped;
   - the CLI going: the approval is marked `cancelled` (a CAS from
     `pending`/`owner-pending`/`ready`), and cannot be approved after;
   - expiry: `approval-expired`;
   - no drain rule: the waiter holds no lifetimes unit, so a cutover does
     not wait for it, and a console that exits takes the connection with
     it (the row is cancelled at the next start, step 5);
   - wake-up: an in-process channel keyed by approval id, registered when
     the row is made and removed when the wait ends (any exit), with a DB
     re-read every 2 s as the backstop. Each wake re-reads the policy
     too: owner approval turned off while the row is `owner-pending`
     moves it to `ready` (the requester's own approval stands); turned on
     while the row is `ready`, see step 7; the passkey gate turned off
     (an owner's approved loosening) makes the approval moot: the waiter
     cancels the row (reason `moot`) and proceeds to step 7 as a
     passkey-off session; if step 7's policy read finds the gate on again
     (an `interactive` PUT reset it meanwhile), it refuses
     `approval-revoked`. "Moot" is never carried forward as a flag (Fable
     R4 P3).
   On `ready` (fully approved), continue. On `denied`: refuse
   `approval-denied`. On `owner-pending`: send `Status{owner-approval}`
   once and keep waiting on the same expiry.
7. **Re-check authority before consuming** (Astra R1 P1-4, Fable R1 P2-1),
   all of it, from current state:
   - the bearer credential is still live (not revoked, not expired: the
     same lookup the auth layer does);
   - the requester is still a member of the account (`apiAccountApp`'s
     membership read, by account id and address);
   - interactive is still on and the policy now in force still allows the
     approval: if owner approval was turned on during the wait and this
     approval has no owner stage, first repeat step 4 (two owners, else
     refuse), then go back to `owner-pending` (send
     `Status{owner-approval}`); if the passkey gate was turned off, the
     approval is moot and the session proceeds;
   - the record is re-read: class, move, import, and the same incarnation
     as at the door (a recreated instance refuses); the fleet placement
     and incarnation used for the grant come from this read;
   - **the declared console command is re-resolved** (Astra R2 P2-1,
     Fable R2 P2-3): for `carlos console`, `resolveConsole` runs again,
     on the **re-read** record's channel, and the command and version must
     equal the row's (what the page showed), else refuse
     `approval-revoked` with a sentence saying the app's console process
     changed while it waited. This is a consistency check on the
     channel's declaration, not proof of what the box runs (below).
     `interactive-start` records this resolution.
   The console-DB reads (credential, membership, policy) and step 8's
   `ready → used` update run in one DB transaction; the record and
   manifest reads come just before it.
   Any failure: refuse `approval-revoked` (or the existing refusal for the
   record's state), and the approval goes to `cancelled`.
8. Consume and admit: `ready` → `used` (one CAS, recording the session id
   about to be minted), then the existing admission. A consume that does
   not land refuses the session. A session that then finds the instance
   busy is refused busy; its approval is `used`, never reusable.
   `interactive-start`'s detail gains the approval id, the approver(s) and
   their gesture times.

What an approval authorizes, exactly (Astra R3 P2-1): a session on that
instance incarnation running the approved argv (`carlos run -it`), or,
for `carlos console`, **the app's console process, whatever the instance
serves** (the `console` selector, as today). The page shows the command
the app's channel currently declares, labelled as what the channel
declares, not as a promise. The box resolves the console process at
attach against its serving generation, which can differ from the
channel's declaration before the request starts (a held update, a
fallback) or after admission (a deploy in the seconds before attach).
Binding the exact command would need the box to check it, a box change;
part 1 does not claim it. §9.15 states this, beside a deeper fact: a
member who can deploy can change what the console process is, without
any passkey.

The wait holds no lifetimes unit and no reservation: the approval is a
console DB row. The request unit ends at the upgrade, as today.

### 7.3 The approval record

Console DB table `session_approvals` (additive migration in a
feature-local migrate function, the stepup.go precedent):

| column | meaning |
|---|---|
| id_hash | sha256 of a random 32-byte id; the door goroutine (sessions) or the CLI (settings) holds the id |
| kind | `session` or `setting` |
| user_code | `newUserCode`'s shape, unique among live rows |
| account_id, app, lifetime | the app, and its `apps.lifetime` at request time |
| host, process, argv | sessions: the instance and what it runs (resolved command), JSON |
| change | settings: the exact change requested, JSON |
| requester | the CLI principal's address |
| cli_token_hash | hash of the bearer that asked |
| client_ip | as the device flow records it |
| console_boot | the console process that holds the waiting door (sessions) |
| created_at, expires_at | expires = created + 10 min |
| state | see 7.3.1 |
| approved_by, approved_at, approved_auth_time | the requester's approval (auth_time for audit only) |
| owner_by, owner_at, owner_auth_time | the second owner's approval |
| session_id | set at consume |

Rows are kept 90 days for the trail, then pruned by the existing sweep. A
**session** row whose `console_boot` is not this process is dead: the
approve page says the terminal has gone and offers nothing to approve
(Fable R1 P3). Settings rows have no door and no `console_boot`; this rule
does not apply to them.

#### 7.3.1 States and transitions

Every transition is one conditional UPDATE that also requires
`expires_at > now` (except into `expired`/`cancelled`) and the stated
from-state; anything else is a no-op that the caller reads as refused.

| from | to | who | when |
|---|---|---|---|
| pending | ready | requester, on replayed step-up | owner approval off (sessions) |
| pending | owner-pending | requester, on replayed step-up | owner approval on (sessions) |
| pending | used | owner, on replayed step-up, in the transaction that writes the policy row | settings (the owner who asked is the approver) |
| owner-pending | ready | another owner, on replayed step-up | sessions |
| owner-pending | ready | the door, on a wake | owner approval turned off during the wait |
| ready | owner-pending | the door, at re-check | owner approval turned on during the wait, no owner stage yet |
| ready | used | the door | sessions: consume |
| pending, owner-pending | denied | the requester, or for owner-pending the requester or any eligible owner | Deny button, ungated |
| pending, owner-pending, ready | cancelled | the door; the CLI (settings, `DELETE`); console start (other boots' session rows); trash, purge (any path), rename or move of the app; `interactive` turned off (settings rows); the sweep (dead lifetime) | CLI gone, authority lost, moot, app lifecycle, settings rules broken at apply |
| pending, owner-pending, ready | expired | the door or the sweep | past `expires_at` |

Only `ready → used` admits a session. A settings approval never passes
through `ready`: it goes from `pending` to `used` in the same transaction
that writes the policy row, so no approved-but-unapplied settings
approval ever exists.

### 7.4 The approve page

`GET /sessions/approve?code=` and `POST /sessions/approve` (new console
routes, parity rows, styleguide components, mockup-kit UX pass), built on
the device page's rules:

- Signed out: the sign-in page with `next` back here.
- The GET only describes. Lookup budget per address and per IP, checked
  before the lookup, spent by lookups that find nothing.
- **Who sees what.** A code resolves for the viewer only if:
  - the viewer is the requester and the row is `pending` (approve or
    deny) or `owner-pending` (deny only; the page shows it waiting for
    another owner); or
  - the row is `owner-pending` and the viewer is an owner of the account
    now and not the requester; or
  - (settings) the viewer is the requester, who is an owner.
  Anyone else gets exactly what a wrong code gets, and spends the budget.
  No oracle.
- The page leads with the state and the code to check against the
  terminal, then: app, instance, command or "the console process" (or the
  setting change), the requester, when, from which IP, and the
  credential's label. Approve (primary) and Deny ("That wasn't me").
- POST: session, CSRF, guess budget (not spent again by the step-up
  replay of a POST that already passed it), then the action. The form
  carries the row's id hash, not the code, so a replay can only ever
  resolve to the row it was parked for. Before an approve POST parks, it
  applies who-sees-what and the method check, so a wrong code or an
  email-method session never costs a passkey round trip or sends an email.
  - **Deny** is ungated and final.
  - **Approve** proceeds only on a **bound step-up attempt** (§7.4.1),
    i.e. all of:
    1. the request is the step-up replay of the POST parked by an attempt
       (`stepUpReplay(r)`), and the attempt the replay came from is bound
       to **this approval row and this stage** (requester or owner);
    2. the browser session's method is Keymail (`SessionInfo`), since an
       email re-confirmation also ends in `resume` and is not a passkey;
    3. the gesture is new: the attempt's callback was the **first** to
       record its (address, `auth_time`) in `spent_gestures` (§7.4.1). Every
       verified Keymail callback records it, ordinary ones with
       insert-or-ignore, bound ones with a strict insert whose result is
       stored on the attempt; the sign-in callback (`handleCallback`)
       records its `auth_time` too, insert-or-ignore, whenever the grant
       carries one (Fable R4 P2-3); so a gesture made for any other
       action, sign-in included, can never approve (Fable R2 P2-2, R3
       P2-2).
       The control that makes each gesture new is Keymail's
       `prompt=login`; this rule is what still holds if Keymail ever
       answers inside `max_age` without prompting. It compares Keymail's
       clock only with itself.
    A first approve POST always starts a new attempt and goes to Keymail,
    even when the session already has a fresh step-up: a new gate
    function, `requireBoundGesture(w, r, addr, raw, binding)`, which
    starts an attempt bound to the row and stage without `stepUpGate`'s
    "already fresh" shortcut. An email-method session gets a sentence
    telling them to sign in with their passkey; nothing is approved.
  - On the replay, inside one DB transaction: re-read the row, re-check
    who-sees-what (the owner role read now, not from the GET; the
    requester still a member), the app's lifetime identity, the attempt
    binding and that its gesture was first, apply the 7.3.1 transition,
    record the approver and the attempt's `auth_time` (read from the
    attempt row, never from `step_ups`, which another tab can overwrite),
    and for a settings approval re-run the §6.2 rules (including
    `interactive` on) and write the policy row.

#### 7.4.1 Step-up attempts: the binding in one place (Paul's ruling A3, 2026-12-03)

The invariant: **a verified Keymail callback replays exactly the action
the console started that step-up for, once, in the browser session that
started it.** Today the step-up cookie carries `state.verifier.pending`
unsigned, and the callback takes the verifier and the pending token from
it independently, so a client that controls its cookies can pair one
action's verified callback with another parked action (Astra R2 P1-1). This
changes the shared step-up path, for every gated action, not only
approvals:

- New console DB table `step_up_attempts`: `state_hash` (primary key),
  `session_hash`, `address`, `verifier`, `pending_hash` (the parked
  action's token hash), `binding` (empty for ordinary actions; for an
  approval, the approval row's id hash and the stage), `created_at`,
  `expires_at` (`stepUpFlowTTL`), `used_at`, `auth_time`, `gesture_first`
  (bool, set by the callback).
- `spent_gestures(address, auth_time, state_hash)`, primary key
  (address, auth_time): one row per gesture the console has accepted,
  from any callback.
- Starting a step-up (`stepUpGate` and `requireBoundGesture`) parks the
  action, mints state and verifier, writes the attempt, and sets a
  **per-attempt cookie** holding the state alone: name
  `__Host-carlos_stepup_<first 12 hex of hash(state)>` when the console
  sets Secure cookies (an https origin, `s.secure`), and
  `carlos_stepup_<...>` otherwise, since a browser drops a `__Host-` cookie
  without Secure (Fable R4 P2-4); path `/`, HttpOnly, SameSite=Lax, max
  age `stepUpFlowTTL`. The verifier and the pending token never leave the
  server. A browser session holds at most 3 unexpired, unused attempts:
  starting a fourth **retires the oldest** (marked used, its parked action
  burned, its cookie cleared), so abandoned confirmations (Back from
  Keymail, a closed tab) never lock anyone out (Fable R4 P2-4). Separate cookies are what let two tabs each finish their own
  confirmation (Astra R3 P2-4, Fable R3 P2-3); the `__Host-` prefix stops
  a sibling subdomain setting one (Fable R3 P3).
- The callback: the cookie named for the query `state` must exist and
  equal it (constant time). That comparison stays: it is what ties the
  callback to the browser that started it. The attempt is found by
  `hash(state)` and must belong to this browser session, be unexpired and
  unused; it is marked used by one conditional UPDATE **before** the code
  exchange (Keymail's code is single use, so a failed exchange could not
  be retried anyway), and only that attempt's cookie is cleared. The
  exchange uses the attempt's verifier. On an `error` return or a failed
  exchange, the attempt's parked action is burned, as today. After the
  address and `auth_time` checks, the callback records the gesture in
  `spent_gestures` (strict for a bound attempt, storing `gesture_first`
  and `auth_time` on the attempt; insert-or-ignore otherwise), takes
  exactly the attempt's `pending_hash`, never a token from the request,
  and replays it with the attempt's state hash in the replay context
  (beside `stepUpReplayKey`), which the approve handler reads.
- `step_ups` keeps being written for **ordinary** attempts only, so
  ordinary actions keep the five-minute window. A bound attempt's callback
  does not write `step_ups`: approving a session must not make the browser
  fresh for other gated actions, such as a device-login approval (Fable R3
  P3).
- A cookie under the old name (`carlos_console_stepup`), from a step-up
  started before the upgrade, is cleared and refused with today's
  "confirmation expired" message; the person tries the action again.
  Attempts and spent gestures older than a day are pruned by the existing
  sweep.
- The email step-up (`emailStepUp`) is a separate mechanism and is not
  changed; approvals refuse email-method sessions anyway.
- Guard tests (all must exist, against the real callback handler with a
  fake Keymail): a cookie carrying another parked action's token is
  refused; a verified callback for action A replays A only, and approval
  B stays pending; two tabs in one cookie jar, two attempts, each replays
  only its own, in both callback orders; a callback redeemed twice is
  refused the second time; an attempt from another browser session is
  refused; a fourth attempt retires the oldest, whose callback is then refused and whose action never runs; an `auth_time` first
  seen on an ordinary action's callback, or at sign-in, cannot approve; the http-origin console uses the unprefixed cookie name; the same
  `auth_time` presented for two approvals approves only the first; a
  bound attempt writes no `step_ups` row; every existing step-up-gated
  action still completes end to end. The fake Keymail enforces PKCE
  (rejects an exchange whose verifier does not match the challenge), so
  the binding tests cannot pass vacuously (Fable R3 P3).
- Keymail cannot step up (unreachable or unsupported): the page says so
  (`stepUpUnavailable`) and nothing is approved. The session's CLI keeps
  waiting until expiry; nothing falls back to ungated.

### 7.5 Owner approval

- After the requester approves, the row is `owner-pending`; the CLI shows
  the link to send to another owner. The console also emails the
  account's other owners a short note with the link if the mailer
  `notifyCLIIssued` uses makes that small; otherwise the CLI's link is
  enough and email goes on the follow-up list.
- The approving owner needs their own replayed step-up (§7.4).

### 7.6 Session limit

- With no app limit, the splice limit is exactly today's (`MaxDuration`
  plus the margin that lets the box's own limit fire first,
  `interactivehub.go`), so G7 holds. With an app limit L, the splice
  limit is L, timed from the box's attach (the splice start); the spec
  says "from attach", not "from process start". A running session keeps
  the limit it was admitted with; a change applies to the next session.
  Only the app-limit path changes how the limit ends (below); the no-limit
  path keeps today's immediate console End exactly (Fable R3 P3).
- At an app limit, the console sends the box `End{limit}` and then ends
  through the same path as a hangup, waiting the usual bound for the
  box's own End, so the session's End and its end row carry the box's
  `Started` and reason `limit` (Fable R1 P2-4, Astra R1 P2-8). If the box's
  End does not come within the bound, the console's End is used with
  `Started` left empty (unknown) and the attach time recorded separately
  in the end row's detail as `attached`; nothing reports a process start
  the console did not observe (Astra R2 P2-2).
- The CLI's limit sentence: the console sets `Detail` on the End it sends
  the CLI to the app's limit ("tito-classic's 30-minute session limit");
  a new CLI prints a sentence built from it; an old CLI prints today's
  "6 hour limit" sentence, which is wrong only for apps with a shorter
  limit and an old CLI. Release notes say so.

## 8. Audit

New activity actions, each with a one-line sentence in the activity view:

- `interactive-approval-requested`: requester, instance, command, approval id.
- `interactive-approved`: approver, auth_time.
- `interactive-owner-approved`: owner, auth_time.
- `interactive-approval-denied`: who denied.
- `interactive-approval-expired`, `-cancelled` (with why: gone,
  revoked, moot, app trashed/renamed/moved/removed, interactive off).
- `interactive-policy-requested` and the existing `interactive` setting
  action with a sentence per setting, naming who approved a loosening.
- `interactive-start` detail gains `approval`, `approved_by`, `owner_by`.
- `interactive-end` keeps started, ended (so duration) and reason.

## 9. Security properties to attack

1. Replay. A replayed step-up approves one row; the parked action is
   burned on take; `ready → used` is one CAS; nothing reads `used`,
   `denied`, `cancelled` or `expired` as approval.
2. Approving someone else's session. Who-sees-what is applied at GET and
   again inside the approve transaction.
3. Cross-binding. The row fixes account, app, host and argv; only the door
   goroutine holding the id consumes it; a new connection makes a new row.
4. Expiry. Every transition checks `expires_at`; the door's timer ends the
   wait.
5. Gesture binding. Only the replay from a step-up attempt bound to this
   row and stage counts (§7.4.1); the attempt, verifier and parked action
   live server-side and are redeemed once; a gesture's (approver,
   `auth_time`) is spent once across all approvals; no timestamp
   comparison between clocks decides anything. Residual: the approval
   relies on Keymail's user-verified assertion as today's step-up does.
6. Email sessions and Keymail outage fail closed.
7. Authority lost during the wait: re-checked before consume.
8. Loosening needs a gesture: no setting that weakens the gate is applied
   on a CLI credential alone.
9. Old writers cannot weaken policy: it lives in the console DB.
10. Stolen CLI credential plus a phished approval: the device flow's
    residual risk, with its mitigations (code to compare, IP and time,
    one-click Deny). The requester is the credential's owner, so the phish
    has to reach that person.
11. Guessing codes: the device flow's budgets; ~39 bits in 10 minutes.
    Flooding: the pending cap.
12. Service credentials: the zero role set at the mux, unchanged.
13. Rollback: a console rolled back below this release ignores the policy
    table and opens sessions ungated. Accepted; in the release notes.
14. Not covered: the non-interactive run door (§1).
15. Not covered: which console process runs. The approval authorizes the
    instance and the app's console process as the instance serves it
    (§7.2), not an exact command: the box resolves it at attach against
    its serving generation, which can differ from what the channel
    declares (held updates, fallbacks, a deploy just before attach). A
    member who can deploy can change the console process with no
    passkey.
16. App lifetime: policy follows rename and move, survives trash and
    restore, and dies with purge; approvals are bound to the app's
    lifetime identity and cancelled by trash, rename, move and purge, so
    no approval or policy outlives or changes apps (§6.1).
17. Off/on: every change of `interactive` resets the passkey setting to
    on, DB first, so no off/on cycle by any route restores an ungated
    app on a credential alone (§6.2).

## 10. Upgrade and release notes

- First line: after the console upgrade, every app with interactive
  sessions on needs a passkey approval per session; the opt-out command,
  and that it needs an owner's passkey.
- Old CLIs get a sentence telling them to update (§7.1); `carlos run -it`
  needs a terminal, so no unattended use breaks.
- An old CLI says "6 hour limit" for a shorter app limit.
- Not covered: `carlos run` without `-it` (§1).
- No box change; no box roll needed.
- Rolling the console back removes the gate.

## 11. Tests (must exist)

- Door: passkey off is byte-identical to today (existing tests unchanged)
  apart from an app limit; gate on + old Open refused `approval-needed`
  with a row; the approval flow end to end over a real WebSocket with a
  fake Keymail; expiry; cancel by CLI close; cancel by a silent CLI after
  `KeepaliveLost`; drain refuses waiters; deny; owner path; owner approval
  turned on mid-wait sends the session back to `owner-pending`; membership
  removed, token revoked, instance recreated mid-wait each refuse
  `approval-revoked`; consume once; busy after approval spends it; pending
  cap; a console restart then a redial is not capped by the dead boot's
  row; a deploy changing the console process mid-wait refuses
  `approval-revoked`; a box pickup slower than `KeepaliveLost` with a
  keepalive-sending CLI still starts; owner approval turned off mid-wait
  releases an `owner-pending` row.
- Approve page: non-requester and non-owner get the wrong-code answer byte
  for byte and spend budget; email session refused; an approve POST with a
  fresh step-up already recorded still parks and goes to Keymail; a POST
  that is not a replay never approves; one gesture cannot approve two rows
  (two parked POSTs, one callback); owner cannot approve own request;
  owner role re-read at the replay; a dead console boot shows "terminal
  gone".
- Settings: no row means gated; tightening by a member; loosening returns
  202 and applies only on an owner's replayed approval; combination and
  two-owner refusals; limit bounds; strict body; `interactive` mixed with
  the new fields refused; poll door answers only its creator's
  credential; `DELETE` cancels; one live settings approval per app; a
  tightening landing before a loosening's approval makes the apply refuse;
  purge deletes the row and cancels approvals; rename and move carry the
  row and leave the old name at the defaults.
- CLI: prints link and code; old-console path unchanged; exit codes; the
  limit sentence.
- Limit: the console ends the session at the app's limit with the box's
  `Started` in the end row.

## 12. Process

- UX pass in the mockup kit for the approve page (requester, owner and
  setting states; approved, denied, expired, terminal-gone pages), 390 px
  and desktop, light and dark, before copy review.
- Luna copy review for every new string (CLI and console), result committed
  as `docs/superpowers/specs/LUNA-COPY-RESULT-INTERACTIVE-PASSKEY.md`.
- Census card for the root-binary files this changes (the CLI's
  `interactive_cli.go`, `apps_*`, `internal/interactive`'s additive fields),
  Astra verdict on #280.
- Parity rows for the console routes, the poll door and the CLI flags;
  `docs/site/cli.md`.
- Reviews: Fable 5.2 and Astra, under the stopping rules. Rounds 1-3 are done;
  a fourth needs Paul's go (asked 2026-12-03).

## 13. Left to the builder

- Exact copy (Luna).
- Where `carlos apps show` prints settings.
- Whether the owner email lands in part 1 or the follow-up list.
- Route names, if the console has a house pattern that beats
  `/sessions/approve`.

## 14. Round 1 findings and their fixes

| finding | family | fix |
|---|---|---|
| Astra P1-1, Fable P1-2: owner credential turns the gate off | CLI possession must not bypass presence | §6.3 loosening needs a replayed-step-up approval |
| Astra P1-2: gesture spend not atomic | one gesture, one approval | §7.4 replay of the parked POST; parked action burned on take; transition in one transaction |
| Astra P1-3, Fable P1-1: clock comparison, any later step-up counts | proof of presence after the request | §5, §7.4: replay-only, no timestamp decides |
| Astra P1-4, Fable P2-1: authority stale after the wait | admission decides on current state | §7.2 step 7 |
| Astra P1-5, Fable P2-3: old writers drop new config fields | unrelated writes must not weaken policy | §6.1 policy in the console DB |
| Astra P1-6: consume state wrong | every required stage completes | §7.3.1 one transition table |
| Astra P2-7: combinations undefined | settings match effective policy | §6.2 |
| Astra P2-8, Fable P2-4: limit message and end row | audit timestamps accurate | §7.6 |
| Fable P2-2: no read deadline in the wait | approval dies with its connection | §7.2 step 6 |
| Fable P2-5: unbounded pending approvals | flood control | §7.2 step 5 |
| Fable P2-6: run door not covered | honest threat model | §1, §9.14, §10 |
| Fable P3s | — | taken: boot id on the row, strip `approve`, one-owner refusal at the door, gate after `resolveConsole`, Status field types, wake channel lifetime |

## 15. Round 2 findings and their fixes

Round 2: Astra `ASTRA-FINDINGS-INTERACTIVE-PASSKEY-R2.md` NOT READY (one
P1), Fable `FABLE-FINDINGS-INTERACTIVE-PASSKEY-R2.md` READY AFTER FIXES.

| finding | family | fix |
|---|---|---|
| Astra P1-1, Fable P3 (stash token swappable in the step-up cookie); Fable P2-2 (relies on Keymail re-prompting) | one gesture approves exactly its action (repeat of R1: stopping rule 2) | Paul chose A3: §7.4.1 server-side single-use attempt bound to the action and approval stage, `spent_gestures` unique index, guard tests |
| Fable P2-1 (`interactive on` over a stored passkey-off row) | CLI possession must not bypass presence (repeat of R1: stopping rule 2) | Paul chose B: §6.2 turning interactive off resets the passkey setting |
| Astra P2-1, Fable P2-3 (approved command not what runs) | execution matches the approved request | §7.2 step 7 re-resolves and compares; what an approval authorizes stated; residual in §9.15 |
| Astra P2-2 (fallback invents a start time) | audit timestamps describe observed execution | §7.6 `Started` unknown, `attached` recorded separately |
| Astra P2-3, Fable P2-4 (rename, move, purge) | policy belongs to the app's lifetime | §6.1 carry on rename and move, delete and cancel on purge |
| Astra P2-4 (mixed settings across two stores) | consuming an approval applies its whole change | §6.3 mixing refused; CLI orders two calls |
| Fable P2-5 (stale settings change applied) | settings match effective policy | §6.3 rules re-run at apply; one live settings approval per app |
| Fable P2-6 (reader and deadline handover) | the approval dies with its connection | §7.2 step 6 one reader, deadline refreshed to the end |
| Fable P2-7 (dead-boot rows count against the cap) | flood control | §7.2 step 5 |
| Fable P3s | — | taken: requester may deny at `owner-pending`; checks before parking; park the row id; settings rows exempt from the dead-boot rule and table fixed; Ctrl-C cancels a settings approval; drain rule dropped; re-check and consume in one transaction; one-owner re-check on the return to `owner-pending`; owner approval turned off releases the row; no-limit keeps today's splice limit; running sessions keep their limit; guess budget not spent twice |

## 16. Round 3 findings and their fixes

Round 3: Astra `ASTRA-FINDINGS-INTERACTIVE-PASSKEY-R3.md` NOT READY (one
P1), Fable `FABLE-FINDINGS-INTERACTIVE-PASSKEY-R3.md` READY AFTER FIXES.

| finding | family | fix |
|---|---|---|
| Astra P1-1, Fable P2-4 (trash deletes the policy; restore loses it) | CLI possession must not loosen policy | §6.1 trash keeps the policy and cancels approvals; purge deletes |
| Astra P2-1 (command claim broader than the window) | execution matches the approved request | §7.2 the approval authorizes the console selector; page labels the channel's declaration; §9.15 |
| Astra P2-2 (approval creation races app removal) | pending authority belongs to an app lifetime | §6.1 lifetime identity on approvals, under the name lock, re-checked at create, apply and consume |
| Astra P2-3, Fable P2-1 (reset ordering; other off routes) | CLI possession must not bypass presence (third appearance; rule 2: enforced in one place) | §6.2 reset on every `interactive` change, DB first; passkey-off refused while off; off cancels settings approvals |
| Astra P2-4, Fable P2-3 (one cookie, two tabs) | independent attempts must not invalidate each other | §7.4.1 per-attempt `__Host-` cookies, at most 3 outstanding |
| Fable P2-2 (spent gestures only from approvals) | one gesture, one approval | §7.4 item 3, §7.4.1 every verified callback records its gesture; approvals need theirs first |
| Fable P3s | — | taken: bound attempts write no `step_ups`; `auth_time` from the attempt row; failed callbacks burn the parked action; fake Keymail enforces PKCE; `__Host-` cookie; passkey off while pending makes the approval moot; re-resolution on the re-read record; no-limit path unchanged; §12 round count |

## 17. Round 4 findings and their fixes

Round 4 (Paul's go, rev-4 diff only): Astra
`ASTRA-FINDINGS-INTERACTIVE-PASSKEY-R4.md` READY AFTER FIXES, Fable
`FABLE-FINDINGS-INTERACTIVE-PASSKEY-R4.md` READY AFTER FIXES. No P1: the
review stops; these P2 fixes are applied without another round (rule 1),
and the code reviews re-check them.

| finding | family | fix |
|---|---|---|
| Astra P2-1, Fable P2-1 (name-lock identity not durable) | pending authority belongs to a durable app lifetime | §6.1 keyed by `apps.lifetime`; name lock for serialization only; restart test |
| Fable P2-2 (purge paths outside `forgetAppTx`) | policy belongs to the app's lifetime | §6.1 lifetime keying covers every removal path; sweep prunes dead lifetimes; test per path |
| Fable P2-3 (sign-in gesture not recorded) | one gesture, one approval | §7.4 item 3 sign-in callback records its `auth_time` |
| Fable P2-4 (attempt cap locks out; `__Host-` on http) | existing gated actions keep working | §7.4.1 retire the oldest; prefix only on https |
| Astra P2-2, Fable P2-5 (CLI order vs the on-edge reset) | a combined command leaves the requested policy | §6.3 `--interactive on` first; tightenings accepted while off; combination test |
| Fable P3s | — | taken: moot then re-gated refuses; §7.3.1 and §8 cancel reasons; re-gating on repeated `--interactive on` in §6.4 and the release notes |
