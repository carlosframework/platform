**PROCEED WITH CHANGES**

1. **Fix the two lines that say "not shown" where we know the answer is "no copy".** This is the main trust risk.
   - The draft line for instances that don't sleep says "Its database is copied a different way". The code's own sentence says the platform "does not keep a copy of its database" (`internal/dbreads/class.go:20-21`), and durability §4.4 says such an instance "has no backup" on UK, US and AU. Say "We don't keep a copy of this database yet" unless a record proves otherwise.
   - "Files aren't shown here yet" reads as "copied, not displayed". Files are published only for born-HA hosts (`internal/activator/hafiles.go:22-36`), and §4.4 says "App files have no copy". For other hosts, say they aren't copied.
   - The spec's rule covers missing records. These are known gaps, and an owner who loses uploads after reading a soft line will feel misled.

2. **Slice 1 is thin but worth shipping, with two things restored.** "Copied up to" and "go back as far as" are new, checkable facts, and #893 rides along.
   - Keep the "get a copy" command on other-region instances. `db pull` already forwards them (`internal/console/apidb.go:144`), so the cut should remove the metadata lines only.
   - Add the honest files line from point 1.
   - Don't announce slice 1 as the backups feature. The restore-test line in slice 2 is what builds confidence.

3. **Anchor "Copied up to 14:02".** Owners will read it as a freshness claim whatever the spec intends, and an instance asleep for three weeks will look three weeks stale. If a record of when the instance last slept or last ran exists, show it beside the line. I didn't verify that one does; if not, the copy must say the time is the last change saved, not the last check.

4. **Split slice 2 and ship the per-box records first.**
   - **2a:** per-box records, the identity bracket, arming, and operator alerts. This fixes a real fault today: each box's publish replaces the single object, so boxes erase each other's verdicts.
   - **2b:** `copy_since`, the console reader, the test line and the operator view.
   - The bracket is reuse and earns its place. The reader machinery (per-box change scopes, `ReadGate`, six-hour relist, enumerating every `copy_since` path) is the part that is bigger than "medium". 2a lets drills run and alert while it is built.

5. **Give drills a coverage target, not only a time budget.** The run is sequential and capped at 25 today (`internal/ops/ops.go:270`); a 45-minute budget on a full box may mean each host is tested every few weeks. Then most owners see an old test or "never tested", which lowers confidence. Set a target such as every host within 7 days, alert operators when the oldest verdict passes it, and state the cadence in the panel.

6. **Put a pull credential before the managed export.** The export is the right answer to "what if I lose the service", but it is the heaviest slice, it waits on slice 2, and review has made it heavier (envelope, guarded client, create-only probe, attempt directories).
   - **3a (small):** a narrow service role that may run `db pull`, which `dbGate` refuses today for every non-person principal (`apidb.go:119`). An owner's cron job or CI then takes a nightly copy to anywhere, on every plan, with no credential custody and no outbound path from boxes.
   - **Its cost:** it lets service credentials read database contents, which was a deliberate refusal and needs its own ruling and review. It is easy for developers, not for everyone.
   - **3b:** the managed export, for owners who want zero-touch.
   - **Reject the scheduled download link.** The console never holds a restored database (`apidb.go:1-5`), so it means storing restored copies platform-side and emailing a bearer link to a whole database. It also only works if someone downloads it.

7. **Check which providers honour create-only writes before building 3b.** Refusal 2 turns away any destination that ignores `If-None-Match: *`. I couldn't verify provider support from here. If a popular cheap destination fails the probe, "very easy" fails at setup with a message owners can't act on.

8. **Risks not yet covered.**
   - **Nobody tests the owner's copy.** A nightly success line invites the same false comfort the spec refuses elsewhere. Add `carlos backups export verify`, run on the owner's machine: fetch the newest complete attempt, check the manifest hash, open it. Warn at setup that a lost age key means unreadable copies.
   - **The export looks like a full backup.** `"files": "not_included"` lives only in the manifest. Put it on the panel line and in the setup email.
   - **Owners aren't told when it stops.** Only two failed nights email them. Downgrades and repeated deferrals should too: email when the newest copy is more than N days old, whatever the cause.
   - **Deferred exports lose their drill.** That gives paying owners worse test coverage exactly when capacity is short. Fall back to a plain drill.
   - **History is 7 days** (`internal/lease/lease.go:93-95`). Say so in the panel, since an owner who notices a bad change after a week has only the export.
   - **"We've been alerted" is a promise.** On a self-hosted deployment, nobody may be receiving it.

I changed no files, so `FABLE-GUIDANCE-member-backups.md` is still empty. Plan mode was active, but the brief is a read-only review with nothing to implement, so there is no plan file.
