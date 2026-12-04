# Review brief: interactive sessions passkey gate spec (#1678 part 1), round 2 of 3

Repo carlos/platform, branch `feat/interactive-approve`, commit named in the
reviewer's prompt.
Under review: `docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md` (rev 2).
Authorities (merged on main): `docs/superpowers/plans/2026-10-24-rootfs-apps-6-interactive.md`
(the interactive session design, RFS-6), the code it names
(`internal/console/apiinteractive.go`, `interactivehub.go`,
`apiinteractivesetting.go`, `stepup.go`, `authcli.go`, `authstore.go`,
`internal/interactive`, `interactive_cli.go`, `apps_updates.go`,
`internal/appconfig/interactive.go`, `internal/host/interactive.go`), and
AGENTS.md.

You are an independent reviewer. Read the document, then the code it
names, and check every claim against that code.

## Fixed: do not re-argue

- Paul's rulings (2026-12-03, relayed by Tito's agent; recorded in the spec
  §2 and discussion #1678): the gate is ON BY DEFAULT for every app with
  interactive sessions on, with an owner opt-out; the passkey is a fresh
  user-verified gesture per session through a link and code like `carlos
  auth login`; an existing browser session or CLI credential alone is not
  enough; owner approval is an optional extra; service credentials stay
  refused; off and the existing refusals behave as today.
- The console's passkey is Keymail's step-up, not console-native WebAuthn
  (stepup.go's header).
- Concurrent sessions are part 2 and out of scope here.

## What to check

Attack it. The security claims are §9; break them.

1. Replay: can an approval, code or gesture admit a second session, by any
   route (a reconnect, a lost-response retry in admission, a console
   restart mid-wait, two tabs)?
2. Approving someone else's session: can a non-requester, a non-owner, or
   the requester posing as the second owner approve, or learn anything
   from the page (oracle) about another person's session?
3. Cross-binding: can a code approved for instance A, command X or CLI
   connection 1 open B, Y or 2?
4. Expiry and freshness: is `auth_time > created_at` plus the spent-gesture
   rule actually implementable with the step_ups table as it is (keyed by
   browser session, upserted)? Does forcing a new step-up when a fresh one
   already exists fit `stepUpGate` and the parked-POST resume path? Clock
   skew between console and Keymail.
5. Fail-closed: email-method sessions, Keymail outage, a console rolled
   back, a CLI that never sends `approve`, an old console with a new CLI.
6. Wire compatibility: `Open.approve`, the new `Status` fields and End
   refusal codes against old CLIs (`interactive_cli.go` `sessionRefusal`,
   `run` loop) and old consoles; the config.json fields against older
   writers of that file. Is "absent = gated" right everywhere it is read
   (console door, box reads of `interactive`)?
7. The waiting connection: does holding the WebSocket through a 10-minute
   approval wait break any invariant of the hub (reservations, lifetimes
   units, drain/cutover, the pickup window, `sessions` WaitGroup, the
   CLI's keepalive and read deadlines)?
8. Session limit enforced by the console ending the splice: does the box
   really end the process when the console leg closes (`peerGone`), and is
   the end row right?
9. Owner approval: the one-owner refusal, owner role re-read at POST,
   requester excluded, the notification email not leaking anything.
10. Anything the spec leaves unspecified that a builder would get wrong.

## Round 2

Earlier rounds: round 1, `ASTRA-FINDINGS-INTERACTIVE-PASSKEY-R1.md` and
`FABLE-FINDINGS-INTERACTIVE-PASSKEY-R1.md` (both NOT READY). Spec §14 maps
each round-1 finding to its fix.

First give one line per round-1 P1 and P2, from BOTH files: resolved,
partly, or not. Carry every unresolved or partly resolved finding forward
at its current severity, then add new findings. The verdict covers
everything outstanding, earlier rounds included.

Rev 2's new mechanisms, which most need attacking:
- the approval accepted only on `stepUpReplay` of the POST parked for it,
  plus a Keymail-method session (§7.4), and the forced park even with a
  fresh step-up: does `resume` really bind one gesture to one parked POST,
  and can anything else set the replay flag or reach the handler as a
  replay (other resume paths, the email path, the demo-claim branch)?
- settings loosening by a `setting`-kind approval applied in the approve
  transaction, and the poll door (§6.3);
- the policy in the console DB, and its removal on purge (§6.1);
- the re-check before consume and the `ready → owner-pending` return
  (§7.2 step 7, §7.3.1);
- the limit ending through the hangup path (§7.6).

This is round 2 of 3. Per AGENTS.md rule 2, if your findings fall in the
same fault family as a round-1 finding that rev 2 tried to fix, say so
explicitly beside the finding.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The
  census, and review of any newly changed security, root, termination
  or production-storage behaviour, still check the fix; see AGENTS.md,
  "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem,
the evidence (file:line, verified), the failure scenario, a concrete
fix and the invariant or trust boundary it breaks (that is its fault
family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
