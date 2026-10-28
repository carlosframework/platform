Reviewed only `f5993f52..54e35662`, within round 1’s fix check.

- **P2-1: RESOLVED** — [localhold.go:60](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-roll-blip/internal/edge/localhold.go:60) and [genproxy.go:112](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-roll-blip/internal/edge/genproxy.go:112): deadline translation now requires a context or timeout error; unrelated peer-mismatch and control-endpoint errors retain their identity.
- **P2-2: RESOLVED** — [localhold_probed_test.go:433](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-roll-blip/internal/edge/localhold_probed_test.go:433): only the marked request dial can signal entry and cancellation. The final live-set assertion checks for erroneous post-cancellation ejection.
- **New P1/P2/P3 problems introduced by the fix: none found.**
- **Census: APPROVE — `internal/edge` envelope**, [overlay:7](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/edge-roll-blip/internal/provision/testdata/plan14-root-reads-edge-roll-blip.tsv:7). The production changes narrow error translation. They add no root access, preserve endpoint and peer refusals, and weaken no security check. No termination or production-storage behavior changes.

`git diff --check` passed. Tests, mutation checks, and the census test were not executed in the read-only sandbox; this verdict rests on source inspection. No files edited.

FIX CHECK: CLEAN