# Luna's copy review: region labels, plan 2

Model gpt-5.6-luna via codex exec, brief `LUNA-COPY-BRIEF-REGION-LABELS-2.md` at 1ddc6922. Answer below, unedited. Applied verbatim; every row of the brief is approved by Paul's delegation (memory: large-copy-decks-delegated). RC-8's shorter text is applied where Luna gave it a reason, a console with fewer than two regions available (one region, or app regions switched off); with two or more, RC-8 keeps "Use --region to choose another." as drafted.

1. | ID | current | new | why |
|---|---|---|---|
| RC-5 | `Region: <place> (from your timezone). Use --region to choose another.` | `Region: <label>, from your timezone. Use --region to choose another.` | Uses the new label form. |
| RC-6 | `Region: <place> (from your network location). Use --region to choose another.` | `Region: <label>, from your network location. Use --region to choose another.` | Uses the new label form. |
| RC-7 | `Region: <place>.` | `Region: <label>.` | Uses the new label form. |
| RC-8 | `Region: <place> (the platform default). Use --region to choose another.` | `Region: <label>, the platform default.` | Removes misleading advice when the flag is off. |
| RC-17 | `live https://<host>` and corresponding lines without a place | `live https://<host> in <label>` and the same suffix on each line | Identifies where the host runs. |
| RC-21 to RC-31 | Eleven strings containing `region <region>` | The same strings with `<place>` | Supports labels and legacy `region <code>`. |
| RC-32 | Not present | `<host> is moving from <place> to <place>. read its database once the move has finished.` | Names both regions during a move. |
| RL-C1 | No REGION column in the listed tables | `REGION` | Adds the column heading. |
| RL-C2 | Not present | `region names could not be read, so each box shows the region it reports.` | Explains the fallback display. |
| RL-D1 | Not present | `The REGION column names where each instance runs, as a place and a code, such as London (uk). While an instance moves, it also says which way.` | Explains the instance column. |
| RL-D2 | Not present | `carlos apps list shows each app's own region, the one it was given when it was created, or the fleet it runs on. Where new instances start can differ. For a pooled app, the app's Running page in the console shows where they start.` | Fixes the incomplete final sentence. |
| RL-D3 | Not present | `The REGION column names where each route or box runs, such as London (uk).` | Explains the route and status column. |

2. Flagged rows:

- RC-8 | The proposed sentence tells users to use `--region` even when the console ignores it. The revised text above removes that advice.
- RL-D2 | The drafted final sentence is grammatically incomplete and does not say what the Running page shows.

- 1: Confirmed. Without a label, existing C9 to C12 wording, table codes, and `region uk` remain unchanged.
- 2: Yes. Remove the sentence because `--region` is ignored when the switch is off.
- 3: Confirmed. A home box uses `the home region`.
- 4: Confirmed. An empty table cell remains the existing dash.

3. 12 changed, 2 flagged, 6 left alone.

## Paul's ruling, 2026-10-26: the code in brackets is upper case

Every label shows its code in upper case: "London (UK)", "Dublin (IE)",
"moving to Sydney (AU)". This is Paul's direct ruling (branch
label-case-running-tile), not a Luna pass: the form Luna reviewed is
unchanged apart from the case. The code stays lower case wherever it is a
value: CLI flags (`--region uk`), JSON code fields (`region`, `from`, `to`)
and stored data. A code with no known place still shows as the bare code.
