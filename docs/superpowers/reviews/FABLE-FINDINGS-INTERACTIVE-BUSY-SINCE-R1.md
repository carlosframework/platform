Reviewer: Fable 5.2 (claude -p --model claude-fable-5-2, read-only tools), brief CODEX-REVIEW-BRIEF-INTERACTIVE-BUSY-SINCE.md (census part skipped), diff eab5b6c77..d944e199f. Round 1. Final answer verbatim below.

# Review: feat/interactive-busy-since, round 1 (Fable)

Census: skipped as instructed (Astra's). The diff stat shows no file under `internal/host` changed.

I ran no tests; everything below is from reading the code.

## P1

None.

## P2

**1. `openSessions` lists admissions that never become sessions.**
- **Problem:** `openSessions` returns every `byID` entry (`internal/console/interactivehub.go:319-327`), and `byID` is "reserved or active" (`:55`). A reserved id is not yet a session.
- **Evidence:** `reserve` runs before the grant write and the record CAS (`internal/console/apiinteractive.go:371`). The id is released only when the admission step returns (`:372-376`), and that step is bounded by `openWait()` plus the grant cleanup (`:386`). `live()` (`interactivehub.go:254-262`) says nothing for an id with no marker in a record, so "the hub holds it" is wider than "live".
- **Failure scenario:** Bill holds shop-1. Paul's door check passes on a stale read, or he races Bill, or his grant write or CAS is slow or fails. For up to `OpenWait`, `carlos apps interactive shop` shows two sessions on shop-1, one being Paul's "since now", which is then refused. The docs line added in `docs/site/cli.md:300` says an instance allows one.
- **Test gap:** `TestInteractiveGetListsOpenSessions` asserts two sessions on `shop-2` (`apiinteractivesetting_read_test.go:115-119, 133-135`), a state the product forbids. Its comment "reserved or active" pins the over-listing as intended.
- **Fix:** list only `sess.active` in `openSessions`. The cost is the instant between the CAS landing and `activate` (`apiinteractive.go:526`), when a live session is briefly not listed. Change the test to activate what it expects listed and to assert a reserved-only id is absent.
- **Invariant:** the list is the app's live sessions, one per instance.

## P3

1. **No cross-account test.** The filter is correct: `sess.acct == acct && sess.app == app` (`interactivehub.go:323`) against the URL-resolved `acct.Sqid` (`apiinteractivesetting.go:174`), with `sess.acct` set from the door's account (`apiinteractive.go:298`). The test covers another app (`tty_o`) but not the same app name under another account sqid. Add one reserved session with a different `acct`.
2. **`agoText` has no day unit.** A session open 30 hours reads "30 hours 5 minutes ago" (`internal/interactive/since.go:22-39`). The date is already shown, so it is readable; only matters for sessions with no limit.
3. **CLI "ago" uses the CLI's clock against the console's `since`** (`apps_interactive.go:143-145`). A CLI clock running behind shows "under a minute ago" for an old session. The absolute time stays right. Acceptable, or have the console send its `now`.
4. **Host-claim consoles omit `sessions`** although their hub holds sessions and the busy sentence there does say since (`apiinteractivesetting.go:155, 173`). Consistent with the field comment; note it in the follow-ups if host-claim users should see the list.
5. **Clock seam comment is slightly off.** `interactivehub.go:128-129` says `clock` serves `openSessions`, which never reads it.

## Checked and sound

1. **Exposure.**
   - The route allows no service role (`routedecls.go:1125`, `svcrole.Set{}`).
   - `apiAccountApp` resolves membership and the app before the handler runs (`apicli.go:70-102`).
   - A trashed or absent lifetime gets a 404 before the list is built (`apiinteractivesetting.go:156-159`).
   - Linked apps are refused (`linkedpolicy.go:262`).
   - Stranger and service tests exist (`apiinteractivesetting_read_test.go:83, 94`).
2. **Locks.**
   - `admissionRefusal` runs after `SetRecordInteractive` returns (`apiinteractive.go:493-521`), not inside the mutation.
   - `sinceOf` takes and drops `h.mu` before `h.now()` (`apiinteractive.go:549-550`, `interactivehub.go:298-306`).
   - `reserve` reads the clock before locking (`:274-275`).
   - Neither new reader calls `onChange`.
   - `since` is written and read only under `h.mu`.
   - An ended or released id leaves `byID` (`:359, :429`), so it is neither listed nor given a since.
3. **`since`.** `reserve` has one production caller (`apiinteractive.go:371`), on a fresh `hubSession` (`:298`). The sweep's and `replacedSession`'s `hubSession`s are never reserved (`runsweep.go:552, 597`; `apiinteractive.go:558`).
4. **Busy sentence.** Both sites go through `busyMsg` (`apiinteractive.go:195, 521`). Nothing in non-test Go matches the sentence text; the wire code is `RefusedBusy`. If the session ends between `live` and `sinceOf`, the old sentence is used.
5. **JSON.**
   - `go 1.26.0` supports `omitzero`: a nil slice is omitted and an empty one is emitted as `[]`.
   - The CLI decodes into `*[]` and prints nothing for nil (`apps_swap.go:178`, `apps_interactive.go:134-137`).
   - The CLI decode is not strict, so an old CLI ignores the new key.
   - The PUT answer shares the struct and never sets `sessions`, so `apps set` output is unchanged.
6. **`SinceText`.** Both times go to UTC. The date is added only when now is on a later UTC day. A negative gap reads "under a minute". Minutes round down. All of this is covered in `since_test.go`.
7. **Tests.** The fixture's fixed clock makes `ixBusy` one string. Every changed test still gets its live marker from a hub reservation (`apiinteractive_refused_test.go:78`, `apiinteractiveapproval_test.go:507`, `apiinteractive_test.go:340`), so they assert the same refusals with the new wording. `TestInteractiveBusyMsgSaysSince` covers both sentences.

**READY AFTER FIXES**
