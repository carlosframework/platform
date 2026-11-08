Reviewed `fafa6933c4721b858b5082856d752716cd9ae527`, round 1 of 3. **One P1 and six P2 findings.** Console code is unchanged from the checkout’s `origin/main`.

1. **P1 — Step 4 cannot recognise the normal custom-domain attach.**
   Fault family: domain completion must reflect actual routing.
   Spec lines 99–102 rely on `AppView.Domains`, but attaching a domain to an already deployed app creates an **alias**, never another route ([domainattach.go:176](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-first-run-next-steps/internal/console/domainattach.go:176)). That alias never enters this slice, so the step remains incomplete even after the domain works. Conversely, `remoteRoute` adds a `DomainView` for an instance record before any box reports its route ([remoteinstances.go:442](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-first-run-next-steps/internal/console/remoteinstances.go:442)).

   Specify an account/app-scoped check covering local aliases and accepted remote alias reports, excluding pending rows, sidecars and platform hosts. Reusing `settingsDomains` would add reads: its claims lookup, `status.LoadBoxes`, and certificate-warm LIST/GETs ([appsettings.go:714](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-first-run-next-steps/internal/console/appsettings.go:714)). Name the data source that avoids those new S3 reads.

2. **P2 — A successful settings request does not establish that settings exist.**
   Fault family: step 3 must represent current, nonempty configuration.
   Spec lines 90–98 include `config/sync`, which succeeds with no config and only touches the generation object ([apiconfig.go:800](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-first-run-next-steps/internal/console/apiconfig.go:800)). PUT also accepts `exec_delivery` alone, or an unset removing the last variable. A permanent account bit additionally survives deletion of the only configured app.

   Define how the stored fact follows successful nonempty bundle contents, across default and named environments, removals, trash/restore and purge. Specify ordering for concurrent writes and delayed database updates so an older result cannot overwrite a newer one or affect a recreated app. Account deletion is a soft delete with explicit cleanup, so table cascades alone would not handle it ([ownership.go:819](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-first-run-next-steps/internal/console/ownership.go:819)).

3. **P2 — The settings-writer inventory is incomplete.**
   Fault family: every qualifying config write must update the derived fact.
   Beyond config PUT, console-controlled writes include environment fork (`apienv.go:341`), relay credentials in default and named environments (`relayops.go:657`, `relayenv.go:74`), scan callback secrets (`scankeysync.go:49`), and mail-event verification keys (`apimail.go:920`). Storage grant/rotation and mail enable/rotation also write actual appconfig variables and secrets through [objstore/walk.go:882](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-first-run-next-steps/internal/objstore/walk.go:882) and [mail/walk.go:956](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-first-run-next-steps/internal/mail/walk.go:956), including named environments.

   These are not merely store-record changes. Cover their successful config writes and corresponding removals, including background repair paths. Update at the config commit boundary: some handlers can fail after their config write has already succeeded.

4. **P2 — Verdict `"ok"` does not prove a running, healthy version.**
   Fault family: deployment completion must not overstate observed state.
   Spec lines 103–105 equate these facts, but `summarize` returns `"ok"` for static/service-only routes without checking a version or channel pointer ([server.go:7005](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-first-run-next-steps/internal/console/server.go:7005)). Its source comment explicitly excludes process liveness ([server.go:2938](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-first-run-next-steps/internal/console/server.go:2938)).

   Define the completion predicate by serving kind. For channel-backed static routes, check the relevant channel from the already-loaded view; an unrelated environment’s valid channel must not validate a route whose channel is missing. Either narrow the health claim to available evidence or identify an existing observation that supports it without new reads.

5. **P2 — Automatic completion needs persistent dismissal state.**
   Fault family: completion must not cause repeated onboarding.
   Lines 46 and 72 require permanent hiding after completion, but only Hide and Skip have specified persistence. Recomputing visibility from live facts makes the card return when a token expires, an app is removed or a domain disappears. Persist completion per person/account, and define how Show clears it. Otherwise Show also immediately hides an already-complete card again.

6. **P2 — Specify the preference-handler security contract.**
   Fault family: only the authenticated person may change their account preferences.
   Lines 82–83 specify storage scope but omit POST-only mutations, session validation, account membership and CSRF checks for Hide, Skip **and Show**. Require these explicitly, derive the person from the session, and accept skips only for steps 3 and 4. The existing [star handler](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-first-run-next-steps/internal/console/applist.go:175) provides the appropriate pattern.

7. **P2 — “Set here” promises an editor that does not exist.**
   Fault family: the offered action must complete the stated task.
   Spec lines 39–41 send users to settings to add secrets before slice 2. The existing Environments section lists names and CLI instructions; it has no env/secret editor ([app_settings.html:267](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-first-run-next-steps/internal/console/templates/app_settings.html:267)). Until slice 2, describe this as instructions and provide the agent/CLI action directly.

Step 1 is feasible without S3 reads: `CLITokens` uses SQL, excludes revoked tokens, and leaves kind/expiry filtering to the caller as specified. Role handling is also feasible: members can create apps and read settings; browser domain attachment is owner-only. Preserve those actual distinctions rather than applying one owner-only check to every action.

No files changed. No tests or subagents run.

NOT READY