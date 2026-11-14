# Fleet record labels: copy deck

The strings for `carlos instances label` and the refusals around it (#1008
option B), drafted from spec §9 of
`docs/superpowers/specs/2026-11-14-fleet-record-labels-design.md`, after a UX
pass on the real CLI output. The deck is `strings.json` (66 strings). Each
C key is marked in the code with
`// approved copy (Cnn), Luna review by Paul's delegation 2026-11-14`.
`TestInstancesLabelCopyKeysPresent` fails if any key from C01 to C50 loses
its marker, and `TestFleetRecordLabelsApprovedCopyApplied` fails if the
approved text of any C key is not in the code. The `docs.cli.label.*`
entries wait for Paul's own review: `paul-review/strings.json`.

## Review

Paul delegated copy review of platform CLI, UI and docs copy inside a plan
to Luna. The release manager (8a3d302) applied that delegation to this deck
on 2026-11-14. Luna reviewed it against `LUNA-COPY-BRIEF.md` and raised no
flags. Rows Luna did not change are approved as they stand.

Every C key is approved (`"status": "approved (Luna, by Paul's delegation)"`
in `strings.json`). The `docs.cli.label.*` entries are applied to
`docs/site/cli.md` as Luna wrote them but still go to Paul
(`"status": "pending Paul's review"`).

Luna's changes, applied verbatim:

| key | new | why |
|---|---|---|
| C08 | `last report from %s (%s ago)` | Replaces internal “binding” with plain wording. |
| C09 | `no box has reported running it since it was created` | Removes internal “binding” and states the missing evidence directly. |
| C15 | `if the report is wrong, tying it moves the instance. it stops on the serving box and starts on %s from its last saved copy` | Splits the long CLI line and clarifies the consequence. |
| C24 | `%s is being handled by %s right now. try again in a few minutes` | Replaces internal “coordinated” with plain wording. |
| C29 | `%s runs %s. tying instances to boxes needs %s or later on the console and every active box of fleet %s` | Matches the code, which checks active fleet boxes. |
| C36 | `could not record that %s holds this instance, so it was not tied. try again` | “Record” is clearer than the internal operation “mark”. |
| C37 | `could not read the instance or its fleet, so it was not tied. try again` | Either read can fail; “or” matches the code. |
| C45 | `%s%s: its final checkpoint failed. its lease stays held until it expires` | Fixes the grammar and states the lease behavior directly. |
| docs.cli.label.when | `Use it when a refusal tells you to tie an instance first, or before you add a second box to a fleet that already runs instances. New process instances on a fleet with more than one box are tied when they are created. Older process instances are the ones that need it.` | Avoids incorrectly claiming that static and externally addressed instances are tied at creation. |
| docs.cli.label.notproof | `The reports are not proof. If they are wrong, tying the instance moves it. It stops on the serving box and starts on the box you named from its last saved copy.` | Splits the long explanation and matches the CLI wording. |
| docs.cli.label.dryrun-output | `shop.example.com is not tied to a box of fleet pi`<br>`  last report from box-1 (3m05s ago)`<br>`  the hub sends its requests to box-1`<br>`  these agree: box-1 looks like the box serving it`<br>`  this is what the boxes reported, not proof of which box runs it now`<br>`box-1 can take it`<br>`if the report is wrong, tying it moves the instance. it stops on the serving box and starts on box-1 from its last saved copy`<br>`to tie it, run:`<br>`  carlos instances label --app shop shop.example.com --box box-1`<br>`dry run. nothing changed` | Keeps the documented example in sync with the revised CLI copy and uses the neutral fleet name `pi`. |

## UX pass

Captured by running the built CLI against a stub console: a dry run with
agreeing evidence, a dry run with disagreeing evidence, an applied label, and
refusals (no evidence, not the serving box, an outside address, the release
floor, an unknown outcome).

Dry run, before:

```text
shop.example.com is not tied to a box of fleet pi
  last binding reported: box-1 (3m05s ago)
  the hub sends its requests to box-1
  these agree: box-1 looks like the box serving it
  this is what the boxes reported, not proof of which box runs it now
box-1 can take it. tie it with carlos instances label --app shop shop.example.com --box box-1
if the report is wrong, tying it moves it: it stops on the box that runs it and starts on box-1 from its last saved copy
dry run. nothing changed
```

Dry run, after:

```text
shop.example.com is not tied to a box of fleet pi
  last binding reported: box-1 (3m05s ago)
  the hub sends its requests to box-1
  these agree: box-1 looks like the box serving it
  this is what the boxes reported, not proof of which box runs it now
box-1 can take it
if the report is wrong, tying it moves it: it stops on the box that runs it and starts on box-1 from its last saved copy
to tie it, run:
  carlos instances label --account bab --app shop shop.example.com --box box-1
dry run. nothing changed
```

Refusals, captured from the built CLI after Luna's review, against a
scratch stub console on 127.0.0.1 (the console address is shown as
`<console>` here). The date and time on the last line come from the CLI's
standard `log.Fatal`; see "Looked at and left".

No evidence (`no_evidence`):

```text
$ carlos instances label --account bab --app shop shop.example.com
using <console> as owner@example.com
shop.example.com is not tied to a box of fleet pi
  no box has reported running it since it was created
  the hub sends its requests to box-1
  this is what the boxes reported, not proof of which box runs it now
2026/11/14 13:41:04 nothing shows which box serves it yet. open it once, then try again in about 10 minutes
```

Not the serving box (`not_serving`):

```text
$ carlos instances label --account bab --app shop --box box-2 shop.example.com
using <console> as owner@example.com
shop.example.com is not tied to a box of fleet pi
  last report from box-1 (3m05s ago)
  the hub sends its requests to box-1
  these agree: box-1 looks like the box serving it
  this is what the boxes reported, not proof of which box runs it now
2026/11/14 13:41:04 box-2 is not the box serving it now. only that box can be named for now
```

Both exit with status 1.

### Changes

1. **C14, the command to run, and new C48.**
   - Before: `%s can take it. tie it with carlos instances label --app %s %s --box %s`
   - After: `%s can take it`, then C15, then `to tie it, run:` (C48), then the command on its own indented line.
   - Why: the command sat inside a sentence, and came before the warning about what it does. Now the reader sees the consequence (C15) before the action, and the command is a line they can copy whole.

2. **The command keeps the operator's console and account** (C14 and C38).
   - Before: the command always read `carlos instances label --app <a> <host> ...`, so an operator on a second console, or with more than one account, got a command that went somewhere else or failed.
   - After: any `--console`, `--destination`, `--account` or `--account-id` the operator typed is repeated in the command, shell-quoted when needed. A flag left to its default stays out.
   - Why: the command must do what it says when pasted.

3. **The no-evidence refusal says what to do: new C47.**
   - Before: the refusal repeated the evidence line just above it (C09, or C10's second form), so the output said the same thing twice and gave no next step.
   - After: `nothing shows which box serves it yet. open it once, then try again in about 10 minutes`
   - Why: no repeated lines; a refusal says what to do. The wait matches C12.

4. **C38, the unknown result.**
   - Before: `the result is unknown: the console did not answer in time. run carlos instances label --app %s %s to see whether it is tied`
   - After (CLI): `the result is unknown: it may or may not be tied. to see which, run:` and the command on its own line.
   - After (console, C38.door): `the result is unknown: it may or may not be tied. to see which, run carlos instances label --app %s %s`
   - Why: C38 is also shown when the save fails at once with an unknown outcome, or the connection drops, or a gateway fails, so "did not answer in time" was wrong. The new words state the one thing that is true in every case, and what to do.

5. **C29, the release floor.**
   - Before: `%s runs %s. every box of fleet %s needs %s or later before instances can be tied to boxes`
   - After: `%s runs %s. tying instances to boxes needs %s or later on the console and on every box of fleet %s`
   - Why: when the console is the one behind, the old line said "the console runs v0.34.0. every box of fleet pi needs ...", which points the reader at the boxes. The new line names both. The placeholders now run: who, their release, the floor, the fleet.

6. **"the console" in C29 gets its own key, C49.** It was added with the floor answer under C29's marker. A separate key lets it be reviewed as a word choice of its own.

7. **The `--account-id` help gets a key, C50.** An earlier review round rewrote it for this command (no capitals, no dash), but it had no key.

### Looked at and left

- **The timestamp on refusal lines.** Refusals go to stderr through the CLI's standard `log.Fatal`, which prints the date and time first. Every other `carlos instances` verb does the same (retry, set-pages, create, delete), so this command keeps it. Dropping it for one verb would make this command the odd one out; dropping it for all is a CLI-wide decision.
- **The `using <console> as <address>` line** is printed by every console command. Unchanged.
- **The order of the evidence block.** State first (C06), then the two reports, then whether they agree, then the dimmed caveat (C13). It already reads top-down; unchanged.
- **The applied answer (C17)** is one line and states the result. Unchanged.

## Keys

- C01 to C45: spec §9 and the plan (C43 to C45 are box log lines).
- C40 and C41 replace the guard's refusals, approved by Paul as SR-5-C02 and SR-5-C01 (`7e86fb1`), so they point at the new command. The stateless replicas deck marks SR-4-C95 and SR-4-C96 as superseded, and they left that deck's built list.
- C46: the console's copy of C31's reasons, used by C42. Same words; a test holds them to C31's. Not in the deck: edit C31's reasons and C46 follows.
- C47: the no-evidence refusal (UX pass).
- C48: `to tie it, run:` (UX pass).
- C49: `the console`, C29's subject when the console is below the floor.
- C50: the `--account-id` help.

## Left out of the deck

- `C46`, the console's reasons: identical to C31's reasons, which are in the deck.
- `carlos instances label` as a command prefix (`labelCommandLine`): command syntax from C01, not prose.
- `instances label: unreadable response: %w`: an internal error a person sees only if the console sends broken JSON on a dry run.
- `<host>: <code>`: the fallback for a refusal code this CLI does not know; it only shows across a version skew.
- The shared flag help for `--app`, `--console`, `--account` and `--destination`: used unchanged by many commands.
- The shared refusals the door reuses: `too many requests. wait a minute and try again`, the missing bucket answer, the start of the owner refusal, and the standard not-found answer.
- The console's own log lines for the door and for creates (`console: api instance label ...`, `... manifest ... cannot be verified ...; refused`): diagnostics for platform operators reading console logs, not text an owner acts on.

## Paul's review of the docs section

Paul approved all nine docs/site/cli.md strings with no edits (copy review juppsfjm5cvfaxuvaa7kw2xk6m, 2026-11-14, submitted by the release manager). The text in docs/site/cli.md already matched byte for byte.
