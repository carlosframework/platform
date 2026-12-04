Reviewer: Fable (claude-fable-5-2, claude -p, read-only tools), same brief and commit. Verbatim below.

**Verdict: READY AFTER FIXES.** No P1, five P2s, three P3s. Nothing was edited or run; all code was read with `git show a16be8f89a1d:<path>`.

## Round-3 P1s and P2s

| Finding | Status |
|---|---|
| Astra P1-1 / Fable P2-4 (trash deletes the policy) | Partly: trash is right; the purge half was narrowed and now misses removal paths (P2-2) |
| Astra P2-1 (command claim too broad) | Resolved |
| Astra P2-2 (approval creation races app removal) | Partly: the identity the spec names cannot be stored on a row (P2-1) |
| Astra P2-3 / Fable P2-1 (reset ordering, other off routes) | Resolved; the fix contradicts §6.3's CLI call order (P2-5) |
| Astra P2-4 / Fable P2-3 (one cookie, two tabs) | Resolved; the cap and the cookie prefix bring new problems (P2-3, P2-4) |
| Fable P2-2 (gestures recorded only by approvals) | Partly: the sign-in callback is still outside the mechanism (P2-3 below, numbered P2-3a) |

## P2

### P2-1. §6.1 names a lifetime identity that does not survive a restart
- **Problem.** The spec says approvals record "the identity the name-lock convention in `apppolicy_names.go` keys on". That is `AppIncarnation{createdAt, freed}`, and `freed` is an in-memory counter.
- **Evidence.** `apppolicy_names.go:27` ("The count lives in memory: a restart ends every request that read one"); `AppIncarnationContext` also answers not-live for a trashed app. Settings approvals survive a restart (§7.2 step 5).
- **Failure scenario.** A builder stores `(created_at, freed)` on the row. After a restart `freed` is 0 again, so a settings approval made before it either never matches or matches on `created_at` alone, which has one-second resolution.
- **Fix.** Name `apps.lifetime` (`store.go:597`, minted in `insertAppRow`, "a purge and recreate mints anew") as the identity stored on approvals, and compare it inside each transaction. Note that trash does not take the name lock or count a freed name (`store.go:3569`, a single UPDATE), so the in-transaction check is what covers trash, not the lock.
- **Family.** Pending authority belongs to an app lifetime.

### P2-2. §6.1 purge now covers only `forgetAppTx` callers; four other paths delete an app row
- **Problem.** Rev 3 said "every other removal path"; rev 4 says "`forgetAppTx`, which purge and a linked app's delete both run; the builder lists every caller".
- **Evidence.** Paths that delete an `apps` row without `forgetAppTx`: `claim_app_identity.go:164` (`PurgeClaimAppRow`), `demo_expiry.go:383`, `demo_claim_transfer.go:949`, `store.go:1950` (account reap). `MarkClaimAppRetired` also trashes outside `TrashAppRow`.
- **Failure scenario.** A claim-mode purge frees the name with the policy row and live approvals intact. The next app of that name inherits owner approval, the limit and `passkey_off`, and a pending settings approval can still land on it. The §6.2 on-edge reset hides the `passkey_off` case only when `interactive` is turned on through the PUT.
- **Fix.** Key `interactive_policies` and approvals by `apps.lifetime` instead of the name, so no removal path matters. Otherwise restore "every path that deletes or trashes an app row" and list these five by name, with a test each.
- **Family.** Policy belongs to the app's lifetime.

### P2-3. §7.4 item 3 says every verified Keymail callback records its gesture; the sign-in callback is not in §7.4.1
- **Problem.** §7.4.1 only describes the step-up callback. Sign-in goes through `handleCallback`, has no attempt row, and already turns a gesture into presence.
- **Evidence.** `server.go:3883-3886` passes a fresh sign-in's `auth_time` to `finishSignin`; `keymail.go:259` returns `auth_time` on any exchange.
- **Failure scenario.** Under the spec's own hypothesis (Keymail answers inside `max_age` without prompting), a person signs in at T. A bound attempt a minute later gets T, its strict insert is first, and the approval lands on the sign-in gesture. That is the "browser session alone" anti-goal.
- **Fix.** `handleCallback` inserts (address, `auth_time`) with insert-or-ignore whenever the grant carries one, fresh flag or not. Add the guard test "an `auth_time` first seen at sign-in cannot approve".
- **Family.** One gesture, one approval.

### P2-4. §7.4.1 the three-attempt cap and the `__Host-` prefix both break the shared step-up path in ordinary use
- **Cap.** An attempt is freed only by a callback. Pressing Back from Keymail, or closing the tab, leaves it outstanding for `stepUpFlowTTL` (10 minutes). Three of those lock the person out of every gated action, including approving `carlos auth login` and the session approval itself, which expires in the same 10 minutes. Today a retry always works (`stepup.go` `stepUpGate` just overwrites the cookie).
  - **Fix.** On a fourth start, retire the oldest outstanding attempt (mark it used, burn its parked action, clear its cookie) instead of refusing. Change the guard test to match.
- **Prefix.** The spec sets `Secure` unconditionally, but the console sets it only on an https origin (`server.go:2047`, `:3018-3024`). A browser rejects a `__Host-` cookie without `Secure`, so on an http origin every step-up ends in "Confirmation expired". Go's cookie jar does not enforce prefixes, so the guard tests would pass while browsers fail.
  - **Fix.** Use the `__Host-` name when `s.secure`, and the unprefixed name otherwise; say so, as `demoReportCookie` (`apidemoreports.go:22`) is the only existing prefixed cookie.
- **Family.** Independent attempts must not invalidate each other; existing gated actions keep working.

### P2-5. §6.2's reset on every `interactive` PUT contradicts §6.3's fixed call order
- **Problem.** §6.3 (unchanged) has the CLI send the policy call first, then `interactive`. Rev 4 refuses passkey-off while `interactive` is off and resets it on every `interactive` PUT.
- **Evidence.** `apps_updates.go:141` sends the interactive call last today.
- **Failure scenario.** `carlos apps set app --interactive on --interactive-passkey off` on an app that is off: the passkey call is refused. On an app that is on: the owner approves with a passkey, then the second call resets it.
- **Fix.** When `--interactive on` is given, send it first, then the policy call. Also say whether a tightening (limit, owner approval) is accepted while `interactive` is off; "settings apply only while on" and "kept across off and on" read both ways.
- **Family.** One change across two stores.

## P3

- **Moot approval, gate back on.** §7.2 step 6 cancels the row when passkey is turned off and proceeds. Step 7 does not say what happens if the gate is on again at its policy read (an `interactive` PUT resets it). Say: refuse `approval-revoked`; never carry "moot" forward as a flag.
- **§7.3.1 table is stale.** The `cancelled` row lists purge, rename and move only. Add trash, `interactive` turned off (settings approvals) and the moot case; add `moot` to §8's cancel reasons.
- **Idempotent `--interactive on` re-gates.** Re-running it on an app an owner ungated resets passkey to on. Acceptable as a tightening, but §6.4 and the release notes should say so, since deploy scripts repeat this command.
