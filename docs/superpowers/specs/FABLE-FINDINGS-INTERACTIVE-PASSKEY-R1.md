Reviewer: Fable (claude-fable-5-2, claude -p, read-only tools), same brief and commit. Verbatim below.

# Fable review, round 1: interactive passkey gate spec at e94a80ce0

**Verdict: NOT READY.** Two P1s, six P2s, six P3s. Nothing was edited or run; findings come from reading the spec against the code.

## P1

### P1-1. The gesture is not bound to the approval (§7.4 rules 2 and 3, §9.5)

Family: one gesture approves exactly the session it was made for.

**Problem.** Freshness is inferred from timestamps on a shared, per-browser-session row, which fails three ways:

- **Any later step-up counts.** `step_ups` is one row per browser session, upserted by every gated action (`stepup.go:160-167`, `:498`). A gesture made for a token revoke or a `carlos auth login` approval has `auth_time > created_at` and is "unspent" on session approvals.
- **The spent check is a time-of-check race.** The spec puts it in `requireSessionGesture`, apart from the approve CAS. Two POSTs on one gesture can both pass it.
- **Two clocks are compared.** `auth_time` is Keymail's clock in whole seconds (`keymail.go:259-260`) and `created_at` is the console's. The callback accepts `auth_time` up to 60 s in the future (`stepup.go:81`, `:169-172`).

**Failure scenarios.**

- Malware on a laptop holds the CLI credential and the console cookie. It keeps an approval pending by redialling every 10 minutes and re-POSTs approve. The first time the person steps up for anything else, the POST lands. A session opens with no gesture made for it.
- With Keymail's clock ahead, a gesture made up to 60 s before the request counts.
- With Keymail's clock behind by N seconds, a real gesture within N seconds of the request never satisfies rule 2, and the page loops.

**Fix.** Drop rules 2 and 3 and the force mode. Approve lands only when the request is the server's own replay of the POST this approval parked (`stepUpReplay(r)`, `stepup.go:516-522`, already used in `billingretire.go:243`) and the session method is Keymail.

- The parked action is session-bound and burned on take (`stepup.go:234-279`), so one gesture gives one replay and one approval.
- Causality comes from the console alone, with no clock comparison.
- A first POST always parks, even if a fresh step-up exists.
- The email step-up also calls `resume` (`emailsignin.go:681`), so keep the method check.
- Record `auth_time` on the row for audit only.

### P1-2. An owner's CLI credential alone turns the gate off (§6, G1)

Family: the CLI credential alone opens nothing.

**Problem.** `--interactive-passkey off`, `--interactive-owner-approval off` and raising the limit go through the existing PUT. That door checks only `acct.Role != RoleOwner` on a bearer credential (`apiinteractivesetting.go:53-56`, `routedecls.go:1111`) and has no step-up.

**Failure scenario.** With a stolen owner credential, `carlos apps set tito-classic --interactive-passkey off` followed by `carlos console` gives a production shell with no gesture. That is exactly §1's threat. G1 says "however obtained".

**Fix.** Every loosening needs a passkey gesture. Either make loosening browser-only behind `requireFreshAuth`, or have the PUT open the same link-and-code approval. Tightening stays as it is. The owner opt-out ruling is untouched; it just costs a gesture.

## P2

1. **Stale door state after the wait (§7.2).** Family: admission decides on current state.
   - The record, setting, membership and credential are read before the upgrade (`apiinteractive.go:103`, `:148`, `:167`, `:188`), then used up to 10 minutes later for the console command, fleet and incarnation (`:284-294`).
   - `InteractiveAdmit` re-checks only move, busy and import (`provision/interactive.go:62-77`).
   - A member removed, a token revoked, owner approval switched on, or an instance moved or recreated mid-wait is not seen.
   - Fix: after full approval and before consume, re-read the record and settings, re-prove membership and credential liveness, then resolve the console command, fleet and incarnation. Also check at the approve POST that the requester is still a member.

2. **No read deadline during the wait (§7.2 step 4).** Family: the approval dies with its connection.
   - `receiveOpen` clears the deadline (`apiinteractive.go:378`) and the reader sets one only once spliced (`:535`).
   - A CLI that vanishes without a FIN stays approvable for 10 minutes. An approval then starts the process on production with nobody attached.
   - Fix: a `KeepaliveLost` read deadline, refreshed per frame, for the whole wait. The CLI already sends keepalives every 15 s (`interactive_cli.go:404`).

3. **Owner approval and the limit fail open under old writers (§6, §9.10).** Family: absence is the safe value.
   - An older binary that rewrites `config.json` drops keys it does not know (`appconfig.go`, the `Interactive` field comment; `store.go:75-78`).
   - That is safe for `interactive_passkey_off`. It silently removes `interactive_owner_approval` and `interactive_limit_seconds`.
   - Old writers are an old CLI in direct-bucket mode, or a console rolled back and forward.
   - Fix: keep the three settings in the console database, since the console is their only reader. Otherwise write this loss into §9.10 and the release notes.

4. **Session limit (§7.6): the end row and the CLI message are wrong.** Family: the audit trail is complete.
   - The limit path returns the console's own End without waiting for the box's (`interactivehub.go:757-761`). `Started` is set only by the box (`host/interactive.go:713`), so limit-ended sessions have no duration, against G6.
   - The CLI prints "ended at its 6 hour limit" for any limit (`interactive_cli.go:62`, `:513`).
   - The console never learns `started`; its timer runs from the splice.
   - Fix: end through `hangUp` so the box's End, with `Started` and reason `limit`, becomes the session's. Say the timer runs from attach. Carry the limit to the new CLI for its sentence, and note that old CLIs say 6 hours.

5. **Pending approvals are unbounded per person (§7.2, §7.3).** Family: flood control.
   - The only bound is 60 dials per window per token (`authcli.go:100`).
   - Each dial becomes a row kept 90 days, an audit row and a socket held 10 minutes.
   - Fix: cap live approvals per requester, say one per instance and three in total, refusing the rest with a sentence.

6. **§1 overstates what the gate closes.** Family: an honest threat model.
   - The non-interactive run door admits any member credential, with no setting and no gesture (`apiruns.go:70-78`, `:382-390`).
   - A stolen credential can still run `carlos run -- bin/rails runner …` against the Classic database.
   - Fix: say so in §9 and the release notes, and file the follow-up. The non-goal stands.

## P3

- A console restart or cutover leaves approvable rows with no door behind them. Add the boot id to the row, have the page say the terminal has gone, and have a draining console refuse its waiters at once.
- `Open.approve` is re-marshalled to the box (`interactivehub.go:648`). That is harmless because the box decodes non-strictly (`host/interactive.go:485`), but say so or strip it.
- An account that drops to one owner later waits 10 minutes and then expires. Refuse at the door instead.
- §7.2 does not say whether the gate runs before or after `resolveConsole`. The approve page needs the resolved command.
- Give the `Status` fields (`url`, `code`, `expires`) their types, and say whether the code is in the URL only or also separate.
- Name the wake channel's lifetime and cleanup.

## Verified as claimed

- An old CLI prints the refusal's Detail and exits 2 (`interactive_cli.go:549-550`).
- An old console ignores `approve`, because the Open decode is non-strict (`apiinteractive.go:375`).
- The strict PUT refuses unknown keys.
- The box ends the process with reason `limit` on the console's End (`host/interactive.go:581-595`, `:901`).
- Service credentials stay refused by the zero role set (`routedecls.go:834`, `:1111`).
- The wait holds no lifetimes unit or reservation.
- Passkey-off stored only when off does fail closed under old writers.
