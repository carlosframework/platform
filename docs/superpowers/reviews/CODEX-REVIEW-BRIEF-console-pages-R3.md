# Console pages: review brief, round 3 (the last)

Read `CODEX-REVIEW-BRIEF-console-pages-R1.md` for the change and its rules,
and `CODEX-FINDINGS-console-pages-R2.md` for round 2. Review the commit after
`a861053a2` (the fixes) against those findings, then anything the fixes broke.
Verify each resolution in the code; do not take this list's word for it.

Round 2 said the serving-evidence family needed one rule and guard tests.
The rule: `copyTally.serves(version)`. A page says a version is live only when
every copy that is not down is known to serve it, or sleeps having last served
the build it would wake on. Nothing else (the channel pointer, the installed
stamp, silence, a static address) is evidence.
`TestNoPageClaimsAnInstalledVersion` renders Overview, Releases (heading, lamp
and pending card), the first-deploy heading and the apps list over six states.

1. The Releases fixture has no route, so it expects "Live". The rendered
   "Live now" case is in the guard test.
2. `RouteView.serving` is the registry's `ServingVersion` or the box's
   `RouteServing`, with no fallback for units: such a copy is up, its version
   not known. With no sweep a local row is unknown, before asleep or failed.
   `Resting` counts a sleeper only when its last served build is the one
   installed; the Running tab says unknown for the same rows.
3. Static: `serves` is false, the lamp is neutral, the heading is "{app} is
   running" and never "Live is up to date".
4. `judge` keeps every copy problem: the tally counts down only on the word
   of the sweep, the hub or a box.
5. The journey's live stage needs `serves` (static: ready, one version ever
   shipped). `handleApp` tallies once, for it and for the overview.
6. Pending card: `NowOn` uses the live lamp's word, or the step's name.
7. `AppView.channel` returns the `(all)` listing error for every channel, and
   an unread manifest on the page stops "Live is up to date". Page 1 holds the
   newest by store time, so an unread new release is on it.
8. `InstanceRow.Worker` and `LadderRoute.Worker`: no external link. Workers
   are left out of a canary's addresses.

Say READY or NOT READY. List P1/P2/P3 findings with file:line, a concrete
failure and a fix. Report only what a user or operator would meet.
