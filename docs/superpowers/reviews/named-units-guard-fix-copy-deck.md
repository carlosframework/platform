Feature: an operator writes a fixed box's named-unit declarations to an AWS SSM parameter; root on the box reads it on its own passes and installs it. Readers: platform operators in a terminal. Facts: root's full pass runs hourly (carlos-adopt.timer); a config write only starts an earlier pass when the write's app runs as a named unit on that box (a unit-backed route). `put` checks the file's format and fields only; the box additionally checks the console-guard rule, if it has an armed console guard. On some boxes the directory holding the guard marker isn't root-only, so root can't trust it, and the box is treated as having no guard.

| id | where | current text |
|---|---|---|
| G-1 | reason in `named-units show` and the box journal | console guard not readable here (an ancestor directory is not root-owned), treated as unguarded |
| G-2 | line printed by `put` after writing | The box installs it on its next config pass (any config write to an app on that box starts one) or within the hour. |
| G-3 | docs sentence (cli.md, put paragraph) | A file that would fail on the box is refused before anything is written. |
| G-4 | docs sentence (cli.md, pickup paragraph; keep the rest of the paragraph) | The box installs it on its next config pass (any config write to an app on that box starts one) or within the hour. |
