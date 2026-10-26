# Luna's copy review: region labels, plan 1

Model gpt-5.6-luna via codex exec, brief `LUNA-COPY-BRIEF-REGION-LABELS-1.md` at 01eb989e. Answer below, unedited. Applied verbatim; every row of the brief is approved by Paul's delegation (memory: large-copy-decks-delegated).

| ID | current | new | why |
|---|---|---|---|
| RL-S1 | `See Running for where new instances start.` | `See Running to find where new instances start.` | More natural phrasing |

Flagged rows:

- None.
- Interpretation 1: confirmed. The `—` is an existing empty-cell mark, not prose.
- Interpretation 2: confirmed. “also in” excludes every-region instances and other accounts’ instances.
- Interpretation 3: confirmed. Offline sentences use `the home region` when no home is named.

1 row changed, 0 flagged, 20 left alone.

## Paul's ruling, 2026-10-26: the code in brackets is upper case

Every label shows its code in upper case: "London (UK)", "Dublin (IE)",
"moving to Sydney (AU)". This is Paul's direct ruling (branch
label-case-running-tile), not a Luna pass: the form Luna reviewed is
unchanged apart from the case. The code stays lower case wherever it is a
value: CLI flags (`--region uk`), JSON code fields (`region`, `from`, `to`)
and stored data. A code with no known place still shows as the bare code.
