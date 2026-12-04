# Follow-ups: busy since / apps interactive sessions (#1678 interim)

Round 1 (Fable 5.2 and Astra): no P1, so the review stops (AGENTS.md
stopping rule 1). Both P2s are fixed in the commit that adds this file:
- Fable P2-1: `openSessions` lists only active sessions. A reserved id whose admission may still be refused is left out. The test now opens sessions through `activate` and checks that a reserved-only id is absent.
- Astra P2: a session of the same app and host in another account is now in the test and must be absent. Removing either filter (`active`, `acct`) makes the test fail; checked by hand.

Also fixed: Fable P3-5, the clock seam comment.

P3s left for later (they never start a round):
- Fable P3-2: `agoText` has no day unit ("30 hours 5 minutes ago"). The date is shown in that case.
- Fable P3-3: the CLI computes "ago" on its own clock against the console's `since`. A skewed CLI clock skews only the "ago"; the time itself stays right.
- Fable P3-4: host-claim consoles omit `sessions`, although their busy sentence says since.
- Part 2 (concurrent sessions) replaces "an instance allows one session at a time" in `docs/site/cli.md`.
