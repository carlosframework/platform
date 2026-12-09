Reviewer: Fable 5.2 (Claude subagent, read-only), brief CODEX-REVIEW-BRIEF-RELEASES-TAB-UX.md, tip 4d4ce1eb0. Round 1. Summary of the final answer below.

**Verdict for tip 4d4ce1eb0: READY AFTER FIXES**: two P2s, no P1. Both are
the same two Astra reported (ASTRA-FINDINGS-RELEASES-TAB-UX-R1.md) and are
fixed in 7892118d1.

## P2

- **P2-1. A canary build loses Make live on a one-channel app.**
  `decorateVersions` marked rows Live from every readable channel, and the
  template drops Make live on a Live row of a one-channel app; `canary/*`
  channels are in `Detail.Channels` (flow.go:312, filtered out of Live now
  by `liveNowTargets`). A canary's History[0] could also lend an unrelated
  Before, and a promote onto a canary a Proposed. Fault family: row state
  and control availability must describe the channel the control posts to.
- **P2-2. Live now's "<when> by <who>" credits a rollback to an earlier
  promoter.** `PromotedAt` is restamped by every signed write, while
  `Actor` is the newest audit entry naming the version, and a rollback
  appends no entry (release.go:1571-1573). Fault family: a displayed time
  and actor must refer to the same event.

## P3 (follow-up list, no round)

- A build live on one channel and proposed for another gets no Proposed
  chip on a ladder app (`Proposed = !Live && ...`); the card still shows it.
- The card shows "—" both when the channel's pointer is unreadable and when
  it serves nothing.
- `agoWords` sits beside the existing `ago` template func, so one page
  (Overview's activity feed beside the card) can show two time styles.

## Checks with no finding

Authority (same pending doors, CSRF, no route or gate touched); controls
apart from P2-1; parse fallbacks; Overview fields; escaping and markup
(only the static arrow icon is template.HTML); time helpers; wire shapes
(`handleAPIReleasesList` builds its own map, new `VersionView` fields are
`json:"-"`, `PendingChangeView` is page-only); updated test assertions
remain meaningful. Targeted console tests passed (236 s).
