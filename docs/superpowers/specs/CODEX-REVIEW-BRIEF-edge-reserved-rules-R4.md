# Review brief: edge reserved headers and private paths (branch), round 4

Paul approved a fourth round on 2026-12-05, on condition that one invariant
is enforced in one place with a guard test.

Repo carlos/platform, branch `edge-reserved-rules-1689`, at the commit named
in your prompt.

Earlier rounds:
- `CODEX-FINDINGS-edge-reserved-rules.md`, at `5312403b4`
- `-R2.md`, at `ade257d0c`
- `-R3.md`, at `a24238037`

The round 3 fixes are `a24238037..<tip>`. The round 1 brief sets the
authorities, the severity scale and the output format. The spec's "Rev 4"
and "Rev 4 additions after Astra round 3" sections are binding rulings: do
not re-argue them.

## Round 4

First give one line for each round 3 P1 and P2: resolved, partly, or not.
Then review `a24238037..<tip>` for new P1 and P2 findings. Check:

1. **The deferred-delivery helper** (`Edge.deferredDeliveryAllowed`) and its
   guard test.
   - Does every held-leg and far-cache delivery site call the helper
     immediately before it serves?
   - Does the scan catch a newly added site?
   - Are the exempt local same-request sites really admitted under the
     current rules?
2. **Unconfirmed rows count as pending,** and `classifyHold` strips the hold
   marker on forward rows.
3. **Fleet-by-role exclusion** at all three entry points. Can a region box
   fail to arm?
4. **Console admission identity in the gate, and placement-based fleet
   refusal.** Is a restore door or any other door affected?
5. **CLI compact encoding and direct-bucket usage.** Are all 27 copy
   literals byte for byte?
6. **Census.** Give a verdict on every unit of the re-proposed card.

End with one verdict. NOT READY must also say whether the P1s share a cause,
and whether refusing the case up front or cutting it would remove them.
