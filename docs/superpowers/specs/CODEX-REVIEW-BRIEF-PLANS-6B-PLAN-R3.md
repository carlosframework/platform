# Plan review brief, round 3: Plans 6b

Round 2 reviewed d705d1c7; its findings are
docs/superpowers/specs/CODEX-FINDINGS-PLANS-6B-PLAN-R2.md. Revision 3 is
`git diff d705d1c7..HEAD`. Rather than patch each scenario, it removed
the replay machinery and states six invariants at the top of the plan
(no replay; recovery re-reads provider truth; operations bound to
subscription + period, one provider request each; capacity decided at
admission; exhaustive enumeration or refusal; background passes only
observe; reconciled intents are history). Context, rulings and
read-only rules are as in rounds 1 and 2. Some unchanged draft strings
and one-line assertions point back to revision 2 at c86d0692; read them
there and say only if one is now inconsistent.

Report:
1. A disposition table for round 2's nine findings and its partly-fixed
   gaps (payment fake cases, request budget).
2. Check the six invariants hold across every task: name any path that
   still resends after a returned call, executes a step outside its
   period, decides capacity from stored state, treats a partial list as
   complete, or lets a background pass mutate provider state.
3. Only NEW findings, graded Critical / Important / Minor, each with a
   concrete failure scenario.
4. Call 17 (unclear outcomes: refuse changes, re-read after 10 minutes,
   operator problem after an hour) is a pending decision for Paul: say
   whether the recommendation is safe.
5. A verdict: accept, accept with fixes, or changes required.

Do not review the wording.
