# Census review brief: named-unit-delivery-114, round 3

Repo carlos/platform, branch `named-unit-delivery-114`, code tip f9ad96e47ae4a22a37f567e8b9fd4b81180eb21c (main 9bcbab0f).

Same role and instructions as round 1 (`docs/superpowers/reviews/CODEX-REVIEW-BRIEF-census-named-unit-delivery-114.md`). Your round 2 verdict, ESCALATED 10 (E1 Backing=unit bypass, E2 env reaper, E3 directory provenance), is `docs/superpowers/reviews/CODEX-FINDINGS-census-named-unit-delivery-114-R2.md`. Commit 975a38fa closed each by refusal: declared hosts only through the declaration-gated writer, declared hosts kept by the reaper and no reap when declarations are unreadable or changed, declaration re-read before every mutation, and every root read through `rootstate`'s descriptor walk (`OpenTrustedFileFrom`, anchored at `/` with uid 0 in production). The card and claims were regenerated: `docs/superpowers/notes/census-proposal-named-unit-delivery-114.md`, `docs/superpowers/notes/census-named-unit-delivery-114-claims.md`; the `internal/rootstate` envelope is newly re-pinned.

First one line per round 2 escalation: resolved or not. Then do exactly what the card's "Review" paragraph says against `git diff origin/main...f9ad96e47ae4a22a37f567e8b9fd4b81180eb21c`: approve or escalate per unit and per re-pinned envelope, one-line reason. End with APPROVED or ESCALATED (n).

Do not edit files. Do not spawn Anthropic-model reviewers or subagents. Do not run the full test suites. Leave GOCACHE unset.
