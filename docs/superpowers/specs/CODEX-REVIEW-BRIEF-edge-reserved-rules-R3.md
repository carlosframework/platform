# Review brief: edge reserved headers and private paths (branch), round 3 of 3

Repo carlos/platform, branch `edge-reserved-rules-1689`, commit named in your
prompt. Earlier rounds:
- Round 1: `CODEX-FINDINGS-edge-reserved-rules.md`, at `5312403b4`.
- Round 2: `CODEX-FINDINGS-edge-reserved-rules-R2.md`, at `ade257d0c`.

The round 2 fixes are `ade257d0c..<tip>`. The round 1 brief still sets the
authorities, the severity scale and the output format.

## Fixed: do not re-argue

Paul's choice under stopping rule 2 (2026-12-05) is recorded in the spec as
"Rev 4: Paul's cut after Astra round 2". Report only mechanisms that fail to
honour it.

- **Apps with rules skip held streams and the far asset cache.** An app with
  non-empty rules is never held and never served from the far asset cache.
  A guard runs each time a held leg opens. The far catch forwards to the
  home first, and checks again after a joined fill.
- **Fleet boxes are out of v1.** They never arm. The console refuses a
  non-empty PUT for an app with fleet instances. Known limit: placements
  added later aren't refused.
- **Store-open recovery is out of scope.**
- **Other rulings stand:** the door mark and capability code stay in with no
  v1 reader; audit durability is deferred.

## Round 3

First give one line for each round 2 P1 and P2: resolved, moot under the
cut, partly, or not. Carry forward everything that is unresolved or partly
resolved. Then review `ade257d0c..<tip>` for new P1 and P2 findings. Check
these in particular:

1. **The held-leg guard.** Can any leg of a held stream for an app that has,
   or newly gets, rules reach the app?
2. **The far catch's rules check.** Does it come before the guard, the
   metering, the cache read and Range? Does the check after the wait work?
3. **Fleet-box detection.** Can a fleet box arm by any path? Can a region
   box fail to arm?
4. **The console's admission-time identity, its object-only body, bounded
   reads, NormalizeValid on GET, and the fleet refusal.**
5. **The CLI.** Every string must be in the copy record byte for byte,
   including the new ER-27 `api.reserved.fleet`. Positional arguments must
   be refused. The client-side list check must run before sending.
6. **Census.** Give a verdict on every unit of the re-proposed card,
   `docs/superpowers/notes/census-proposal-edge-reserved-rules-1689.md`.

This is the last round. A NOT READY verdict must also say whether the P1s
share one cause, and whether refusing the case up front or cutting the
feature would remove them.
