# Rolling app alerts slice 1: copies not running

Branch `app-alerts-1790`. Spec:
`docs/superpowers/specs/2026-12-07-app-alerts-addendum.md`. Plan:
`docs/superpowers/plans/2026-12-07-app-alerts-1-copy-unhealthy.md`.

Follow the normal release process. Dev first, then flagship.

## The rule is off until an operator turns it on

The new rule, copies not running (`copy_unhealthy`), is off by default.
Rolling the release changes nothing an operator sees until someone turns
it on under Fleet > Alerts, for the whole fleet or for single apps.

## Hubs need this release first

A copy is judged from its hub's heartbeat. Only hubs on v0.55.0 or later
write the fields the rule needs: how long each copy has not been running,
when the table was read, and whether it was whole. A hub on an older
release still lists its copies, but the rule does not judge them. The
Rules page names those hubs, at most ten of them, so roll the boxes
before turning the rule on.

## Heartbeat size

The heartbeat grows by a few fields per copy. A heartbeat stays at or
under 768 KiB with the new fields. If it would go over, the box drops the
copy fields and marks the heartbeat as having done so. If it is still too
big, the box writes the old shape, as today, with no mark.

The Rules page names a hub that dropped the fields. It knows one by the
mark, or, for the old shape, because the hub is on v0.55.0 or later and
lists copies with no `replica_copies_sampled_at`. Two limits:

- It names at most ten such hubs, the first by name. On a large fleet a
  hub can drop the fields and not be named.
- A hub whose release does not read as a version (a dev build) is not
  named when it writes the old shape.

To check one hub, read its heartbeat: `copy_fields_dropped`, or copies
with no `replica_copies_sampled_at`, mean its copies are not judged.

Before the roll, the largest dev hub heartbeat was 33,887 bytes
(`status/boxes/sophie-knitting.json` in `carlos-dev-640012953448`, read
2026-12-07).

After the dev roll, read the sizes again. This is read-only:

```
aws s3 ls --profile kass s3://carlos-dev-640012953448/status/boxes/
```

Record the largest here, with the date:

- After the dev roll: not read yet.

## Census

The root-read census proposal is
`docs/superpowers/notes/census-proposal-app-alerts-1.md`, with its overlay
`internal/provision/testdata/plan14-root-reads-app-alerts-1.tsv`. No unit
adds a root read. The reviewer's verdicts go on #280 before the merge.

The record-write census (9B8) re-pins three digests in
`internal/provision/app_alerts_1_census_test.go`: `WriteBox` (it now picks
one of three bodies by size; the key and the compare-and-swap write are
unchanged), `finishDemoClaimAbort` (it also deletes the app's per-app alert
settings) and `routeDecls` (two new settings routes). No record write is
added.

## Copy

The rule's text (its title, the alert messages and the Rules page lines)
is a draft. It stays a draft until Paul's copy review is applied, and
nothing merges before that.
