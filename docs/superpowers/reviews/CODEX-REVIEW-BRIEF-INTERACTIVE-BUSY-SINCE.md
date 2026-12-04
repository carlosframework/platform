# Review brief: busy refusal says since when; apps interactive lists sessions (#1678 interim), round 1 of 3

Repo carlos/platform, branch `feat/interactive-busy-since`, commit d944e199f421575e651f8a33102d7c6e6e0f4abd.
Under review: the diff `eab5b6c775a92bef491a4bb9e803dda96775c2a8..d944e199f421575e651f8a33102d7c6e6e0f4abd` (whole branch, small), and the
census card `docs/superpowers/notes/census-proposal-interactive-busy-since.md`.
Authorities (merged on main): `docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md`
(part 1: the door, hub, read door `GET /api/cli/apps/{account}/{app}/interactive`),
AGENTS.md "The census: the reviewer decides". Paul asked for this change on
2026-12-04 (relayed by Tito's coordinator): the busy refusal names who holds
the session, since when and how long; `carlos apps interactive` lists open
sessions; console and CLI only, its own small PR for the next console release.

You are an independent reviewer. Read the diff, then the code it reaches,
and check every claim against that code.

## Fixed: do not re-argue

- The copy is Luna's, applied verbatim (`LUNA-COPY-RESULT-INTERACTIVE-BUSY-SINCE.md`).
- Concurrent sessions are a separate later change (part 2); one session per
  instance stays.

## What to check

1. Information exposure. The read door is member-only (person, any role);
   it now lists, for the app, each open session's instance, opener's
   address and since. Can it list another account's or another app's
   sessions (the hub is keyed by account sqid + app + host)? Can a
   non-member, service credential or a stranger reach it?
2. `openSessions` lists what the hub holds (`byID`: reserved or active).
   Is that exactly the live sessions, as `live()` defines them? Does a
   reserved id whose admission then fails stay listed (released?), or an
   ended one? Any lock-order or deadlock risk with `h.mu` (busyMsg is
   called from inside the admission's record-CAS mutation path:
   `admissionRefusal` → `h.busyMsg` → `sinceOf` takes `h.mu`; is
   `h.mu` ever held there)?
3. `reserve` now reads the clock before taking `h.mu` and sets `since`
   only if zero. Any path that reserves a session twice, or reuses a
   hubSession, so since is wrong?
4. The busy sentence at both sites (pre-upgrade 409 JSON and the End after
   the CAS). Old CLIs print Detail verbatim: confirm nothing parses it.
5. JSON shape: `sessions` is `omitzero` (absent from a host-claim
   console, `[]` otherwise). The CLI decodes `*[]` and prints nothing
   for absent. Old CLI against new console, new CLI against old console.
6. `interactive.SinceText`: UTC, date only when now is on a later UTC day,
   skew handling, rounding.
7. Tests: do they prove 1-6, and do the changed existing tests still test
   what they did (the fixture's fixed hub clock)?

## Census (part B)

Give a verdict for every unit and every re-pinned envelope on the card
(`.` and `internal/interactive`), citing the lines read. Reject if a
change lets root open, run, query or follow anything it did not before from
a path or input a tenant, an app or a box agent can create, write or name;
if it weakens a check, refusal, validation, argument or environment root
relies on; or if the diff cannot settle either. Context: the root-package
change is CLI output code run by a person; `internal/interactive` gains a
pure formatting function. Nothing in `internal/host` changed; confirm.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge. For the census, a rejected unit or envelope.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Census: one line per unit and envelope, APPROVE or REJECT, lines read.
Then findings ranked P1, P2, P3. Each gives the problem, the evidence
(file:line, verified), the failure scenario, a concrete fix and the
invariant or trust boundary it breaks. End with exactly one verdict:
**READY**, **READY AFTER FIXES** (no P1; listed P2s fixed without another
round), or **NOT READY** (P1s listed).

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
