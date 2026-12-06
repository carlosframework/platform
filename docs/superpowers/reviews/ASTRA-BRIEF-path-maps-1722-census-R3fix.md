# Review brief: #1722 round 3 fix diff, census and security check (not a new round)

Repo carlos/platform, branch `path-maps-1722`, commit bbfc18c5bcd9d9cf60ceb69e66d03d61e6b879d7.
Under review: the round 3 fix commit 45356badd370e9a663948c1764c4709a8ed535e2
(`git show 45356badd`), the merge of main after it, and the census overlay
re-proposed on main.

This is not a fourth review round. AGENTS.md "Stopping rules" rule 1: the
census, and review of newly changed security behaviour, still apply to the
diff a round's fixes produce. Check only:

1. The round 3 P1 fix (Paul's ruling, 2026-12-06): `attachPaths` and
   `buildRemotePaths` never fold a row whose prefix is
   `domains.ReservedPathPrefix`. Does a stored pre-upgrade `.carlos` row
   now leave a fleet hostname's login and `/.carlos/` paths with the
   forward row on every box? Test: `TestForwardHostIgnoresAStoredReservedRow`.
2. The newly changed credential handling: `gate.StripCookie` (removes only
   gate cookie pairs from the header text, leaves other pairs verbatim, and a
   request without one untouched) as called from `Edge.admitGate`. Can a
   gate cookie survive it (spacing, case, several Cookie headers, a pair
   with no "=")? Does it change anything for a request with no gate cookie?
3. The census card `docs/superpowers/notes/census-proposal-path-maps-1722.md`:
   a verdict, approve or reject, for every unit and every re-pinned envelope
   it lists, using its review question. Round 3 rejected the purge units
   for a basis that said "narrows" only; the basis now records the
   platform-alias widening.

Report P1/P2 findings only for these three points, then the census
verdicts, then one line: CENSUS APPROVED or CENSUS REJECTED (units listed).
Do not edit files. Do not spawn subagents. Targeted `go test -run` is fine
(leave GOCACHE unset).
