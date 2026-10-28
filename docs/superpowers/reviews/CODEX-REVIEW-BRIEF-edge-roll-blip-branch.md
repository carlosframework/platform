# Review brief: edge-roll-blip whole branch (#434 part B, option 2), round 1 of 3

Repo carlos/platform, branch `edge-roll-blip`, commit fe5e9dc57052161113924df354af9d45bea4cb4e (the commit before this brief).
Under review: the diff `ee066183642d4b8e374f4fa5052b0b92349a60fc..fe5e9dc57052161113924df354af9d45bea4cb4e` (origin/main is merged in; review the branch's own changes:
`git diff ee066183642d4b8e374f4fa5052b0b92349a60fc..fe5e9dc57052161113924df354af9d45bea4cb4e`). Mostly `internal/edge/`, one test fixture in
`internal/host/applessroute_test.go`, census overlay files, and docs.
Authorities: the spec `docs/superpowers/specs/2026-10-27-edge-roll-blip-design.md`
(rev 4; its own review ended at round 3, READY AFTER FIXES, P2s applied) and the plan
`docs/superpowers/plans/2026-10-27-edge-roll-blip.md`; AGENTS.md. Do not review against
unmerged branches.

You are an independent reviewer. Read the spec, then the diff, and check the code against
the spec and against the existing code it touches.

## Fixed: do not re-argue

- Paul's ruling, 2026-10-28, on amadan #434 ("2 then 3"): scope is the local-upstream hold
  plus a startup log line. No `carlos-edge.socket`, no unit, root, updater, install or
  rollback change. The spec's "Later: option 3" section is not built and not under review.
- Controller ruling (in `docs/superpowers/reviews/edge-roll-blip-ledger-minors.md`): no
  idempotent-request replay in this branch. Requests queued in a local upstream's accept
  backlog when it closes its listener are reset after connect; the dial hold cannot cover
  them, and the witness counts them separately as `resets` (bounded by its 8 workers).
  You may say whether that ruling leaves a defect, but not as a P1 unless the code is wrong.

## What to check

1. D10 (`localhold.go`, `tcpProxy`, `genproxy.go` unix paths): local detection, one
   absolute deadline bounding every attempt and wait, what is retried, causes filed
   (`answered.go`/`proxyCause`), no goroutine or connection leak, behaviour unchanged for
   non-local upstreams and with the hold off.
2. D10b (`prober.go` Hold/readmitHold, `multiProxy` DialContext): never dials an ejected
   upstream; no Eject on budget exhaustion or cancel; formula vs the prober's real tick
   schedule; races on shared prober state; the prober transport now dialing through
   `hold.dialer` (nil in production).
3. D8 (`listeners.go`, `RunWithActivatorReady`): binding behaviour identical to
   `ListenAndServe(TLS)` (empty-address defaults, TLS config, fatal message the large-box
   test greps), no change to when the edge accepts relative to startup/latch/certs.
4. Tests: do they test behaviour, would they fail on the regressions they name, are they
   fast and non-flaky in CI (loaded, sometimes -race), and does the witness
   (`localhold_witness_test.go`) measure honestly.
5. Cross-compile (darwin/windows) and anything linux-only.
6. Triage the deferred minors in `docs/superpowers/reviews/edge-roll-blip-ledger-minors.md`:
   name any that must be fixed before merge.

## Census (AGENTS.md "The census")

The census card is `docs/superpowers/notes/census-proposal-edge-roll-blip.md` (overlay
`internal/provision/testdata/plan14-root-reads-edge-roll-blip.tsv`). Give a verdict for every
unit and the re-pinned envelope (`internal/edge`), citing the lines you read: reject if the
change lets root open, run, query or follow anything it did not before from a path or input a
tenant, an app or a box agent can create, write or name; if it weakens a check, refusal,
validation, argument or environment root relies on; or if the diff cannot settle it.
Otherwise approve.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The census, and review of
  any newly changed security, root, termination or production-storage behaviour, still check
  the fix; see AGENTS.md, "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep
the review open.

## Output

Findings ranked P1, P2, P3. Each gives the area, the problem, the evidence (file:line,
verified), the failure scenario, a concrete fix and the invariant or trust boundary it breaks
(its fault family). Then the census verdicts (one line per unit and envelope). End with
exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run
the full test suites (a focused `go test ./internal/edge/ -run X` is fine if you need one).
