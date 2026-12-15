# Code review brief: never saved, round 3 of 3, the last (#1969)

Read the round 1 brief for scope, rulings, invariant and severities
(`CODE-REVIEW-BRIEF-never-saved-1969-R1.md`), then the two findings files
(`CODE-FINDINGS-never-saved-1969-R1.md`, `-R2.md`).

## Part 1: the round 2 fixes

Review `git diff dd8e4bd08..HEAD`. Does each fix close its finding, and does
it break anything? Look hardest at:

- `WakePlan.rescued`: `heldIdentityOK`, `recoverySelection`,
  `statelessFinalRecord`. Is any other exemption for a planned wake still open
  to a rescue? Does a planned wake that is not a rescue behave as before?
- `detachSavedCopyGate` writes the labelled mark after the question is
  answered and before the box is detached.
- `SavedCopyFirstPass`.
- `apiSession.flagAccepted`.

Do not raise earlier points again without new evidence. This is the last
round: say plainly what must not merge as it is, and what can be a follow-up.

## Part 2: the root-read census

Rule on the card `docs/superpowers/notes/census-proposal-never-saved-start-1969.md`
(AGENTS.md, "The census"). Read `git diff origin/main...HEAD` for the files it
names. For every unit, new disposition and envelope: does any root read now
open, run, query or follow a path or input that a tenant, app or box agent can
create, write or name, or is a check weakened? Answer approve or reject per
row, then the verdict for the whole card. A rejection is a finding for the
author to fix; nothing goes to Paul.

## Answer

Part 1 ends with READY or NOT READY, Part 2 with APPROVED or REJECTED.
