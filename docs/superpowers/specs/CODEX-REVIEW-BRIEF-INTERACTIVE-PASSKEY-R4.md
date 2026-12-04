# Review brief: interactive sessions passkey gate spec (#1678 part 1), round 4 (Paul approved a fourth round, 2026-12-03)

Repo carlos/platform, branch `feat/interactive-approve`, commit named in the
reviewer's prompt.
Under review: `docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md` (rev 4).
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

## Round 4: the rev-4 diff only

Scope (Paul, 2026-12-03): review ONLY what changed from rev 3 to rev 4:
`git diff c6632b6ed47e47dae3cbcea94f958adeca95c237 a16be8f89a1d -- docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md`.
Unchanged text was reviewed in rounds 1-3 and is out of scope unless a
rev-4 change breaks it.

IMPORTANT: another agent is implementing Task 1 in this checkout, so
working-tree files under internal/console may be mid-edit. Read code ONLY
at the reviewed commit: `git show a16be8f89a1d:<path>` (for example
`git show a16be8f89a1d:internal/console/stepup.go`). Never cite the
working tree.

Earlier rounds: R1, R2, R3 findings files (ASTRA- and
FABLE-FINDINGS-INTERACTIVE-PASSKEY-R{1,2,3}.md); spec §14-§16 map each
finding to its fix. First give one line per round-3 P1 and P2, from BOTH
R3 files: resolved, partly, or not. Then new findings in the rev-4 diff
only.

Paul's rulings, fixed: A3 (server-side single-use step-up attempt bound to
the action and approval stage, spent-gesture index, guard tests; hardens
the shared step-up path); B (turning interactive off resets passkey
approval to on; rev 4 extends the reset to every interactive change, DB
first, as the rule-2 enforcement of the same family); the non-interactive
run door stays out of part 1.

Most need attacking in the diff:
- §6.1 trash keeps the policy, purge deletes it, approvals bound to the
  app's lifetime identity under the name lock;
- §6.2 the reset on every `interactive` change, DB before bucket, and the
  refusal of passkey-off while off;
- §7.4.1 per-attempt `__Host-` cookies (max 3), the callback's
  cookie-by-state lookup, gesture recording from every verified callback,
  no `step_ups` for bound attempts;
- §7.2/§9.15 the narrowed claim about which console process runs.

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
