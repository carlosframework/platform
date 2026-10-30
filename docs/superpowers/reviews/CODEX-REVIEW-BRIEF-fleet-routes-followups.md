# Review brief: fleet-routes-followups (deferred minors of #457 Phase 1a), round 1 of 3

Repo carlos/platform, branch `fleet-routes-followups`, diff `65fd8060..<this brief's parent>`.
Authorities: main's code (fleet public routes merged 65fd8060, live in v0.32.0 on dev and flagship), the spec docs/superpowers/specs/2026-10-29-fleet-public-routes-design.md, AGENTS.md (census, stopping rules).

You are an independent reviewer. The branch closes the follow-ups listed in docs/superpowers/reviews/fleet-public-routes-deferred-minors.md (dispositions at its end) as triaged in docs/superpowers/reviews/CODEX-FINDINGS-fleet-public-routes-branch-R2.md. Commits by area: registry (SetFleetBoxIf membership witness; PutForward's kept-column list from one production literal `forwardKept`; dns_checked_at preservation; PutForward refuses a non-forward kind, empty Host or non-fleet Region with new sentinel ErrNotForward in remoteErrors), edge (upgrade-close cancels the request context; HTTP plan-throttle path for a forward row; box-side throttle exemption test; comment), console (comments, merged loop firstFleetPlacement, TestFleetFromRoutesSplitOnForwardRows), host (comments; budget test checks the removal PUT; §6 baseline clause), 27fe53bb (one owner map: Registry.FleetOwners used by Edge.Reload and hubFleetOwners), e2e (catch-all after trash, oks<=6, no first-dial 401, gate origin pinned, Region passed), docs, census overlay.

## What to check
1. No behaviour change beyond the stated tightenings: PutForward's new refusals cannot reject anything the forward phase legitimately writes (read internal/provision/forward.go's call sites); ErrNotForward over the remote transport; the owner-map fold keeps Reload's and the hub's owner semantics identical (raw account, missing fleets, read errors), and keeps the forward phase and the edge converging and failing closed.
2. The tests: does each new test fail without its fix (the report claims mutations), and is any vacuous.
3. Census: verdict for every unit and envelope on docs/superpowers/notes/census-proposal-fleet-routes-followups.md (Edge.Reload, Registry.PutForward, var putForwardSQL, Registry.FleetOwners (new), hubFleetOwners, the registry field list re-pin, envelopes internal/edge, internal/host, internal/registry), per AGENTS.md "Getting a change approved".
4. The skipped items: is any skip wrong (something that should have been done here)?

## Severity
P1 unsafe/wrong/fails, blocks merge; P2 wrong or missing, fixed without another round; P3 polish.

## Output
Findings P1, P2, P3 with evidence (file:line), failure scenario, fix. Census verdicts. End with exactly one verdict: READY, READY AFTER FIXES, or NOT READY.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
