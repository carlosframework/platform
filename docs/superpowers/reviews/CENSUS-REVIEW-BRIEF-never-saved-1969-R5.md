# Census check: never saved (#1969), the record fix

Root-read census verdict only; the code review rounds are used up.

You approved this branch's census at `a22c4a89c`. Your note outside that
verdict was right: round 3 fix 1 was incomplete. `1655f8eb0` completes it, and
main's `362386e15` (edge host case, with its own approved overlay) is merged.
The overlay was proposed again on top of it.

Read `docs/superpowers/notes/census-proposal-never-saved-start-1969.md` and
`git show 1655f8eb0`. Give APPROVE or REJECT, with file and line evidence, for:

1. the units new on the card: `buildStates.beforeExec` and
   `buildStates.heldTarget` (authority rows, dispositions kept), and
   `Service.doWakeChangingMode`, which now marks the context (`WithRescue`);
2. the envelopes `internal/activator` and `internal/host`, which pinned again,
   reading also `HeldWake.OnAnother`, `WithRescue`, `Rescued`, `heldWakeOf`
   and `keptOnAnother`;
3. every other unit and envelope on the card: whether your verdict stands.

Then, outside the verdict, one line: does `1655f8eb0` close the gap you named,
yes or no, and why. End with APPROVED or REJECTED. Read only; no network;
change nothing.
