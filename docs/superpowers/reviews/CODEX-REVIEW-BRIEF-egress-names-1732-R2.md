# Review brief: egress allows by DNS name (#1732), round 2 of 3

Repo carlos/platform, branch `egress-dns-1732`, code at commit
e90980259bd3cd24b34b24f5e863bceaeadf4fb1. Everything in round 1's brief
(`CODEX-REVIEW-BRIEF-egress-names-1732.md`) holds: same scope (design,
code, census card `docs/superpowers/notes/census-proposal-egress-dns-1732.md`,
re-proposed after the fixes), same "Fixed" list, same severity and output.

## Round 2

Earlier rounds: `ASTRA-FINDINGS-egress-names-1732-R1.md` (Astra, NOT READY:
P1-1 cap order, P1-2 fleet check, P1-3 failure semantics, P2-4 converge
overwrite, P2-5 linger) and `FABLE-FINDINGS-egress-names-1732-R1.md`
(Fable whole-branch, READY AFTER FIXES: P2-1 import swap, P2-2 name-driven
revoke restart; P3s). The fixes are commit e90980259 (message lists each).
Fable P2-2 is recorded as accepted in the design (§6 Root), with a
follow-up; treat that as a ruling unless you find it unsafe.

On P1-2: a fleet box cannot read control/edges/ through its store door by
design (the door lists only app policies), and the console has never been
able to check fleet boxes' addresses (`not_checked`). The fix is: the agent
checks where it can read and defers when a read is incomplete; the console
resolves every added name at grant time and refuses an answer that holds a
published box address; root refuses the box's own addresses everywhere.
Judge whether that preserves the fleet-isolation property to the same
standard address entries meet, not whether a fleet box can do the
impossible.

First give one line per P1 and P2 from round 1 (both files): resolved,
partly, or not. Carry every unresolved or partly resolved finding forward
at its current severity, then add new findings, then the census verdicts
(every unit and re-pinned envelope on the re-proposed card). The verdict
covers everything outstanding.
