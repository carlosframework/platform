# Census check: #1722, after the cookie refusal (not a review round)

Repo carlos/platform, branch `path-maps-1722`, commit 17479ccee8a533a8762ff532169749c03bc75d4b.

Earlier census checks: `docs/superpowers/reviews/ASTRA-FINDINGS-path-maps-1722-census-R3fix.md`
and `-census-R3fix-2.md`. Paul's ruling on the second one (2026-12-06,
stopping rule 2, gate family): refuse up front. `gate.StripCookie` now
reports false when the Cookie header text names a gate cookie net/http did
not read, and `Edge.admitGate` answers 400 without delivering. Paul
accepted the earlier P2: when a gate cookie IS present, the header is
rewritten exactly as `Admit` does on every gated route (not verbatim);
do not raise it again.

Check only:
1. Can a gate cookie the gate would verify still reach a prefix-selected
   ungated app through `admitGate` (commit 17479ccee8a533a8762ff532169749c03bc75d4b)? Tests:
   `TestStripCookie*` (internal/gate), `TestForwardHostPathMapCookieAndHAIdentity`.
2. The census card `docs/superpowers/notes/census-proposal-path-maps-1722.md`:
   a verdict for every unit and every re-pinned envelope, using its review
   question.

Report P1 findings only for point 1, then the verdicts, then one line:
CENSUS APPROVED or CENSUS REJECTED (units listed). Do not edit files. Do
not spawn subagents. Targeted `go test -run` is fine (leave GOCACHE unset).
