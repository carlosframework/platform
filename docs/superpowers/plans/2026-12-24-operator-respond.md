# Operator Respond (Slice 2) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `carlos operator suspend|takedown|restore|actions` lets an ops owner, or an agent within limits the console enforces, stop an account, a person or one app, and undo it completely.

**Architecture:** One table of actions is the only source of truth. What is turned off (hosts, changes, email, push, storage, sign-in) is always worked out from the actions still open, by the door at once and by a minute pass until it is in force. Boxes already obey a turned-off host list in each account's limits record, so nothing here needs a box release.

**Tech Stack:** Go, SQLite, the console's `routeDecl` table, the limits record, IAM store policies, `clireg`.

**Spec:** `docs/superpowers/specs/2026-12-23-operator-review-and-suspension-design.md` (sections 5, 7, 9 and 11)

## Global Constraints

- Public repo: no real account, detection rule, limit or protected name anywhere. Fixtures use `example.com` and `shop`.
- Nothing deletes data, settings, domains or credentials. Restore puts back exactly what was there before.
- Owners and visitors never see the reason or the evidence. An account's history says only that the platform suspended it.
- Everything a customer can choose is under a JSON key named `untrusted`.
- An action in force is never cleared by a plan change, payment, sponsorship or lapse pass.
- A fact the console can't read refuses the agent. It never lets it through.
- The agent never sends a notice, deletes, or restores what a person did.
- User-facing text goes through copy review before it is written into files. No em dashes in copy.
- Pass `ctx` down; no `time.Sleep` in tests. Commit subjects under 80 characters. Stage files by name.

## Review Focus

1. An owner creates an app, instance or domain the moment before a suspension: it is off too, on the next pass at the latest (Task 2).
2. An account and one of its apps are both stopped, and only the account is restored: the app stays off (Tasks 1 and 2).
3. The app's email was already paused for a cap or by hand: restoring brings that pause back and doesn't start the mail (Task 4).
4. A suspended person holds a second tab, a second CLI token and an unfinished sign-in link: all are refused, and all work again after a restore (Task 5).
5. The console restarts, or storage fails, halfway through: the action stays open, says which part isn't in force, and the pass finishes it (Tasks 2, 4 and 6).

---

### Task 1: Actions, who may act, and the agent's limits

**Files:**
- Create: `internal/console/opactions_store.go`, `internal/console/opactions_policy.go`, and a `_test.go` for each
- Modify: `internal/console/store.go` (migration), `internal/console/store_gate.go`, `internal/console/server.go` (`Config`), `cmd/console/main.go`

**Interfaces:**
- Produces:
  - `type OperatorAction struct { ID int64; Kind, Address, App string; AccountID int64; Reason, Evidence, By, Credential string; At, UndoneAt time.Time; UndoneBy, UndoneReason string }`, with `Kind` one of `account`, `person`, `app`. `Credential` is the moderator's `credential_id`, which survives a rotate and is fresh on every mint. It is empty for a person.
  - `func (s *Store) OpenAction(ctx, a OperatorAction, mail []operatorMailRow, limit int, now time.Time) (int64, error)`; `UndoAction(ctx, id int64, by, reason string, now time.Time) error`; `OpenActionsFor(ctx, accountID int64) ([]OperatorAction, error)`
  - `ErrActionOpen` (carries the open action's ID), `ErrActionLimit`, `ErrActionUndone`
  - `type ModeratorPolicy struct { DailyLimit int; Protected []string }` from `CONSOLE_MODERATOR_POLICY`: `{"daily_limit": n, "protected": ["<sqid>", "<address>"]}`
  - `func (s *Server) operatorActor(w, r) (Principal, bool)`; `func (s *Server) moderatorMayAct(ctx, target OperatorAction) error`

- [ ] **Step 1: Failing store tests.** A second open action on one target is `ErrActionOpen`; after an undo, a new one is allowed. An app action and its account's action are open together. `limit` counts every moderator's actions of all three kinds in the last 24 hours, restored ones included, inside the insert's own transaction: with a limit of 2, ten concurrent calls open exactly 2. A person's actions neither count nor are limited. A failed mail row insert leaves no action.
- [ ] **Step 2: Implement** `operator_actions` (partial indexes on open rows by account and by address) and `operator_mail` (Task 6 sends it). The stored target is one column (`<sqid>`, `<sqid>/<app>` or an address), so both tables go in `claimSQLTables` as `NonApp` with the reason that they grant no app authority. A database restored from before this change gets them on start.
- [ ] **Step 3: Failing gate tests.** `operatorActor` admits an ops-account owner and a moderator whose minter still is one. A fleet operator who isn't an ops owner gets a 403 with a JSON `error`; everyone else gets the bare 404.
- [ ] **Step 4: Failing `TestModeratorMayAct`**, one row per refusal: no policy; a malformed policy (the console still starts, and logs it without its contents); limit 0; no evidence; the ops account; an operator; an account an operator belongs to; a paid plan; a live subscription; a sponsored account; a platform account; a platform's customer; a protected sqid; a protected address in any case; a person in any such account; and any of these reads failing. A free account with none of these is allowed.
- [ ] **Step 5: Implement.** A person acting is refused only for themself, an ops owner, and the ops account. **Run** `go test ./internal/console -run 'OperatorAction|ModeratorMayAct|StoreGate'`. **Commit.**

### Task 2: Turn the hosts off

**Files:**
- Create: `internal/console/opactions_hosts.go`, `internal/console/opactions_hosts_test.go`
- Modify: `internal/console/accountplans.go`, `internal/console/planlimits.go`
- Test: `internal/host/plans_pass_test.go`

**Interfaces:**
- Consumes: `OpenActionsFor`, `lapseInventory`, `lapseHosts`, `disabledColumn`, `lapseLock`
- Produces: `account_plans.operator_disabled`; `AccountPlanRow.OperatorDisabled []string`; `func (s *Store) SetOperatorDisabled(accountID int64, hosts []string, now time.Time) (bool, error)`; `func (s *Server) operatorHosts(ctx, acct *Account, open []OperatorAction) ([]string, error)`; `func (s *Server) convergeActions(ctx, acct *Account, now time.Time) error`

A box matches `*.<parent>` one label deep. So an account's list is `<sqid>.<apps domain>`, `*.<sqid>.<apps domain>`, and every host in the inventory (workers, instances on their own names, custom domains and catch-alls). An app's list is `<app>.<sqid>.<apps domain>`, the same with `*.` in front, and its own inventory hosts.

- [ ] **Step 1: Failing host tests.** An account's list covers an app created after it was computed. An app's list covers none of its siblings. An unreadable inventory still turns off the two computed names, returns an error, and never shortens a list already in force. Static, linked and path-mapped apps are each covered, or named in the error.
- [ ] **Step 2: Failing publish tests.** The record's `Disabled` is the sorted union of both columns, and the revision rises. A plan change, a payment, a new sponsorship, `convergeLapse` and `clearLapseOff` each leave `operator_disabled` as it was. The owner's lapse page (`planlapse_keep.go`) shows none of these hosts as lapsed.
- [ ] **Step 3: Failing box test** in `plans_pass_test.go`: with a record holding `*.<sqid>.<apps domain>`, `planDisabledFor` and `planDisabledRoute` are true for a new app's host, and false for another account's.
- [ ] **Step 4: Implement.** `convergeActions` runs under `lapseLock`, writes the column, publishes the row at once and bumps the serial. The plan limits pass runs it each minute for accounts with an open action or a non-empty column. With no catalogue, or a plan the catalogue can't price, it returns an error saying so. **Run** `go test ./internal/console ./internal/host -run 'OperatorHosts|Lapse|PlanLimits|PlanDisabled'`. **Commit.**

### Task 3: Refuse changes, in one place

**Files:**
- Create: `internal/console/suspendgate.go`, `internal/console/suspendgate_test.go`
- Modify: `internal/console/routedecls.go`, and the handlers classed `offOwn`

**Interfaces:**
- Produces: `routeDecl.Off offClass` with `offUnset`, `offRefuse`, `offAllow`, `offOwn`; `func (d routeDecl) offClass() (offClass, bool)`; `func (s *Server) suspended(ctx, accountID int64, app string) (bool, error)`; `func (s *Server) refuseSuspended(w, r, acct *Account, app string) bool`

`registerDecls` wraps every door. A door that can change something and has `{account}` or `{sqid}` in its path is `offRefuse` without saying so. One without must name its class. The wrapper refuses only a caller who belongs to the account (a member, or its own credential), so nobody else learns that it is suspended.

| Class | Doors |
|---|---|
| `offRefuse` | the default; also `GET …/instances/{host}/interactive`, which opens a shell |
| `offAllow` | sign in and out, revoking a session or credential, the billing portal and `billing/renewal` (cancelling), POST doors that only read, box and webhook doors, operator and system doors |
| `offOwn` | doors that learn the account from a body or token: `/invite/{token}`, `/sessions/approve`, `link/*`, `/api/link*`, `relay/rotate`, demo claims into an account |

- [ ] **Step 1: Failing `TestEveryDoorHasAnOffClass`:** walk `routeDecls`; fail for a changing or methodless door with no class, for `offOwn` with no case in the behaviour table, and for `offAllow` with no reason in the test's list.
- [ ] **Step 2: Failing `TestSuspendedDoors`**, through the real router. For every `offRefuse` door: a member and an admin credential of a suspended account get 403 with `"code":"suspended"` (a page in the browser), and the handler never runs. The account's name and its sqid behave the same. A non-member gets exactly the answer they got before. For a taken-down app, its own doors refuse and a sibling's don't. Reads answer 200. A failed lookup refuses with a 503.
- [ ] **Step 3: Implement.** One indexed query per changing request, and none for reads. Classify the doors, then add `refuseSuspended` to each `offOwn` handler. **Run** `go test ./internal/console -run 'OffClass|Suspended|Route|Census|Claim'`. **Commit.**

### Task 4: Hold email, push and storage

**Files:**
- Create: `internal/console/opactions_holds.go`, `internal/console/opactions_holds_test.go`
- Modify: `internal/mailwire/mailwire.go`, `internal/console/apimail.go`, `internal/console/apipush.go`, `internal/console/apiinstancesender.go`, `internal/console/planstorage.go`, `internal/console/apimedia.go`, `internal/objstore/{objstore,provisioner,walk,aws,memprovisioner}.go`, and the `EnsureUser` wrappers in `internal/console/claim_backends.go`, `claim_purge_backend.go` and `claim_store_effects.go`

**Interfaces:**
- Consumes: `convergeActions`, `OpenActionsFor`
- Produces: `mailwire.PauseKindSuspended = "suspended"`; table `operator_holds (target, kind, ref, prior)`, `NonApp` like Task 1's; `objstore.DenyMode` (`DenyNone`, `DenyWrites`, `DenyAll`) replacing `denyWrites bool` in `EnsureUser`; `objstore.Record.Suspended`

- [ ] **Step 1: Failing email and push tests.** Every sender of a suspended account is held, per-instance senders included, with the earlier pause saved first. The cap, hourly and daily plan passes and a day roll don't lift it. `carlos email pause --resume`, an instance's resume and `carlos push resume` answer 409 naming the action. Restore puts back no pause, a cap pause or a manual pause exactly as it was. In `mailwire`, a pause of a kind the reader doesn't know still holds, so released boxes obey it.
- [ ] **Step 2: Failing storage tests.** `DenyAll` adds an unconditional `Deny s3:*` on the bucket and its objects. `DenyWrites` gives today's policy byte for byte. The plan pass can't loosen a suspended store. Restore returns to `DenyWrites` when the plan still denies writes, and to `DenyNone` otherwise. No key is minted or deleted either way. Media jobs refuse a suspended store.
- [ ] **Step 3: Implement**, called from `convergeActions` after the hosts. Each part is tried even when another fails, and its result is kept as `apps`, `email`, `push` and `storage`: `done`, `pending` or `failed`. **Run** `go test ./internal/mailwire ./internal/objstore ./internal/console -run 'Pause|Suspend|Deny|Store|Hold'`. **Commit.**

### Task 5: Suspend a person

**Files:**
- Modify: `internal/console/store.go`, `internal/console/svcprincipal.go`, `internal/console/authstore.go`, `internal/console/apiinteractiveapproval.go`, `internal/console/emailsignin.go`
- Test: `internal/console/opactions_person_test.go`

**Interfaces:**
- Produces: `const personOpenSQL`, one `NOT EXISTS` clause on open `person` actions; `func (s *Store) PersonSuspended(ctx, address string) (bool, error)`; `func (s *Store) SuspendedPersonReach(ctx, address string) (only []Account, credentials []CLIToken, err error)`

- [ ] **Step 1: Failing tests.** With a person suspended, `SessionAddress`, `SessionInfo`, `SessionMethodID`, `CLIPrincipalContext`, `CLITokenAddressContext` and `personCredentialLiveQ` each refuse, looking exactly like an unknown token. Keymail, email code, email link, social and CLI-approve sign-ins make no session and show one plain page. Every sign-in method linked to the person is covered. After a restore, the same cookie and the same token work.
- [ ] **Step 2: Failing census test:** any SQL in the package that reads `sessions` or `cli_tokens` by `token_hash` holds `personOpenSQL`, or is listed with a reason.
- [ ] **Step 3: Failing reach test:** `only` lists the accounts where they are the single member. `credentials` lists live service credentials they minted elsewhere. Those keep working, because a shared account's deploys may depend on them.
- [ ] **Step 4: Implement**, with the clause inside each lookup's own statement so it can't go stale. **Run** `go test ./internal/console -run 'Person|Session|SignIn|Principal|Token'`. **Commit.**

### Task 6: The doors, the emails and the confirmation

**Files:**
- Create: `internal/console/apioperatoract.go`, `internal/console/opactions_mail.go`, `internal/console/opactions_confirm.go`, and a `_test.go` for each
- Modify: `internal/console/routedecls.go`, `internal/console/apioperator_test.go`, `internal/console/opaudit.go`, claim fixtures and probes

**Interfaces:**
- Consumes: everything above; `planNoticeRecipients`, `deliverHTML`, box status reports
- Produces these doors, each `Allow: svcrole.Exactly(svcrole.Moderator)` except the notice door, which takes no credential:

```
POST /api/cli/operator/accounts/{account}/suspend              {reason, evidence, hold_notice}
POST /api/cli/operator/people/{address}/suspend                {reason, evidence, hold_notice}
POST /api/cli/operator/accounts/{account}/apps/{app}/takedown  {reason, evidence, hold_notice}
POST /api/cli/operator/actions/{id}/restore                    {reason}
POST /api/cli/operator/actions/{id}/notice                     {do: "send"|"drop"}
GET  /api/cli/operator/actions?open=1&after=<cursor>
GET  /api/cli/operator/actions/{id}
action: {id, kind, account, at, by_agent, undone, parts:{apps,email,push,storage}, hosts:[{state, box}],
         notice, ops_email, subscription, elsewhere:[…], untrusted:{address, app, reason, evidence, by, …}}
```

- [ ] **Step 1: Failing door tests.** An empty reason is 400. An open target is 409 with its ID. With no catalogue, `account` and `app` are 409 with the reason and write no row, while `person` works. An agent restoring a person's action, or another credential's, gets 403. `subscription` is true when there is a live one, and Stripe is never called. `elsewhere` names linked deployments and customer-fleet boxes, where only public traffic stops. `TestModeratorDoors` and `TestOperatorDoorsMarkUntrusted` cover the new doors, and prove no role reaches the notice door.
- [ ] **Step 2: Failing email tests.** An agent's action commits together with one row per ops owner. With no ops owner or no way to send email, the action is refused and nothing changes. The email holds the reason, the evidence with `https` written `hxxps`, and the exact restore command. A failed send is retried, survives a restart, and shows as unsent in `actions`. A person's action queues the owner's notice unless held; an agent's is always held. `send` and `drop` each work once. A platform's customer is told through the platform's owners, as `planNoticeRecipients` does.
- [ ] **Step 3: Failing audit tests.** The ops log has the actor, target, reason and evidence. The account's own history has one line with none of them.
- [ ] **Step 4: Failing confirmation tests.** The console asks each platform host over HTTPS, 8 at a time, 5 seconds each, never following a redirect and never asking a custom domain (its DNS belongs to the customer). `503` with `X-Carlos-Answer: plan-disabled` is `off`; `X-Carlos-Box` is matched to a box's label by its hash. Anything else is `answering`, and an error is `unknown`. After a restore, the page being gone is `on`.
- [ ] **Step 5: Implement.** The POST answers 202 with the action, and the CLI follows with GETs. **Run** `go test ./internal/console -run 'Operator|Moderator|Claim|Route|Notice'`. **Commit.**

### Task 7: The commands

**Files:**
- Modify: `operator.go`, `operator_test.go`, `parity/parity.tsv` (then `make parity-doc`), `docs/site/cli.md`, `AGENTS.md`

- [ ] **Step 1: Copy review with Paul.** The deck holds help, prompts, results, errors, the refusal an owner sees, the sign-in refusal, both emails, the history line and the docs section.
- [ ] **Step 2: Failing tests.** `suspend account`, `suspend person`, `takedown <sqid>/<app>`, `restore <id>`, `actions [--open]` and `notice <id> send|drop` call their doors with exactly what was typed. `--reason` is required. Each action prints its ID and the exact restore command first, before it waits. The wait ends when every host has confirmed, or after 90 seconds with a non-zero exit, naming each host and part not yet in force. `--json` prints one object. Customer text is escaped on a terminal.
- [ ] **Step 3: Implement**, then docs and parity. In AGENTS.md, replace "Today it only reads" with the enforced limits, and say that a new door needs an off class.
- [ ] **Step 4: Run** the root package's targeted tests, `make code-health`, `gofmt -l`, `go vet`, darwin and windows builds, and `make census-card`. **Commit.**

### Task 8: Review and dev check

- [ ] Astra reviews the whole branch, three rounds at most, with Task 3's door classes and Task 5's token lookups called out.
- [ ] CI green on amadan. Ask Paul to say merge.
- [ ] Dev, with a throwaway account: a web app with a schedule and a worker, a static site, a store, a sender and a custom domain. Suspend it, time how long until every address is off (target: under a minute), and confirm nothing wakes, storage reads fail with the app's own key, email doesn't send, and a deploy is refused. Restore, and confirm each is back. Repeat for one app and one person.
- [ ] Dev, with a moderator credential: every refusal in `TestModeratorMayAct` that can be set up safely, the daily limit, and the email arriving. Then revoke the credential, clear the policy and delete the throwaway account.
- [ ] Ask Paul before any flagship release, and for the flagship's daily limit and protected list.

## Decisions for Paul

1. **One extra command.** `carlos operator notice <id> send|drop`. The spec says a person sends a held notice but names no command for it.
2. **A suspended person's service credentials keep working** in accounts they share, so other people's deploys don't break. The command lists them so they can be revoked.
3. **A suspended owner can still** read, sign out, revoke credentials and cancel their subscription. Everything else is refused.
4. **CLI only.** #2120 also asks for console buttons. The approved spec has none, so they would be a later slice.

## Known limits

- Suspending a person doesn't stop them signing up again with another address.
- The confirmation asks from outside. It names the boxes that answered, not every box holding the app, and an app could imitate the page until its box acts. Boxes reporting it themselves needs a box release.
- A command or shell already running finishes before its app stops (spec section 11).
