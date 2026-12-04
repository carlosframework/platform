# Round 2 dispositions (precert-cname-1441, #1441)

Astra R2: READY AFTER FIXES (two P2, two P3). Fable R2: READY (three P3).
Both approve the census.

- **Astra P2-1, sibling probe can send an explicit foreign CNAME direct
  beside a same-target `*.<host>`: declined, documented and pinned.**
  Removing the probe brings back Fable R1 P2 (a zone wildcard CNAME would be
  refused where main orders successfully). With the probe, the ambiguous
  shape behaves exactly as main did before #1441: a direct order, one failed
  validation an hour, logged, HTTP-01 behind it; the TXT is still only
  written at a locally built name. Fable R2 P3-1 reached the same
  conclusion. The limit is stated in preIssueChallenge's comment and pinned
  by the test case "an explicit foreign CNAME beside a same-target wildcard".
- **Astra P2-2, foreign-CNAME test passes without the refusal: fixed.** The
  fake provider now holds `ti.example`; removing the refusal makes the test
  fail with "CA saw 1 accounts, 1 orders" (mutation-checked).
- **Astra P3 / Fable P3-3, census basis omits the probe: fixed** (card and
  overlay re-proposed).
- **Fable R1 P3-4 / Astra P3, delegated collision test: added**
  (TestSameDelegatedChallengeNameOrdersDoNotCollide).
- **Fable P3-2, name the delegation target in the retry log for a wildcard
  zone hosted elsewhere:** follow-up; the #1441 recipe on the discussion
  names the record to create.
