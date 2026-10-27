# Plan review brief, round 4: Plans 6b

Round 3 reviewed c2e313e3; its findings are
docs/superpowers/specs/CODEX-FINDINGS-PLANS-6B-PLAN-R3.md. Revision 4 is
`git diff c2e313e3..HEAD`. Paul ruled Call 17 (auto first, then an
operator); the mechanism is now built on Stripe's documented
idempotency guarantees, cited in the plan. Subscription schedules were
considered and rejected, with citations. Context, rulings and read-only
rules as in rounds 1-3. Text the plan marks as binding in revision 2
(c86d0692) or revision 3 (b505823d) is part of the plan; read it there.

Report:
1. A disposition table for round 3's eight findings and the inherited
   discovery-cap note.
2. Check the cited Stripe guarantees are used correctly: same key and
   byte-identical parameters only; resend window inside the key
   lifetime; cached 500s treated as unknown; 409 handling; nothing
   released on a negative read; the 25-hour restore margin actually
   prevents a first restore landing in the next period (including
   resends and clock skew); MarkOpApplied as the only path to applied;
   background passes write nothing to the provider.
3. Only NEW findings, graded Critical / Important / Minor with a
   concrete failure scenario.
4. A verdict: accept, accept with fixes, or changes required.

Do not review the wording.
