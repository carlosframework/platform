# Review brief: edge reserved headers and private paths (branch), round 2 of 3

Repo carlos/platform, branch `edge-reserved-rules-1689`, commit named in your
prompt. Round 1 reviewed `06ccb1f7d..5312403b4`; its findings are in
`docs/superpowers/specs/CODEX-FINDINGS-edge-reserved-rules.md`. The fixes are
`5312403b4..<tip>`. Everything in the round 1 brief
(`CODEX-REVIEW-BRIEF-edge-reserved-rules.md`) still applies: the authorities,
the "Fixed: do not re-argue" list, the severity scale and the output format.

## Also fixed (controller rulings on round 1, recorded in spec rev 3, "Rev 3 changes")

- **P1-5(b):** an app's held streams are closed when its rules change, not
  re-checked per leg.
- **P1-7:** a door capability header on 2xx replies (`Carlos-Store-Marks:
  edge-rules`). An unmarked 404 counts as an old-hub absence only while the
  fleet box has never seen the mark.
- **P2 audit durability:** declined. It follows the platform-wide `s.audit`
  pattern and is on the follow-up list.
- **Code-health record raised:** `runAgent` and `agent.go` were raised in
  `.amadan/code-health.tsv`, with reasons, for the feature's wiring lines.

## Round 2

First give one line per P1 and P2 from round 1: resolved, partly, or not.
Carry every unresolved or partly resolved finding forward at its current
severity. Then review the fix diff `5312403b4..<tip>` for new P1 and P2
findings: bypass, fail-open, fail-safe, oracle, request budget, CAS, and the
copy being byte for byte. Look especially at:

1. **The shared per-app lock in `internal/host/edgerules_pass.go`.** Check
   for deadlocks, for lock ordering against `edgeRulesPassMu`, and whether
   the gate's mark is right in both completion orders.
2. **The capability header.** Is it ever set on a refusal or a 404? Is it
   recorded from every fleetapi reply path? An unconfirmed row made before
   the box saw the mark is kept until a good read: is that acceptable, or
   is it P2?
3. **The far-cache owner check** (`serveAssetFar`, the joined fill) and the
   host pass covering asset owners.
4. **Held streams closing on a rules change.** Are the triggers right?
   Does anything leak?
5. **The console door's whole-body read and app-lifetime write path.**
6. **The census.** The re-proposed card is
   `docs/superpowers/notes/census-proposal-edge-reserved-rules-1689.md`.
   Give a verdict on every unit, as in round 1.

The verdict covers everything still outstanding, round 1 included.
