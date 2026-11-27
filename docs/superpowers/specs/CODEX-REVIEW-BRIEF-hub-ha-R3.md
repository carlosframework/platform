# Astra review brief: hub HA design, round 3 (final)

Same context and fixed rulings as `CODEX-REVIEW-BRIEF-hub-ha.md`. Review rev 3 of `docs/superpowers/specs/2026-11-25-hub-ha-design.md` at the commit named in the prompt. Rounds 1 and 2 are in `CODEX-FINDINGS-hub-ha-R1.md` and `-R2.md`; §7 maps every finding.

Rev 3 applied stopping rule 2: revocation and stale-hub reachability are NARROWED (no lease; revocation pending until every hub in the signed hub set acknowledges; Part 2 only when every fleet box is at the floor; no handover answer and no hub-to-hub forward). Treat those narrowings as rulings: report only a mechanism that fails to honour the narrowed statements (H-1, H-3 as restated), not the absence of the cut mechanisms.

1. A disposition table for every open or partly closed finding from round 2: CLOSED, PARTLY, OPEN, with evidence.
2. Only NEW findings in rev 3 (P1/P2/P3, section, file:line proof, concrete fix). This is the final round: a P1 here goes to Paul with options, so name only what would make the design fail or cause an outage. Where a mechanism is named, bounded and assigned to the build with a test, treat it as complete at design level.

End with a verdict line: READY, READY AFTER FIXES, or NOT READY.
