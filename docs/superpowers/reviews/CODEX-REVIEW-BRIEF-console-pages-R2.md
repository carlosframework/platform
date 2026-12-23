# Console pages: review brief, round 2

Read `CODEX-REVIEW-BRIEF-console-pages-R1.md` for the change and its rules,
and `CODEX-FINDINGS-console-pages-R1.md` for round 1. Review the commit after
`04560bc32` (the fixes) against those findings, then anything the fixes broke.
Verify each resolution in the code; do not take this list's word for it.

1. TestLogsToolbar: classes checked by token, Follow and Pause secondary.
2. Versions: `RouteView.serving` holds what a copy serves (local:
   `ServingVersion`, or `Version` for a systemd unit, which the adopt pass
   stamps only after its restart; remote: `RouteServing`). Replicas count each
   healthy copy's own version. An awake copy that names none is
   `Unversioned`. `Resting` stays the installed build: it is what wakes.
   The Running tab's version column is the installed build, as before.
3. Late sweep: `onTime` judges a reading by when it was ready.
4. Hub evidence: the sweep and the hub are read apart. `RouteView.desired`
   makes a replicated host with no hub reading unknown, whatever its box says.
5. "Everything looks good": `Unseen` covers starting, unversioned, unsampled
   and unknown copies, and domains no report reads. `judge` no longer lifts
   the verdict of an app still starting.
6. Static and service: setting-up and failed first; a service is unsampled;
   a static site is "running" with no version. A static address is answered
   from the channel pointer on each request (`edge/static.go`), with no
   adoption step, so `serves` accepts it for "Live now".
7. "The others still are" and "The rest still report" need every copy known.
   Step counts name sleeping copies.
8. Cold cost: the apps list waits 250 ms, Releases 1 s; the host index is
   built once. The refresh a miss starts is the shared, detached one. That is
   the "explicit unavailable state" option of finding 8.
9. Pending card: `CanConfirm`, `CanReject`.
10. Promotion menu, and the Running now buttons: `mayPromote`.
11. "Live now": `markLive`; the delay stays beside the actor; "Live is up to
    date" needs its pointers and listing read, and every copy accounted for.
12. Workers: left out of live copies and address picks when there is anything
    else, and never linked.
13. One `h1`, two spans. 14. Labels. 15. Unused CSS and copy removed.
Also: the email link page's CSP starts from `default-src 'none'`, and the
themed claim page is tested with a footer.

Say READY or NOT READY. List P1/P2/P3 findings with file:line, a concrete
failure and a fix. Report only what a user or operator would meet.
